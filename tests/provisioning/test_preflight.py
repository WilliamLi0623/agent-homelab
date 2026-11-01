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


if __name__ == "__main__":
    unittest.main()
