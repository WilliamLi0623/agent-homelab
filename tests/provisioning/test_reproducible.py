"""W10A offline artifacts: synthetic bytes only except local source builds."""
import base64
import copy
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest
from unittest import mock
import zipfile

from test_preflight import preflight, ROOT, FIXTURES


NAMES = ("homelab-ops-mcp", "homelab-run-agent")
REVISION = "1234567890abcdef" * 2 + "12345678"


def builder_module():
    spec = importlib.util.spec_from_file_location(
        "build_binaries", ROOT / "tools/provisioning/build_binaries.py")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


class ArtifactContractTests(unittest.TestCase):
    def test_preflight_detects_changed_removed_and_added_byte(self):
        manifest = json.loads((FIXTURES / "site-a.json").read_text())
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp) / "artifacts"
            shutil.copytree(FIXTURES / "artifacts-a", root)
            for name in NAMES:
                path = root / (name + ".txt")
                original = path.read_bytes()
                for payload in (bytes([original[0] ^ 1]) + original[1:],
                                original[:-1], original + b"x"):
                    with self.subTest(name=name, payload_size=len(payload)):
                        path.write_bytes(payload)
                        result = preflight.evaluate(manifest, root)
                        self.assertEqual(result["status"], "blocked")
                        self.assertIn("digest_mismatch", [d["category"] for d in result["diagnostics"]])
                path.write_bytes(original)

    def test_local_git_provenance_is_bound_and_limited_to_our_binaries(self):
        original = json.loads((FIXTURES / "site-a.json").read_text())
        for index, item in enumerate(original["artifacts"]):
            manifest = copy.deepcopy(original)
            artifact = manifest["artifacts"][index]
            artifact["provenance"]["upstream"] = "git:" + artifact["revision"]
            result = preflight.evaluate(manifest, FIXTURES / "artifacts-a")
            self.assertEqual(result["status"], "ready" if item["consumer"] in NAMES else "invalid")
            for upstream in ("git:" + "f" * 40, "git:main", "git:", "git:" + artifact["revision"] + "\n"):
                artifact["provenance"]["upstream"] = upstream
                self.assertEqual(preflight.evaluate(manifest, FIXTURES / "artifacts-a")["status"], "invalid")

    def test_documentation_example_keeps_all_six_unresolved(self):
        manifest = json.loads((ROOT / "artifacts/manifest.example.json").read_text())
        result = preflight.evaluate(manifest, FIXTURES / "artifacts-a")
        self.assertEqual(result["status"], "blocked")
        self.assertEqual(len(result["plan"]), 6)
        self.assertTrue(all(p["status"] == "unresolved" for p in result["plan"]))


class ReproductionTests(unittest.TestCase):
    def test_deliberately_nonreproducible_fixture_fails_without_records(self):
        build = builder_module()
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            source = root / "source"
            source.mkdir()
            (source / "input").write_bytes(b"synthetic source")
            calls = []

            def fixture(src, out, revision, go, cache):
                self.assertEqual(list(src.iterdir()), [src / "input"])
                self.assertFalse(out.exists())
                calls.append(src)
                out.mkdir()
                for name in NAMES:
                    (out / name).write_bytes(b"synthetic build " + str(len(calls)).encode())

            with self.assertRaisesRegex(build.BuildError, "non_reproducible"):
                build.double_build(source, root / "work", REVISION, "unused", root, builder=fixture)
            self.assertEqual(len(set(calls)), 2)
            self.assertFalse((root / "work/artifacts.json").exists())

    def test_comparison_checks_size_digest_and_missing_output(self):
        build = builder_module()
        with tempfile.TemporaryDirectory() as tmp:
            left, right = Path(tmp) / "a", Path(tmp) / "b"
            left.mkdir()
            right.mkdir()
            for name in NAMES:
                (left / name).write_bytes(b"aaa")
                (right / name).write_bytes(b"aaa")
            self.assertEqual([r["name"] for r in build.compare_outputs(left, right)], list(NAMES))
            for payload in (b"aab", b"aa", b"aaaa"):
                (right / NAMES[0]).write_bytes(payload)
                with self.assertRaises(build.BuildError):
                    build.compare_outputs(left, right)
            (right / NAMES[0]).unlink()
            with self.assertRaises(build.BuildError):
                build.compare_outputs(left, right)

    def test_records_stable_sorted_schema_valid_and_only_four_still_blocked(self):
        build = builder_module()
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            summaries = []
            for name in reversed(NAMES):
                payload = ("synthetic " + name).encode()
                (root / name).write_bytes(payload)
                summaries.append({"name": name, "size": len(payload), "sha256": hashlib.sha256(payload).hexdigest()})
            environment = {"toolchain": "go1.24.11", "synthetic": True}
            notices = {"synthetic": True, "modules": []}
            records = build.write_records(root, REVISION, summaries, environment, notices)
            files = {p.name: p.read_bytes() for p in root.iterdir()}
            self.assertEqual(records, build.write_records(root, REVISION, list(reversed(summaries)), environment, notices))
            self.assertEqual(files, {p.name: p.read_bytes() for p in root.iterdir()})
            self.assertEqual([r["consumer"] for r in records], list(NAMES))
            for record in records:
                diagnostics = []
                preflight._validate(record, preflight.SCHEMA["$defs"]["artifact"], "", diagnostics)
                self.assertEqual(diagnostics, [])
                self.assertEqual(record["version"], "0.0.0+git." + REVISION)
                recipe = json.loads((root / record["build_recipe"]["file"]).read_text())
                self.assertEqual(recipe["artifact"]["size"], (root / record["file"]).stat().st_size)
                self.assertEqual(recipe["environment"], environment)
                self.assertEqual(record["provenance"]["upstream"], "git:" + REVISION)
            manifest = json.loads((ROOT / "artifacts/manifest.example.json").read_text())
            manifest["artifacts"] = [next((r for r in records if r["consumer"] == a["consumer"]), a)
                                     for a in manifest["artifacts"]]
            result = preflight.evaluate(manifest, root)
            self.assertEqual(result["status"], "blocked")
            self.assertEqual({p["consumer"] for p in result["plan"] if p["status"] == "verified"}, set(NAMES))
            self.assertEqual({p["consumer"] for p in result["plan"] if p["status"] == "unresolved"},
                             {"hermes-environment", "hermes-launcher", "worker-template-standard", "worker-template-large"})
            for p in root.glob("*.json"):
                self.assertNotIn("://", p.read_text())

    def test_build_environment_discards_ambient_flags_credentials_and_workspaces(self):
        build = builder_module()
        with tempfile.TemporaryDirectory() as tmp:
            env = build.build_environment(Path(tmp), Path(tmp) / "modules")
            self.assertEqual(env["GOFLAGS"], "-mod=readonly")
            self.assertEqual(env["GOTOOLCHAIN"], "local")
            self.assertEqual(env["GOWORK"], "off")
            self.assertEqual(env["GOENV"], "off")
            self.assertEqual(env["GOPROXY"], "off")
            self.assertEqual(env["CGO_ENABLED"], "0")
            self.assertEqual(env["GOAMD64"], "v1")
            self.assertFalse(any(k.startswith(("SSH_", "HOMELAB_")) for k in env))

    def test_module_notices_preserve_exact_bytes_and_reject_checksum_or_notice_gaps(self):
        build = builder_module()
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            source, cache, toolchain = root / "source", root / "modules", root / "go"
            source.mkdir()
            toolchain.mkdir()
            notice = b"Synthetic licence notice; preserve every byte.\n"
            (source / "LICENSE").write_bytes(notice)
            (toolchain / "LICENSE").write_bytes(notice)
            module_path, version = "example.invalid/synthetic", "v1.0.0"
            archive = cache / "cache/download" / module_path / "@v" / (version + ".zip")
            archive.parent.mkdir(parents=True)
            module = {"Require": [{"Path": module_path, "Version": version}]}
            for has_notice in (True, False):
                files = {module_path + "@" + version + "/go.mod": b"synthetic module"}
                if has_notice:
                    files[module_path + "@" + version + "/LICENSE"] = notice
                with zipfile.ZipFile(archive, "w") as zipped:
                    for name, data in files.items():
                        zipped.writestr(name, data)
                checksum_input = b"".join((hashlib.sha256(data).hexdigest() + "  " + name + "\n").encode()
                                           for name, data in sorted(files.items()))
                checksum = "h1:" + base64.b64encode(hashlib.sha256(checksum_input).digest()).decode()
                (source / "go.sum").write_text(f"{module_path} {version} {checksum}\n")
                if has_notice:
                    result = build.module_notices(source, module, cache, toolchain)
                    self.assertEqual(base64.b64decode(result["modules"][0]["notices"][0]["text_b64"]), notice)
                    self.assertEqual(base64.b64decode(result["modules"][0]["module_path_b64"]).decode(), module_path)
                    self.assertNotIn("example.invalid", json.dumps(result))
                else:
                    with self.assertRaisesRegex(build.BuildError, "module_licence_missing"):
                        build.module_notices(source, module, cache, toolchain)
            (source / "go.sum").write_text(f"{module_path} {version} h1:synthetic-mismatch\n")
            with self.assertRaisesRegex(build.BuildError, "module_checksum_mismatch"):
                build.module_notices(source, module, cache, toolchain)
            (source / "go.sum").write_text("")
            with self.assertRaisesRegex(build.BuildError, "missing_module_checksum"):
                build.module_notices(source, module, cache, toolchain)

    def test_wrong_toolchain_and_dirty_checkout_fail_closed(self):
        build = builder_module()
        with mock.patch.object(build, "command", return_value=b"go1.22.0\nlinux\namd64\n"):
            with self.assertRaisesRegex(build.BuildError, "toolchain_policy"):
                build.check_toolchain("unused", ROOT, {})
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            subprocess.run(["git", "clone", "--quiet", "--no-hardlinks", str(ROOT), str(root / "repo")], check=True)
            (root / "repo/untracked-source.go").write_text("synthetic changed source")
            with self.assertRaisesRegex(build.BuildError, "source_not_clean"):
                build.snapshot(root / "repo", root / "snapshot")

    def test_recipe_must_match_the_frozen_source(self):
        build = builder_module()
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            recipe = root / "tools/provisioning/build_binaries.py"
            recipe.parent.mkdir(parents=True)
            for payload in (None, b"synthetic different recipe"):
                if payload is not None:
                    recipe.write_bytes(payload)
                with self.assertRaisesRegex(build.BuildError, "recipe_source_mismatch"):
                    build.verify_recipe(root)
            recipe.write_bytes((ROOT / "tools/provisioning/build_binaries.py").read_bytes())
            build.verify_recipe(root)


class BinaryProbeTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.temp = tempfile.TemporaryDirectory()
        cls.addClassCleanup(cls.temp.cleanup)
        cls.root = Path(cls.temp.name)
        cls.version = "0.0.0+git." + REVISION
        for name in NAMES:
            subprocess.run(["go", "build", "-trimpath", "-buildvcs=false", "-ldflags=-X main.version=" + cls.version,
                            "-o", str(cls.root / name), "./cmd/" + name], cwd=ROOT, check=True,
                           stdout=subprocess.PIPE, stderr=subprocess.PIPE)

    def test_version_and_help_exit_before_runtime_state_or_configuration(self):
        for name in NAMES:
            for flag in ("--version", "--help"):
                with self.subTest(name=name, flag=flag):
                    state = self.root / "must-not-exist"
                    env = {"HOMELAB_RUN_AGENT_STATE": str(state),
                           "HOMELAB_OPS_MCP_STATE_PATH": str(state),
                           "SSH_ORIGINAL_COMMAND": "synthetic-invalid-command"}
                    result = subprocess.run([str(self.root / name), flag], env=env,
                                            input=b"must not read stdin", capture_output=True, timeout=5)
                    self.assertEqual(result.returncode, 0, result.stderr)
                    self.assertEqual(result.stderr, b"")
                    self.assertIn(name, result.stdout.decode())
                    self.assertIn(self.version if flag == "--version" else "Usage:", result.stdout.decode())
                    self.assertFalse(state.exists())
            result = subprocess.run([str(self.root / name), "--help", "extra"], env={}, capture_output=True, timeout=5)
            self.assertEqual(result.returncode, 2)


if __name__ == "__main__":
    unittest.main()
