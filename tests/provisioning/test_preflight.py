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
        for name in ("tokens", "users"):
            for row in self.data[name] if type(self.data[name]) is list else []:
                if type(row) is dict and type(row.get("expire")) is int and row["expire"] > 1:
                    timestamps.add(row["expire"])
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


if __name__ == "__main__":
    unittest.main()
