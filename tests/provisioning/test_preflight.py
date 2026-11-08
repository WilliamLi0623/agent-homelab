"""Offline contract tests. Every artifact and site here is synthetic."""
import contextlib
import copy
import importlib.util
import io
import json
import os
from pathlib import Path
import shutil
import socket
import subprocess
import sys
import tempfile
from types import SimpleNamespace
import unittest
from unittest import mock


ROOT = Path(__file__).resolve().parents[2]
FIXTURES = Path(__file__).resolve().parent / "fixtures"
SPEC = importlib.util.spec_from_file_location(
    "preflight", ROOT / "tools/provisioning/preflight.py"
)
preflight = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(preflight)


class PreflightTests(unittest.TestCase):
    def setUp(self):
        self.manifest = json.loads((FIXTURES / "site-a.json").read_text())
        self.artifact_dir = FIXTURES / "artifacts-a"

    def check(self, manifest=None, artifact_dir=None):
        return preflight.evaluate(
            self.manifest if manifest is None else manifest,
            self.artifact_dir if artifact_dir is None else artifact_dir,
        )

    def category(self, category, result=None, status="invalid"):
        result = self.check() if result is None else result
        self.assertEqual(result["status"], status, result)
        self.assertIn(category, [d["category"] for d in result["diagnostics"]])

    def test_two_site_policies_and_deterministic_dependency_plan(self):
        for site in ("a", "b"):
            manifest = json.loads((FIXTURES / f"site-{site}.json").read_text())
            first = self.check(manifest, FIXTURES / f"artifacts-{site}")
            self.assertEqual(first["status"], "ready", first)
            self.assertEqual(first, self.check(manifest, FIXTURES / f"artifacts-{site}"))
            self.assertEqual(first["diagnostics"], [])
            self.assertEqual({p["consumer"] for p in first["plan"]}, {
                "hermes-environment", "hermes-launcher", "homelab-ops-launch",
                "homelab-ops-mcp", "homelab-run-agent", "worker-template-standard",
                "worker-template-large"})
            locations = [p["location"] for p in first["plan"]]
            self.assertLess(locations.index("/artifacts/0"), locations.index("/artifacts/1"))
            self.assertTrue(all(p["status"] == "verified" for p in first["plan"]))
        self.manifest["artifacts"].reverse()
        result = self.check()
        locations = [p["location"] for p in result["plan"]]
        self.assertLess(locations.index("/artifacts/6"), locations.index("/artifacts/5"))

    def test_unknown_fields_at_every_object_boundary_are_redacted(self):
        paths = [(), ("site",), ("site", "network"), ("site", "limits"),
                 ("site", "worker_vmids"), ("site", "private_state"),
                 ("artifacts", 0), ("artifacts", 0, "build_recipe"),
                 ("artifacts", 0, "provenance"),
                 ("artifacts", 0, "provenance", "notice")]
        for path in paths:
            manifest = copy.deepcopy(self.manifest)
            obj = manifest
            for key in path:
                obj = obj[key]
            obj["synthetic-sensitive-key"] = "synthetic-sensitive-value"
            result = self.check(manifest)
            self.category("unknown_field", result)
            self.assertNotIn("synthetic-sensitive", json.dumps(result))

    def test_schema_required_fields_types_and_revision(self):
        for value in (2, True, "1", None):
            manifest = copy.deepcopy(self.manifest)
            manifest["manifest_revision"] = value
            self.category("schema", self.check(manifest))
        del self.manifest["site"]["network"]
        self.category("required_field")

    def test_wrong_json_types_at_all_contract_leaves_fail_without_exception(self):
        paths = [("site", "os"), ("site", "template_vmids"),
                 ("site", "ops_inputs", 0), ("site", "network", "mode"),
                 ("artifacts", 0, "consumer"), ("artifacts", 0, "status")]
        for path in paths:
            for value in ({"synthetic-sensitive": "value"}, [], True, 1, None):
                manifest = copy.deepcopy(self.manifest)
                obj = manifest
                for key in path[:-1]:
                    obj = obj[key]
                obj[path[-1]] = value
                result = self.check(manifest)
                self.category("schema", result)
                self.assertNotIn("synthetic-sensitive", json.dumps(result))

    def test_unsupported_site_contracts(self):
        for key, value in [("os", "windows"), ("architecture", "arm64"),
                           ("storage", "network-filesystem")]:
            manifest = copy.deepcopy(self.manifest)
            manifest["site"][key] = value
            self.category("schema", self.check(manifest))
        for key, value in [("mode", "host"), ("egress", "unrestricted"),
                           ("pve_transport", "http"), ("ssh", "shell")]:
            manifest = copy.deepcopy(self.manifest)
            manifest["site"]["network"][key] = value
            self.category("schema", self.check(manifest))

    def test_protected_and_reserved_ranges_cannot_be_adopted(self):
        for first, last in [(101, 101), (210, 210), (231, 231), (2999, 3000),
                            (3899, 3900), (3990, 3990), (4000, 4999), (3100, 3000)]:
            manifest = copy.deepcopy(self.manifest)
            manifest["site"]["worker_vmids"] = {"first": first, "last": last}
            self.category("vmid_range", self.check(manifest))
        for vmids in ([3000, 3901], [3900, 3900], [3900, 3990], [3900, 3902]):
            manifest = copy.deepcopy(self.manifest)
            manifest["site"]["template_vmids"] = vmids
            self.category("schema", self.check(manifest))

    def test_limits_and_actual_ops_input_names(self):
        for key, value in [("max_workers", 101), ("max_large", 3), ("vm101_max_runs", 2)]:
            manifest = copy.deepcopy(self.manifest)
            manifest["site"]["limits"][key] = value
            self.category("ops_limits", self.check(manifest))
        for inputs in ([], self.manifest["site"]["ops_inputs"] + ["UNUSED_ENV"],
                       self.manifest["site"]["ops_inputs"] * 2):
            manifest = copy.deepcopy(self.manifest)
            manifest["site"]["ops_inputs"] = inputs
            self.assertEqual(self.check(manifest)["status"], "invalid")
        source = (ROOT / "internal/opsmcp/server.go").read_text()
        import re
        actual = set(re.findall(r'"(HOMELAB_OPS_MCP_[A-Z0-9_]+)"', source))
        self.assertEqual(set(self.manifest["site"]["ops_inputs"]), actual)

    def test_local_missing_mismatched_and_unresolved_fixtures(self):
        for fixture, category in [("missing", "artifact_missing"),
                                  ("mismatched", "digest_mismatch"),
                                  ("unresolved", "hermes_environment_unresolved")]:
            manifest = json.loads((FIXTURES / f"{fixture}.json").read_text())
            result = self.check(manifest)
            self.category(category, result, "blocked")
            self.assertNotEqual(result["plan"][0]["status"], "verified")
        self.category("runner_absent", result, "blocked")

    def test_each_binary_missing_duplicate_and_unresolved_entries(self):
        for name in ("homelab-ops-launch", "homelab-ops-mcp", "homelab-run-agent"):
            with self.subTest(consumer=name):
                original = next(a for a in self.manifest["artifacts"] if a["consumer"] == name)
                manifest = copy.deepcopy(self.manifest)
                manifest["artifacts"] = [a for a in manifest["artifacts"] if a["consumer"] != name]
                self.category("runner_absent" if name == "homelab-run-agent" else "consumer_absent",
                              self.check(manifest), "blocked")
                for duplicate_id in (True, False):
                    manifest = copy.deepcopy(self.manifest)
                    duplicate = copy.deepcopy(original)
                    if not duplicate_id:
                        duplicate["id"] = "synthetic-duplicate"
                    manifest["artifacts"].append(duplicate)
                    self.category("duplicate_artifact" if duplicate_id else "duplicate_consumer",
                                  self.check(manifest))
                for key in ("status", "version", "revision", "file", "sha256", "build_recipe", "provenance"):
                    manifest = copy.deepcopy(self.manifest)
                    artifact = next(a for a in manifest["artifacts"] if a["consumer"] == name)
                    artifact[key] = "unresolved" if key == "status" else None
                    result = self.check(manifest)
                    self.category("unresolved_metadata", result, "blocked")
                    self.assertEqual(next(p["status"] for p in result["plan"]
                                          if p["consumer"] == name), "unresolved")

    def test_ops_launcher_unknown_fields_and_duplicate_json_keys_are_redacted(self):
        original = next(a for a in self.manifest["artifacts"] if a["consumer"] == "homelab-ops-launch")
        for path in ((), ("build_recipe",), ("provenance",), ("provenance", "notice")):
            manifest = copy.deepcopy(self.manifest)
            obj = next(a for a in manifest["artifacts"] if a["consumer"] == original["consumer"])
            for key in path:
                obj = obj[key]
            obj["synthetic-sensitive-key"] = "synthetic-sensitive-value"
            result = self.check(manifest)
            self.category("unknown_field", result)
            self.assertNotIn("synthetic-sensitive", json.dumps(result))
        payload = json.dumps(self.manifest).replace(
            '"consumer": "homelab-ops-launch"',
            '"consumer": "homelab-ops-launch", "consumer": "synthetic-sensitive-value"')
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "manifest.json"
            path.write_text(payload)
            stdout = io.StringIO()
            with contextlib.redirect_stdout(stdout):
                code = preflight.main(["--offline", "--manifest", str(path),
                                       "--artifact-dir", str(self.artifact_dir)])
            self.assertEqual(code, 2)
            self.category("manifest_input", json.loads(stdout.getvalue()))
            self.assertNotIn("synthetic-sensitive", stdout.getvalue())

    def test_exact_revision_version_digest_and_provenance(self):
        for key, value in [("revision", "main"), ("revision", "123abcd"),
                           ("version", "latest"), ("version", "1.*"),
                           ("sha256", "sha256:missing"), ("architecture", "arm64")]:
            manifest = copy.deepcopy(self.manifest)
            manifest["artifacts"][0][key] = value
            self.category("schema", self.check(manifest))
        for key in ("version", "revision", "file", "sha256", "build_recipe", "provenance"):
            manifest = copy.deepcopy(self.manifest)
            manifest["artifacts"][0][key] = None
            self.category("unresolved_metadata", self.check(manifest), "blocked")
        for upstream in ("file:///example", "http://example.invalid/source",
                         "https://user:synthetic@example.invalid/source",
                         "https://example.invalid/?token=synthetic"):
            manifest = copy.deepcopy(self.manifest)
            manifest["artifacts"][0]["provenance"]["upstream"] = upstream
            self.category("upstream_reference", self.check(manifest))

    def test_recipe_and_notice_bytes_are_verified(self):
        for path in [("build_recipe",), ("provenance", "notice")]:
            manifest = copy.deepcopy(self.manifest)
            obj = manifest["artifacts"][0]
            for key in path:
                obj = obj[key]
            obj["sha256"] = "0" * 64
            self.category("digest_mismatch", self.check(manifest), "blocked")

    def test_missing_cyclic_duplicate_and_unused_dependencies(self):
        self.manifest["artifacts"][0]["requires"] = ["missing-dependency"]
        self.category("dependency_unresolved", status="blocked")
        self.manifest["artifacts"][0]["requires"] = ["hermes-launcher"]
        self.category("dependency_cycle", status="blocked")
        self.manifest["artifacts"][0]["requires"] = []
        extra = copy.deepcopy(self.manifest["artifacts"][0])
        self.manifest["artifacts"].append(extra)
        self.category("duplicate_artifact")
        extra["id"] = "unused-dependency"
        extra["consumer"] = "dependency"
        self.category("unused_artifact")
        self.manifest["artifacts"][0]["requires"] = [extra["id"]]
        self.assertEqual(self.check()["status"], "ready")

    def test_unresolved_dependency_blocks_dependents(self):
        self.manifest["artifacts"][0]["status"] = "unresolved"
        result = self.check()
        plan = {item["location"]: item["status"] for item in result["plan"]}
        self.assertEqual(plan["/artifacts/0"], "unresolved")
        self.assertEqual(plan["/artifacts/1"], "blocked")
        self.category("dependency_unresolved", result, "blocked")

    def test_private_state_is_a_declaration_never_opened(self):
        for directory in ("relative/state", "/", "/var/lib/../state", str(ROOT),
                          str(self.artifact_dir), "/var/lib/example.invalid/ops-a/",
                          "/var/lib/example.invalid/ops\n"):
            manifest = copy.deepcopy(self.manifest)
            manifest["site"]["private_state"]["directory"] = directory
            self.category("private_state_path", self.check(manifest))
        for key, value in [("state_path", "/etc/example.invalid"),
                           ("state_path", "/var/lib/example.invalid/ops-a/.env"),
                           ("audit_path", self.manifest["site"]["private_state"]["state_path"]),
                           ("directory_mode", "0755"), ("file_mode", "0644")]:
            manifest = copy.deepcopy(self.manifest)
            manifest["site"]["private_state"][key] = value
            self.assertEqual(self.check(manifest)["status"], "invalid")

    def test_launcher_must_declare_environment_dependency(self):
        self.manifest["artifacts"][1]["requires"] = []
        self.category("hermes_environment_dependency", status="blocked")

    def test_unsupported_verifier_host_fails_closed(self):
        with mock.patch.object(preflight.sys, "platform", "win32"):
            self.category("unsupported_verifier")

    def test_local_byte_boundary_refuses_escape_symlinks_and_special_files(self):
        for name in ("../credentials", "/etc/example.invalid", "a/../b", ".env", "auth.json"):
            manifest = copy.deepcopy(self.manifest)
            manifest["artifacts"][0]["file"] = name
            self.category("artifact_path", self.check(manifest))
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "link").symlink_to(self.artifact_dir, target_is_directory=True)
            self.category("artifact_directory", self.check(artifact_dir=root / "link"))
            for kind in ("symlink", "fifo", "directory", "hardlink"):
                candidate = root / kind
                if kind == "symlink":
                    candidate.symlink_to(self.artifact_dir / "hermes-environment.txt")
                elif kind == "fifo":
                    os.mkfifo(candidate)
                elif kind == "directory":
                    candidate.mkdir()
                else:
                    (root / "original").write_text("Synthetic data")
                    os.link(root / "original", candidate)
                manifest = copy.deepcopy(self.manifest)
                manifest["artifacts"][0]["file"] = kind
                self.category("artifact_file_type", self.check(manifest, root))

    def check_artifact_directory(self, path, cwd, status, exit_code):
        previous = os.getcwd()
        try:
            os.chdir(cwd)
            result = self.check(artifact_dir=path)
        finally:
            os.chdir(previous)
        cli = subprocess.run(
            [sys.executable, str(ROOT / "tools/provisioning/preflight.py"),
             "--offline", "--manifest", str(FIXTURES / "site-a.json"),
             "--artifact-dir", os.fspath(path)],
            cwd=cwd, capture_output=True, text=True, check=False,
        )
        self.assertEqual(result["status"], status, result)
        self.assertEqual(cli.returncode, exit_code, cli.stdout + cli.stderr)
        self.assertEqual(cli.stderr, "")
        self.assertEqual(json.loads(cli.stdout), result)
        if status == "invalid":
            self.assertEqual(result["diagnostics"], [
                {"location": "/artifact_directory", "category": "artifact_directory"}])
            self.assertEqual(result["plan"], [])

    def test_artifact_directory_rejects_parent_traversal_before_normalization(self):
        with tempfile.TemporaryDirectory() as tmp:
            supplied, actual = Path(tmp) / "supplied", Path(tmp) / "actual"
            shutil.copytree(self.artifact_dir, supplied)
            shutil.copytree(FIXTURES / "artifacts-b", actual)
            (actual / "child").mkdir()
            (supplied / "child").mkdir()
            (supplied / "redirect").symlink_to(actual / "child", target_is_directory=True)
            self.category("digest_mismatch", self.check(artifact_dir=actual), "blocked")
            # Kernel traversal reaches B, whereas lexical normalization selects A.
            with open(str(supplied) + "/redirect/../hermes-environment.txt", "rb") as stream:
                self.assertEqual(stream.read(), (actual / "hermes-environment.txt").read_bytes())
            for relative in ("redirect/..", "nonexistent/..", "child/..", "../supplied"):
                for path in (relative, str(supplied) + "/" + relative):
                    with self.subTest(path=path):
                        self.check_artifact_directory(path, supplied, "invalid", 2)

    def test_artifact_directory_rejects_empty_and_odd_components(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            shutil.copytree(self.artifact_dir, root / "supplied")
            for name in ("odd\\name", "odd\nname", "odd\x7fname"):
                shutil.copytree(self.artifact_dir, root / name)
            for path in ("", "supplied//.", ".//supplied", "/" + str(root / "supplied"),
                         "odd\\name", "odd\nname", "odd\x7fname"):
                with self.subTest(path=path):
                    self.check_artifact_directory(path, root, "invalid", 2)

    def test_artifact_directory_preserves_relative_dot_and_trailing_slashes(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            # Ordinary names, including spaces and hidden directories, remain usable.
            supplied = root / ".supplied artifacts"
            shutil.copytree(self.artifact_dir, supplied)
            for path in (supplied, supplied.name, "./" + supplied.name,
                         supplied.name + "/", supplied.name + "///",
                         "./" + supplied.name + "/./", str(supplied) + "/"):
                with self.subTest(path=path):
                    self.check_artifact_directory(path, root, "ready", 0)
            for path in (".", "./"):
                with self.subTest(path=path):
                    self.check_artifact_directory(path, supplied, "ready", 0)

    def test_no_network_execution_credentials_or_writes(self):
        # Limit reads to the schema and explicitly declared fixture files. No
        # ambient configuration, environment values, private state or credentials.
        real_open = os.open
        allowed_names = {p.name for p in self.artifact_dir.iterdir()}
        def guarded_open(path, flags, *args, **kwargs):
            self.assertFalse(flags & (os.O_WRONLY | os.O_RDWR | os.O_CREAT | os.O_TRUNC))
            if not flags & os.O_DIRECTORY:
                self.assertIn(str(path), allowed_names)
            return real_open(path, flags, *args, **kwargs)
        with contextlib.ExitStack() as stack:
            for name in ("socket.socket", "socket.create_connection", "subprocess.Popen", "os.system"):
                stack.enter_context(mock.patch(name, side_effect=AssertionError(name)))
            stack.enter_context(mock.patch.dict(os.environ, {"HOMELAB_OPS_MCP_PVE_TOKEN": "synthetic-only"}))
            stack.enter_context(mock.patch("os.open", side_effect=guarded_open))
            stack.enter_context(mock.patch("builtins.open", side_effect=AssertionError("unexpected read")))
            stack.enter_context(mock.patch("io.open", side_effect=AssertionError("unexpected read")))
            self.assertEqual(self.check()["status"], "ready")

    def test_cli_json_exit_codes_redaction_and_offline_required(self):
        for fixture, expected in [("site-a", 0), ("missing", 3), ("mismatched", 3), ("unresolved", 3)]:
            stdout = io.StringIO()
            with contextlib.redirect_stdout(stdout):
                code = preflight.main(["--offline", "--manifest", str(FIXTURES / f"{fixture}.json"),
                                       "--artifact-dir", str(self.artifact_dir)])
            self.assertEqual(code, expected)
            self.assertEqual(json.loads(stdout.getvalue())["status"], "ready" if expected == 0 else "blocked")
        for args in ([], ["--apply"], ["--offline", "--manifest", "/synthetic-sensitive-path"],
                     ["--offline", "--manifest", "synthetic", "--artifact-dir", "synthetic", "--extra-secret"]):
            stdout, stderr = io.StringIO(), io.StringIO()
            with contextlib.redirect_stdout(stdout), contextlib.redirect_stderr(stderr):
                code = preflight.main(args)
            self.assertEqual(code, 2)
            self.assertNotIn("synthetic", stdout.getvalue() + stderr.getvalue())
            self.assertEqual(json.loads(stdout.getvalue())["status"], "invalid")

    def test_json_duplicate_keys_malformed_input_and_missing_file(self):
        for payload in ('{"manifest_revision":1,"manifest_revision":1}', '{"secret": NaN}',
                        '{"secret":', '[]', '{"manifest_revision":1e999}'):
            with tempfile.TemporaryDirectory() as tmp:
                manifest = Path(tmp) / "input.json"
                manifest.write_text(payload)
                stdout = io.StringIO()
                with contextlib.redirect_stdout(stdout):
                    code = preflight.main(["--offline", "--manifest", str(manifest),
                                           "--artifact-dir", str(self.artifact_dir)])
                self.assertEqual(code, 2)
                self.assertNotIn("secret", stdout.getvalue())

    def test_documentation_manifest_cannot_claim_ready(self):
        manifest = json.loads((ROOT / "artifacts/manifest.example.json").read_text())
        result = self.check(manifest)
        self.category("hermes_environment_unresolved", result, "blocked")
        self.category("runner_unresolved", result, "blocked")
        self.assertTrue(all(a["sha256"] is None for a in manifest["artifacts"]))


class PVEACLTests(unittest.TestCase):
    """PR-E lives in the registered preflight partition; all inputs are synthetic."""

    # Independent output contract: never derive these names from the checker.
    RECEIPT_CHECKS = {
        "input_files", "sheet", "binding", "token_identity", "privsep", "token_expiry",
        "user_identity", "user_enabled", "user_expiry", "no_password_hint", "no_group_hint",
        "census", "worker_pool", "standard_template", "worker_storage", "other_guests",
        "bridge_disabled", "effective_exact", "acl_equal", "acl_exact",
    }
    RECEIPT_CATEGORIES = {
        "usage", "unsupported_platform", "input_file", "input_size", "input_changed",
        "json", "duplicate_key", "shape", "sheet", "binding", "bridge_unverified",
        "user_realm", "token_identity", "privsep", "token_expiry", "user_identity",
        "user_disabled", "user_expiry", "user_groups", "never_granted", "owner_review_required",
        "effective_path", "effective_mismatch", "protected_scope", "acl_path", "acl_equality",
        "acl_mismatch", "duplicate_record", "role_reference", "internal",
    }
    TOKEN_EXPIRE = 1807654321
    USER_EXPIRE = 1809876543

    @classmethod
    def setUpClass(cls):
        spec = importlib.util.spec_from_file_location(
            "check_pve_acl", ROOT / "tools/provisioning/check_pve_acl.py")
        cls.checker = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(cls.checker)

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(prefix="synthetic-acl-")
        self.addCleanup(self.tmp.cleanup)
        self.directory = Path(self.tmp.name)
        self.now = 1800000123
        self.user = "synthetic-user@pve"
        self.token = "synthetic-token"
        self.permissions = {
            "/vms": {"VM.Audit": 1},
            "/pool/synthetic-pool": {"VM.Allocate": 1, "VM.Config.Options": 1,
                                     "VM.PowerMgmt": 1, "VM.Audit": 1},
            "/vms/3900": {"VM.Clone": 1, "VM.Audit": 1},
            "/storage/synthetic-storage": {"Datastore.AllocateSpace": 1},
        }
        self.data = {
            "sheet": json.loads((ROOT / "artifacts/pve-token-acl.sheet.json").read_text()),
            "binding": {"schema_version": 1, "user_id": self.user, "token_id": self.token,
                        "placeholders": {"<worker-pool>": "synthetic-pool",
                                         "<standard-template>": "3900",
                                         "<worker-storage>": "synthetic-storage",
                                         "<bridge>": None}},
            "permissions": self.permissions,
            "tokens": [{"tokenid": self.token, "privsep": 1,
                        "expire": self.TOKEN_EXPIRE}],
            "users": [{"userid": self.user, "enable": 1, "expire": self.USER_EXPIRE}],
            "acls": [], "roles": [],
        }
        for i, (path, privileges) in enumerate(self.permissions.items()):
            role = "synthetic-role-" + str(i)
            self.data["roles"].append({"roleid": role, "privs": ",".join(privileges)})
            for kind, identity in (("user", self.user), ("token", self.user + "!" + self.token)):
                self.data["acls"].append({"path": path, "propagate": 1, "roleid": role,
                                          "type": kind, "ugid": identity})

    def args(self):
        args = []
        for name, value in self.data.items():
            path = self.directory / (name + ".json")
            path.write_text(json.dumps(value))
            args.extend(["--" + name, str(path)])
        return args + ["--now", str(self.now)]

    def assert_receipt(self, output, stderr, category=None, code=1):
        self.assertEqual(stderr, "")
        timestamps = {self.now, self.TOKEN_EXPIRE, self.USER_EXPIRE}
        metadata = set()
        for name in ("tokens", "users"):
            for row in self.data[name] if type(self.data[name]) is list else []:
                if type(row) is dict and type(row.get("expire")) is int and row["expire"] > 1:
                    timestamps.add(row["expire"])
                if type(row) is dict:
                    for field in ("comment", "email", "realm-type"):
                        value = row.get(field)
                        if type(value) is str and value:
                            metadata.add(value)
        for value in metadata:
            self.assertNotIn(json.dumps(value), output + stderr)
        for role in self.data["roles"] if type(self.data["roles"]) is list else []:
            if type(role) is dict:
                for value in role.values():
                    if type(value) is str and value:
                        self.assertNotIn(json.dumps(value), output + stderr)
        for marker in ("synthetic", *(str(value) for value in timestamps),
                       "3900", "4000", str(self.directory),
                       "/vms", "/pool", "/storage", "VM.Audit", "VM.Clone", "@pve"):
            self.assertNotIn(marker, output + stderr)
        receipt = json.loads(output)
        self.assertEqual(set(receipt), {"alias", "ok", "categories", "checks", "counts"})
        self.assertEqual(receipt["alias"], "PVE-TOKEN-A")
        self.assertIs(type(receipt["ok"]), bool)
        self.assertEqual(receipt["ok"], code == 0)
        self.assertIs(type(receipt["categories"]), list)
        self.assertTrue(all(type(value) is str and value in self.RECEIPT_CATEGORIES
                            for value in receipt["categories"]))
        self.assertEqual(receipt["categories"], [] if category is None else [category])
        self.assertIs(type(receipt["checks"]), dict)
        self.assertEqual(set(receipt["checks"]), self.RECEIPT_CHECKS)
        self.assertTrue(all(type(v) is bool for v in receipt["checks"].values()))
        self.assertTrue(all(value == (code == 0) for name, value in receipt["checks"].items()
                            if name != "input_files"))
        self.assertIs(type(receipt["counts"]), dict)
        self.assertEqual(set(receipt["counts"]), {"effective_paths", "unrelated_users"})
        self.assertTrue(all(type(v) is int for v in receipt["counts"].values()))
        self.assertEqual(receipt["counts"], {
            "effective_paths": len(self.data["permissions"]) if code == 0 else 0,
            "unrelated_users": len(self.data["users"]) - 1 if code == 0 else 0,
        })
        return receipt

    def invoke(self, args=None, category=None, code=1):
        stdout, stderr = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(stdout), contextlib.redirect_stderr(stderr):
            result = self.checker.main(self.args() if args is None else args)
        self.assertEqual(result, code)
        return self.assert_receipt(stdout.getvalue(), stderr.getvalue(), category, code)

    def test_exact_candidate_passes_offline_without_writes(self):
        args = self.args()
        before = {p: p.read_bytes() for p in self.directory.iterdir()}
        real_open = os.open

        def readonly(path, flags, *rest, **kwargs):
            self.assertFalse(flags & (os.O_WRONLY | os.O_RDWR | os.O_CREAT | os.O_TRUNC))
            return real_open(path, flags, *rest, **kwargs)

        with mock.patch.object(self.checker.os, "open", side_effect=readonly), \
                mock.patch.object(socket, "socket", side_effect=AssertionError("network")), \
                mock.patch.object(subprocess, "Popen", side_effect=AssertionError("process")):
            receipt = self.invoke(args, code=0)
        self.assertTrue(all(receipt["checks"].values()))
        self.assertEqual(receipt["counts"]["effective_paths"], 4)
        self.assertEqual(before, {p: p.read_bytes() for p in self.directory.iterdir()})

    def test_missing_extra_privilege_and_propagation(self):
        for change in ("missing", "extra", "propagation"):
            with self.subTest(change=change):
                saved = copy.deepcopy(self.permissions)
                privileges = self.permissions["/pool/synthetic-pool"]
                if change == "missing":
                    del privileges["VM.Allocate"]
                elif change == "extra":
                    privileges["VM.Migrate"] = 1
                else:
                    privileges["VM.Allocate"] = 0
                self.invoke(category="effective_mismatch")
                self.permissions.clear()
                self.permissions.update(saved)

    def test_never_granted_on_every_path_even_zero(self):
        never = ["Permissions.Modify", "VM.Config.Disk", "VM.Config.Network", "VM.Config.CPU",
                 "VM.Config.Memory", "VM.Config.HWType", "VM.Console", "VM.Monitor",
                 "VM.Snapshot", "VM.Snapshot.Rollback", "VM.Snapshot.synthetic-future",
                 "Datastore.Allocate"]
        for path in list(self.permissions) + ["/vms/4000", "/sdn/zones/synthetic-bridge", "/"]:
            for privilege in never:
                for flag in (0, 1):
                    with self.subTest(path=path, privilege=privilege, flag=flag):
                        permissions = copy.deepcopy(self.permissions)
                        self.data["permissions"] = permissions
                        permissions.setdefault(path, {})[privilege] = flag
                        self.invoke(category="never_granted")
        self.data["permissions"] = self.permissions

    def test_conditional_privileges_need_new_review(self):
        for privilege in ("Pool.Allocate", "Sys.Audit", "Sys.Modify", "Sys.synthetic-future"):
            self.permissions["/pool/synthetic-pool"][privilege] = 1
            self.invoke(category="owner_review_required")
            del self.permissions["/pool/synthetic-pool"][privilege]

    def test_extra_and_protected_paths(self):
        for path in ("/", "/nodes", "/nodes/synthetic-node", "/sdn", "/access",
                     "/access/synthetic-scope", "/pool/synthetic-other", "/vms/3900/child"):
            with self.subTest(path=path):
                self.permissions[path] = {"VM.Audit": 1}
                self.invoke(category="effective_path")
                del self.permissions[path]
        del self.permissions["/vms"]
        self.invoke(category="effective_mismatch")

    def test_other_guests_are_audit_only(self):
        for vmid in ("101", "210", "3000", "3901", "3902", "3990", "4000", "4999"):
            path = "/vms/" + vmid
            self.permissions[path] = {"VM.Audit": 1}
            self.invoke(code=0)
            self.permissions[path]["VM.PowerMgmt"] = 1
            self.invoke(category="protected_scope")
            del self.permissions[path]

    def test_token_metadata(self):
        original = copy.deepcopy(self.data["tokens"])
        self.data["tokens"][0]["expire"] = self.now + 90 * 86400
        self.invoke(code=0)
        for field, value, category in (
                ("privsep", 0, "privsep"), ("privsep", None, "shape"),
                ("expire", 0, "token_expiry"), ("expire", self.now, "token_expiry"),
                ("expire", self.now - 1, "token_expiry"),
                ("expire", self.now + 90 * 86400 + 1, "token_expiry"),
                ("tokenid", "synthetic-wrong", "token_identity")):
            self.data["tokens"] = copy.deepcopy(original)
            self.data["tokens"][0][field] = value
            self.invoke(category=category)
        for field in ("expire", "privsep"):
            self.data["tokens"] = copy.deepcopy(original)
            del self.data["tokens"][0][field]
            self.invoke(category="shape")
        for rows in ([], original * 2, original + [dict(original[0], tokenid="synthetic-other")]):
            self.data["tokens"] = rows
            self.invoke(category="token_identity")

    def test_user_policy_and_no_password_hint(self):
        original = copy.deepcopy(self.data["users"])
        self.data["users"][0]["expire"] = 0
        self.invoke(code=0)
        for field, value, category in (
                ("enable", 0, "user_disabled"), ("expire", self.now, "user_expiry"),
                ("expire", self.now + 1, "user_expiry"), ("groups", "synthetic-group", "user_groups"),
                ("password", "synthetic-secret", "shape"),
                ("password_login", True, "shape")):
            self.data["users"] = copy.deepcopy(original)
            self.data["users"][0][field] = value
            self.invoke(category=category)
        for rows in ([], original * 2):
            self.data["users"] = rows
            self.invoke(category="user_identity")
        unrelated = {"userid": "synthetic-other@pve", "enable": 0, "expire": 0}
        self.data["users"] = original + [unrelated, unrelated]
        self.invoke(category="user_identity")
        self.data["users"] = original
        self.data["binding"]["user_id"] = "synthetic-user@pam"
        self.invoke(category="user_realm")

    def test_pve_user_list_optional_fields_are_accepted(self):
        original = copy.deepcopy(self.data["users"])
        for metadata in (
                {"comment": "synthetic-comment"},
                {"email": "synthetic@example.invalid"},
                {"realm-type": "pve"},
                {"comment": "synthetic-comment", "email": "synthetic@example.invalid",
                 "realm-type": "pve"},
                {"comment": "", "email": "synthetic arbitrary text\n", "realm-type": "pve"}):
            for bound in (True, False):
                with self.subTest(metadata=metadata, bound=bound):
                    self.data["users"] = copy.deepcopy(original)
                    if not bound:
                        self.data["users"].append({
                            "userid": "synthetic-other@pve", "enable": 0, "expire": 0})
                    self.data["users"][-1].update(metadata)
                    self.invoke(code=0)

    def test_pve_user_list_optional_fields_require_strings(self):
        original = copy.deepcopy(self.data["users"])
        for field, valid in (("comment", "synthetic-comment"),
                             ("email", "synthetic@example.invalid"), ("realm-type", "pve")):
            for bound in (True, False):
                with self.subTest(field=field, bound=bound):
                    self.data["users"] = copy.deepcopy(original)
                    if not bound:
                        self.data["users"].append({
                            "userid": "synthetic-other@pve", "enable": 0, "expire": 0})
                    user = self.data["users"][-1]
                    user[field] = valid
                    self.invoke(code=0)
                    for invalid in (1, None, [], True, {}):
                        with self.subTest(invalid=invalid):
                            user[field] = invalid
                            self.invoke(category="shape")

    def test_pve_user_list_realm_type_is_bound_user_only(self):
        self.data["users"][0]["realm-type"] = "pve"
        for index, realm in enumerate(("pve", "pam", "openid", "synthetic-realm", "")):
            self.data["users"].append({
                "userid": f"synthetic-other-{index}@{realm or 'pve'}", "enable": 0, "expire": 0,
                "realm-type": realm})
        self.invoke(code=0)
        for realm in ("pam", "openid", "synthetic-realm", "", "PVE"):
            with self.subTest(realm=realm):
                self.data["users"][0]["realm-type"] = realm
                self.invoke(category="user_realm")

    def test_pve_user_list_unknown_fields_still_refuse(self):
        self.data["users"].append({
            "userid": "synthetic-other@pam", "enable": 0, "expire": 0})
        for user in self.data["users"]:
            user.update({"comment": "synthetic-comment", "email": "synthetic@example.invalid",
                         "realm-type": "pve" if user["userid"] == self.user else "pam"})
        self.invoke(code=0)
        for index, user in enumerate(self.data["users"]):
            for field in ("password", "keys", "tokens", "firstname"):
                with self.subTest(index=index, field=field):
                    user[field] = "synthetic-secret"
                    self.invoke(category="shape")
                    del user[field]

    def test_pve_user_list_metadata_is_value_free(self):
        self.data["users"].append({
            "userid": "synthetic-other@openid", "enable": 0, "expire": 0})
        before = self.invoke(code=0)
        for version in (1, 2):
            for index, user in enumerate(self.data["users"]):
                user.update({"comment": f"private-comment-marker-{version}-{index}",
                             "email": f"private-email-marker-{version}-{index}@example.invalid",
                             "realm-type": "pve" if user["userid"] == self.user else "openid"})
            self.assertEqual(self.invoke(code=0), before)
        self.data["users"][0]["enable"] = 0
        self.invoke(category="user_disabled")

    def test_pve_role_list_special_is_optional_and_accepts_integer_flags(self):
        before = self.invoke(code=0)
        self.data["roles"].extend([
            {"roleid": "Administrator", "privs": "Permissions.Modify,Sys.Modify,VM.Console"},
            {"roleid": "PVEAuditor", "privs": "VM.Audit,Sys.Audit"},
            {"roleid": "NoAccess", "privs": ""},
        ])
        self.assertEqual(self.invoke(code=0), before)
        for special in (0, 1):
            with self.subTest(special=special):
                for role in self.data["roles"]:
                    role["special"] = special
                self.assertEqual(self.invoke(code=0), before)

    def test_pve_role_list_special_requires_integer_zero_or_one(self):
        self.data["roles"].append({"roleid": "Administrator", "privs": "Sys.Modify"})
        for index in (0, -1):
            role = self.data["roles"][index]
            for invalid in ("0", "1", True, False, None, 2, -1, 0.0, 1.0, [], {}):
                with self.subTest(index=index, invalid=invalid):
                    role["special"] = 1
                    self.invoke(code=0)
                    role["special"] = invalid
                    self.invoke(category="shape")
            del role["special"]

    def test_pve_role_list_unknown_fields_still_refuse(self):
        self.data["roles"].append({"roleid": "NoAccess", "privs": ""})
        for role in self.data["roles"]:
            role["special"] = 1
        self.invoke(code=0)
        for index in (0, -1):
            role = self.data["roles"][index]
            for field in ("comment", "builtin", "synthetic-unknown"):
                with self.subTest(index=index, field=field):
                    role[field] = "synthetic-secret"
                    self.invoke(category="shape")
                    del role[field]
            for field in ("roleid", "privs"):
                with self.subTest(index=index, missing=field):
                    value = role.pop(field)
                    self.invoke(category="shape")
                    role[field] = value

    def test_pve_role_list_special_does_not_change_grants(self):
        role = self.data["roles"][0]
        for privileges, category in (
                ("VM.Audit", None), ("", "acl_mismatch"),
                ("VM.Migrate", "acl_mismatch"), ("VM.Audit,VM.Migrate", "acl_mismatch"),
                ("VM.Console", "never_granted"), ("Sys.Audit", "owner_review_required")):
            role["privs"] = privileges
            code = 0 if category is None else 1
            before = self.invoke(category=category, code=code)
            for special in (0, 1):
                with self.subTest(privileges=privileges, special=special):
                    role["special"] = special
                    self.assertEqual(self.invoke(category=category, code=code), before)
            del role["special"]

    def test_pve_role_list_receipts_are_value_free(self):
        before = self.invoke(code=0)
        for version in (0, 1):
            for index, role in enumerate(self.data["roles"]):
                old_id = role["roleid"]
                role["roleid"] = f"private-role-marker-{version}-{index}"
                role["special"] = version
                for acl in self.data["acls"]:
                    if acl["roleid"] == old_id:
                        acl["roleid"] = role["roleid"]
            self.data["roles"].append({
                "roleid": f"private-unbound-role-marker-{version}",
                "privs": f"Private.PrivilegeMarker{version}", "special": version})
            self.assertEqual(self.invoke(code=0), before)
        self.data["roles"][-1]["special"] = "private-special-marker"
        self.invoke(category="shape")
        self.data["roles"][-1]["special"] = 1
        self.data["roles"][0]["privs"] = "Private.RefusedPrivilegeMarker"
        self.invoke(category="acl_mismatch")

    def test_acl_equality_and_exact_grants(self):
        original = copy.deepcopy(self.data["acls"])
        self.data["acls"].pop()
        self.invoke(category="acl_equality")
        self.data["acls"] = original
        self.data["roles"][0]["privs"] += ",VM.Migrate"
        self.invoke(category="acl_mismatch")

    def test_acl_grants_cannot_hide_behind_effective_intersection(self):
        original = copy.deepcopy(self.data["acls"])
        for path in ("/", "/nodes", "/sdn", "/access", "/vms/4000", "/pool/synthetic-other"):
            for kind, identity in (("token", self.user + "!" + self.token), ("user", self.user)):
                self.data["acls"] = original + [{"path": path, "propagate": 1,
                    "roleid": "synthetic-role-1", "type": kind, "ugid": identity}]
                self.invoke(category="protected_scope" if path == "/vms/4000" else "acl_path")
        self.data["acls"] = original
        for privilege, category in (("VM.Console", "never_granted"), ("Sys.Audit", "owner_review_required")):
            self.data["roles"][0]["privs"] = privilege
            self.invoke(category=category)

    def test_acl_required_paths_propagation_roles_and_duplicates(self):
        original = copy.deepcopy(self.data["acls"])
        self.data["acls"] = original[2:]
        self.invoke(category="acl_mismatch")
        self.data["acls"] = copy.deepcopy(original)
        for row in self.data["acls"][:2]:
            row["propagate"] = 0
        self.invoke(category="acl_mismatch")
        self.data["acls"] = [dict(row, propagate=0) for row in original[:2]] + original
        self.invoke(category="acl_mismatch")
        self.data["acls"] = original + [original[0]]
        self.invoke(category="duplicate_record")
        self.data["acls"] = copy.deepcopy(original)
        self.data["acls"][0]["roleid"] = "synthetic-unknown"
        self.invoke(category="role_reference")
        self.data["acls"] = original
        self.data["roles"].append(copy.deepcopy(self.data["roles"][0]))
        self.invoke(category="duplicate_record")

    def test_wrong_shapes_types_and_extra_fields(self):
        original = copy.deepcopy(self.data)
        for name in self.data:
            for value in (None, True, 1, "synthetic-secret"):
                with self.subTest(name=name, value=value):
                    self.data = copy.deepcopy(original)
                    self.data[name] = value
                    self.invoke(category="sheet" if name == "sheet" else "shape")
        for name in ("binding", "tokens", "users", "acls", "roles"):
            self.data = copy.deepcopy(original)
            row = self.data[name][0] if isinstance(self.data[name], list) else self.data[name]
            row["synthetic-unknown"] = "synthetic-secret"
            self.invoke(category="shape")
        for name, field in (("tokens", "expire"), ("tokens", "privsep"), ("users", "enable"),
                            ("users", "expire"), ("acls", "propagate")):
            for value in (True, "1", 1.0, None):
                self.data = copy.deepcopy(original)
                self.data[name][0][field] = value
                self.invoke(category="shape")
        for value in (True, "1", 1.0, None, 2, -1):
            self.data = copy.deepcopy(original)
            self.data["permissions"]["/vms"]["VM.Audit"] = value
            self.invoke(category="shape")
        for value in ([], None, True, 1, "synthetic-secret"):
            self.data = copy.deepcopy(original)
            self.data["permissions"]["/vms"] = value
            self.invoke(category="shape")

    def test_binding_closed_and_cannot_retarget_template(self):
        original = copy.deepcopy(self.data["binding"])
        for placeholder in original["placeholders"]:
            self.data["binding"] = copy.deepcopy(original)
            del self.data["binding"]["placeholders"][placeholder]
            self.invoke(category="binding")
        for placeholder, value in (("<unknown>", "synthetic-secret"),
                                   ("<standard-template>", "4000"),
                                   ("<worker-pool>", "../synthetic-secret"),
                                   ("<worker-storage>", "synthetic/path"),
                                   ("<bridge>", "synthetic-bridge")):
            self.data["binding"] = copy.deepcopy(original)
            self.data["binding"]["placeholders"][placeholder] = value
            self.invoke(category="binding" if placeholder != "<bridge>" else "bridge_unverified")

    def test_sheet_is_pinned_including_limits_and_conditional_rules(self):
        original = copy.deepcopy(self.data["sheet"])
        for key in original:
            self.data["sheet"] = copy.deepcopy(original)
            del self.data["sheet"][key]
            self.invoke(category="sheet")
        self.data["sheet"] = copy.deepcopy(original)
        self.data["sheet"]["limits"]["MAX_LARGE"] = 1
        self.invoke(category="sheet")
        self.data["sheet"] = copy.deepcopy(original)
        self.data["sheet"]["schema_version"] = True
        self.invoke(category="sheet")

    def test_strict_json_and_duplicate_keys_for_every_input(self):
        for name in self.data:
            for payload, category in (
                    ('{"synthetic-secret":1,"synthetic-secret":2}', "duplicate_key"),
                    ('{"nested":{"synthetic-secret":1,"synthetic-secret":2}}', "duplicate_key"),
                    ('{"synthetic-secret":NaN}', "json"),
                    ('{"synthetic-secret":Infinity}', "json"),
                    ('{"synthetic-secret":', "json"), ('{} {}', "json"),
                    ('[' * 2000, "json")):
                args = self.args()
                (self.directory / (name + ".json")).write_text(payload)
                self.invoke(args, category=category)
        args = self.args()
        (self.directory / "binding.json").write_bytes(b"\xffsynthetic-secret")
        self.invoke(args, category="json")

    def test_symlinks_hardlinks_special_files_missing_and_oversized(self):
        for name in self.data:
            args = self.args()
            path = self.directory / (name + ".json")
            link = self.directory / "synthetic-link"
            link.symlink_to(path)
            args[args.index("--" + name) + 1] = str(link)
            self.invoke(args, category="input_file")
            link.unlink()
            os.link(path, link)
            args[args.index("--" + name) + 1] = str(path)
            self.invoke(args, category="input_file")
            link.unlink()
            path.write_bytes(b" " * (1024 * 1024 + 1))
            self.invoke(args, category="input_size")
        args = self.args()
        link = self.directory / "synthetic-parent"
        link.symlink_to(self.directory, target_is_directory=True)
        args[1] = str(link / "sheet.json")
        self.invoke(args, category="input_file")
        args[1] = str(self.directory / "synthetic-missing")
        self.invoke(args, category="input_file")
        fifo = self.directory / "synthetic-fifo"
        os.mkfifo(fifo)
        args[1] = str(fifo)
        self.invoke(args, category="input_file")
        args[1] = str(self.directory)
        self.invoke(args, category="input_file")

    def test_same_handle_metadata_changes_and_size_growth_refuse(self):
        real_read = os.read
        args = self.args()
        changed = False

        def change(fd, size):
            nonlocal changed
            data = real_read(fd, size)
            if not changed:
                changed = True
                os.chmod(self.directory / "sheet.json", 0o400)
            return data

        with mock.patch.object(self.checker.os, "read", side_effect=change):
            self.invoke(args, category="input_changed")
        os.chmod(self.directory / "sheet.json", 0o600)
        args = self.args()
        with mock.patch.object(self.checker.os, "read", side_effect=[b" " * (1024 * 1024 + 1), b""]):
            self.invoke(args, category="input_size")

    def test_well_formed_unrelated_users_and_their_acls_are_accepted(self):
        self.data["roles"].append({"roleid": "synthetic-empty-role", "privs": ""})
        self.data["users"].append({"userid": "synthetic-other@pam", "enable": 0, "expire": 0})
        self.data["acls"].append({"path": "/", "propagate": 1, "roleid": "synthetic-role-1",
                                  "type": "user", "ugid": "synthetic-other@pam"})
        self.invoke(code=0)
        self.data["acls"][0]["roleid"] = "synthetic-empty-role"
        self.data["acls"][1]["roleid"] = "synthetic-empty-role"
        self.invoke(category="acl_mismatch")

    def test_malformed_additional_users_refuse(self):
        original = copy.deepcopy(self.data["users"])
        for row, category in (
                ({"userid": "synthetic-other@pve", "enable": True, "expire": 0}, "shape"),
                ({"userid": "synthetic-other@pam", "enable": 1, "expire": 0,
                  "synthetic-extra": "synthetic-secret"}, "shape"),
                (copy.deepcopy(original[0]), "user_identity")):
            with self.subTest(category=category, row=row):
                self.data["users"] = original + [row]
                self.invoke(category=category)

    def test_unrelated_users_do_not_change_selected_identity_checks_or_grant_counts(self):
        before = self.invoke(code=0)
        original = copy.deepcopy(self.data["users"])
        for identity, enabled in (("synthetic-other@pve", 0), ("synthetic-other@pve", 1),
                                  ("synthetic-other@pam", 1)):
            with self.subTest(identity=identity, enabled=enabled):
                self.data["users"] = original + [
                    {"userid": identity, "enable": enabled, "expire": self.USER_EXPIRE + 123}]
                after = self.invoke(code=0)
                self.assertEqual(after["checks"], before["checks"])
                self.assertEqual(after["counts"]["effective_paths"], before["counts"]["effective_paths"])
                # Only the informational unrelated-row count changes; it grants no authority.
                self.assertEqual(after["counts"]["unrelated_users"], 1)
                self.assertEqual(before["counts"]["unrelated_users"], 0)

    def test_bounds_and_string_schemas(self):
        original = copy.deepcopy(self.data)
        cases = [
            ("binding", None, "schema_version", 2),
            ("binding", None, "token_id", "synthetic!wrong"),
            ("binding", None, "user_id", "synthetic/wrong@pve"),
            ("tokens", 0, "tokenid", []),
            ("tokens", 0, "comment", {}),
            ("tokens", 0, "expire", -1),
            ("tokens", 0, "expire", 2**53),
            ("users", 0, "groups", []),
            ("users", 0, "enable", 2),
            ("acls", 0, "type", "synthetic-wrong"),
            ("acls", 0, "ugid", []),
            ("acls", 0, "path", "synthetic-relative"),
            ("roles", 0, "privs", []),
            ("roles", 0, "privs", "VM.Audit,synthetic invalid"),
        ]
        for name, index, key, value in cases:
            self.data = copy.deepcopy(original)
            row = self.data[name] if index is None else self.data[name][index]
            row[key] = value
            self.invoke(category="shape")
        self.data = copy.deepcopy(original)
        self.data["roles"][0]["privs"] = "VM.Audit,VM.Audit"
        self.invoke(category="duplicate_record")

    def test_literal_paths_size_precheck_and_platform(self):
        args = self.args()
        for path in ("", "/synthetic/../sheet.json", "/synthetic/./sheet.json",
                     "//synthetic/sheet.json", "/synthetic//sheet.json", "/synthetic/\\sheet.json",
                     "/synthetic/\nsheet.json", str(self.directory) + "/./sheet.json",
                     str(self.directory) + "/../" + self.directory.name + "/sheet.json"):
            args[1] = path
            self.invoke(args, category="input_file")
        args = self.args()
        (self.directory / "sheet.json").write_bytes(b" " * (1024 * 1024 + 1))
        with mock.patch.object(self.checker.os, "read", side_effect=AssertionError("must not read")):
            self.invoke(args, category="input_size")
        with mock.patch.object(self.checker.sys, "platform", "synthetic-platform"):
            self.invoke(args, category="unsupported_platform")

    def test_same_descriptor_and_unexpected_errors_are_value_free(self):
        args = self.args()
        real_read, real_stat = os.read, os.fstat
        fds = []
        reads = []

        def checked(fd):
            fds.append(fd)
            return real_stat(fd)

        def read(fd, size):
            reads.append(fd)
            self.assertEqual(fd, fds[-1])
            return real_read(fd, size)

        with mock.patch.object(self.checker.os, "fstat", side_effect=checked), \
                mock.patch.object(self.checker.os, "read", side_effect=read):
            self.invoke(args, code=0)
        self.assertEqual(len(fds), 14)
        self.assertTrue(reads)
        with mock.patch.object(self.checker, "read_json", side_effect=RuntimeError("synthetic-secret")):
            self.invoke(args, category="internal")

    def test_usage_is_value_free_and_clock_is_explicit(self):
        for args in ([], ["--synthetic-secret"], self.args()[:-2],
                     self.args()[:-1] + ["synthetic-secret"],
                     self.args() + ["--now", str(self.now)], self.args() + ["--synthetic-secret"]):
            self.invoke(args, category="usage", code=2)

    def test_cli_process(self):
        for code, category in ((0, None), (1, "privsep"), (2, "usage")):
            with self.subTest(code=code):
                self.data["tokens"][0]["privsep"] = 1 if code == 0 else 0
                args = self.args() if code != 2 else ["--synthetic-secret"]
                result = subprocess.run([
                    sys.executable, "-B", str(ROOT / "tools/provisioning/check_pve_acl.py"), *args],
                    capture_output=True, text=True, timeout=10)
                self.assertEqual(result.returncode, code, result.stderr)
                self.assert_receipt(result.stdout, result.stderr, category, code)


class WorkerTemplateTests(unittest.TestCase):
    """PR-F2 stays in the registered partition; no privileged fixture setup."""

    POLICY = {
        "authenticationmethods": "publickey", "pubkeyauthentication": "yes",
        "passwordauthentication": "no", "kbdinteractiveauthentication": "no",
        "hostbasedauthentication": "no", "gssapiauthentication": "no",
        "kerberosauthentication": "no", "permitemptypasswords": "no", "usepam": "no",
        "permituserenvironment": "no", "permituserrc": "no",
        "authorizedkeysfile": "/etc/homelab-worker/authorized_keys",
        "authorizedkeyscommand": "none", "authorizedprincipalsfile": "none",
        "authorizedprincipalscommand": "none", "trustedusercakeys": "none",
        "permittty": "no", "disableforwarding": "yes", "permittunnel": "no",
        "exposeauthinfo": "no", "strictmodes": "yes",
        "forcecommand": "/opt/synthetic/bin/homelab-worker-tools exec",
    }
    CATEGORIES = {
        "usage", "unsupported_platform", "input_file", "input_size", "input_changed",
        "binding", "skeleton", "tree_file", "tree_changed", "tree_limit",
        "socket_mask", "service_mask", "socket_wants", "host_key", "authorized_keys",
        "credential", "tools", "account", "home", "sshrc", "dropin",
        "capture_shape", "capture_policy", "internal",
    }

    @classmethod
    def setUpClass(cls):
        spec = importlib.util.spec_from_file_location(
            "check_worker_template", ROOT / "tools/provisioning/check_worker_template.py")
        cls.checker = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(cls.checker)

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(prefix="synthetic-template-")
        self.addCleanup(self.tmp.cleanup)
        self.directory = Path(self.tmp.name)
        self.tree = self.directory / "rootfs"
        self.tree.mkdir(mode=0o755)
        for name in ("etc/ssh/sshd_config.d", "etc/systemd/system",
                     "etc/homelab-worker", "home/synthetic-run", "opt/synthetic/bin"):
            (self.tree / name).mkdir(parents=True, exist_ok=True)
        for path in self.tree.rglob("*"):
            path.chmod(0o755)
        self.tools = self.tree / "opt/synthetic/bin/homelab-worker-tools"
        self.tools.write_bytes(b"synthetic binary; never execute\n")
        self.tools.chmod(0o755)
        self.passwd = self.tree / "etc/passwd"
        self.passwd.write_text("root:x:0:0::/root:/bin/sh\n"
                               "synthetic-run:x:1001:1001::/home/synthetic-run:/bin/sh\n")
        self.passwd.chmod(0o644)
        self.dropin = self.tree / "etc/ssh/sshd_config.d/10-homelab-worker.conf"
        self.skeleton = (ROOT / "deploy/worker/sshd_config.d/10-homelab-worker.conf.example")
        self.rendered = self.skeleton.read_text().replace("<run-account>", "synthetic-run").replace(
            "<worker-tools>", "/opt/synthetic/bin/homelab-worker-tools")
        self.dropin.write_text(self.rendered)
        self.dropin.chmod(0o644)
        for unit in ("ssh.socket", "ssh.service"):
            (self.tree / "etc/systemd/system" / unit).symlink_to("/dev/null")
        self.binding = self.directory / "binding.json"
        self.bound = {"schema_version": 1, "placeholders": {
            "<run-account>": "synthetic-run",
            "<worker-tools>": "/opt/synthetic/bin/homelab-worker-tools"}}
        self.write_binding()
        self.capture = self.directory / "sshd.txt"
        self.write_capture(self.POLICY)
        self.nonroot = set()

    def write_binding(self):
        self.binding.write_text(json.dumps(self.bound))
        self.binding.chmod(0o600)

    def write_capture(self, policy):
        self.capture.write_text("".join(k + " " + v + "\n" for k, v in policy.items()))

    def args(self):
        return ["--rootfs", str(self.tree), "--binding", str(self.binding),
                "--sshd-capture", str(self.capture)]

    @contextlib.contextmanager
    def root_metadata(self):
        # Only inode ownership is simulated. Modes, links, content and traversal
        # are real. Production always requires uid 0; it has no owner override.
        inodes = {(p.lstat().st_dev, p.lstat().st_ino) for p in
                  [self.tree, *self.tree.rglob("*")]}
        nonroot = {(p.lstat().st_dev, p.lstat().st_ino) for p in self.nonroot}
        real_fstat, real_stat = os.fstat, os.stat

        def metadata(info):
            key = (info.st_dev, info.st_ino)
            if key not in inodes:
                return info
            values = {name: getattr(info, name) for name in dir(info) if name.startswith("st_")}
            values["st_uid"] = 1001 if key in nonroot else 0
            return SimpleNamespace(**values)

        with mock.patch.object(self.checker.os, "fstat", side_effect=lambda fd: metadata(real_fstat(fd))), \
                mock.patch.object(self.checker.os, "stat", side_effect=lambda *a, **kw: metadata(real_stat(*a, **kw))):
            yield

    def invoke(self, category=None, args=None, code=None):
        if code is None:
            code = 0 if category is None else 1
        out, err = io.StringIO(), io.StringIO()
        with self.root_metadata(), contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            result = self.checker.main(self.args() if args is None else args)
        self.assertEqual(result, code, out.getvalue())
        self.assertEqual(err.getvalue(), "")
        receipt = json.loads(out.getvalue())
        self.assertEqual(receipt, {"alias": "WORKER-TEMPLATE-A", "ok": code == 0,
                                  "categories": [] if category is None else [category]})
        self.assertTrue(set(receipt["categories"]) <= self.CATEGORIES)
        self.assertNotIn("synthetic", out.getvalue())
        return out.getvalue()

    def test_exact_tree_and_skeleton_policy(self):
        directives = [line for line in self.rendered.splitlines() if line and not line.startswith("#")]
        self.assertEqual(directives[-2:], ["Match User synthetic-run",
                                          "    ForceCommand /opt/synthetic/bin/homelab-worker-tools exec"])
        global_policy = dict(line.lower().split(" ", 1) for line in directives[:-2])
        self.assertEqual(global_policy, {k: v.lower() for k, v in self.POLICY.items() if k != "forcecommand"})
        self.assertEqual(self.invoke(), self.invoke())

    def test_both_masks_must_be_null_symlinks(self):
        for unit, category in (("ssh.socket", "socket_mask"), ("ssh.service", "service_mask")):
            path = self.tree / "etc/systemd/system" / unit
            for shape in ("missing", "regular", "wrong_target"):
                with self.subTest(unit=unit, shape=shape):
                    path.unlink()
                    if shape == "regular":
                        path.write_text("/dev/null\n")
                    elif shape == "wrong_target":
                        path.symlink_to("/synthetic-marker")
                    self.invoke(category)
                    if path.exists() or path.is_symlink():
                        path.unlink()
                    path.symlink_to("/dev/null")

    def test_socket_wants_everywhere_and_aliases(self):
        for base in ("etc/systemd/system", "usr/lib/systemd/system", "run/systemd/system", "synthetic"):
            wants = self.tree / base / "synthetic.target.wants"
            wants.mkdir(parents=True, exist_ok=True)
            for name, target in (("ssh.socket", "/usr/lib/systemd/system/ssh.socket"),
                                 ("synthetic-alias.socket", "/usr/lib/systemd/system/ssh.socket")):
                link = wants / name
                link.symlink_to(target)
                self.invoke("socket_wants")
                link.unlink()
            wants.rmdir()
            wants.symlink_to("/synthetic-marker")
            self.invoke("socket_wants")
            wants.unlink()

    def test_socket_requires_and_upholds_regular_entries_without_reading_contents(self):
        real_open = os.open

        def checked(path, flags, *args, **kwargs):
            self.assertNotEqual(Path(path).name, "ssh.socket", "must not open forbidden contents")
            return real_open(path, flags, *args, **kwargs)

        for suffix in ("requires", "upholds"):
            with self.subTest(suffix=suffix):
                dependency = self.tree / "etc/systemd/system" / ("synthetic.service." + suffix)
                dependency.mkdir()
                leaf = dependency / "ssh.socket"
                leaf.write_text("synthetic-marker-secret")
                try:
                    with mock.patch.object(self.checker.os, "open", side_effect=checked):
                        self.invoke("socket_wants")
                finally:
                    leaf.unlink()
                    dependency.rmdir()

    def test_socket_requires_and_upholds_everywhere_and_aliases(self):
        for suffix in ("requires", "upholds"):
            for base in ("etc/systemd/system", "usr/lib/systemd/system",
                         "run/systemd/system", "synthetic/nested"):
                dependency = self.tree / base / ("synthetic.service." + suffix)
                dependency.mkdir(parents=True, exist_ok=True)
                self.invoke()
                safe_link = dependency / "synthetic-safe.service"
                safe_link.symlink_to("/usr/lib/systemd/system/ssh.service")
                self.invoke()
                for name, target in (("ssh.socket", "/usr/lib/systemd/system/ssh.socket"),
                                     ("synthetic-alias.socket", "/usr/lib/systemd/system/ssh.socket"),
                                     ("synthetic-relative.socket", "../ssh.socket"),
                                     ("synthetic-local.socket", "ssh.socket")):
                    with self.subTest(suffix=suffix, base=base, name=name):
                        link = dependency / name
                        link.symlink_to(target)
                        try:
                            self.invoke("socket_wants")
                        finally:
                            link.unlink()
                safe_link.unlink()
                dependency.rmdir()

    def test_socket_requires_and_upholds_must_be_directories(self):
        target = self.directory / "synthetic-target"
        target.mkdir()
        for suffix in ("requires", "upholds"):
            for shape in ("regular", "symlink", "fifo"):
                with self.subTest(suffix=suffix, shape=shape):
                    dependency = self.tree / "etc/systemd/system" / ("synthetic.service." + suffix)
                    if shape == "regular":
                        dependency.write_text("synthetic-marker-secret")
                    elif shape == "symlink":
                        dependency.symlink_to(target)
                    else:
                        os.mkfifo(dependency)
                    try:
                        self.invoke("socket_wants")
                    finally:
                        dependency.unlink()

    def test_forbidden_files_without_reading_their_values(self):
        for path, category in (("etc/ssh/ssh_host_synthetic_key", "host_key"),
                               ("etc/ssh/ssh_host_synthetic_key.pub", "host_key"),
                               ("home/synthetic-run/authorized_keys", "authorized_keys"),
                               ("home/synthetic-run/.ssh/authorized_keys", "authorized_keys"),
                               ("home/synthetic-run/.ssh/authorized_keys2", "authorized_keys"),
                               ("etc/homelab-worker/authorized_keys", "authorized_keys"),
                               ("etc/homelab-worker/credential.env", "credential"),
                               ("etc/homelab-worker/pins.env", "credential"),
                               ("etc/ssh/sshrc", "sshrc")):
            with self.subTest(path=path):
                leaf = self.tree / path
                leaf.parent.mkdir(parents=True, exist_ok=True)
                leaf.write_text("synthetic-marker-secret")
                self.invoke(category)
                leaf.unlink()
                leaf.symlink_to("/synthetic-marker-secret")
                self.invoke(category)
                leaf.unlink()
                if leaf.parent.name == ".ssh":
                    leaf.parent.rmdir()

    def test_tools_owner_mode_ancestry_and_symlinks(self):
        self.nonroot.add(self.tools)
        self.invoke("tools")
        self.nonroot.clear()
        for mode in (0o644, 0o775, 0o4755, 0o2755):
            self.tools.chmod(mode)
            self.invoke("tools")
        self.tools.chmod(0o755)
        for ancestor in (self.tree, self.tools.parent, self.tree / "opt"):
            ancestor.chmod(0o775)
            self.invoke("tools")
            ancestor.chmod(0o755)
            self.nonroot.add(ancestor)
            self.invoke("tools")
            self.nonroot.clear()
        self.tools.unlink()
        self.tools.symlink_to("/synthetic-marker")
        self.invoke("tools")

    def test_account_shell_home_and_ambiguity(self):
        good = self.passwd.read_text()
        for bad in (good.replace("/bin/sh", "/bin/bash"), good + good.splitlines()[1] + "\n",
                    good.replace(":1001:1001:", ":0:1001:"),
                    good.replace("/home/synthetic-run", "/home/../synthetic-marker")):
            self.passwd.write_text(bad)
            self.invoke("account")
        self.passwd.write_text(good)
        home = self.tree / "home/synthetic-run"
        self.nonroot.add(home)
        self.invoke("home")
        self.nonroot.clear()
        (home / "synthetic-marker").write_text("synthetic-marker-secret")
        self.invoke("home")

    def test_dropin_byte_drift_extra_and_missing_match(self):
        for content in (self.rendered.replace("PermitTTY no", "PermitTTY yes"),
                        self.rendered + "SetEnv SYNTHETIC=synthetic-marker-secret\n",
                        self.rendered.replace("Match User synthetic-run\n", "")):
            self.dropin.write_text(content)
            self.invoke("dropin")

    def test_tree_configuration_owner_and_mode(self):
        for path, category in ((self.dropin, "dropin"), (self.passwd, "account")):
            self.nonroot = {path}
            self.invoke(category)
            self.nonroot.clear()
            path.chmod(0o600)
            self.invoke(category)
            path.chmod(0o644)

    def test_every_capture_rule_missing_or_wrong(self):
        for key in self.POLICY:
            with self.subTest(key=key):
                policy = dict(self.POLICY)
                del policy[key]
                self.write_capture(policy)
                self.invoke("capture_policy")
                policy[key] = "synthetic-marker-secret"
                self.write_capture(policy)
                self.invoke("capture_policy")

    def test_capture_closed_shapes_and_environment(self):
        original = self.capture.read_text()
        for suffix, category in (("synthetic-marker-secret yes\n", "capture_shape"),
                                 ("not a keyword line\n", "capture_shape"),
                                 ("permittty no\n", "capture_shape"),
                                 ("permittty\n", "capture_shape"),
                                 ("\n", "capture_shape"),
                                 ("port synthetic-marker\n", "capture_shape"),
                                 ("acceptenv LANG\n", "capture_policy"),
                                 ("setenv SYNTHETIC=synthetic-marker-secret\n", "capture_policy")):
            self.capture.write_text(original + suffix)
            self.invoke(category)
        for bad in (original.replace("\n", "\r\n"), original + "\x00synthetic-marker", ""):
            self.capture.write_text(bad)
            self.invoke("capture_shape")
        self.capture.write_bytes(b"\xffsynthetic-marker")
        self.invoke("capture_shape")

    def test_full_capture_known_optional_fields(self):
        with self.capture.open("a") as stream:
            stream.write("port 22\naddressfamily any\nhostkey /etc/ssh/ssh_host_ed25519_key\n"
                         "hostkey /etc/ssh/ssh_host_rsa_key\nlistenaddress [::]:22\n"
                         "listenaddress 0.0.0.0:22\nciphers synthetic-cipher\n"
                         "subsystem sftp internal-sftp\nlogverbose none\n")
        self.invoke()

    def test_binding_closed_unknown_missing_and_injection(self):
        original = copy.deepcopy(self.bound)
        for key in original["placeholders"]:
            self.bound = copy.deepcopy(original)
            del self.bound["placeholders"][key]
            self.write_binding()
            self.invoke("binding")
        for field, value in (("<unknown>", "synthetic-marker-secret"),
                             ("<run-account>", "root"), ("<run-account>", "synthetic\nMatch All"),
                             ("<worker-tools>", "/opt/../synthetic-marker"),
                             ("<worker-tools>", "/opt/synthetic-marker exec"),
                             ("<worker-tools>", "/opt/synthetic-marker")):
            self.bound = copy.deepcopy(original)
            self.bound["placeholders"][field] = value
            self.write_binding()
            self.invoke("binding")
        for payload in ('{"schema_version":1,"schema_version":1}', '{"x":NaN}',
                        '{"synthetic-marker":', '[' * 2000):
            self.binding.write_text(payload)
            self.invoke("binding")

    def test_symlinked_external_inputs_and_components(self):
        for index, target in ((1, self.tree), (3, self.binding), (5, self.capture)):
            args = self.args()
            link = self.directory / "synthetic-link"
            link.symlink_to(target)
            args[index] = str(link)
            self.invoke("input_file", args)
            link.unlink()
        link = self.directory / "synthetic-parent"
        link.symlink_to(self.directory)
        args = self.args()
        args[5] = str(link / self.capture.name)
        self.invoke("input_file", args)
        args[5] = str(link / ".." / self.capture.name)
        self.invoke("input_file", args)

    def test_unrelated_external_parent_changes_do_not_change_evidence(self):
        original = self.checker.check_tree

        def check(*args):
            original(*args)
            (self.directory / "synthetic-unrelated-sibling").write_text("synthetic-marker")

        with mock.patch.object(self.checker, "check_tree", side_effect=check):
            self.invoke()

    def test_oversized_hardlinked_special_and_changed_inputs(self):
        self.capture.write_bytes(b"x" * (1024 * 1024 + 1))
        self.invoke("input_size")
        self.write_capture(self.POLICY)
        link = self.directory / "synthetic-hardlink"
        os.link(self.capture, link)
        self.invoke("input_file")
        link.unlink()
        fifo = self.directory / "synthetic-fifo"
        os.mkfifo(fifo)
        args = self.args()
        args[5] = str(fifo)
        self.invoke("input_file", args)
        real_read = os.read
        changed = False

        def read(fd, size):
            nonlocal changed
            data = real_read(fd, size)
            if not changed:
                changed = True
                self.binding.chmod(0o400)
            return data

        with mock.patch.object(self.checker.os, "read", side_effect=read):
            self.invoke("input_changed")

    def test_tree_symlink_ancestor(self):
        ssh = self.tree / "etc/ssh"
        ssh.rename(self.tree / "synthetic-ssh")
        ssh.symlink_to("../synthetic-ssh")
        self.invoke("dropin")

    def test_directory_mutation_during_census_and_scan_bounds(self):
        real_scandir = os.scandir
        changed = False

        def scan(fd):
            nonlocal changed
            result = real_scandir(fd)
            if not changed and isinstance(fd, int):
                changed = True
                (self.tree / "synthetic-marker").mkdir()
            return result

        with mock.patch.object(self.checker.os, "scandir", side_effect=scan):
            self.invoke("tree_changed")
        with mock.patch.object(self.checker, "MAX_ENTRIES", 1):
            self.invoke("tree_limit")
        with mock.patch.object(self.checker, "MAX_DEPTH", 1):
            self.invoke("tree_limit")

    def test_changed_tree_file_and_oversized_tree_input(self):
        real_read = os.read
        changed = False
        dropin_inode = self.dropin.stat().st_ino

        def read(fd, size):
            nonlocal changed
            data = real_read(fd, size)
            if not changed and os.fstat(fd).st_ino == dropin_inode:
                changed = True
                self.dropin.chmod(0o600)
            return data

        with mock.patch.object(self.checker.os, "read", side_effect=read):
            self.invoke("tree_changed")
        self.dropin.chmod(0o644)
        self.dropin.write_bytes(b"x" * (1024 * 1024 + 1))
        self.invoke("input_size")

    def test_tools_special_hardlink_and_large_binary(self):
        # Real static Go tools need not fit the configuration-file size bound.
        self.tools.write_bytes(b"x" * (1024 * 1024 + 1))
        self.invoke()
        other = self.tree / "opt/synthetic/bin/synthetic-hardlink"
        os.link(self.tools, other)
        self.invoke("tools")
        other.unlink()
        self.tools.unlink()
        os.mkfifo(self.tools, mode=0o755)
        self.invoke("tools")

    def test_tree_critical_parent_symlink_and_missing_home(self):
        home = self.tree / "home/synthetic-run"
        home.rmdir()
        self.invoke("home")
        home.symlink_to("/synthetic-marker")
        self.invoke("home")

    def test_no_follow_flags_no_writes_no_execution_or_network(self):
        real_open = os.open
        opens = []

        def checked(path, flags, *args, **kwargs):
            opens.append(flags)
            self.assertTrue(flags & os.O_NOFOLLOW)
            self.assertTrue(flags & os.O_CLOEXEC)
            self.assertFalse(flags & (os.O_WRONLY | os.O_RDWR | os.O_CREAT | os.O_TRUNC))
            if not flags & os.O_DIRECTORY:
                self.assertTrue(flags & os.O_NONBLOCK)
            return real_open(path, flags, *args, **kwargs)

        def fail(*args, **kwargs):
            raise AssertionError("synthetic-marker forbidden effect")

        with mock.patch.object(self.checker.os, "open", side_effect=checked), \
                mock.patch.object(self.checker.os, "write", side_effect=fail), \
                mock.patch.object(subprocess, "Popen", side_effect=fail), \
                mock.patch.object(socket, "socket", side_effect=fail), \
                mock.patch.object(self.checker.os, "execve", side_effect=fail):
            self.invoke()
        self.assertTrue(opens)

    def test_skeleton_pin_and_opaque_unrelated_symlinks(self):
        (self.tree / "synthetic-opaque-link").symlink_to("/synthetic-marker")
        self.invoke()
        with mock.patch.object(self.checker, "SKELETON_SHA256", "0" * 64):
            self.invoke("skeleton")

    def test_real_nonroot_tree_is_not_accepted(self):
        if os.getuid() == 0:
            self.skipTest("requires ordinary fixture owner")
        out = io.StringIO()
        with contextlib.redirect_stdout(out):
            result = self.checker.main(self.args())
        self.assertEqual(result, 1)
        self.assertEqual(json.loads(out.getvalue())["categories"], ["tools"])

    def test_binding_top_level_types_version_and_valid_duplicate(self):
        original = copy.deepcopy(self.bound)
        for value in (dict(original, schema_version=True), dict(original, schema_version=2),
                      dict(original, synthetic_marker="synthetic-marker-secret"),
                      {"placeholders": original["placeholders"]}, [], None):
            self.binding.write_text(json.dumps(value))
            self.invoke("binding")
        self.binding.write_text('{"schema_version":1,' + json.dumps(original)[1:])
        self.invoke("binding")

    def test_passwd_encoding_rows_and_missing_account(self):
        original = self.passwd.read_bytes()
        for value in (original.rstrip(b"\n"), original.replace(b"root:x", b"ro\tot:x"),
                      original.splitlines(keepends=True)[0],
                      original.replace(b"root:x:0:0", b"root:x:bad:0"),
                      original + b"synthetic-malformed\n", b"\xffsynthetic-marker"):
            self.passwd.write_bytes(value)
            self.invoke("account")

    def test_mask_ownership_and_regular_wanted_unit(self):
        for unit, category in (("ssh.socket", "socket_mask"), ("ssh.service", "service_mask")):
            self.nonroot = {self.tree / "etc/systemd/system" / unit}
            self.invoke(category)
        self.nonroot.clear()
        wants = self.tree / "etc/systemd/system/synthetic.target.wants"
        wants.mkdir()
        (wants / "ssh.socket").write_text("synthetic-marker-secret")
        self.invoke("socket_wants")

    def test_mask_link_change_during_readback(self):
        fd = os.open(self.tree, os.O_RDONLY | os.O_DIRECTORY)
        self.addCleanup(os.close, fd)
        with self.root_metadata():
            real_stat = os.stat
            count = 0

            def changed(name, *args, **kwargs):
                nonlocal count
                info = real_stat(name, *args, **kwargs)
                if name == "ssh.socket":
                    count += 1
                    if count == 2:
                        return self.changed_stat(info, st_ctime_ns=info.st_ctime_ns + 1)
                return info

            with mock.patch.object(self.checker.os, "stat", side_effect=changed):
                self.assert_refusal("tree_changed", lambda: self.checker.mask(fd, "ssh.socket", "socket_mask"))

    def assert_refusal(self, category, action):
        with self.assertRaises(self.checker.Refusal) as caught:
            action()
        self.assertEqual(caught.exception.category, category)

    @staticmethod
    def changed_stat(info, **changes):
        values = {name: getattr(info, name) for name in dir(info) if name.startswith("st_")}
        return SimpleNamespace(**dict(values, **changes))

    def test_input_size_precheck_and_growth_are_independent(self):
        self.capture.write_bytes(b"x" * (1024 * 1024 + 1))
        with mock.patch.object(self.checker.os, "read", side_effect=AssertionError("must not read")):
            self.assert_refusal("input_size", lambda: self.checker.read_external(str(self.capture)))
        self.write_capture(self.POLICY)
        with mock.patch.object(self.checker.os, "read", side_effect=[b"x" * (1024 * 1024 + 1), b""]):
            self.assert_refusal("input_size", lambda: self.checker.read_external(str(self.capture)))

    def test_directory_type_and_exit_snapshot(self):
        fd = os.open(self.tree, os.O_RDONLY | os.O_DIRECTORY)
        self.addCleanup(os.close, fd)
        real_fstat = os.fstat

        def enter():
            with self.checker.directory(fd, [], "tree_file"):
                pass

        with mock.patch.object(self.checker.os, "fstat", side_effect=lambda handle:
                               self.changed_stat(real_fstat(handle), st_mode=0o100644)):
            self.assert_refusal("tree_file", enter)

        def changed():
            with self.checker.directory(fd, [], "tree_file"):
                self.tree.chmod(0o700)

        self.assert_refusal("tree_changed", changed)

    def test_tool_descriptor_changes(self):
        real_fstat = os.fstat
        inode = self.tools.stat().st_ino
        count = 0

        def fstat(fd):
            nonlocal count
            info = real_fstat(fd)
            if info.st_ino == inode:
                count += 1
                if count == 2:
                    return self.changed_stat(info, st_mtime_ns=info.st_mtime_ns + 1)
            return info

        with mock.patch.object(self.checker.os, "fstat", side_effect=fstat):
            self.invoke("tree_changed")

    def test_census_root_change_without_outer_path_guard(self):
        fd = os.open(self.tree, os.O_RDONLY | os.O_DIRECTORY)
        self.addCleanup(os.close, fd)
        real_scandir = os.scandir

        def scandir(handle):
            if handle == fd:
                self.tree.chmod(0o700)
            return real_scandir(handle)

        with mock.patch.object(self.checker.os, "scandir", side_effect=scandir):
            self.assert_refusal("tree_changed", lambda: self.checker.scan_tree(fd, "/home/synthetic-run"))

    def test_census_entry_change_and_child_identity_and_device(self):
        child = self.tree / "synthetic-dir"
        child.mkdir()
        data = self.tree / "synthetic-data"
        data.write_text("synthetic-marker")
        fd = os.open(self.tree, os.O_RDONLY | os.O_DIRECTORY)
        self.addCleanup(os.close, fd)
        real_fstat, real_stat = os.fstat, os.stat
        child_inode, data_inode = child.stat().st_ino, data.stat().st_ino
        count = 0

        def changed_entry(*args, **kwargs):
            nonlocal count
            info = real_stat(*args, **kwargs)
            if info.st_ino == data_inode:
                count += 1
                if count == 2:
                    return self.changed_stat(info, st_ctime_ns=info.st_ctime_ns + 1)
            return info

        with mock.patch.object(self.checker.os, "stat", side_effect=changed_entry):
            self.assert_refusal("tree_changed", lambda: self.checker.scan_tree(fd, "/home/synthetic-run"))
        def changed_child(handle):
            info = real_fstat(handle)
            if info.st_ino == child_inode:
                # A substituted directory descriptor stays internally stable;
                # only its identity disagrees with the original directory entry.
                return self.changed_stat(info, st_ino=info.st_ino + 1)
            return info

        with mock.patch.object(self.checker.os, "fstat", side_effect=changed_child):
            self.assert_refusal("tree_changed", lambda: self.checker.scan_tree(fd, "/home/synthetic-run"))

        def another_device(info):
            if info.st_ino == child_inode:
                return self.changed_stat(info, st_dev=info.st_dev + 1)
            return info

        with mock.patch.object(self.checker.os, "stat", side_effect=lambda *a, **kw: another_device(real_stat(*a, **kw))), \
                mock.patch.object(self.checker.os, "fstat", side_effect=lambda handle: another_device(real_fstat(handle))):
            self.assert_refusal("tree_file", lambda: self.checker.scan_tree(fd, "/home/synthetic-run"))

    def test_usage_platform_and_unexpected_exception_are_value_free(self):
        for args in ([], ["--synthetic-marker-secret"], self.args()[:-1],
                     self.args() + ["--binding", str(self.binding)]):
            self.invoke("usage", args, code=2)
        with mock.patch.object(self.checker.sys, "platform", "synthetic-platform"):
            self.invoke("unsupported_platform")
        with mock.patch.object(self.checker.os, "O_NOFOLLOW", 0):
            self.invoke("unsupported_platform")
        with mock.patch.object(self.checker, "check_tree", side_effect=RuntimeError("synthetic-marker-secret")):
            self.invoke("internal")

    def test_cli_usage_receipt(self):
        result = subprocess.run([sys.executable, "-B", str(ROOT / "tools/provisioning/check_worker_template.py"),
                                 "--synthetic-marker-secret"], capture_output=True, text=True, timeout=10)
        self.assertEqual(result.returncode, 2)
        self.assertEqual(result.stderr, "")
        self.assertEqual(json.loads(result.stdout), {"alias": "WORKER-TEMPLATE-A", "ok": False,
                                                    "categories": ["usage"]})


if __name__ == "__main__":
    unittest.main()
