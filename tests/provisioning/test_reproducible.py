"""W10A offline artifacts: synthetic bytes only except local source builds."""
import base64
import copy
import hashlib
import importlib.util
import io
import json
import os
from pathlib import Path
import shlex
import shutil
import struct
import subprocess
import sys
import tempfile
import tarfile
import unittest
from unittest import mock
import zipfile

from test_preflight import preflight, ROOT, FIXTURES


NAMES = ("homelab-ops-launch", "homelab-ops-mcp", "homelab-run-agent")
REVISION = "1234567890abcdef" * 2 + "12345678"


def synthetic_elf(program_type=1, section_type=None):
    """Minimal ELF64/amd64 metadata, not an executable program."""
    ident = b"\x7fELF\x02\x01\x01" + bytes(9)
    program_types = [1] if program_type == 1 else [1, program_type]
    end = 64 + 56 * len(program_types)
    header = struct.pack("<16sHHIQQQIHHHHHH", ident, 2, 62, 1, 0, 64,
                         end if section_type is not None else 0, 0,
                         64, 56, len(program_types), 64 if section_type is not None else 0,
                         1 if section_type is not None else 0, 0)
    program = b"".join(struct.pack("<IIQQQQQQ", kind, 5, 0, 0, 0, end, end, 4096)
                       for kind in program_types)
    section = (struct.pack("<IIQQQQIIQQ", 0, section_type, 0, 0, 0, 0, 0, 0, 0, 0)
               if section_type is not None else b"")
    return header + program + section


def elf_range_cases():
    """Range failures with complete tables; keep unrelated fields valid."""
    def changed(payload, *fields):
        data = bytearray(payload)
        for offset, value in fields:
            struct.pack_into("<Q", data, offset, value)
        return bytes(data)

    plain = synthetic_elf()
    section = synthetic_elf(section_type=1)
    maximum = 2**64 - 1
    return {
        "missing-payload": changed(section, (96, len(section) + 32),
                                   (104, len(section) + 32)),
        "segment-offset": changed(plain, (72, maximum), (112, 1)),
        "segment-size": changed(plain, (96, maximum), (104, maximum)),
        "segment-wrap": changed(plain, (72, maximum), (96, maximum),
                                (104, maximum), (112, 1)),
        "load-memory-size": changed(plain, (104, 0)),
        "load-alignment-power": changed(plain, (112, 3)),
        "load-alignment-congruence": changed(plain, (80, 1)),
        # Check every entry, including file-backed segments other than PT_LOAD.
        "note-range": changed(synthetic_elf(program_type=4), (128, maximum)),
        "later-load-memory-size": changed(synthetic_elf(program_type=4),
                                          (120, 1), (160, 0)),
        "section-offset": changed(section, (144, maximum), (152, 1)),
        "section-end": changed(section, (144, len(section) - 1), (152, 2)),
        "section-wrap": changed(section, (144, maximum), (152, maximum)),
    }


def valid_elf_ranges():
    plain = synthetic_elf()
    cases = {"original": plain}
    for alignment in (0, 1):
        data = bytearray(plain)
        struct.pack_into("<Q", data, 80, 1)  # No congruence requirement.
        struct.pack_into("<Q", data, 112, alignment)
        cases["alignment-" + str(alignment)] = bytes(data)
    data = bytearray(plain)
    struct.pack_into("<Q", data, 72, 2**64 - 1)
    struct.pack_into("<QQQ", data, 96, 0, 32, 1)
    cases["empty-segment"] = bytes(data)
    for kind in (1, 8):  # SHT_PROGBITS at EOF; SHT_NOBITS has no file payload.
        data = bytearray(synthetic_elf(section_type=kind))
        offset, size = (len(data) - 1, 1) if kind == 1 else (2**64 - 1, 2**64 - 1)
        struct.pack_into("<QQ", data, 144, offset, size)
        cases["section-" + str(kind)] = bytes(data)
    return cases


def real_launcher_ranges(directory):
    """Build but never execute a real launcher; retain tables when truncating."""
    path = directory / "real-launcher"
    subprocess.run(["go", "build", *builder_module().build_flags(REVISION),
                    "-o", str(path), "./cmd/homelab-ops-launch"], cwd=ROOT,
                   env=dict(os.environ, CGO_ENABLED="0", GOOS="linux", GOARCH="amd64"),
                   check=True, capture_output=True, timeout=600)
    payload = path.read_bytes()
    phoff, shoff = struct.unpack_from("<QQ", payload, 32)
    phsize, phnum, shsize, shnum = struct.unpack_from("<HHHH", payload, 54)
    program_end = phoff + phsize * phnum
    table_end = max(program_end, shoff + shsize * shnum)
    assert table_end < len(payload)
    no_sections = bytearray(payload[:program_end])
    struct.pack_into("<Q", no_sections, 40, 0)
    struct.pack_into("<HHH", no_sections, 58, 0, 0, 0)
    return payload, {"complete-tables": payload[:table_end],
                     "omitted-sections": bytes(no_sections)}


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

    def test_documentation_example_keeps_all_seven_unresolved(self):
        manifest = json.loads((ROOT / "artifacts/manifest.example.json").read_text())
        result = preflight.evaluate(manifest, FIXTURES / "artifacts-a")
        self.assertEqual(result["status"], "blocked")
        self.assertEqual(len(result["plan"]), 7)
        self.assertIn("homelab-ops-launch", [p["consumer"] for p in result["plan"]])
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
                    # Only the launcher varies; the other artifacts agree.
                    payload = b"synthetic build"
                    if name == "homelab-ops-launch":
                        payload += str(len(calls)).encode()
                    (out / name).write_bytes(payload)

            with self.assertRaisesRegex(build.BuildError, "non_reproducible"):
                build.double_build(source, root / "work", REVISION, "unused", root, builder=fixture)
            self.assertEqual(len(set(calls)), 2)
            for attempt in ("first", "second"):
                output = root / "work" / attempt / "output"
                self.assertEqual({p.name for p in output.iterdir()}, set(NAMES))

    def test_corrupt_source_copy_is_refused_before_compilation(self):
        build = builder_module()
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            source = root / "source"
            source.mkdir()
            (source / "input").write_bytes(b"synthetic committed source")
            copytree = shutil.copytree
            def corrupted_copy(src, dst, **kwargs):
                result = copytree(src, dst, **kwargs)
                (dst / "input").write_bytes(b"synthetic corrupted copy")
                return result
            compiler = mock.Mock()
            with mock.patch.object(build.shutil, "copytree", side_effect=corrupted_copy):
                with self.assertRaisesRegex(build.BuildError, "source_tree_mismatch"):
                    build.double_build(source, root / "work", REVISION, "unused", root, builder=compiler)
            compiler.assert_not_called()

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
            for name in NAMES:
                for payload in (b"aab", b"aa", b"aaaa"):
                    (right / name).write_bytes(payload)
                    with self.assertRaisesRegex(build.BuildError, "non_reproducible"):
                        build.compare_outputs(left, right)
                (right / name).unlink()
                with self.assertRaisesRegex(build.BuildError, "artifact_missing_or_unsafe"):
                    build.compare_outputs(left, right)
                (right / name).write_bytes(b"aaa")

    def test_static_elf_refuses_dynamic_and_malformed_metadata(self):
        build = builder_module()
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "synthetic-launcher"
            path.write_bytes(synthetic_elf())
            build.verify_static_elf(path)
            payloads = [synthetic_elf(program_type=3),  # PT_INTERP
                        synthetic_elf(program_type=2),  # PT_DYNAMIC
                        synthetic_elf(section_type=6),  # SHT_DYNAMIC
                        b"synthetic non-ELF", synthetic_elf()[:63], synthetic_elf()[:-1]]
            # Wrong class, byte order, machine, table offsets, entry sizes/counts.
            for offset, fmt, value in ((4, "B", 1), (5, "B", 2), (18, "H", 183),
                                       (32, "Q", 2**64 - 1), (54, "H", 0),
                                       (56, "H", 0), (56, "H", 65535),
                                       (40, "Q", 2**64 - 1), (60, "H", 1)):
                data = bytearray(synthetic_elf())
                struct.pack_into("<" + fmt, data, offset, value)
                payloads.append(bytes(data))
            for payload in payloads:
                with self.subTest(payload=payload[:16]):
                    path.write_bytes(payload)
                    with self.assertRaisesRegex(build.BuildError, "^launcher_not_static_elf$"):
                        build.verify_static_elf(path)

    def test_static_elf_segment_and_section_ranges(self):
        build = builder_module()
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / "synthetic-launcher"
            for name, payload in valid_elf_ranges().items():
                with self.subTest(valid=name):
                    path.write_bytes(payload)
                    build.verify_static_elf(path)
            for name, payload in elf_range_cases().items():
                with self.subTest(invalid=name):
                    path.write_bytes(payload)
                    with self.assertRaisesRegex(build.BuildError, "^launcher_not_static_elf$"):
                        build.verify_static_elf(path)

    @unittest.skipUnless(shutil.which("go"), "local Go toolchain unavailable")
    def test_static_elf_real_launcher_and_payload_truncation(self):
        build = builder_module()
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            complete, truncated = real_launcher_ranges(root)
            path = root / "launcher-input"
            path.write_bytes(complete)
            build.verify_static_elf(path)
            for name, payload in truncated.items():
                with self.subTest(truncation=name, size=len(payload)):
                    path.write_bytes(payload)
                    with self.assertRaisesRegex(build.BuildError, "^launcher_not_static_elf$"):
                        build.verify_static_elf(path)

    def test_records_stable_sorted_schema_valid_and_only_four_still_blocked(self):
        build = builder_module()
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            summaries = []
            for name in reversed(NAMES):
                payload = ("synthetic " + name).encode()
                (root / name).write_bytes(payload)
                summaries.append({"name": name, "size": len(payload), "sha256": hashlib.sha256(payload).hexdigest()})
            environment = {"toolchain": "go1.27.5", "synthetic": True}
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
        # Earlier pins (1.24.11, 1.25.14) and one patch too old are refused as well.
        for old in (b"go1.24.11", b"go1.25.14", b"go1.27.4"):
            with self.subTest(old=old), mock.patch.object(build, "command", return_value=old + b"\nlinux\namd64\n"):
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


class OfflineCLITests(unittest.TestCase):
    """Real Git and CLI boundaries; the compiler emits explicitly synthetic bytes."""

    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name)
        self.source = self.root / "source"
        self.source.mkdir()
        self.git_env = {"PATH": os.defpath, "LC_ALL": "C",
                        "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.devnull,
                        "GIT_TERMINAL_PROMPT": "0"}
        self.git("init", "--quiet", "--template=")
        (self.source / ".git/info").mkdir(exist_ok=True)
        recipe = self.source / "tools/provisioning/build_binaries.py"
        recipe.parent.mkdir(parents=True)
        recipe.write_bytes((ROOT / "tools/provisioning/build_binaries.py").read_bytes())
        (self.source / "go.mod").write_text("module example.invalid/synthetic\n\ngo 1.22\n")
        (self.source / "go.sum").write_text("")
        (self.source / ".gitignore").write_text("w10a-*/\n")
        (self.source / "LICENSE").write_text("Synthetic licence notice.\n")
        (self.source / "excluded.txt").write_text("Synthetic excluded blob.\n")
        self.git("add", ".")
        self.git("-c", "user.name=Synthetic", "-c", "user.email=fixture@example.invalid",
                 "-c", "commit.gpgsign=false", "commit", "--quiet", "-m", "synthetic fixture")
        self.cache = self.root / "modules"
        self.cache.mkdir()
        self.toolchain = self.root / "toolchain"
        tools = self.toolchain / "pkg/tool/linux_amd64"
        tools.mkdir(parents=True)
        for name in ("compile", "link"):
            (tools / name).write_bytes(b"synthetic tool")
        (self.toolchain / "LICENSE").write_text("Synthetic toolchain licence.\n")
        self.go = self.toolchain / "go"
        self.go.write_text("#!" + sys.executable + "\n" + '''
import json
import os
from pathlib import Path
import sys
root = Path(__file__).parent
args = sys.argv[1:]
if args == ["env", "GOVERSION", "GOHOSTOS", "GOHOSTARCH"]:
    print("go1.27.5\\nlinux\\namd64")
elif args == ["env", "GOROOT"]:
    print(root)
elif args == ["mod", "edit", "-json"]:
    print(json.dumps({"Go": "1.22", "Require": []}))
elif args == ["mod", "verify"]:
    pass
elif args[0] == "build":
    output = Path(args[args.index("-o") + 1])
    if output.name == "homelab-ops-launch":
        output.write_bytes(SYNTHETIC_ELF)
        if (root / "dynamic-launcher").exists():
            output.write_bytes(DYNAMIC_ELF)
    else:
        output.write_bytes(b"synthetic binary " + output.name.encode())
    with (root / "builds.jsonl").open("a") as log:
        log.write(json.dumps({"source": str(Path.cwd()), "output": str(output),
                              "args": args, "cgo": os.environ.get("CGO_ENABLED")}) + "\\n")
    if (root / "fail-second").exists() and len((root / "builds.jsonl").read_text().splitlines()) == 4:
        print("synthetic private failure", file=sys.stderr)
        sys.exit(17)
else:
    sys.exit(19)
'''.replace("SYNTHETIC_ELF", repr(synthetic_elf())).replace("DYNAMIC_ELF", repr(synthetic_elf(3))))
        self.go.chmod(0o755)

    def git(self, *args):
        return subprocess.run(["git", "-C", str(self.source), *args],
                              env=self.git_env, capture_output=True, check=True).stdout

    def cli(self, output, mode="reproduce", env=None, timeout=30):
        return subprocess.run(
            [sys.executable, str(ROOT / "tools/provisioning/build_binaries.py"), mode,
             "--offline", "--source", str(self.source), "--module-cache", str(self.cache),
             "--output", str(output), "--go", str(self.go)],
            env=env, capture_output=True, text=True, timeout=timeout)

    def commit_fixture(self):
        self.git("add", ".")
        self.git("-c", "user.name=Synthetic", "-c", "user.email=fixture@example.invalid",
                 "-c", "commit.gpgsign=false", "commit", "--quiet", "-m", "synthetic source")

    def test_archive_attributes_cannot_omit_or_substitute_committed_go_bytes(self):
        build = builder_module()
        go_file = self.source / "cmd/homelab-ops-mcp/committed.go"
        go_file.parent.mkdir(parents=True)
        payload = b'package main\nconst marker = "$Format:%H$"\n'
        go_file.write_bytes(payload)
        self.commit_fixture()
        revision = self.git("rev-parse", "HEAD").decode().strip()
        for attribute in ("export-ignore", "export-subst"):
            with self.subTest(attribute=attribute):
                (self.source / ".git/info/attributes").write_text(
                    "cmd/homelab-ops-mcp/committed.go " + attribute + "\n")
                self.assertEqual(self.git("status", "--porcelain"), b"")
                # Positive control: real Git's archive differs at the same HEAD.
                with tarfile.open(fileobj=io.BytesIO(self.git("archive", "HEAD"))) as archive:
                    if attribute == "export-ignore":
                        self.assertNotIn("cmd/homelab-ops-mcp/committed.go", archive.getnames())
                    else:
                        self.assertNotEqual(archive.extractfile(
                            "cmd/homelab-ops-mcp/committed.go").read(), payload)
                destination = self.root / attribute
                actual, tree = build.snapshot(self.source, destination)
                self.assertEqual(actual, revision)
                self.assertEqual((destination / go_file.relative_to(self.source)).read_bytes(), payload)
                self.assertEqual(tree, self.git("rev-parse", "HEAD^{tree}").decode().strip())

    def test_replace_refs_and_grafts_refuse_both_cli_modes(self):
        blob = self.git("rev-parse", "HEAD:excluded.txt").decode().strip()
        replacement = self.git("rev-parse", "HEAD:LICENSE").decode().strip()
        for metadata in ("replace", "packed-replace", "grafts"):
            if metadata != "grafts":
                self.git("replace", blob, replacement)
                if metadata == "packed-replace":
                    self.git("pack-refs", "--all")
            else:
                (self.source / ".git/info/grafts").write_text(
                    self.git("rev-parse", "HEAD").decode())
            try:
                for mode in ("build", "reproduce"):
                    with self.subTest(metadata=metadata, mode=mode):
                        output = self.root / (metadata + mode)
                        result = self.cli(output, mode)
                        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
                        self.assertEqual(json.loads(result.stdout)["category"], "source_history_override")
                        self.assertFalse(output.exists())
                        self.assertFalse((self.toolchain / "builds.jsonl").exists())
            finally:
                if metadata != "grafts":
                    self.git("replace", "-d", blob)
                else:
                    (self.source / ".git/info/grafts").unlink()

    def test_case_and_unicode_collisions_refuse_before_build(self):
        build = builder_module()
        for left, right in (("case.go", "CASE.go"), ("caf\u00e9.go", "cafe\u0301.go"),
                            ("Dir/a.go", "dir/b.go")):
            with self.subTest(left=left, right=right):
                for name in (left, right):
                    path = self.source / name
                    path.parent.mkdir(parents=True, exist_ok=True)
                    path.write_text("synthetic source")
                self.commit_fixture()
                with self.assertRaisesRegex(build.BuildError, "source_path_collision"):
                    build.snapshot(self.source, self.root / "snapshot")
                for name in (left, right):
                    (self.source / name).unlink()
                self.commit_fixture()

    def test_hidden_worktree_change_is_refused_without_status(self):
        self.git("update-index", "--assume-unchanged", "excluded.txt")
        (self.source / "excluded.txt").write_text("synthetic altered bytes")
        self.assertEqual(self.git("status", "--porcelain"), b"")
        build = builder_module()
        with self.assertRaisesRegex(build.BuildError, "source_not_clean"):
            build.snapshot(self.source, self.root / "snapshot")

    def test_object_formats_preserve_modes_symlinks_and_tree_identity(self):
        build = builder_module()
        for algorithm in ("sha1", "sha256"):
            with self.subTest(algorithm=algorithm):
                self.source = self.root / algorithm
                self.source.mkdir()
                self.git("init", "--quiet", "--template=", "--object-format=" + algorithm)
                (self.source / "dir").mkdir()
                (self.source / "dir/executable").write_bytes(b"synthetic executable\0\xff\n")
                (self.source / "dir/executable").chmod(0o755)
                (self.source / "dir.c").write_bytes(b"synthetic regular\r\n")
                (self.source / "link").symlink_to("dir/executable")
                (self.source / "dir/relative-link").symlink_to("../dir.c")
                self.commit_fixture()
                expected_tree = self.git("rev-parse", "HEAD^{tree}").decode().strip()
                destination = self.root / (algorithm + "-snapshot")
                revision, actual_tree = build.snapshot(self.source, destination)
                self.assertEqual(actual_tree, expected_tree)
                self.assertEqual(len(actual_tree), 40 if algorithm == "sha1" else 64)
                self.assertEqual((destination / "dir/executable").stat().st_mode & 0o777, 0o755)
                self.assertEqual((destination / "dir.c").stat().st_mode & 0o777, 0o644)
                self.assertTrue((destination / "link").is_symlink())
                self.assertEqual(os.readlink(destination / "dir/relative-link"), "../dir.c")
                def fixture(src, out, *args):
                    self.assertTrue((src / "link").is_symlink())
                    self.assertEqual(build.tree_id(src, algorithm), expected_tree)
                    out.mkdir()
                    for name in NAMES:
                        (out / name).write_bytes(b"synthetic")
                build.double_build(destination, self.root / (algorithm + "-builds"), revision,
                                   "unused", self.cache, builder=fixture, expected_tree=expected_tree)

    def test_unsafe_symlinks_and_gitlinks_refuse(self):
        build = builder_module()
        for target in ("../outside", "/synthetic-only", "missing", "link"):
            with self.subTest(target=target):
                link = self.source / "link"
                link.symlink_to(target)
                self.commit_fixture()
                with self.assertRaisesRegex(build.BuildError, "unsafe_source_symlink"):
                    build.snapshot(self.source, self.root / "snapshot")
                self.assertFalse((self.root / "snapshot").exists())
                link.unlink()
                self.commit_fixture()
        head = self.git("rev-parse", "HEAD").decode().strip()
        self.git("update-index", "--add", "--cacheinfo", "160000," + head + ",submodule")
        self.git("-c", "user.name=Synthetic", "-c", "user.email=fixture@example.invalid",
                 "-c", "commit.gpgsign=false", "commit", "--quiet", "-m", "synthetic gitlink")
        with self.assertRaisesRegex(build.BuildError, "unsupported_source_entry"):
            build.snapshot(self.source, self.root / "snapshot")

    def test_unsafe_paths_and_modes_refuse_before_writes(self):
        build = builder_module()
        oid = self.git("rev-parse", "HEAD:LICENSE").strip()
        for path in (b"../outside", b"/absolute", b"a/./b", b"a//b", b"a/../../b",
                     b"a\\b", b".git/config", b"dir/.GIT/config", b"bad\nname"):
            with self.subTest(path=path):
                with self.assertRaisesRegex(build.BuildError, "unsafe_source_path"):
                    build.source_entries(b"100644 blob " + oid + b"\t" + path + b"\0", "sha1")
        for mode in (b"100664", b"100600", b"040000", b"160000", b"010644"):
            with self.subTest(mode=mode):
                with self.assertRaisesRegex(build.BuildError, "unsupported_source_entry"):
                    build.source_entries(mode + b" blob " + oid + b"\tfile\0", "sha1")

    def test_missing_objects_refuse_both_cli_modes_without_transport(self):
        marker, _ = self.missing_blob(promisor=False)
        for mode in ("build", "reproduce"):
            with self.subTest(mode=mode):
                output = self.root / mode
                result = self.cli(output, mode)
                self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
                self.assertEqual(json.loads(result.stdout)["category"], "source_incomplete")
                self.assertFalse(marker.exists())
                self.assertFalse(output.exists())
                self.assertFalse((self.toolchain / "builds.jsonl").exists())

    def test_missing_commit_and_tree_refuse_without_building(self):
        for spec in ("HEAD", "HEAD^{tree}"):
            oid = self.git("rev-parse", spec).decode().strip()
            path = self.source / ".git/objects" / oid[:2] / oid[2:]
            data = path.read_bytes()
            path.unlink()
            try:
                for mode in ("build", "reproduce"):
                    with self.subTest(spec=spec, mode=mode):
                        result = self.cli(self.root / mode, mode)
                        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
                        self.assertEqual(json.loads(result.stdout)["category"], "source_incomplete")
                        self.assertFalse((self.root / mode).exists())
                        self.assertFalse((self.toolchain / "builds.jsonl").exists())
            finally:
                path.write_bytes(data)

    def test_object_and_written_bytes_and_whole_tree_are_verified(self):
        build = builder_module()
        command = build.command
        def corrupted_object(args, cwd, env):
            data = command(args, cwd, env)
            return data + b"synthetic alteration" if "blob" in args else data
        with mock.patch.object(build, "command", side_effect=corrupted_object):
            with self.assertRaisesRegex(build.BuildError, "source_object_mismatch"):
                build.snapshot(self.source, self.root / "snapshot")
        verify = build.verify_tree
        for mutation, category in (("blob", "source_blob_mismatch"),
                                   ("mode", "source_blob_mismatch"),
                                   ("directory", "source_tree_mismatch")):
            def corrupted_write(src, algorithm, tree, entries):
                if mutation == "blob":
                    (src / "excluded.txt").write_bytes(b"synthetic alteration")
                elif mutation == "mode":
                    (src / "excluded.txt").chmod(0o755)
                else:
                    (src / "unexpected-empty-directory").mkdir()
                verify(src, algorithm, tree, entries)
            with self.subTest(mutation=mutation), mock.patch.object(build, "verify_tree", side_effect=corrupted_write):
                with self.assertRaisesRegex(build.BuildError, category):
                    build.snapshot(self.source, self.root / "snapshot")
                self.assertFalse((self.root / "snapshot").exists())

    def test_cli_archive_attributes_preserve_real_compiled_behavior(self):
        # No compiler stub: both CLI modes must compile exactly the committed Go
        # bytes even though real git archive would omit or rewrite this init.
        self.go = Path(shutil.which("go")).resolve()
        for name in NAMES:
            package = self.source / "cmd" / name
            package.mkdir(parents=True)
            (package / "main.go").write_text(
                'package main\nvar version string\nfunc main() {}\n')
            (package / "committed.go").write_text(
                'package main\nimport "fmt"\n'
                'func init() { fmt.Println("synthetic committed $Format:%H$") }\n')
        self.commit_fixture()
        revision = self.git("rev-parse", "HEAD").decode().strip()
        for attribute in ("export-ignore", "export-subst"):
            (self.source / ".git/info/attributes").write_text(
                "cmd/*/committed.go " + attribute + "\n")
            self.assertEqual(self.git("status", "--porcelain"), b"")
            for mode in ("build", "reproduce"):
                with self.subTest(attribute=attribute, mode=mode):
                    output = self.root / (attribute + mode)
                    result = self.cli(output, mode, timeout=600)
                    self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
                    self.assertEqual(json.loads(result.stdout)["revision"], revision)
                    if mode == "reproduce":
                        for name in NAMES:
                            recipe = json.loads((output / (name + ".recipe.json")).read_text())
                            self.assertEqual(recipe["recipe_revision"], 2)
                            self.assertEqual(recipe["environment"]["source_tree"],
                                             self.git("rev-parse", "HEAD^{tree}").decode().strip())
                            self.assertEqual(recipe["environment"]["source_object_format"], "sha1")
                            self.assertNotIn("source_archive_sha256", recipe["environment"])
                    for name in NAMES:
                        probe = subprocess.run([str(output / name)], env={}, capture_output=True,
                                               check=True, timeout=5)
                        self.assertEqual(probe.stdout, b"synthetic committed $Format:%H$\n")
                        self.assertEqual(probe.stderr, b"")

    def filter_helper(self, kind):
        marker = self.root / (kind + "-filter-invoked")
        helper = self.root / (kind + "-filter")
        helper.write_text("#!" + sys.executable + "\n"
                          + "from pathlib import Path\nimport sys\n"
                          + "Path(" + repr(str(marker)) + ").touch()\n"
                          + ('''sys.stdout.buffer.write(sys.stdin.buffer.read())
''' if kind == "clean" else '''
# A real persistent Git filter process, serving every request until Git closes
# stdin. No sleeps or external IO; a broken guard must not leak a hung helper.
def read_packets():
    packets = []
    while True:
        header = sys.stdin.buffer.read(4)
        if not header:
            sys.exit(0)
        size = int(header, 16)
        if size == 0:
            return packets
        packets.append(sys.stdin.buffer.read(size - 4))

def write_packets(packets):
    for packet in packets:
        sys.stdout.buffer.write(("%04x" % (len(packet) + 4)).encode() + packet)
    sys.stdout.buffer.write(b"0000")
    sys.stdout.buffer.flush()

assert read_packets() == [b"git-filter-client\\n", b"version=2\\n"]
write_packets([b"git-filter-server\\n", b"version=2\\n"])
assert b"capability=clean\\n" in read_packets()
write_packets([b"capability=clean\\n"])
while True:
    request = read_packets()
    assert b"command=clean\\n" in request
    content = read_packets()
    write_packets([b"status=success\\n"])
    write_packets(content)
    write_packets([])
'''))
        helper.chmod(0o755)
        return marker, shlex.quote(str(helper))

    def touch_filter_input(self):
        # Force real Git status to compare content without changing source bytes.
        path = self.source / "excluded.txt"
        before = path.stat()
        os.utime(path, ns=(before.st_atime_ns, before.st_mtime_ns - 2_000_000_000))

    def assert_cli_filters_unused(self, marker):
        self.filter_attempt = getattr(self, "filter_attempt", 0) + 1
        for mode in ("build", "reproduce"):
            with self.subTest(mode=mode):
                self.touch_filter_input()
                output = self.root / (f"public-{self.filter_attempt}-" + mode)
                result = self.cli(output, mode)
                self.assertFalse(marker.exists(),
                                 f"offline {mode} ran a filter; exit={result.returncode}, "
                                 f"published={output.exists()}")
                self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
                self.assertEqual(json.loads(result.stdout)["status"],
                                 "built" if mode == "build" else "reproduced")
                self.assertEqual(result.stderr, "")
                self.assertTrue(output.is_dir())
                self.assertTrue((self.toolchain / "builds.jsonl").is_file())
                self.assertEqual(list(self.root.glob("w10a-*")), [])

    def test_cli_clean_filter_from_info_attributes_never_runs(self):
        # Review B1: clean source + local config + info attributes + mtime only.
        marker, helper = self.filter_helper("clean")
        self.git("config", "filter.localprobe.clean", helper)
        (self.source / ".git/info/attributes").write_text("excluded.txt filter=localprobe\n")
        self.assert_cli_filters_unused(marker)
        # Positive control proves the real fixture invokes the helper without
        # the offline CLI's guard, yet still reports a clean worktree.
        self.touch_filter_input()
        self.assertEqual(self.git("status", "--porcelain"), b"")
        self.assertTrue(marker.is_file())

    def test_cli_included_filters_and_all_attribute_sources_never_run(self):
        # Both executable filter protocols, all attribute sources, and a
        # conditional include resolved by real Git rather than a config parser.
        included = self.root / "included config"
        include_key = "includeIf.gitdir:" + str(self.source / ".git") + ".path"
        for attributes in ("info", "tracked", "core"):
            if attributes == "info":
                attr = self.source / ".git/info/attributes"
            elif attributes == "tracked":
                attr = self.source / ".gitattributes"
            else:
                attr = self.root / "global attributes"
                self.git("config", "core.attributesFile", str(attr))
            attr.write_text("excluded.txt filter=localprobe\n")
            if attributes == "tracked":
                self.git("add", ".gitattributes")
                self.git("-c", "user.name=Synthetic", "-c", "user.email=fixture@example.invalid",
                         "-c", "commit.gpgsign=false", "commit", "--quiet", "-m", "synthetic attributes")
            for kind in ("clean", "process"):
                with self.subTest(attributes=attributes, kind=kind):
                    marker, helper = self.filter_helper(kind)
                    self.git("config", "--file", str(included), "filter.localprobe." + kind, helper)
                    self.git("config", include_key, str(included))
                    try:
                        self.assert_cli_filters_unused(marker)
                        self.touch_filter_input()
                        self.assertEqual(self.git("status", "--porcelain"), b"")
                        self.assertTrue(marker.is_file())
                    finally:
                        self.git("config", "--unset-all", include_key)
                        included.unlink()
                        marker.unlink(missing_ok=True)
            if attributes == "tracked":
                self.git("rm", "--quiet", ".gitattributes")
                self.git("-c", "user.name=Synthetic", "-c", "user.email=fixture@example.invalid",
                         "-c", "commit.gpgsign=false", "commit", "--quiet", "-m", "remove synthetic attributes")
            else:
                attr.unlink()

    def test_cli_worktree_filters_never_run(self):
        self.git("config", "extensions.worktreeConfig", "true")
        (self.source / ".git/info/attributes").write_text("excluded.txt filter=localprobe\n")
        for kind in ("clean", "process"):
            with self.subTest(kind=kind):
                marker, helper = self.filter_helper(kind)
                key = "filter.localprobe." + kind
                self.git("config", "--worktree", key, helper)
                try:
                    self.assert_cli_filters_unused(marker)
                    self.touch_filter_input()
                    self.assertEqual(self.git("status", "--porcelain"), b"")
                    self.assertTrue(marker.is_file())
                finally:
                    self.git("config", "--worktree", "--unset-all", key)
                    marker.unlink(missing_ok=True)

    def test_cli_ignores_every_filter_key_even_inactive_or_empty(self):
        # Attributes need not currently select the driver. Also cover section
        # case folding, dots in subsection names, and false/empty
        # values: none may cause object plumbing to invoke or echo commands.
        for name in ("localprobe", "Probe.with.dots"):
            for setting, value in (("clean", ""), ("smudge", ""),
                                   ("process", ""), ("required", "false")):
                with self.subTest(name=name, setting=setting):
                    key = "FiLtEr." + name + "." + setting.upper()
                    self.git("config", key, value)
                    try:
                        self.assert_cli_filters_unused(self.root / "never-invoked")
                    finally:
                        self.git("config", "--unset-all", key)

    def test_cli_ambient_and_included_filter_config_never_runs(self):
        marker, helper = self.filter_helper("clean")
        ambient = self.root / "ambient.config"
        self.git("config", "--file", str(ambient), "filter.localprobe.clean", helper)
        (self.source / ".git/info/attributes").write_text("excluded.txt filter=localprobe\n")
        for scope in ("SYSTEM", "GLOBAL"):
            for mode in ("build", "reproduce"):
                with self.subTest(scope=scope, mode=mode):
                    self.touch_filter_input()
                    output = self.root / (scope + mode)
                    env = dict(os.environ, GIT_CONFIG_NOSYSTEM="0")
                    env["GIT_CONFIG_" + scope] = str(ambient)
                    result = self.cli(output, mode, env=env)
                    self.assertFalse(marker.exists())
                    self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
                    self.assertTrue(output.is_dir())
        # Locally included config also cannot activate object transformations.
        (self.toolchain / "builds.jsonl").unlink()
        self.git("config", "include.path", str(ambient))
        self.assert_cli_filters_unused(marker)

    def missing_blob(self, promisor):
        # All remote bytes and transport processes are local synthetic fixtures.
        remote = self.root / "remote.git"
        self.git("clone", "--quiet", "--bare", "--no-hardlinks", str(self.source), str(remote))
        marker = self.root / "transport-invoked"
        upload = self.root / "upload-pack"
        upload.write_text("#!" + sys.executable + "\nimport os, sys\nfrom pathlib import Path\n"
                          + "Path(" + repr(str(marker)) + ").touch()\n"
                          + "os.execv(" + repr(shutil.which("git"))
                          + ", ['git', 'upload-pack', *sys.argv[1:]])\n")
        upload.chmod(0o755)
        self.git("remote", "add", "origin", str(remote))
        self.git("config", "remote.origin.uploadpack", str(upload))
        self.git("config", "protocol.file.allow", "always")
        if promisor:
            self.git("config", "remote.origin.promisor", "true")
        blob = self.git("rev-parse", "HEAD:excluded.txt").decode().strip()
        self.git("sparse-checkout", "set", "--no-cone", "/*", "!/excluded.txt")
        loose = self.source / ".git/objects" / blob[:2] / blob[2:]
        self.assertTrue(loose.is_file())
        loose.unlink()
        self.assertEqual(self.git("status", "--porcelain"), b"")
        self.assertFalse(marker.exists())
        return marker, blob

    def test_missing_promised_blob_never_invokes_transport(self):
        marker, blob = self.missing_blob(promisor=True)
        build = builder_module()
        error = None
        try:
            build.snapshot(self.source, self.root / "snapshot")
        except build.BuildError as exc:
            error = str(exc)
        self.assertFalse(marker.exists(), "offline snapshot invoked the remote transport")
        self.assertEqual(error, "source_incomplete")
        self.assertFalse((self.root / "snapshot").exists())
        # Positive control: without the recipe's guards the same real Git fixture
        # fetches the missing object and invokes the instrumented local transport.
        self.git("cat-file", "blob", blob)
        self.assertTrue(marker.is_file())

    def test_cli_missing_promised_blob_publishes_nothing(self):
        marker, _ = self.missing_blob(promisor=True)
        output = self.root / "public"
        result = self.cli(output)
        self.assertFalse(marker.exists(), "offline CLI invoked the remote transport")
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertEqual(json.loads(result.stdout)["category"], "source_incomplete")
        self.assertFalse(output.exists())
        self.assertEqual(list(self.root.glob("w10a-*")), [])

    def test_git_environment_blocks_lazy_fetch_and_transport_independently(self):
        marker, blob = self.missing_blob(promisor=True)
        build = builder_module()
        for lazy_guard in (True, False):
            with self.subTest(lazy_guard=lazy_guard):
                env = build.git_environment()
                if not lazy_guard:
                    env.pop("GIT_NO_LAZY_FETCH")
                result = subprocess.run(["git", "-C", str(self.source), "cat-file", "blob", blob],
                                        env=env, capture_output=True, timeout=30)
                self.assertNotEqual(result.returncode, 0)
                self.assertFalse(marker.exists(), "repository protocol.file.allow bypassed the offline fence")
        self.git("cat-file", "blob", blob)
        self.assertTrue(marker.is_file())

    def test_missing_unpromised_blob_is_refused_before_export(self):
        marker, _ = self.missing_blob(promisor=False)
        # Even export-ignore must not conceal incomplete source inputs.
        (self.source / ".git/info/attributes").write_text("excluded.txt export-ignore\n")
        build = builder_module()
        with self.assertRaisesRegex(build.BuildError, "source_incomplete"):
            build.snapshot(self.source, self.root / "snapshot")
        self.assertFalse(marker.exists())
        self.assertFalse((self.root / "snapshot").exists())

    def test_promisor_metadata_is_refused_even_with_complete_objects(self):
        build = builder_module()
        for key, value in (("extensions.partialClone", "origin"),
                           ("remote.origin.promisor", "true"),
                           ("remote.origin.promisor", "false")):
            with self.subTest(key=key, value=value):
                self.git("config", key, value)
                try:
                    with self.assertRaisesRegex(build.BuildError, "source_incomplete"):
                        build.snapshot(self.source, self.root / (key + value))
                finally:
                    self.git("config", "--unset-all", key)
        # A leftover promisor pack marker is sufficient even without config.
        pack = self.source / ".git/objects/pack"
        (pack / ("pack-" + "1" * 40 + ".promisor")).touch()
        with self.assertRaisesRegex(build.BuildError, "source_incomplete"):
            build.snapshot(self.source, self.root / "pack-snapshot")

    def test_gitfile_and_included_promisor_config_are_checked(self):
        build = builder_module()
        metadata = self.root / "metadata"
        (self.source / ".git").rename(metadata)
        (self.source / ".git").write_text("gitdir: ../metadata\n")
        # Ordinary .git indirection remains supported.
        build.snapshot(self.source, self.root / "complete")
        included = self.root / "included.config"
        included.write_text('[remote "fixture"]\n\tpromisor = true\n')
        self.git("config", "include.path", str(included))
        with self.assertRaisesRegex(build.BuildError, "source_incomplete"):
            build.snapshot(self.source, self.root / "included")
        self.git("config", "--unset-all", "include.path")
        (metadata / "objects/pack" / ("pack-" + "1" * 40 + ".promisor")).touch()
        with self.assertRaisesRegex(build.BuildError, "source_incomplete"):
            build.snapshot(self.source, self.root / "pack")

    def test_alternate_object_store_is_refused(self):
        build = builder_module()
        alternate = self.root / "alternate-objects"
        alternate.mkdir()
        (self.source / ".git/objects/info/alternates").write_text(str(alternate) + "\n")
        with self.assertRaisesRegex(build.BuildError, "source_incomplete"):
            build.snapshot(self.source, self.root / "snapshot")

    def test_cli_output_parent_alias_cannot_enter_source(self):
        alias = self.root / "source-alias"
        alias.symlink_to(self.source, target_is_directory=True)
        for mode in ("build", "reproduce"):
            with self.subTest(mode=mode):
                output = alias / ("public-" + mode)
                result = self.cli(output, mode)
                try:
                    self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
                    self.assertEqual(json.loads(result.stdout)["category"], "output_must_be_outside_source")
                    self.assertFalse(output.exists())
                    self.assertEqual(self.git("status", "--porcelain"), b"")
                    self.assertFalse((self.toolchain / "builds.jsonl").exists())
                finally:
                    if output.is_dir():
                        shutil.rmtree(output)  # Only this disposable fixture's output.

    def test_cli_second_build_failure_never_publishes_partial_output(self):
        output = self.root / "public"
        (self.toolchain / "fail-second").touch()
        result = self.cli(output)
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertEqual(json.loads(result.stdout), {"status": "failed", "category": "command_failed"})
        self.assertEqual(result.stderr, "")
        calls = [json.loads(line) for line in (self.toolchain / "builds.jsonl").read_text().splitlines()]
        self.assertEqual(len(calls), 4)
        self.assertEqual(calls[0]["source"], calls[1]["source"])
        self.assertEqual(calls[1]["source"], calls[2]["source"])
        self.assertNotEqual(calls[2]["source"], calls[3]["source"])
        self.assertFalse(output.exists())
        self.assertEqual(list(self.root.glob("w10a-*")), [])
        self.assertTrue(all(not Path(call["output"]).exists() for call in calls))
        self.assertEqual(self.git("status", "--porcelain"), b"")

    def test_cli_complete_source_and_outside_alias_succeed(self):
        actual = self.root / "outputs"
        actual.mkdir()
        alias = self.root / "output-alias"
        alias.symlink_to(actual, target_is_directory=True)
        output = alias / "public"
        result = self.cli(output)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertEqual(json.loads(result.stdout)["status"], "reproduced")
        self.assertTrue((actual / "public/artifacts.json").is_file())
        calls = [json.loads(line) for line in (self.toolchain / "builds.jsonl").read_text().splitlines()]
        self.assertEqual([Path(c["output"]).name for c in calls], list(NAMES) * 2)
        records = json.loads((output / "artifacts.json").read_text())
        self.assertEqual([r["consumer"] for r in records], list(NAMES))
        revision = self.git("rev-parse", "HEAD").decode().strip()
        for call in calls:
            self.assertEqual(call["cgo"], "0")
            self.assertEqual(call["args"], [
                "build", "-trimpath", "-buildvcs=false", "-pgo=off",
                "-ldflags=-buildid= -X main.version=0.0.0+git." + revision,
                "-o", call["output"], "./cmd/" + Path(call["output"]).name])
        self.assertEqual(self.git("status", "--porcelain"), b"")
        self.assertEqual(list(actual.glob("w10a-*")), [])

    def test_cli_dynamic_launcher_refuses_without_publishing_in_both_modes(self):
        (self.toolchain / "dynamic-launcher").touch()
        for mode in ("build", "reproduce"):
            with self.subTest(mode=mode):
                output = self.root / mode
                result = self.cli(output, mode)
                self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
                self.assertEqual(json.loads(result.stdout),
                                 {"status": "failed", "category": "launcher_not_static_elf"})
                self.assertEqual(result.stderr, "")
                self.assertFalse(output.exists())
                self.assertEqual(list(self.root.glob("w10a-*")), [])

    def check_launcher_payloads(self, cases, accepted=False):
        compiler = self.go.read_text()
        for name, payload in cases.items():
            self.go.write_text(compiler.replace(repr(synthetic_elf()), repr(payload)))
            for mode in ("build", "reproduce"):
                with self.subTest(case=name, mode=mode):
                    output = self.root / (name + "-" + mode)
                    result = self.cli(output, mode)
                    self.assertEqual(result.returncode, 0 if accepted else 1,
                                     result.stdout + result.stderr)
                    if accepted:
                        self.assertEqual(json.loads(result.stdout)["status"],
                                         "built" if mode == "build" else "reproduced")
                        self.assertEqual((output / "homelab-ops-launch").read_bytes(), payload)
                    else:
                        self.assertEqual(json.loads(result.stdout),
                                         {"status": "failed", "category": "launcher_not_static_elf"})
                        self.assertFalse(output.exists())
                    self.assertEqual(result.stderr, "")
                    self.assertEqual(list(self.root.glob("w10a-*")), [])
        self.go.write_text(compiler)

    def test_cli_launcher_ranges_refuse_before_publication_in_both_modes(self):
        self.check_launcher_payloads(elf_range_cases())

    def test_cli_valid_launcher_ranges_in_both_modes(self):
        self.check_launcher_payloads(valid_elf_ranges(), accepted=True)

    @unittest.skipUnless(shutil.which("go"), "local Go toolchain unavailable")
    def test_cli_real_launcher_payload_truncation_in_both_modes(self):
        complete, truncated = real_launcher_ranges(self.root)
        self.check_launcher_payloads({"real-launcher": complete}, accepted=True)
        self.check_launcher_payloads(truncated)


class BinaryProbeTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.temp = tempfile.TemporaryDirectory()
        cls.addClassCleanup(cls.temp.cleanup)
        cls.root = Path(cls.temp.name)
        cls.version = "0.0.0+git." + REVISION
        # The ops launcher deliberately exposes neither information flag.
        for name in ("homelab-ops-mcp", "homelab-run-agent"):
            subprocess.run(["go", "build", "-trimpath", "-buildvcs=false", "-ldflags=-X main.version=" + cls.version,
                            "-o", str(cls.root / name), "./cmd/" + name], cwd=ROOT, check=True,
                           stdout=subprocess.PIPE, stderr=subprocess.PIPE)

    def test_version_and_help_exit_before_runtime_state_or_configuration(self):
        for name in ("homelab-ops-mcp", "homelab-run-agent"):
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
