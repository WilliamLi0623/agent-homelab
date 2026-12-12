"""Offline tests of the worker-image helpers. Every archive and layer here is synthetic."""
import gzip
import hashlib
import importlib.util
import io
import json
import os
from pathlib import Path
import subprocess
import sys
import tarfile
import tempfile
import unittest
import zlib


ROOT = Path(__file__).resolve().parents[2]
TOOLS = ROOT / "tools/provisioning"
FIXTURES = Path(__file__).resolve().parent / "fixtures"
CHECK_REFERENCE = FIXTURES / "worker_image_check_reference.py"
# sha256 of the procedure's reviewed inline check_image.py (revision 3).
CHECK_REFERENCE_SHA256 = "c68f27340c6c7566171c8ed21ab5f03bb5791ec8199313507aecb03994285dcd"


def load(name):
    spec = importlib.util.spec_from_file_location(name, TOOLS / (name + ".py"))
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


image = load("worker_image_derive")

WRAPPERS = {
    "go": b'#!/bin/sh\nexport GOROOT=/usr/local/go\nexec /usr/local/go/bin/go "$@"\n',
    "gofmt": b'#!/bin/sh\nexport GOROOT=/usr/local/go\nexec /usr/local/go/bin/gofmt "$@"\n',
}
CORE_CONFIG = b"[core]\n\trepositoryformatversion = 0\n\tfilemode = true\n\tbare = true\n"
BOUNDED_CONFIG = CORE_CONFIG + b"[pack]\n\tthreads = 1\n"
REFERENCE = "localhost/codex-worker:revival-test"
WORKER = b"synthetic reviewed worker bytes"
WORKER_PIN = hashlib.sha256(WORKER).hexdigest()
COMMIT = "a" * 40
MIRROR = "opt/codex-repositories/agent-homelab.git/"


def add_go_tools(archive):
    for tool, wrapper in WRAPPERS.items():
        for name, body in (("usr/local/bin/" + tool, wrapper),
                           ("usr/local/go/bin/" + tool, (tool + " real binary").encode())):
            member = tarfile.TarInfo(name)
            member.mode, member.size = 0o755, len(body)
            archive.addfile(member, io.BytesIO(body))


def tar_bytes(entries):
    """entries: (name, bytes) for files (mode 0644) or (name, None) for directories."""
    buffer = io.BytesIO()
    with tarfile.open(fileobj=buffer, mode="w", format=tarfile.PAX_FORMAT) as archive:
        for name, body in entries:
            member = tarfile.TarInfo(name)
            if body is None:
                member.type, member.mode = tarfile.DIRTYPE, 0o755
                archive.addfile(member)
            else:
                member.size, member.mode = len(body), 0o644
                archive.addfile(member, io.BytesIO(body))
    return buffer.getvalue()


def synthetic_base(path, docker=True, layers=2):
    """A linux/amd64 base archive in OCI layout (two layers, or more); returns its manifest digest.

    The procedure's check expects the real base's twelve layers; layers=12 adds
    ten small layers after the first two.
    """
    raw = [tar_bytes([("etc", None), ("etc/base-marker", b"retained base\n")]),
           tar_bytes([("usr", None), ("usr/bin", None), ("usr/bin/tool", b"#!/bin/sh\n")])]
    raw += [tar_bytes([("opt", None), ("opt/layer-%02d" % n, b"layer %d\n" % n)]) for n in range(3, layers + 1)]
    blobs = [gzip.compress(layer, mtime=0) for layer in raw]
    config = image.encoded({
        "architecture": "amd64", "os": "linux",
        "config": {"Env": ["PATH=/usr/bin:/bin", "NODE_VERSION=1"], "Entrypoint": ["old"], "Cmd": ["old-arg"],
                   "Healthcheck": {"Test": ["NONE"]}},
        "history": [{"created_by": "base layer %d" % n} for n in range(1, len(raw) + 1)],
        "rootfs": {"type": "layers", "diff_ids": [image.digest(layer) for layer in raw]}})
    kind = "application/vnd.docker" if docker else "application/vnd.oci"
    manifest = image.encoded({
        "schemaVersion": 2,
        "mediaType": ("application/vnd.docker.distribution.manifest.v2+json" if docker
                      else "application/vnd.oci.image.manifest.v1+json"),
        "config": {"mediaType": (kind + ".container.image.v1+json" if docker
                                 else "application/vnd.oci.image.config.v1+json"),
                   "digest": image.digest(config), "size": len(config)},
        "layers": [{"mediaType": ("application/vnd.docker.image.rootfs.diff.tar.gzip" if docker
                                  else "application/vnd.oci.image.layer.v1.tar+gzip"),
                    "digest": image.digest(blob), "size": len(blob)} for blob in blobs]})
    with tarfile.open(path, "w") as archive:
        for blob in [config, manifest] + blobs:
            image.add_bytes(archive, "blobs/sha256/" + image.digest(blob)[7:], blob)
    return image.digest(manifest)


def worker_layer(path, worker=WORKER, mirror=True, extra=(), agentd_mode=0o755):
    with tarfile.open(path, "w", format=tarfile.PAX_FORMAT) as layer:
        for directory in ["usr", "usr/local", "usr/local/bin"]:
            member = tarfile.TarInfo(directory)
            member.type, member.mode = tarfile.DIRTYPE, 0o755
            layer.addfile(member)
        add_go_tools(layer)
        member = tarfile.TarInfo("usr/local/bin/codex-agentd")
        member.mode, member.size = agentd_mode, len(worker)
        layer.addfile(member, io.BytesIO(worker))
        for directory in ["var/lib/codex-worker/control", "var/lib/codex-worker/source", "etc/codex-worker"]:
            member = tarfile.TarInfo(directory)
            member.mode, member.type = 0o700, tarfile.DIRTYPE
            layer.addfile(member)
        if mirror:
            for name, contents in {"HEAD": b"ref: refs/heads/main\n", "config": BOUNDED_CONFIG,
                                   "refs/heads/main": (COMMIT + "\n").encode(),
                                   "objects/pack/pack-" + "1" * 40 + ".pack": b"synthetic pack"}.items():
                image.add_bytes(layer, MIRROR + name, contents)
        for name, contents in extra:
            image.add_bytes(layer, name, contents)


def run_tool(script, *args, timeout=60):
    return subprocess.run([sys.executable, "-I", str(script), *map(str, args)],
                          capture_output=True, text=True, timeout=timeout)


# Results of the reviewed v4 derive_image.py (sha256 cf9a17d1…) on the synthetic
# inputs above, recorded by running that original file and this module on the
# same inputs (both gave these bytes). A change here is a change of the derive
# step's behaviour, not a test update. The layer, manifest and archive values
# also depend on zlib's deflate output (as the procedure's B6 control does).
V4_VECTORS = {
    ("docker", False): ("ecba645ca1d86f5ffd2c6bbb8596d1303b5f233e1e17f862b62ce2aad8bc3595",
                        "ef19a1790471f461bc5a986757a8f1fb72d47243f27c0ebf52711f6bc48d9b0c",
                        "bd67768cdcd6f3974cef379522439ed49542e25195cdd4290cedc8d641850eca",
                        "4930d2e2ce136536cc3e0978f22e835af0278fb913158ebeeaadb2ccfb1899b1",
                        "176bfa1a836739b8c75966948219356d623d7af7383670477796b501bcc14abb",
                        "28c826d895937fc18e7e11855338c49065b17d3fa54576d174c142c295a1851d"),
    ("docker", True): ("ecba645ca1d86f5ffd2c6bbb8596d1303b5f233e1e17f862b62ce2aad8bc3595",
                       "225662f5f2f6cbd662980a21c5746a8628c30fce69c25714ba379a34933c5f92",
                       "2dec62c63b32bdacdf8c7d1b20c75a4eced525b94d63f63ede09f115d555eb75",
                       "cd1702160ca2da8b30c918d116b4854fc210961ba6dd5ab2b5a4632f92815754",
                       "dd4b5f53fb9b5b857fcdda8d1338c88facc21a99638feecb3fe677c807804a22",
                       "8b020ac9ac03191fa46c9b8fb1e1fcead456275643a0091764da0b496a832d49"),
    ("oci", False): ("76e7a3927cf978ced5605d16590366f8ee7606770cf4e1464bbf9dd5aee009ab",
                     "ef19a1790471f461bc5a986757a8f1fb72d47243f27c0ebf52711f6bc48d9b0c",
                     "bd67768cdcd6f3974cef379522439ed49542e25195cdd4290cedc8d641850eca",
                     "4930d2e2ce136536cc3e0978f22e835af0278fb913158ebeeaadb2ccfb1899b1",
                     "c8a83ef00d0fde1ddf4e4331885bbaebb7cb259b596514288ea447da0a844ef5",
                     "9eb7137ffb26f4bf547fda35b6d83e318d95e68a8a2d8cb42983e777c002560a"),
    ("oci", True): ("76e7a3927cf978ced5605d16590366f8ee7606770cf4e1464bbf9dd5aee009ab",
                    "225662f5f2f6cbd662980a21c5746a8628c30fce69c25714ba379a34933c5f92",
                    "2dec62c63b32bdacdf8c7d1b20c75a4eced525b94d63f63ede09f115d555eb75",
                    "cd1702160ca2da8b30c918d116b4854fc210961ba6dd5ab2b5a4632f92815754",
                    "203ff2b5c3908993d061b59604d46399315f3d570dc87c3586cd97664e87bdf1",
                    "096d4e35c398d148700ea12eef6c1bd596777757eea90f7973e8426799f1ea4b"),
}
# The v4 make_worker_layer.py output for the synthetic SDK and mirror of
# synthetic_sources(), recorded the same way.
V4_WORKER_LAYER = "d791d57b0c4b2492c574df14a010b28e98ab40402339a036b00cd8fb6a948f29"


def git_env():
    return dict(os.environ, GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL="/dev/null", GIT_CONFIG_SYSTEM="/dev/null")


def synthetic_sources(root):
    """A synthetic Go root and bare mirror; returns (sdk, mirror, commit, agentd, pin)."""
    sdk = root / "sdk"
    (sdk / "bin").mkdir(parents=True)
    for tool in WRAPPERS:
        (sdk / "bin" / tool).write_bytes((tool + " real binary").encode())
        (sdk / "bin" / tool).chmod(0o755)
    (sdk / "src").mkdir()
    (sdk / "src" / "x.go").write_text("package x\n")
    repository = root / "src.git"
    (repository / "objects").mkdir(parents=True)
    (repository / "refs/heads").mkdir(parents=True)

    def object_id(kind, body):
        raw = kind.encode() + b" " + str(len(body)).encode() + b"\0" + body
        sha = hashlib.sha1(raw).hexdigest()
        path = repository / "objects" / sha[:2] / sha[2:]
        path.parent.mkdir(exist_ok=True)
        path.write_bytes(zlib.compress(raw))
        return sha
    tree = object_id("tree", b"")
    commit = object_id("commit", ("tree " + tree + "\nauthor P <p@example.invalid> 1 +0000\n"
                                  "committer P <p@example.invalid> 1 +0000\n\nx\n").encode())
    (repository / "HEAD").write_text("ref: refs/heads/main\n")
    (repository / "refs/heads/main").write_text(commit + "\n")
    (repository / "config").write_bytes(CORE_CONFIG)
    agentd = root / "agentd"
    agentd.write_bytes(b"synthetic worker")
    agentd.chmod(0o755)
    return sdk, repository, commit, agentd, hashlib.sha256(b"synthetic worker").hexdigest()


def rewrite(source, target, index=None, drop=(), replace=None):
    """Copy an OCI archive, optionally with a new index, without some blobs, or with changed blob bytes."""
    with tarfile.open(source) as old, tarfile.open(target, "w") as new:
        for member in old:
            data = old.extractfile(member).read() if member.isfile() else None
            if member.name in drop:
                continue
            if member.name == "index.json" and index is not None:
                data = json.dumps(index).encode()
            if replace and member.name in replace:
                data = replace[member.name]
            if data is None:
                new.addfile(member)
            else:
                member.size = len(data)
                new.addfile(member, io.BytesIO(data))


class ImageTests(unittest.TestCase):
    """The five tests of the reviewed v4 test_derive_image.py, adapted only in their imports."""

    def test_new_manifest_config_and_layers_are_consistent_and_reproducible(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            original = io.BytesIO()
            with tarfile.open(fileobj=original, mode="w") as layer:
                image.add_bytes(layer, "base-marker", b"retained base")
            base_layer = gzip.compress(original.getvalue(), mtime=0)
            config = image.encoded({"architecture": "amd64", "os": "linux", "config": {"Env": ["PATH=/usr/bin:/bin"], "Entrypoint": ["old"], "Cmd": ["old-arg"]}, "rootfs": {"type": "layers", "diff_ids": [image.digest(original.getvalue())]}})
            manifest = image.encoded({"schemaVersion": 2, "mediaType": "application/vnd.oci.image.manifest.v1+json", "config": {"mediaType": "application/vnd.oci.image.config.v1+json", "digest": image.digest(config), "size": len(config)}, "layers": [{"mediaType": "application/vnd.oci.image.layer.v1.tar+gzip", "digest": image.digest(base_layer), "size": len(base_layer)}]})
            base = root / "base.tar"
            with tarfile.open(base, "w") as archive:
                for blob in [config, manifest, base_layer]:
                    image.add_bytes(archive, "blobs/sha256/" + image.digest(blob)[7:], blob)
            source_hash = hashlib.sha256(base.read_bytes()).hexdigest()
            added = root / "added.tar"
            worker = b"synthetic reviewed worker bytes"
            with tarfile.open(added, "w") as layer:
                add_go_tools(layer)
                member = tarfile.TarInfo("usr/local/bin/codex-agentd")
                member.mode, member.size = 0o755, len(worker)
                layer.addfile(member, io.BytesIO(worker))
                for path in ["var/lib/codex-worker/control", "var/lib/codex-worker/source", "etc/codex-worker"]:
                    member = tarfile.TarInfo(path)
                    member.mode, member.type = 0o700, tarfile.DIRTYPE
                    layer.addfile(member)
            pin = hashlib.sha256(worker).hexdigest()
            first = image.derive(base, image.digest(manifest), added, root / "first.tar", "localhost/codex-worker:revival-test", pin)
            second = image.derive(base, image.digest(manifest), added, root / "second.tar", "localhost/codex-worker:revival-test", pin)
            self.assertEqual((root / "first.tar").read_bytes(), (root / "second.tar").read_bytes())
            self.assertEqual(first["manifest"], second["manifest"])
            self.assertEqual(source_hash, hashlib.sha256(base.read_bytes()).hexdigest())
            with tarfile.open(root / "first.tar") as archive:
                index = json.load(archive.extractfile("index.json"))
                self.assertEqual(index["manifests"][0]["digest"], first["manifest"])
                m = json.loads(image.read_blob(archive, first["manifest"]))
                c = json.loads(image.read_blob(archive, m["config"]["digest"]))
                self.assertEqual(c["config"]["Entrypoint"], ["/usr/local/bin/codex-agentd"])
                self.assertEqual(c["config"]["Cmd"], [])
                self.assertEqual(c["rootfs"]["diff_ids"][-1], image.digest(added.read_bytes()))
                compressed = image.read_blob(archive, m["layers"][-1]["digest"])
                self.assertEqual(gzip.decompress(compressed), added.read_bytes())
                self.assertEqual(m["layers"][0]["digest"], image.digest(base_layer))
            with self.assertRaises(ValueError):
                image.derive(base, image.digest(manifest), added, root / "first.tar", "localhost/codex-worker:revival-test", pin)
            with self.assertRaises(ValueError):
                image.derive(base, image.digest(manifest), added, root / "bad.tar", "localhost/codex-worker:revival-test", "0" * 64)
            self.assertFalse((root / "bad.tar").exists())

    def test_repository_overlay_requires_pin_and_refuses_hooks_or_changed_config(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            worker = b"synthetic worker"
            pin = hashlib.sha256(worker).hexdigest()
            commit = "a" * 40
            prefix = "opt/codex-repositories/agent-homelab.git/"
            for mode in ["valid", "wrong_ref", "config_command", "hook", "threads_missing", "threads_zero", "threads_negative", "threads_many", "threads_duplicate", "remote", "credentials", "alternates"]:
                path = root / (mode + ".tar")
                with tarfile.open(path, "w") as archive:
                    add_go_tools(archive)
                    member = tarfile.TarInfo("usr/local/bin/codex-agentd")
                    member.mode, member.size = 0o755, len(worker)
                    archive.addfile(member, io.BytesIO(worker))
                    config = BOUNDED_CONFIG
                    if mode == "config_command":
                        config += b"[core]\n\tsshCommand = unexpected\n"
                    if mode == "threads_missing":
                        config = CORE_CONFIG
                    if mode in {"threads_zero", "threads_negative", "threads_many"}:
                        value = {"threads_zero": b"0", "threads_negative": b"-1", "threads_many": b"99999"}[mode]
                        config = config.replace(b"threads = 1", b"threads = " + value)
                    if mode == "threads_duplicate":
                        config += b"[pack]\n\tthreads = 0\n"
                    if mode == "remote":
                        config += b'[remote "origin"]\n\turl = https://example.invalid/repository\n'
                    if mode == "credentials":
                        config += b"[credential]\n\thelper = unexpected\n"
                    metadata = {"HEAD": b"ref: refs/heads/main\n", "config": config, "refs/heads/main": (("b" * 40 if mode == "wrong_ref" else commit) + "\n").encode()}
                    if mode == "hook":
                        metadata["hooks/pre-commit"] = b"unexpected hook"
                    if mode == "alternates":
                        metadata["objects/info/alternates"] = b"/unexpected/objects\n"
                    for name, contents in metadata.items():
                        image.add_bytes(archive, prefix + name, contents)
                with self.assertRaises(ValueError):
                    image.check_layer(path, pin)
                with self.subTest(mode=mode):
                    if mode == "valid":
                        image.check_layer(path, pin, commit)
                    else:
                        with self.assertRaises(ValueError):
                            image.check_layer(path, pin, commit)

    def test_go_tools_require_exact_wrappers_and_complete_regular_root_owned_pair(self):
        with tempfile.TemporaryDirectory() as directory:
            worker = b"synthetic worker"
            pin = hashlib.sha256(worker).hexdigest()
            cases = ["valid", "copied_binaries", "changed_goroot", "lost_arguments", "added_command", "oversized_wrapper", "missing_all"]
            for tool in ("go", "gofmt"):
                for location in ("usr/local/bin/", "usr/local/go/bin/"):
                    for defect in ("missing", "mode", "owner", "group", "symlink", "directory"):
                        cases.append((defect, location + tool))
            for i, mode in enumerate(cases):
                path = Path(directory) / (str(i) + ".tar")
                with tarfile.open(path, "w") as archive:
                    files = {"usr/local/bin/codex-agentd": worker}
                    for tool, wrapper in WRAPPERS.items():
                        files["usr/local/bin/" + tool] = wrapper
                        files["usr/local/go/bin/" + tool] = (tool + " real binary").encode()
                    if mode == "copied_binaries":
                        for tool in WRAPPERS:
                            files["usr/local/bin/" + tool] = files["usr/local/go/bin/" + tool]
                    if mode == "changed_goroot":
                        files["usr/local/bin/go"] = WRAPPERS["go"].replace(b"export GOROOT=/usr/local/go", b"export GOROOT=/tmp/other")
                    if mode == "lost_arguments":
                        files["usr/local/bin/go"] = WRAPPERS["go"].replace(b'"$@"', b"$*")
                    if mode == "added_command":
                        files["usr/local/bin/gofmt"] = WRAPPERS["gofmt"] + b"echo unexpected\n"
                    if mode == "oversized_wrapper":
                        files["usr/local/bin/go"] = WRAPPERS["go"] + b"#" * 4096
                    if mode == "missing_all":
                        files = {"usr/local/bin/codex-agentd": worker}
                    if isinstance(mode, tuple) and mode[0] == "missing":
                        del files[mode[1]]
                    for name, body in files.items():
                        member = tarfile.TarInfo(name)
                        member.mode, member.size = 0o755, len(body)
                        if isinstance(mode, tuple) and mode[1] == name:
                            defect = mode[0]
                            if defect == "mode": member.mode = 0o775
                            if defect == "owner": member.uid = 1000
                            if defect == "group": member.gid = 1000
                            if defect == "symlink": member.type, member.linkname, member.size = tarfile.SYMTYPE, "/usr/local/go/bin/go", 0
                            if defect == "directory": member.type, member.size = tarfile.DIRTYPE, 0
                        archive.addfile(member, io.BytesIO(body))
                with self.subTest(mode=mode):
                    if mode == "valid":
                        image.check_layer(path, pin)
                    else:
                        with self.assertRaises(ValueError):
                            image.check_layer(path, pin)

    def test_packager_emits_fixed_wrappers_without_changing_sdk(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            sdk = root / "sdk"; (sdk / "bin").mkdir(parents=True)
            for tool in WRAPPERS:
                (sdk / "bin" / tool).write_bytes((tool + " real binary").encode())
                (sdk / "bin" / tool).chmod(0o755)
            before = {p.name: p.read_bytes() for p in (sdk / "bin").iterdir()}
            repository = root / "source.git"; (repository / "objects").mkdir(parents=True)
            (repository / "refs/heads").mkdir(parents=True)
            def object_id(kind, body):
                raw = kind.encode() + b" " + str(len(body)).encode() + b"\0" + body
                sha = hashlib.sha1(raw).hexdigest()
                path = repository / "objects" / sha[:2] / sha[2:]
                path.parent.mkdir(exist_ok=True); path.write_bytes(zlib.compress(raw))
                return sha
            tree = object_id("tree", b"")
            commit = object_id("commit", ("tree " + tree + "\nauthor Probe <probe@invalid> 1 +0000\ncommitter Probe <probe@invalid> 1 +0000\n\nSynthetic fixture\n").encode())
            (repository / "HEAD").write_text("ref: refs/heads/main\n")
            (repository / "refs/heads/main").write_text(commit + "\n")
            (repository / "config").write_bytes(CORE_CONFIG)
            original_objects = {str(p.relative_to(repository)): hashlib.sha256(p.read_bytes()).hexdigest() for p in (repository / "objects").rglob("*") if p.is_file()}
            worker = root / "agentd"; worker.write_bytes(b"synthetic worker"); worker.chmod(0o755)
            pin = hashlib.sha256(worker.read_bytes()).hexdigest()
            output = root / "layer.tar"
            env = dict(os.environ, GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL="/dev/null", GIT_CONFIG_SYSTEM="/dev/null")
            result = subprocess.run([sys.executable, "-I", str(TOOLS / "worker_image_layers.py"), "worker",
                "--agentd", str(worker), "--agentd-sha256", pin, "--source", str(repository),
                "--source-commit", commit, "--goroot", str(sdk), "--output", str(output)],
                env=env, capture_output=True, timeout=15)
            self.assertEqual(result.returncode, 0, result.stderr.decode())
            with tarfile.open(output) as archive:
                self.assertEqual(archive.extractfile("opt/codex-repositories/agent-homelab.git/config").read(), BOUNDED_CONFIG)
                for tool, wrapper in WRAPPERS.items():
                    member = archive.getmember("usr/local/bin/" + tool)
                    self.assertTrue(member.isfile())
                    self.assertEqual((member.mode, member.uid, member.gid), (0o755, 0, 0))
                    self.assertEqual(archive.extractfile(member).read(), wrapper)
            self.assertEqual({p.name: p.read_bytes() for p in (sdk / "bin").iterdir()}, before)
            self.assertEqual((repository / "config").read_bytes(), CORE_CONFIG)
            # Applying only the fixed config to this synthetic mirror preserves
            # its existing commit and objects, and remains valid to real Git.
            (repository / "config").write_bytes(BOUNDED_CONFIG)
            for args, expected in ((["config", "--local", "--get", "pack.threads"], b"1\n"),
                                   (["rev-parse", "refs/heads/main"], (commit + "\n").encode()),
                                   (["fsck", "--full", "--strict"], None)):
                check = subprocess.run(["git", "-C", str(repository), *args], env=env, capture_output=True, timeout=15)
                self.assertEqual(check.returncode, 0, check.stderr.decode())
                if expected is not None:
                    self.assertEqual(check.stdout, expected)
            self.assertEqual({str(p.relative_to(repository)): hashlib.sha256(p.read_bytes()).hexdigest() for p in (repository / "objects").rglob("*") if p.is_file()}, original_objects)

    def test_forbidden_overlay_member_refused_before_output(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            for i, path in enumerate(["../../etc/passwd", "/etc/passwd", "etc/shadow"]):
                layer_path = root / f"layer-{i}.tar"
                with tarfile.open(layer_path, "w") as archive:
                    image.add_bytes(archive, path, b"bad")
                with self.assertRaises(ValueError):
                    image.check_layer(layer_path, "0" * 64)


class V4EquivalenceTests(unittest.TestCase):
    """The imported helpers produce exactly what the reviewed v4 files produced."""

    def test_derive_without_new_options_reproduces_the_v4_bytes(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            for (kind, mirror), (base_hex, config, diff_id, layer, manifest, archive) in V4_VECTORS.items():
                with self.subTest(kind=kind, mirror=mirror):
                    base = root / f"{kind}-{mirror}-base.tar"
                    self.assertEqual(synthetic_base(base, kind == "docker"), "sha256:" + base_hex)
                    raw = root / f"{kind}-{mirror}-layer.tar"
                    worker_layer(raw, mirror=mirror)
                    output = root / f"{kind}-{mirror}-image.tar"
                    args = ["--base", base, "--base-manifest", "sha256:" + base_hex, "--layer", raw,
                            "--output", output, "--reference", REFERENCE, "--agentd-sha256", WORKER_PIN]
                    if mirror:
                        args += ["--source-commit", COMMIT]
                    result = run_tool(TOOLS / "worker_image_derive.py", *args)
                    self.assertEqual(result.returncode, 0, result.stderr)
                    printed = json.loads(result.stdout)
                    self.assertEqual(printed, {
                        "reference": REFERENCE, "manifest": "sha256:" + manifest,
                        "base_manifest": "sha256:" + base_hex, "config": "sha256:" + config,
                        "layer": "sha256:" + layer, "diff_id": "sha256:" + diff_id,
                        "agentd_sha256": WORKER_PIN, "source_commit": COMMIT if mirror else None,
                        "output": str(output)})
                    self.assertEqual(hashlib.sha256(output.read_bytes()).hexdigest(), archive)
                    self.assertEqual(output.stat().st_mode & 0o777, 0o600)

    def test_worker_layer_reproduces_the_v4_bytes(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            sdk, repository, commit, agentd, pin = synthetic_sources(root)
            output = root / "out" / "layer.tar"
            output.parent.mkdir()
            result = subprocess.run([sys.executable, "-I", str(TOOLS / "worker_image_layers.py"), "worker",
                                     "--agentd", str(agentd), "--agentd-sha256", pin, "--source", str(repository),
                                     "--source-commit", commit, "--goroot", str(sdk), "--output", str(output)],
                                    env=git_env(), capture_output=True, text=True, timeout=30)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(hashlib.sha256(output.read_bytes()).hexdigest(), V4_WORKER_LAYER)
            receipt = {"file": str(output), "sha256": V4_WORKER_LAYER, "bytes": output.stat().st_size,
                       "agentd_sha256": pin, "source_commit": commit, "source_fsck_rc": 0}
            self.assertEqual(json.loads(result.stdout), receipt)
            self.assertEqual(json.loads(output.with_suffix(".json").read_text()), receipt)
            again = subprocess.run([sys.executable, "-I", str(TOOLS / "worker_image_layers.py"), "worker",
                                    "--agentd", str(agentd), "--agentd-sha256", pin, "--source", str(repository),
                                    "--source-commit", commit, "--goroot", str(sdk), "--output", str(output)],
                                   env=git_env(), capture_output=True, text=True, timeout=30)
            self.assertNotEqual(again.returncode, 0)
            self.assertEqual(hashlib.sha256(output.read_bytes()).hexdigest(), V4_WORKER_LAYER)


class CheckReferenceTests(unittest.TestCase):
    """worker_image_check.py behaves exactly as the procedure's reviewed inline check_image.py."""

    @classmethod
    def setUpClass(cls):
        cls.directory = tempfile.TemporaryDirectory()
        root = cls.root = Path(cls.directory.name)
        cls.base_manifest = synthetic_base(root / "base.tar", layers=12)
        cls.new_worker = b"new synthetic worker"
        cls.new_pin = hashlib.sha256(cls.new_worker).hexdigest()
        worker_layer(root / "old.tar")
        worker_layer(root / "new.tar", worker=cls.new_worker)
        worker_layer(root / "new-mode.tar", worker=cls.new_worker, agentd_mode=0o750)
        worker_layer(root / "new-extra.tar", worker=cls.new_worker, extra=[(MIRROR + "objects/pack/pack-" + "2" * 40 + ".idx", b"x")])
        cls.control = image.derive(root / "base.tar", cls.base_manifest, root / "old.tar", root / "control.tar",
                                   "localhost/codex-worker:control", WORKER_PIN, COMMIT)
        cls.new = image.derive(root / "base.tar", cls.base_manifest, root / "new.tar", root / "image.tar",
                               "localhost/codex-worker:candidate", cls.new_pin, COMMIT)
        other = image.derive(root / "other-base.tar", synthetic_base(root / "other-base.tar", docker=False, layers=12),
                             root / "new.tar", root / "other-image.tar", "localhost/codex-worker:candidate",
                             cls.new_pin, COMMIT)
        cls.other_manifest = other["manifest"]
        with tarfile.open(root / "image.tar") as archive:
            index = json.load(archive.extractfile("index.json"))
        entry = index["manifests"][0]
        digest_entry = json.loads(json.dumps(entry))
        digest_entry["annotations"]["io.containerd.image.name"] = "localhost/codex-worker@" + cls.new["manifest"]
        pinned = dict(index, manifests=[entry, digest_entry])
        rewrite(root / "image.tar", root / "pinned.tar", index=pinned)
        layer_blob = "blobs/sha256/" + cls.new["layer"][7:]
        rewrite(root / "image.tar", root / "missing-blob.tar", drop={layer_blob})
        rewrite(root / "pinned.tar", root / "pinned-missing-blob.tar", drop={layer_blob})
        rewrite(root / "image.tar", root / "corrupt-blob.tar", replace={layer_blob: b"not the layer"})

    @classmethod
    def tearDownClass(cls):
        cls.directory.cleanup()

    def cases(self):
        r, new = self.root, self.new
        tag = "localhost/codex-worker:candidate"
        return [
            ("layers agentd only", ("layers", r / "old.tar", r / "new.tar"), True),
            ("layers identical", ("layers", r / "old.tar", r / "old.tar"), False),
            ("layers other member", ("layers", r / "old.tar", r / "new-extra.tar"), False),
            ("layers agentd mode", ("layers", r / "old.tar", r / "new-mode.tar"), False),
            ("layers missing file", ("layers", r / "old.tar", r / "absent.tar"), False),
            ("image", ("image", r / "control.tar", r / "image.tar", r / "new.tar", self.new_pin), True),
            ("image control manifest", ("image", r / "control.tar", r / "image.tar", r / "new.tar", self.new_pin,
                                        self.control["manifest"]), True),
            ("image wrong control manifest", ("image", r / "control.tar", r / "image.tar", r / "new.tar",
                                              self.new_pin, new["manifest"]), False),
            ("image wrong agentd", ("image", r / "control.tar", r / "image.tar", r / "new.tar", WORKER_PIN), False),
            ("image wrong raw layer", ("image", r / "control.tar", r / "image.tar", r / "old.tar", self.new_pin), False),
            ("image other base", ("image", r / "control.tar", r / "other-image.tar", r / "new.tar", self.new_pin), False),
            ("image missing blob", ("image", r / "control.tar", r / "missing-blob.tar", r / "new.tar", self.new_pin), False),
            ("image corrupt blob", ("image", r / "control.tar", r / "corrupt-blob.tar", r / "new.tar", self.new_pin), False),
            ("image pinned as derived", ("image", r / "control.tar", r / "pinned.tar", r / "new.tar", self.new_pin), False),
            ("pinned", ("pinned", r / "pinned.tar", new["manifest"], tag), True),
            ("pinned with derived", ("pinned", r / "pinned.tar", new["manifest"], tag, r / "image.tar"), True),
            ("pinned other derived", ("pinned", r / "pinned.tar", new["manifest"], tag, r / "control.tar"), False),
            ("pinned tag only", ("pinned", r / "image.tar", new["manifest"], tag), False),
            ("pinned wrong tag", ("pinned", r / "pinned.tar", new["manifest"], "localhost/codex-worker:other"), False),
            ("pinned missing blob", ("pinned", r / "pinned-missing-blob.tar", new["manifest"], tag), False),
        ]

    def test_reference_is_the_reviewed_inline_script(self):
        self.assertEqual(hashlib.sha256(CHECK_REFERENCE.read_bytes()).hexdigest(), CHECK_REFERENCE_SHA256)

    def test_every_documented_case_matches_the_reference(self):
        for name, args, passes in self.cases():
            with self.subTest(case=name):
                reference = run_tool(CHECK_REFERENCE, *args)
                committed = run_tool(TOOLS / "worker_image_check.py", *args)
                self.assertEqual(reference.returncode == 0, passes, reference.stdout + reference.stderr)
                self.assertEqual(committed.returncode, reference.returncode, committed.stderr)
                self.assertEqual(committed.stdout, reference.stdout)
                if "Traceback" not in reference.stderr:
                    self.assertEqual(committed.stderr, reference.stderr)
                else:
                    self.assertIn("Traceback", committed.stderr)
