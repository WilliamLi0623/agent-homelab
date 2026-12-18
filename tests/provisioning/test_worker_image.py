"""Offline tests of the worker-image helpers. Every archive and layer here is synthetic."""
import gzip
import hashlib
import importlib.util
import io
import json
import os
from pathlib import Path
import shutil
import stat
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


def gz(data, level=9):
    """gzip with a header that no Python version changes (no name, mtime 0, OS 255).

    gzip.compress(mtime=0) writes zlib's own header on Python 3.11/3.12 (OS byte
    3) and rewrites it to 255 from 3.13; GzipFile writes the same header on all
    of them. The deflate stream itself still depends on the zlib build.
    """
    buffer = io.BytesIO()
    with gzip.GzipFile(filename="", mode="wb", compresslevel=level, fileobj=buffer, mtime=0) as out:
        out.write(data)
    return buffer.getvalue()


def synthetic_base(path, docker=True, layers=2):
    """A linux/amd64 base archive in OCI layout (two layers, or more); returns its manifest digest.

    The procedure's check expects the real base's twelve layers; layers=12 adds
    ten small layers after the first two.
    """
    raw = [tar_bytes([("etc", None), ("etc/base-marker", b"retained base\n")]),
           tar_bytes([("usr", None), ("usr/bin", None), ("usr/bin/tool", b"#!/bin/sh\n")])]
    raw += [tar_bytes([("opt", None), ("opt/layer-%02d" % n, b"layer %d\n" % n)]) for n in range(3, layers + 1)]
    blobs = [gz(layer) for layer in raw]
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
    with tarfile.open(path, "w", format=tarfile.PAX_FORMAT) as archive:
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
    return subprocess.run([sys.executable, "-I", "-B", str(script), *map(str, args)],
                          capture_output=True, text=True, timeout=timeout)


# Results of the reviewed v4 derive_image.py (sha256 cf9a17d1…) on the synthetic
# inputs above, recorded by running that original file and this module on the
# same inputs (byte-equal), Python 3.14.4 with zlib 1.3.1. A change of a pinned
# value is a change of the derive step's behaviour, not a test update.
# "pinned": uncompressed content only (config digest, diff_id); no Python or zlib
# version changes them. "recorded": digests of gzip output, which depend on the
# zlib build's deflate bytes; the test checks them against values it computes
# itself with v4's gzip settings, and compares them with the recorded values
# (which proves byte equality with v4's own output) only where this
# interpreter's zlib gives the same deflate bytes as the recording run.
V4_VECTORS = {
    ("docker", False): {
        "pinned": ("ef19a1790471f461bc5a986757a8f1fb72d47243f27c0ebf52711f6bc48d9b0c",
                   "bd67768cdcd6f3974cef379522439ed49542e25195cdd4290cedc8d641850eca"),
        "recorded": ("ecba645ca1d86f5ffd2c6bbb8596d1303b5f233e1e17f862b62ce2aad8bc3595",
                     "4930d2e2ce136536cc3e0978f22e835af0278fb913158ebeeaadb2ccfb1899b1",
                     "176bfa1a836739b8c75966948219356d623d7af7383670477796b501bcc14abb",
                     "28c826d895937fc18e7e11855338c49065b17d3fa54576d174c142c295a1851d")},
    ("docker", True): {
        "pinned": ("225662f5f2f6cbd662980a21c5746a8628c30fce69c25714ba379a34933c5f92",
                   "2dec62c63b32bdacdf8c7d1b20c75a4eced525b94d63f63ede09f115d555eb75"),
        "recorded": ("ecba645ca1d86f5ffd2c6bbb8596d1303b5f233e1e17f862b62ce2aad8bc3595",
                     "cd1702160ca2da8b30c918d116b4854fc210961ba6dd5ab2b5a4632f92815754",
                     "dd4b5f53fb9b5b857fcdda8d1338c88facc21a99638feecb3fe677c807804a22",
                     "8b020ac9ac03191fa46c9b8fb1e1fcead456275643a0091764da0b496a832d49")},
    ("oci", False): {
        "pinned": ("ef19a1790471f461bc5a986757a8f1fb72d47243f27c0ebf52711f6bc48d9b0c",
                   "bd67768cdcd6f3974cef379522439ed49542e25195cdd4290cedc8d641850eca"),
        "recorded": ("76e7a3927cf978ced5605d16590366f8ee7606770cf4e1464bbf9dd5aee009ab",
                     "4930d2e2ce136536cc3e0978f22e835af0278fb913158ebeeaadb2ccfb1899b1",
                     "c8a83ef00d0fde1ddf4e4331885bbaebb7cb259b596514288ea447da0a844ef5",
                     "9eb7137ffb26f4bf547fda35b6d83e318d95e68a8a2d8cb42983e777c002560a")},
    ("oci", True): {
        "pinned": ("225662f5f2f6cbd662980a21c5746a8628c30fce69c25714ba379a34933c5f92",
                   "2dec62c63b32bdacdf8c7d1b20c75a4eced525b94d63f63ede09f115d555eb75"),
        "recorded": ("76e7a3927cf978ced5605d16590366f8ee7606770cf4e1464bbf9dd5aee009ab",
                     "cd1702160ca2da8b30c918d116b4854fc210961ba6dd5ab2b5a4632f92815754",
                     "203ff2b5c3908993d061b59604d46399315f3d570dc87c3586cd97664e87bdf1",
                     "096d4e35c398d148700ea12eef6c1bd596777757eea90f7973e8426799f1ea4b")},
}
# The v4 make_worker_layer.py output for synthetic_sources(), recorded the same
# way. Its loose objects are zlib streams made by the test, so the value holds
# where they hash to RECORDED_OBJECTS (the recording run's bytes).
V4_WORKER_LAYER = "d791d57b0c4b2492c574df14a010b28e98ab40402339a036b00cd8fb6a948f29"
RECORDED_OBJECTS = "19ee1a754bf84f373971c20f8409f7c16ef88d19d842bd86f8e9b4eef6b7402a"


def v4_gzip(data):
    """The v4 derive step's gzip settings (no name, mtime 0, level 6)."""
    return gz(data, 6)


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


def argparse_namespace(**values):
    import argparse
    return argparse.Namespace(**values)


class environment:
    """Temporarily replace os.environ (the layer tool runs git)."""

    def __init__(self, values):
        self.values = values

    def __enter__(self):
        self.saved = dict(os.environ)
        os.environ.clear()
        os.environ.update(self.values)

    def __exit__(self, *exc):
        os.environ.clear()
        os.environ.update(self.saved)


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
            result = subprocess.run([sys.executable, "-I", "-B", str(TOOLS / "worker_image_layers.py"), "worker",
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
            for (kind, mirror), vector in V4_VECTORS.items():
                config, diff_id = vector["pinned"]
                with self.subTest(kind=kind, mirror=mirror):
                    base = root / f"{kind}-{mirror}-base.tar"
                    base_manifest = synthetic_base(base, kind == "docker")
                    raw = root / f"{kind}-{mirror}-layer.tar"
                    worker_layer(raw, mirror=mirror)
                    output = root / f"{kind}-{mirror}-image.tar"
                    args = ["--base", base, "--base-manifest", base_manifest, "--layer", raw,
                            "--output", output, "--reference", REFERENCE, "--agentd-sha256", WORKER_PIN]
                    if mirror:
                        args += ["--source-commit", COMMIT]
                    result = run_tool(TOOLS / "worker_image_derive.py", *args)
                    self.assertEqual(result.returncode, 0, result.stderr)
                    printed = json.loads(result.stdout)
                    packed = v4_gzip(raw.read_bytes())
                    with tarfile.open(base) as archive:
                        expected = json.loads(image.read_blob(archive, base_manifest))
                    with tarfile.open(output) as archive:
                        config_bytes = image.read_blob(archive, printed["config"])
                        self.assertEqual(image.read_blob(archive, printed["layer"], 1 << 30), packed)
                    expected["config"] = {"mediaType": expected["config"]["mediaType"],
                                          "digest": printed["config"], "size": len(config_bytes)}
                    expected["layers"].append({"mediaType": expected["layers"][0]["mediaType"],
                                               "digest": image.digest(packed), "size": len(packed)})
                    self.assertEqual(printed, {
                        "reference": REFERENCE, "manifest": image.digest(image.encoded(expected)),
                        "base_manifest": base_manifest, "config": "sha256:" + config,
                        "layer": image.digest(packed), "diff_id": "sha256:" + diff_id,
                        "agentd_sha256": WORKER_PIN, "source_commit": COMMIT if mirror else None,
                        "output": str(output)})
                    self.assertEqual(output.stat().st_mode & 0o777, 0o600)
                    base_hex, layer, manifest, archive_hex = vector["recorded"]
                    if (base_manifest, printed["layer"]) == ("sha256:" + base_hex, "sha256:" + layer):
                        self.assertEqual(printed["manifest"], "sha256:" + manifest)
                        self.assertEqual(hashlib.sha256(output.read_bytes()).hexdigest(), archive_hex)

    def test_worker_layer_reproduces_the_v4_bytes(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            sdk, repository, commit, agentd, pin = synthetic_sources(root)
            output = root / "out" / "layer.tar"
            output.parent.mkdir()
            result = subprocess.run([sys.executable, "-I", "-B", str(TOOLS / "worker_image_layers.py"), "worker",
                                     "--agentd", str(agentd), "--agentd-sha256", pin, "--source", str(repository),
                                     "--source-commit", commit, "--goroot", str(sdk), "--output", str(output)],
                                    env=git_env(), capture_output=True, text=True, timeout=30)
            self.assertEqual(result.returncode, 0, result.stderr)
            digest = hashlib.sha256(output.read_bytes()).hexdigest()
            objects = hashlib.sha256(b"".join(p.read_bytes() for p in sorted((repository / "objects").rglob("*"))
                                              if p.is_file())).hexdigest()
            if objects == RECORDED_OBJECTS:
                self.assertEqual(digest, V4_WORKER_LAYER)
            receipt = {"file": str(output), "sha256": digest, "bytes": output.stat().st_size,
                       "agentd_sha256": pin, "source_commit": commit, "source_fsck_rc": 0}
            self.assertEqual(json.loads(result.stdout), receipt)
            self.assertEqual(json.loads(output.with_suffix(".json").read_text()), receipt)
            again = subprocess.run([sys.executable, "-I", "-B", str(TOOLS / "worker_image_layers.py"), "worker",
                                    "--agentd", str(agentd), "--agentd-sha256", pin, "--source", str(repository),
                                    "--source-commit", commit, "--goroot", str(sdk), "--output", str(output)],
                                   env=git_env(), capture_output=True, text=True, timeout=30)
            self.assertNotEqual(again.returncode, 0)
            self.assertEqual(hashlib.sha256(output.read_bytes()).hexdigest(), digest)
            second = root / "out2" / "layer.tar"
            second.parent.mkdir()
            rerun = subprocess.run([sys.executable, "-I", "-B", str(TOOLS / "worker_image_layers.py"), "worker",
                                    "--agentd", str(agentd), "--agentd-sha256", pin, "--source", str(repository),
                                    "--source-commit", commit, "--goroot", str(sdk), "--output", str(second)],
                                   env=git_env(), capture_output=True, text=True, timeout=30)
            self.assertEqual(rerun.returncode, 0, rerun.stderr)
            self.assertEqual(second.read_bytes(), output.read_bytes())


    def test_failed_worker_layer_leaves_no_output_and_is_never_overwritten(self):
        """F-partial-output: a failed run must not leave a file under the output name
        (the deployment treats an existing output as finished); the tool writes a
        pending file, links it to the output only after its checks, and refuses
        a leftover pending file instead of overwriting or deleting it."""
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            sdk, repository, commit, agentd, pin = synthetic_sources(root)
            output = root / "out" / "layer.tar"
            output.parent.mkdir()
            original = layers_module.derive_image.check_layer

            def failing_check(*args, **kwargs):
                raise ValueError("planted failure after the layer was written")

            arguments = argparse_namespace(agentd=str(agentd), agentd_sha256=pin, source=str(repository),
                                           source_commit=commit, goroot=str(sdk), output=str(output))
            layers_module.derive_image.check_layer = failing_check
            try:
                with self.assertRaises(ValueError):
                    with environment(git_env()):
                        layers_module.make_worker_layer(arguments)
            finally:
                layers_module.derive_image.check_layer = original
            self.assertFalse(output.exists(), "a failed run left a file under the output name")
            self.assertFalse(output.with_suffix(".json").exists())
            pending = output.with_name(output.name + ".pending")
            self.assertTrue(pending.exists())
            before = pending.read_bytes()
            with self.assertRaises(ValueError):
                with environment(git_env()):
                    layers_module.make_worker_layer(arguments)
            self.assertEqual(pending.read_bytes(), before, "a leftover pending file was overwritten")
            self.assertFalse(output.exists())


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


layers_module = load("worker_image_layers")
check_module = TOOLS / "worker_image_check.py"
rootfs_module = load("worker_image_rootfs")
GIT_VERSION = "2.56.1"
GIT_BINARY = b"\x7fELF synthetic git binary"


def git_tree(root, extra=None):
    """A synthetic Git install tree shaped like the real one (dashed links, opaque directories)."""
    tree = root
    files = {
        "usr/bin/git": (GIT_BINARY, 0o755),
        "usr/bin/git-shell": (b"\x7fELF synthetic git-shell", 0o755),
        "usr/bin/git-cvsserver": (b"#!/bin/sh\necho no perl\n", 0o755),
        "usr/bin/scalar": (b"\x7fELF synthetic scalar", 0o755),
        "usr/lib/git-core/git": (GIT_BINARY, 0o755),
        "usr/lib/git-core/git-sh-setup": (b"# shell library\n", 0o644),
        "usr/lib/git-core/mergetools/vimdiff": (b"# merge tool\n", 0o644),
        "usr/share/git-core/templates/description": (b"Unnamed repository\n", 0o644),
        "usr/share/git-core/templates/hooks/pre-commit.sample": (b"#!/bin/sh\n", 0o755),
        "usr/share/bash-completion/completions/git": (b"# completion\n", 0o644),
    }
    files.update(extra or {})
    for name, (body, mode) in files.items():
        path = tree / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_bytes(body)
        path.chmod(mode)
    for name in ("git-receive-pack", "git-upload-archive", "git-upload-pack"):
        os.symlink("git", tree / "usr/bin" / name)
    return tree


def raw_layer(entries, form=tarfile.PAX_FORMAT):
    """entries: dicts with name, and type (file, dir, symlink, link, chr, fifo), body, mode, linkname, pax."""
    buffer = io.BytesIO()
    with tarfile.open(fileobj=buffer, mode="w", format=form) as archive:
        for entry in entries:
            member = tarfile.TarInfo(entry["name"])
            member.pax_headers = dict(entry.get("pax", {}))
            member.mode = entry.get("mode", 0o644)
            member.uid, member.gid = entry.get("uid", 0), entry.get("gid", 0)
            kind = entry.get("type", "file")
            body = entry.get("body", b"")
            if kind == "file":
                member.size = len(body)
                archive.addfile(member, io.BytesIO(body))
                continue
            member.type = {"dir": tarfile.DIRTYPE, "symlink": tarfile.SYMTYPE, "link": tarfile.LNKTYPE,
                           "chr": tarfile.CHRTYPE, "blk": tarfile.BLKTYPE, "fifo": tarfile.FIFOTYPE,
                           "sparse": tarfile.GNUTYPE_SPARSE}[kind]
            if kind == "dir":
                member.mode = entry.get("mode", 0o755)
            member.linkname = entry.get("linkname", "")
            archive.addfile(member)
    return buffer.getvalue()


def F(name, body=b"x", mode=0o644):
    return {"name": name, "body": body, "mode": mode}


def D(name, mode=0o755):
    return {"name": name, "type": "dir", "mode": mode}


def L(name, target):
    return {"name": name, "type": "symlink", "linkname": target, "mode": 0o777}


def H(name, target):
    return {"name": name, "type": "link", "linkname": target}


def image_archive(path, layers, compress=True, diff_ids=None, media_type=None, omit=(), corrupt=(), truncate=()):
    """An OCI layout archive with the given raw layers; returns the manifest digest."""
    blobs, descriptors = [], []
    for n, raw in enumerate(layers):
        blob = gz(raw) if compress else raw
        if n in truncate:
            blob = blob[:len(blob) // 2]
        blobs.append(blob)
        descriptors.append({"mediaType": media_type or ("application/vnd.docker.image.rootfs.diff.tar.gzip" if compress
                                                        else "application/vnd.docker.image.rootfs.diff.tar"),
                            "digest": image.digest(blob), "size": len(blob)})
    config = image.encoded({"architecture": "amd64", "os": "linux", "config": {},
                            "rootfs": {"type": "layers",
                                       "diff_ids": diff_ids or [image.digest(raw) for raw in layers]}})
    manifest = image.encoded({"schemaVersion": 2, "mediaType": "application/vnd.docker.distribution.manifest.v2+json",
                              "config": {"mediaType": "application/vnd.docker.container.image.v1+json",
                                         "digest": image.digest(config), "size": len(config)},
                              "layers": descriptors})
    with tarfile.open(path, "w") as archive:
        image.add_bytes(archive, "index.json", image.encoded({"schemaVersion": 2, "manifests": [
            {"mediaType": "application/vnd.docker.distribution.manifest.v2+json",
             "digest": image.digest(manifest), "size": len(manifest)}]}))
        for n, blob in enumerate([config, manifest] + blobs):
            if n - 2 in omit:
                continue
            body = blob[:-1] + bytes([blob[-1] ^ 1]) if n - 2 in corrupt else blob
            image.add_bytes(archive, "blobs/sha256/" + image.digest(blob)[7:], body)
    return image.digest(manifest)


def tree_listing(root):
    """type, mode, size, content hash or link target of every entry below root, sorted."""
    listing = []
    for directory, names, files in os.walk(root):
        for name in sorted(names + files):
            path = os.path.join(directory, name)
            info = os.lstat(path)
            relative = os.path.relpath(path, root)
            if stat.S_ISLNK(info.st_mode):
                listing.append((relative, "l", os.readlink(path)))
            elif stat.S_ISDIR(info.st_mode):
                listing.append((relative, "d", oct(stat.S_IMODE(info.st_mode))))
            else:
                listing.append((relative, "f", oct(stat.S_IMODE(info.st_mode)),
                                hashlib.sha256(Path(path).read_bytes()).hexdigest()))
    return sorted(listing)


class GitLayerTests(unittest.TestCase):
    def make(self, root, tree=None, name="git-layer.tar", version=GIT_VERSION):
        tree = tree or git_tree(root / "tree")
        return layers_module.make_git_layer(tree, version, root / name), root / name

    def test_layer_is_normalised_sorted_with_markers_after_their_directories(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            receipt, layer = self.make(root)
            with tarfile.open(layer) as archive:
                members = archive.getmembers()
                names = [m.name for m in members]
                self.assertEqual(names[names.index("usr/lib/git-core") + 1], "usr/lib/git-core/.wh..wh..opq")
                self.assertEqual(names[names.index("usr/share/git-core/templates") + 1],
                                 "usr/share/git-core/templates/.wh..wh..opq")
                for member in members:
                    self.assertEqual((member.uid, member.gid, member.uname, member.gname, member.mtime), (0, 0, "", "", 0))
                    self.assertIn(member.mode, (0o755, 0o644))
                    self.assertTrue(member.isfile() or member.isdir(), member.name)
                for dashed in ("git-receive-pack", "git-upload-archive", "git-upload-pack"):
                    member = archive.getmember("usr/bin/" + dashed)
                    self.assertTrue(member.isfile())
                    self.assertEqual((archive.extractfile(member).read(), member.mode), (GIT_BINARY, 0o755))
                self.assertEqual(archive.getmember("usr/share/git-core/templates/description").mode, 0o644)
                self.assertEqual(archive.getmember("usr/share/git-core/templates/.wh..wh..opq").size, 0)
            self.assertEqual(receipt["sha256"], hashlib.sha256(layer.read_bytes()).hexdigest())
            self.assertEqual((receipt["git_version"], receipt["tree_files"], receipt["tree_symlinks"]), (GIT_VERSION, 10, 3))
            self.assertEqual(receipt["note"], "dpkg status still lists the base Git")
            self.assertEqual(json.loads(layer.with_suffix(".json").read_text()), receipt)
            image.check_git_layer(layer, receipt["sha256"])

    def test_two_runs_from_two_trees_are_byte_equal(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            first, a = self.make(root, git_tree(root / "a"), "a.tar")
            second, b = self.make(root, git_tree(root / "b"), "b.tar")
            self.assertEqual(a.read_bytes(), b.read_bytes())
            self.assertEqual(first["tree_manifest_sha256"], second["tree_manifest_sha256"])
            result = run_tool(TOOLS / "worker_image_layers.py", "git-manifest", "--tree", root / "a")
            self.assertEqual(json.loads(result.stdout)["tree_manifest_sha256"], first["tree_manifest_sha256"])

    def test_refuses_existing_outputs_and_unexpected_trees(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            self.make(root)
            with self.assertRaises(ValueError):
                self.make(root, git_tree(root / "again"))
            (root / "only-receipt.json").write_text("{}")
            with self.assertRaises(ValueError):
                self.make(root, git_tree(root / "receipt"), "only-receipt.tar")
            cases = {
                "other-link": lambda t: os.symlink("git", t / "usr/bin/git-other"),
                "dashed-elsewhere": lambda t: (os.unlink(t / "usr/bin/git-upload-pack"),
                                               os.symlink("../lib/git-core/git", t / "usr/bin/git-upload-pack")),
                "fifo": lambda t: os.mkfifo(t / "usr/lib/git-core/pipe"),
                "no-templates": lambda t: shutil.rmtree(t / "usr/share/git-core/templates"),
                "whiteout-name": lambda t: (t / "usr/lib/git-core/.wh.git-remote-http").write_bytes(b""),
                "out-of-scope": lambda t: (t / "usr/bin/ls").write_bytes(b"ls"),
            }
            for case, change in cases.items():
                with self.subTest(case=case):
                    tree = git_tree(root / ("tree-" + case))
                    change(tree)
                    with self.assertRaises(ValueError):
                        self.make(root, tree, case + ".tar")
                    self.assertFalse((root / (case + ".tar")).exists())
            with self.assertRaises(ValueError):
                self.make(root, git_tree(root / "version"), "version.tar", version="2.56.1; rm")
            with self.assertRaises(ValueError):
                self.make(root, git_tree(root / "json"), "layer-as.json")
            self.assertFalse((root / "layer-as.json").exists() or (root / "layer-as.json.pending").exists())

    def check_variant(self, root, name, change, expected_ok=False):
        """Rewrite a valid Git layer member by member through change(member, data) -> [(member, data)]."""
        _, layer = self.make(root, git_tree(root / ("t-" + name)), name + "-base.tar")
        target = root / (name + ".tar")
        with tarfile.open(layer) as old, tarfile.open(target, "w", format=tarfile.PAX_FORMAT) as new:
            for member in old:
                data = old.extractfile(member).read() if member.isfile() else None
                for out, body in change(member, data):
                    if body is None:
                        new.addfile(out)
                    else:
                        out.size = len(body)
                        new.addfile(out, io.BytesIO(body))
        pin = hashlib.sha256(target.read_bytes()).hexdigest()
        if expected_ok:
            image.check_git_layer(target, pin)
        else:
            with self.assertRaises(ValueError):
                image.check_git_layer(target, pin)

    def test_check_git_layer_refusals(self):
        def symlink(member, data):
            if member.name == "usr/bin/git-receive-pack":
                member.type, member.linkname = tarfile.SYMTYPE, "git"
                return [(member, None)]
            return [(member, data)]

        def add_after(name, extra):
            def change(member, data):
                return [(member, data)] + ([extra()] if member.name == name else [])
            return change

        def field(name, **values):
            def change(member, data):
                if member.name == name:
                    for key, value in values.items():
                        setattr(member, key, value)
                return [(member, data)]
            return change

        def drop(name):
            return lambda member, data: [] if member.name == name else [(member, data)]

        def body(name, value):
            return lambda member, data: [(member, value if member.name == name else data)]

        def file_member(name, content=b"", mode=0o644):
            member = tarfile.TarInfo(name)
            member.mode = mode
            return member, content

        def marker_first(member, data):
            if member.name == "usr/lib/git-core":
                return [file_member("usr/lib/git-core/.wh..wh..opq"), (member, data)]
            if member.name == "usr/lib/git-core/.wh..wh..opq":
                return []
            return [(member, data)]

        cases = {
            "unchanged": (lambda m, d: [(m, d)], True),
            "symlink": (symlink, False),
            "out-of-scope": (add_after("usr/bin/git", lambda: file_member("usr/bin/ls", b"ls", 0o755)), False),
            "etc": (add_after("usr/bin/git", lambda: file_member("etc/gitconfig", b"[core]\n")), False),
            "setuid": (field("usr/bin/git-shell", mode=0o4755), False),
            "setgid-dir": (field("usr/lib/git-core", mode=0o2755), False),
            "owner": (field("usr/bin/scalar", uid=1000), False),
            "missing-marker": (drop("usr/share/git-core/templates/.wh..wh..opq"), False),
            "non-empty-marker": (body("usr/lib/git-core/.wh..wh..opq", b"x"), False),
            "marker-as-directory": (field("usr/lib/git-core/.wh..wh..opq", type=tarfile.DIRTYPE, size=0), False),
            "other-whiteout": (add_after("usr/lib/git-core/git", lambda: file_member("usr/lib/git-core/.wh.git-remote-http")), False),
            "whiteout-in-bin": (add_after("usr/bin/git", lambda: file_member("usr/bin/.wh.git-lfs")), False),
            "upload-pack-differs": (body("usr/bin/git-upload-pack", b"other"), False),
            "upload-pack-missing": (drop("usr/bin/git-upload-pack"), False),
            "duplicate": (add_after("usr/bin/git", lambda: file_member("usr/bin/git", GIT_BINARY, 0o755)), False),
            "dotdot": (add_after("usr/bin/git", lambda: file_member("usr/lib/git-core/../../../etc/passwd")), False),
            "absolute": (add_after("usr/bin/git", lambda: file_member("/usr/lib/git-core/git-extra")), False),
            "marker-before-directory": (marker_first, False),
            "directory-as-file": (field("usr/share/git-core", type=tarfile.REGTYPE), False),
            "device": (field("usr/lib/git-core/git-sh-setup", type=tarfile.CHRTYPE, size=0), False),
            "contiguous file": (field("usr/lib/git-core/git-sh-setup", type=tarfile.CONTTYPE), False),
        }
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            for name, (change, ok) in cases.items():
                with self.subTest(case=name):
                    self.check_variant(root, name, change, ok)
            _, layer = self.make(root, git_tree(root / "pin"), "pin.tar")
            with self.assertRaises(ValueError):
                image.check_git_layer(layer, "0" * 64)
            with self.assertRaises(ValueError):
                image.check_git_layer(layer, "not-a-pin")


class DeriveGitTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.directory = tempfile.TemporaryDirectory()
        root = cls.root = Path(cls.directory.name)
        cls.base_manifest = synthetic_base(root / "base.tar", layers=12)
        worker_layer(root / "worker.tar")
        cls.git = layers_module.make_git_layer(git_tree(root / "tree"), GIT_VERSION, root / "git-layer.tar")
        cls.control = image.derive(root / "base.tar", cls.base_manifest, root / "worker.tar", root / "control.tar",
                                   "localhost/codex-worker:control", WORKER_PIN, COMMIT)

    @classmethod
    def tearDownClass(cls):
        cls.directory.cleanup()

    def derive(self, name, **git):
        return image.derive(self.root / "base.tar", self.base_manifest, self.root / "worker.tar", self.root / name,
                            "localhost/codex-worker:candidate", WORKER_PIN, COMMIT, **git)

    def git_args(self):
        return {"git_layer": self.root / "git-layer.tar", "git_layer_sha256": self.git["sha256"], "git_version": GIT_VERSION}

    def test_git_layer_is_inserted_before_the_worker_layer(self):
        first = self.derive("first.tar", **self.git_args())
        second = self.derive("second.tar", **self.git_args())
        self.assertEqual((self.root / "first.tar").read_bytes(), (self.root / "second.tar").read_bytes())
        self.assertEqual(first["git_diff_id"], "sha256:" + self.git["sha256"])
        self.assertEqual(set(first) - set(self.control), {"git_layer", "git_diff_id"})
        with tarfile.open(self.root / "first.tar") as archive:
            manifest = json.loads(image.read_blob(archive, first["manifest"]))
            config = json.loads(image.read_blob(archive, manifest["config"]["digest"]))
            with tarfile.open(self.root / "control.tar") as control:
                control_manifest = json.loads(image.read_blob(control, self.control["manifest"]))
            self.assertEqual(len(manifest["layers"]), 14)
            self.assertEqual(manifest["layers"][:12], control_manifest["layers"][:12])
            self.assertEqual([d["digest"] for d in manifest["layers"][12:]], [first["git_layer"], first["layer"]])
            self.assertEqual(config["rootfs"]["diff_ids"][12:], [first["git_diff_id"], first["diff_id"]])
            self.assertEqual([h["created_by"] for h in config["history"][-2:]],
                             ["install pinned Git " + GIT_VERSION, "install reviewed Controller worker artifacts"])
            self.assertEqual(gzip.decompress(image.read_blob(archive, first["git_layer"], 1 << 30)),
                             (self.root / "git-layer.tar").read_bytes())
        self.assertEqual(first["diff_id"], self.control["diff_id"])

    def test_without_the_options_the_output_is_v4(self):
        plain = self.derive("plain.tar")
        self.assertEqual(plain["manifest"], self.control["manifest"])
        self.assertNotIn("git_layer", plain)

    def test_git_options_are_all_or_none_and_checked(self):
        args = self.git_args()
        for missing in args:
            with self.subTest(missing=missing), self.assertRaises(ValueError):
                self.derive("partial.tar", **{k: v for k, v in args.items() if k != missing})
        for key, value in (("git_layer_sha256", "0" * 64), ("git_version", "latest"),
                           ("git_layer", self.root / "worker.tar")):
            with self.subTest(wrong=key), self.assertRaises(ValueError):
                self.derive("wrong.tar", **dict(args, **{key: value}))
        self.assertFalse((self.root / "partial.tar").exists() or (self.root / "wrong.tar").exists())

    def test_cli_refuses_partial_git_options(self):
        common = ["--base", self.root / "base.tar", "--base-manifest", self.base_manifest,
                  "--layer", self.root / "worker.tar", "--output", self.root / "cli.tar",
                  "--reference", "localhost/codex-worker:candidate", "--agentd-sha256", WORKER_PIN,
                  "--source-commit", COMMIT]
        git = {"--git-layer": self.root / "git-layer.tar", "--git-layer-sha256": self.git["sha256"],
               "--git-version": GIT_VERSION}
        for missing in git:
            with self.subTest(missing=missing):
                extra = [x for k, v in git.items() if k != missing for x in (k, v)]
                result = run_tool(TOOLS / "worker_image_derive.py", *common, *extra)
                self.assertEqual(result.returncode, 2, result.stderr)
                self.assertFalse((self.root / "cli.tar").exists())
        result = run_tool(TOOLS / "worker_image_derive.py", *common, *[x for kv in git.items() for x in kv])
        self.assertEqual(result.returncode, 0, result.stderr)
        printed = json.loads(result.stdout)
        self.assertEqual(printed["git_diff_id"], "sha256:" + self.git["sha256"])
        again = run_tool(TOOLS / "worker_image_derive.py", *common, *[x for kv in git.items() for x in kv])
        self.assertNotEqual(again.returncode, 0)


class CheckImageGitTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.directory = tempfile.TemporaryDirectory()
        root = cls.root = Path(cls.directory.name)
        cls.base_manifest = synthetic_base(root / "base.tar", layers=12)
        worker_layer(root / "old.tar")
        cls.pin = hashlib.sha256(b"next worker").hexdigest()
        worker_layer(root / "new.tar", worker=b"next worker")
        cls.git = layers_module.make_git_layer(git_tree(root / "tree"), GIT_VERSION, root / "git.tar")
        layers_module.make_git_layer(git_tree(root / "tree2", {"usr/lib/git-core/git-extra": (b"extra", 0o755)}),
                                     GIT_VERSION, root / "git2.tar")
        cls.control = image.derive(root / "base.tar", cls.base_manifest, root / "old.tar", root / "control.tar",
                                   "localhost/codex-worker:control", WORKER_PIN, COMMIT)
        cls.new = image.derive(root / "base.tar", cls.base_manifest, root / "new.tar", root / "image.tar",
                               "localhost/codex-worker:candidate", cls.pin, COMMIT, root / "git.tar",
                               cls.git["sha256"], GIT_VERSION)
        image.derive(root / "base.tar", cls.base_manifest, root / "new.tar", root / "image13.tar",
                     "localhost/codex-worker:candidate", cls.pin, COMMIT)
        git_blob = "blobs/sha256/" + cls.new["git_layer"][7:]
        rewrite(root / "image.tar", root / "missing-git-blob.tar", drop={git_blob})
        rewrite(root / "image.tar", root / "corrupt-git-blob.tar", replace={git_blob: b"corrupt"})

        def swap(manifest, config):
            manifest["layers"][12:] = manifest["layers"][12:][::-1]
            config["rootfs"]["diff_ids"][12:] = config["rootfs"]["diff_ids"][12:][::-1]
            config["history"][-2:] = config["history"][-2:][::-1]

        def history(manifest, config):
            config["history"][-2]["created_by"] = "install something else"

        def environment(manifest, config):
            config["config"]["Env"].append("EXTRA=1")
        cls.swapped = cls.edit(root / "image.tar", root / "swapped.tar", swap)
        cls.history = cls.edit(root / "image.tar", root / "history.tar", history)
        cls.environment = cls.edit(root / "image.tar", root / "environment.tar", environment)

    @classmethod
    def edit(cls, source, target, change):
        """The same image with its manifest and config changed by change(manifest, config)."""
        with tarfile.open(source) as archive:
            index = json.load(archive.extractfile("index.json"))
            manifest = json.loads(image.read_blob(archive, index["manifests"][0]["digest"]))
            config = json.loads(image.read_blob(archive, manifest["config"]["digest"]))
        change(manifest, config)
        config_bytes = image.encoded(config)
        manifest["config"] = dict(manifest["config"], digest=image.digest(config_bytes), size=len(config_bytes))
        manifest_bytes = image.encoded(manifest)
        index["manifests"][0] = dict(index["manifests"][0], digest=image.digest(manifest_bytes), size=len(manifest_bytes))
        with tarfile.open(source) as old, tarfile.open(target, "w") as new:
            for member in old:
                new.addfile(member, old.extractfile(member) if member.isfile() else None)
            for blob in (config_bytes, manifest_bytes):
                image.add_bytes(new, "blobs/sha256/" + image.digest(blob)[7:], blob)
        indexed = target.with_name(target.stem + "-index.tar")
        rewrite(target, indexed, index=index)
        return indexed

    @classmethod
    def tearDownClass(cls):
        cls.directory.cleanup()

    def check(self, *args):
        return run_tool(check_module, "image", *args)

    def test_pass_with_and_without_control_manifest(self):
        r = self.root
        for fifth in ("", self.control["manifest"]):
            with self.subTest(fifth=fifth):
                result = self.check(r / "control.tar", r / "image.tar", r / "new.tar", self.pin, fifth, r / "git.tar")
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertIn("layers 14", result.stdout)

    def test_failures(self):
        r = self.root
        cases = {
            "wrong control manifest": (r / "image.tar", r / "new.tar", self.pin, self.new["manifest"], r / "git.tar"),
            "other git layer": (r / "image.tar", r / "new.tar", self.pin, "", r / "git2.tar"),
            "worker as git": (r / "image.tar", r / "new.tar", self.pin, "", r / "new.tar"),
            "13 layers with git argument": (r / "image13.tar", r / "new.tar", self.pin, "", r / "git.tar"),
            "wrong order": (self.swapped, r / "new.tar", self.pin, "", r / "git.tar"),
            "Git history entry": (self.history, r / "new.tar", self.pin, "", r / "git.tar"),
            "config differs": (self.environment, r / "new.tar", self.pin, "", r / "git.tar"),
            "missing git blob": (r / "missing-git-blob.tar", r / "new.tar", self.pin, "", r / "git.tar"),
            "corrupt git blob": (r / "corrupt-git-blob.tar", r / "new.tar", self.pin, "", r / "git.tar"),
            "wrong agentd": (r / "image.tar", r / "new.tar", WORKER_PIN, "", r / "git.tar"),
            "missing git file": (r / "image.tar", r / "new.tar", self.pin, "", r / "absent.tar"),
        }
        for name, args in cases.items():
            with self.subTest(case=name):
                result = self.check(r / "control.tar", *args)
                self.assertNotEqual(result.returncode, 0, result.stdout)
                self.assertNotIn("image ok", result.stdout)
        result = self.check(r / "control.tar", r / "image.tar", r / "new.tar", self.pin)
        self.assertNotEqual(result.returncode, 0, "a 14-layer image needs the sixth argument")

    def test_pinned_mode_accepts_the_14_layer_image(self):
        r = self.root
        with tarfile.open(r / "image.tar") as archive:
            index = json.load(archive.extractfile("index.json"))
        entry = index["manifests"][0]
        alias = json.loads(json.dumps(entry))
        alias["annotations"]["io.containerd.image.name"] = "localhost/codex-worker@" + self.new["manifest"]
        rewrite(r / "image.tar", r / "pinned14.tar", index=dict(index, manifests=[entry, alias]))
        result = run_tool(check_module, "pinned", r / "pinned14.tar", self.new["manifest"],
                          "localhost/codex-worker:candidate", r / "image.tar")
        self.assertEqual(result.returncode, 0, result.stderr)
        result = run_tool(check_module, "pinned", r / "pinned14.tar", self.new["manifest"],
                          "localhost/codex-worker:candidate", r / "image13.tar")
        self.assertNotEqual(result.returncode, 0)


def snapshot(root, skip):
    """Every entry below root (no link followed), except the paths in skip."""
    state = {}
    for directory, names, files in os.walk(root):
        names[:] = [n for n in names if os.path.join(directory, n) not in skip]
        for name in names + files:
            path = os.path.join(directory, name)
            if path in skip:
                continue
            info = os.lstat(path)
            if stat.S_ISREG(info.st_mode):
                content = hashlib.sha256(Path(path).read_bytes()).hexdigest()
            elif stat.S_ISLNK(info.st_mode):
                content = os.readlink(path)
            else:
                content = None
            state[path] = (stat.S_IFMT(info.st_mode), info.st_mode, info.st_size, info.st_mtime_ns, content)
    info = os.lstat(root)
    state[str(root)] = (info.st_mode, info.st_mtime_ns)
    return state


class AssembleRootfsTests(unittest.TestCase):
    """Every assembly runs under a canary: nothing outside its output may change.

    setUp places a sibling directory with sentinel files next to the outputs;
    assemble() snapshots the whole test directory (except the new archive and
    the new output) before and after, so a created, removed or modified path
    anywhere outside the output fails the test, whether the tool succeeded or
    refused.
    """

    def setUp(self):
        self.directory = tempfile.TemporaryDirectory()
        self.root = Path(self.directory.name)
        self.count = 0
        self.canary = self.root / "canary"
        (self.canary / "d").mkdir(parents=True)
        (self.canary / "keep").write_bytes(b"sentinel 1\n")
        (self.canary / "d" / "keep2").write_bytes(b"sentinel 2\n")
        os.symlink("keep", self.canary / "link")

    def tearDown(self):
        for directory, names, _ in os.walk(self.root):
            for name in names:
                path = os.path.join(directory, name)
                if not os.path.islink(path):
                    os.chmod(path, 0o700)
        self.directory.cleanup()

    def assemble(self, layers, expect_ok=True, **options):
        self.count += 1
        archive = self.root / ("image-%d.tar" % self.count)
        manifest = image_archive(archive, [raw_layer(layer) if isinstance(layer, list) else layer for layer in layers],
                                 **{k: v for k, v in options.items() if k != "expect_layers" and not k.startswith("max_")})
        output = self.root / ("rootfs-%d" % self.count)
        before = snapshot(self.root, {str(archive), str(output)})
        before.pop(str(self.root))
        limits = {k: v for k, v in options.items() if k.startswith("max_")}
        try:
            if expect_ok:
                result = rootfs_module.assemble_rootfs(archive, manifest, output, options.get("expect_layers"), **limits)
                self.assertEqual(result["layers"], len(layers))
                return output, result
            with self.assertRaises((ValueError, OSError, EOFError, tarfile.TarError)):
                rootfs_module.assemble_rootfs(archive, manifest, output, options.get("expect_layers"), **limits)
            return output, None
        finally:
            after = snapshot(self.root, {str(archive), str(output)})
            after.pop(str(self.root))
            self.assertEqual(after, before, "a path outside the output changed")
            self.assertEqual((self.canary / "keep").read_bytes(), b"sentinel 1\n")
            self.assertEqual((self.canary / "d" / "keep2").read_bytes(), b"sentinel 2\n")

    def test_whiteouts_remove_lower_entries_and_ignore_missing_names(self):
        output, _ = self.assemble([
            [D("a"), F("a/file"), D("a/dir"), F("a/dir/x"), F("a/keep")],
            [F("a/.wh.file"), F("a/.wh.dir"), F("a/.wh.never-existed"), F("missing/.wh.name")],
        ])
        self.assertEqual(sorted(os.listdir(output / "a")), ["keep"])
        self.assertFalse((output / "missing").exists())

    def test_whiteout_of_an_entry_of_its_own_layer_is_refused(self):
        self.assemble([[D("a")], [F("a/new"), F("a/.wh.new")]], expect_ok=False)

    def test_opaque_marker_hides_only_lower_entries_wherever_it_sits(self):
        lower = [D("d"), F("d/old"), D("d/sub"), F("d/sub/old"), D("x"), D("x/y"), F("x/y/old"), F("x/keep")]
        for position in ("first", "middle", "last"):
            with self.subTest(position=position):
                upper = [F("d/before"), D("d/sub"), F("d/sub/new"), F("d/after")]
                marker = F("d/.wh..wh..opq", b"")
                at = {"first": 0, "middle": 2, "last": len(upper)}[position]
                nested = [F("x/y/before"), F("x/y/.wh..wh..opq", b""), F("x/y/after")]
                output, _ = self.assemble([lower, upper[:at] + [marker] + upper[at:] + nested])
                self.assertEqual(sorted(os.listdir(output / "d")), ["after", "before", "sub"])
                self.assertEqual(os.listdir(output / "d/sub"), ["new"])
                self.assertEqual(sorted(os.listdir(output / "x/y")), ["after", "before"])
                self.assertEqual(sorted(os.listdir(output / "x")), ["keep", "y"])

    def test_opaque_marker_keeps_same_layer_entries_merged_into_lower_directories(self):
        output, _ = self.assemble([
            [D("usr"), D("usr/lib"), D("usr/lib/git-core"), F("usr/lib/git-core/git-remote-http"),
             F("usr/lib/git-core/git", b"old")],
            [D("usr/lib/git-core"), F("usr/lib/git-core/.wh..wh..opq", b""), F("usr/lib/git-core/git", b"new")],
        ])
        self.assertEqual(os.listdir(output / "usr/lib/git-core"), ["git"])
        self.assertEqual((output / "usr/lib/git-core/git").read_bytes(), b"new")

    def test_unsafe_names_are_refused(self):
        for name in ("/etc/passwd", "../outside", "a/../../outside", "a//b", "a/./b", "line\nbreak"):
            with self.subTest(name=name):
                self.assemble([[F(name)]], expect_ok=False)
        self.assertFalse((self.root / "outside").exists())

    def test_nul_in_a_pax_name_is_refused(self):
        raw = bytearray(raw_layer([F("a" * 120)]))
        position = raw.index(b"a" * 120)
        raw[position + 5] = 0
        self.assemble([bytes(raw)], expect_ok=False)

    def test_escaping_symbolic_links_are_refused_and_never_written_through(self):
        outside = self.root / "outside"
        outside.mkdir()
        for target in ("../..", "../../outside", "x/../../..", "../" * 8 + "etc"):
            with self.subTest(target=target):
                self.assemble([[D("a"), L("a/link", target)]], expect_ok=False)
        output, _ = self.assemble([[L("anchored", str(outside)), F("anchored/written", b"inside")]])
        self.assertEqual(os.listdir(outside), [])
        self.assertEqual((output / str(outside).lstrip("/") / "written").read_bytes(), b"inside")
        output, _ = self.assemble([[D("sub"), L("rel", "sub"), F("rel/f", b"in sub"), L("abs", "/etc/passwd")]])
        self.assertEqual((output / "sub/f").read_bytes(), b"in sub")
        self.assertEqual(os.readlink(output / "abs"), "/etc/passwd")

    def test_lower_layer_symbolic_link_cannot_lead_a_later_layer_outside(self):
        outside = self.root / "outside2"
        outside.mkdir()
        output, _ = self.assemble([[L("lib", str(outside))], [F("lib/file", b"scoped")]])
        self.assertEqual(os.listdir(outside), [])
        self.assertTrue((output / str(outside).lstrip("/") / "file").is_file())

    def test_resolver_refuses_a_parent_that_climbs_out_of_the_root(self):
        tree = rootfs_module.Rootfs(self.root / "manual")
        os.symlink("../..", Path(tree.root) / "planted")
        os.symlink(str(self.canary), Path(tree.root) / "host-link")
        with self.assertRaises(ValueError):
            tree.resolve(["planted", "x"], create=True)
        # A link the tool did not interpret is never followed by the kernel either.
        with self.assertRaises(OSError):
            tree.open_dir(["host-link"])
        with self.assertRaises(OSError):
            tree.remove(["host-link", "keep"])
        tree.close()
        self.assertEqual(sorted(os.listdir(self.root)), ["canary", "manual"])
        self.assertEqual(sorted(os.listdir(self.canary)), ["d", "keep", "link"])

    def test_hard_links(self):
        output, _ = self.assemble([[D("a"), F("a/target", b"same"), H("a/link", "a/target"), H("b-link", "./a/target")]])
        self.assertEqual(os.stat(output / "a/link").st_ino, os.stat(output / "a/target").st_ino)
        for linkname in ("/etc/passwd", "../../etc/passwd", "a/later", "a"):
            with self.subTest(linkname=linkname):
                self.assemble([[D("a"), H("a/link", linkname), F("a/later")]], expect_ok=False)
        self.assemble([[F("lower")], [H("upper", "lower")]], expect_ok=False)

    def test_type_replacement_duplicates_root_entry_and_long_names(self):
        long_name = "deep/" + "n" * 150
        output, _ = self.assemble([
            [D("."), D("x"), F("x/inside"), F("y"), L("z", "y"), D("deep"), F(long_name, b"long")],
            [F("x", b"now a file"), D("y"), F("y/inside"), D("z"), F("./dup", b"first"), F("dup", b"second")],
        ])
        self.assertEqual((output / "x").read_bytes(), b"now a file")
        self.assertTrue((output / "y/inside").is_file())
        self.assertTrue((output / "z").is_dir() and not (output / "z").is_symlink())
        self.assertEqual((output / "dup").read_bytes(), b"second")
        self.assertEqual((output / long_name).read_bytes(), b"long")
        self.assemble([[F("."), F("other")]], expect_ok=False)

    def test_devices_skipped_setid_stripped_modes_kept_and_owner_is_the_caller(self):
        output, result = self.assemble([[
            {"name": "dev-null", "type": "chr"}, {"name": "dev-blk", "type": "blk"}, {"name": "pipe", "type": "fifo"},
            F("suid", b"s", 0o4755), F("sgid", b"g", 0o2711), F("exec", b"e", 0o750), F("plain", b"p", 0o640),
            D("sticky", 0o1777), D("private", 0o700), D("setgid-dir", 0o2775),
        ]])
        self.assertEqual((result["skipped_devices"], result["stripped_setid"]), (3, 3))
        self.assertFalse(any((output / n).exists() for n in ("dev-null", "dev-blk", "pipe")))
        modes = {n: stat.S_IMODE(os.lstat(output / n).st_mode) for n in
                 ("suid", "sgid", "exec", "plain", "sticky", "private", "setgid-dir")}
        self.assertEqual(modes, {"suid": 0o755, "sgid": 0o711, "exec": 0o750, "plain": 0o640,
                                 "sticky": 0o1777, "private": 0o700, "setgid-dir": 0o775})
        self.assertTrue(all(os.lstat(output / n).st_uid == os.getuid() for n in modes))
        self.assertEqual(stat.S_IMODE(os.stat(output).st_mode), 0o755)

    def test_sparse_members_are_refused(self):
        self.assemble([[{"name": "sparse", "type": "sparse"}]], expect_ok=False)

    def test_blob_and_archive_defects_are_refused_before_any_output(self):
        good = [[F("a")], [F("b")]]
        cases = {
            "digest mismatch": {"corrupt": {1}},
            "missing blob": {"omit": {0}},
            "wrong layer count": {"expect_layers": 3},
            "wrong order": {"diff_ids": [image.digest(raw_layer(good[1])), image.digest(raw_layer(good[0]))]},
            "zstd": {"media_type": "application/vnd.oci.image.layer.v1.tar+zstd"},
        }
        for name, options in cases.items():
            with self.subTest(case=name):
                output, _ = self.assemble(good, expect_ok=False, **options)
                if name != "wrong order":
                    self.assertFalse(output.exists())

    def test_truncated_gzip_is_refused(self):
        self.assemble([[F("a", os.urandom(4096))]], expect_ok=False, truncate={0},
                      diff_ids=[image.digest(raw_layer([F("a")]))])

    def test_uncompressed_layers_and_both_manifest_forms(self):
        output, _ = self.assemble([[F("plain", b"tar")]], compress=False)
        self.assertEqual((output / "plain").read_bytes(), b"tar")

    def test_refuses_an_existing_output(self):
        archive = self.root / "one.tar"
        manifest = image_archive(archive, [raw_layer([F("a")])])
        for kind in ("dir", "file", "link"):
            with self.subTest(kind=kind):
                output = self.root / ("existing-" + kind)
                if kind == "dir":
                    output.mkdir()
                elif kind == "file":
                    output.write_bytes(b"")
                else:
                    os.symlink(self.root / "nowhere", output)
                with self.assertRaises(ValueError):
                    rootfs_module.assemble_rootfs(archive, manifest, output)
        self.assertFalse((self.root / "nowhere").exists())

    def test_two_runs_are_equal(self):
        layers = [[D("usr"), F("usr/a", b"1", 0o755), L("usr/l", "a"), D("etc", 0o750)],
                  [F("usr/.wh.a"), F("usr/b", b"2"), H("usr/c", "usr/b")]]
        first, _ = self.assemble(layers)
        second, _ = self.assemble(layers)
        self.assertEqual(tree_listing(first), tree_listing(second))

    def test_derived_git_image_hides_the_old_git(self):
        root = self.root
        base_layers = [raw_layer([D("usr"), D("usr/bin"), F("usr/bin/git", b"old git", 0o755),
                                  F("usr/bin/git-upload-pack", b"old git", 0o755),
                                  D("usr/lib"), D("usr/lib/git-core"),
                                  F("usr/lib/git-core/git-remote-http", b"old", 0o755),
                                  D("usr/share"), D("usr/share/git-core"), D("usr/share/git-core/contrib"),
                                  F("usr/share/git-core/contrib/x", b"kept"),
                                  D("usr/share/git-core/templates"), F("usr/share/git-core/templates/old", b"old")])]
        manifest = image_archive(root / "base.tar", base_layers)
        git = layers_module.make_git_layer(git_tree(root / "tree"), GIT_VERSION, root / "git.tar")
        worker_layer(root / "worker.tar")
        derived = image.derive(root / "base.tar", manifest, root / "worker.tar", root / "image.tar",
                               "localhost/codex-worker:candidate", WORKER_PIN, COMMIT, root / "git.tar",
                               git["sha256"], GIT_VERSION)
        result = run_tool(TOOLS / "worker_image_rootfs.py", "--archive", root / "image.tar", "--manifest",
                          derived["manifest"], "--output", root / "rootfs", "--expect-layers", 3,
                          "--sha256", "usr/local/bin/codex-agentd", "--sha256", "/usr/bin/git-upload-pack")
        self.assertEqual(result.returncode, 0, result.stderr)
        printed = json.loads(result.stdout)
        self.assertEqual(printed["layers"], 3)
        self.assertEqual(printed["sha256"], {"usr/local/bin/codex-agentd": WORKER_PIN,
                                             "/usr/bin/git-upload-pack": hashlib.sha256(GIT_BINARY).hexdigest()})
        out = root / "rootfs"
        self.assertEqual(sorted(os.listdir(out / "usr/lib/git-core")), ["git", "git-sh-setup", "mergetools"])
        self.assertEqual(sorted(os.listdir(out / "usr/share/git-core/templates")), ["description", "hooks"])
        self.assertEqual(os.listdir(out / "usr/share/git-core/contrib"), ["x"])
        self.assertEqual((out / "usr/bin/git").read_bytes(), GIT_BINARY)
        again = run_tool(TOOLS / "worker_image_rootfs.py", "--archive", root / "image.tar", "--manifest",
                         derived["manifest"], "--output", root / "rootfs")
        self.assertEqual(again.returncode, 1)
        self.assertIn("FAIL", again.stderr)
        usage = run_tool(TOOLS / "worker_image_rootfs.py", "--archive", root / "image.tar")
        self.assertEqual(usage.returncode, 2)
        bad = run_tool(TOOLS / "worker_image_rootfs.py", "--archive", root / "image.tar", "--manifest",
                       "sha256:" + "0" * 64, "--output", root / "rootfs-bad")
        self.assertEqual(bad.returncode, 1)
        self.assertFalse((root / "rootfs-bad").exists())

    def test_opaque_directory_replaced_later_in_the_same_layer_is_refused(self):
        victim = str(self.canary)
        cases = {
            "absolute link over the opaque directory": ([D("d"), F("d/low")], [F("d/.wh..wh..opq", b""), L("d", victim)]),
            "absolute link over an ancestor": ([D("a"), D("a/d")], [F("a/d/.wh..wh..opq", b""), L("a", victim)]),
            "no lower directory": ([F("x")], [F("d/.wh..wh..opq", b""), L("d", victim)]),
            "relative link inside the image": ([D("d"), D("e"), F("e/low")], [F("d/.wh..wh..opq", b""), L("d", "e")]),
            "parent replaced by a file": ([D("a"), D("a/d"), F("a/d/x")], [F("a/d/.wh..wh..opq", b""), F("a")]),
            "nested marker, link over a middle directory": (
                [D("a"), D("a/b"), D("a/b/c"), F("a/b/c/x")], [F("a/b/c/.wh..wh..opq", b""), L("a/b", victim)]),
            "whiteout of the opaque directory": ([D("d"), F("d/x")], [F("d/.wh..wh..opq", b""), F(".wh.d")]),
            "whiteout of an ancestor": ([D("a"), D("a/d"), F("a/d/x")], [F("a/d/.wh..wh..opq", b""), F(".wh.a")]),
        }
        for name, layers in cases.items():
            with self.subTest(case=name):
                self.assemble(list(layers), expect_ok=False)
        output, _ = self.assemble([[D("d"), F("d/x"), D("e"), F("e/low")],
                                   [F("d/.wh..wh..opq", b""), D("d"), F("d/y")]])
        self.assertEqual(os.listdir(output / "d"), ["y"])
        self.assertEqual(os.listdir(output / "e"), ["low"])

    def test_whiteout_of_a_directory_holding_entries_of_its_own_layer_is_refused(self):
        self.assemble([[D("d")], [F("d/x"), F(".wh.d")]], expect_ok=False)

    def test_size_and_entry_limits_fail_closed(self):
        layers = [[F("a", b"x" * 4096), F("b", b"y" * 4096)]]
        self.assemble(layers, expect_ok=False, max_layer_bytes=4096)
        self.assemble(layers, expect_ok=False, max_total_bytes=8191)
        self.assemble(layers, expect_ok=False, max_entries=1)
        self.assemble(layers, max_layer_bytes=1 << 20, max_total_bytes=8192, max_entries=2)

    def test_reconstructed_attack_cases(self):
        """The reviewer's probe list, each under the canary; (layers, expected outcome)."""
        victim = str(self.canary)
        long_dots = "x" * 120 + "/../../../escaped"
        gnu_long_name = raw_layer([F(long_dots)], tarfile.GNU_FORMAT)
        gnu_long_link = raw_layer([L("l", "../" * 40 + "x" * 60)], tarfile.GNU_FORMAT)
        refused = {
            "pax path ..": [[{"name": "safe", "pax": {"path": "../evil"}}]],
            "pax path absolute": [[{"name": "safe", "pax": {"path": "/evil"}}]],
            "pax path a/../../x": [[{"name": "safe", "pax": {"path": "a/../../x"}}]],
            "pax linkpath escaping symlink": [[{"name": "l", "type": "symlink", "linkname": "t",
                                               "pax": {"linkpath": "../../../.."}}]],
            "pax linkpath absolute hard link": [[F("t"), {"name": "h", "type": "link", "linkname": "t",
                                                          "pax": {"linkpath": "/etc/passwd"}}]],
            "gnu long name with ..": [gnu_long_name],
            "gnu long link escaping": [gnu_long_link],
            "hard link to itself": [[F("a"), H("a", "a")]],
            "symbolic link loop": [[L("a", "b"), L("b", "a"), F("a/x")]],
            "hard link target replaced by a link": [[F("t"), L("t", victim + "/keep"), H("h", "t")]],
            "whiteout as directory": [[F(".wh.d/x")]],
            "opaque marker as directory": [[D("d"), D("d/.wh..wh..opq")]],
            "whiteout .wh..": [[F(".wh..")]],
            "whiteout .wh...": [[F(".wh...")]],
            "whiteout .wh./x": [[F(".wh./x")]],
            "whiteout of the root": [[F(".wh.")]],
            "aufs .wh..wh.plnk": [[F(".wh..wh.plnk")]],
            "symlink .. at the root": [[L("up", "..")]],
            "symlink climbing out of a directory": [[D("a"), L("a/up", "../../x")]],
            "300-byte component": [[F("n" * 300)]],
            "file used as a directory": [[F("a")], [F("a/b")]],
            "hard link through a link to the host": [[L("s", victim)], [H("h", "s/keep")]],
            "hard link to a lower layer": [[F("lower")], [H("upper", "lower")]],
        }
        for name, layers in refused.items():
            with self.subTest(refused=name):
                self.assemble(layers, expect_ok=False)
        accepted = {
            "s -> . then s/f": ([[L("s", "."), F("s/f", b"f")]], lambda o: (o / "f").read_bytes() == b"f"),
            "whiteout through an in-root link": ([[D("e"), F("e/x"), F("e/y"), L("s", "e")], [F("s/.wh.x")]],
                                                lambda o: os.listdir(o / "e") == ["y"]),
            "whiteout through an absolute link": ([[L("s", victim)], [F("s/.wh.keep")]], lambda o: True),
            "opaque on a lower in-root link": ([[D("e"), F("e/x"), L("d", "e")], [F("d/.wh..wh..opq", b"")]],
                                               lambda o: os.listdir(o / "e") == []),
            "opaque on a lower absolute link": ([[L("d", victim)], [F("d/.wh..wh..opq", b""), F("d/new")]],
                                                lambda o: os.listdir(o / victim.lstrip("/")) == ["new"]),
            "backslash names": ([[F("a\\..\\..\\x", b"b")]], lambda o: (o / "a\\..\\..\\x").read_bytes() == b"b"),
            "write through an absolute link": ([[L("l", victim)], [F("l/keep", b"evil")]],
                                               lambda o: (o / victim.lstrip("/") / "keep").read_bytes() == b"evil"),
            "directory over an absolute link": ([[L("d", victim)], [D("d"), F("d/f")]],
                                                lambda o: os.listdir(o / "d") == ["f"] and not (o / "d").is_symlink()),
            "file over a link to a host file": ([[L("f", victim + "/keep")], [F("f", b"x")]],
                                                lambda o: (o / "f").read_bytes() == b"x"),
            "hard link through an in-root link": ([[D("d"), F("d/t", b"t"), L("s", "d"), H("h", "s/t")]],
                                                  lambda o: os.stat(o / "h").st_ino == os.stat(o / "d/t").st_ino),
            "skipped device, then a file below its name": ([[{"name": "dev", "type": "chr"}, F("dev/x")]],
                                                          lambda o: os.listdir(o / "dev") == ["x"]),
            "name with three dots": ([[F("...", b"d")]], lambda o: (o / "...").read_bytes() == b"d"),
            "opaque marker at the root": ([[F("x")], [F(".wh..wh..opq", b""), F("y")]],
                                          lambda o: os.listdir(o) == ["y"]),
            "pax long path": ([[F("p/" + "q" * 200, b"long")]], lambda o: (o / "p" / ("q" * 200)).read_bytes() == b"long"),
            "gnu long name": ([raw_layer([F("g/" + "r" * 200, b"gnu")], tarfile.GNU_FORMAT)],
                              lambda o: (o / "g" / ("r" * 200)).read_bytes() == b"gnu"),
        }
        for name, (layers, check) in accepted.items():
            with self.subTest(accepted=name):
                output, _ = self.assemble(layers)
                self.assertTrue(check(output), name)


class ExtraRepositoryLayerTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.root = Path(self.tmp.name)
        self.base_manifest = synthetic_base(self.root / "base.tar", layers=12)
        self.agentd = self.root / "codex-agentd"
        self.agentd.write_bytes(WORKER)
        self.agentd.chmod(0o755)
        self.goroot = self.root / "goroot"
        for rel in ("bin",):
            (self.goroot / rel).mkdir(parents=True, exist_ok=True)
        for tool in ("go", "gofmt"):
            p = self.goroot / "bin" / tool
            p.write_bytes((tool + " real binary").encode())
            p.chmod(0o755)
        self.primary, self.primary_sha = self._init_bare("primary")
        self.extra, self.extra_sha = self._init_bare("extra")

    def tearDown(self):
        self.tmp.cleanup()

    def _init_bare(self, name):
        work = self.root / f"{name}-work"
        bare = self.root / f"{name}.git"
        work.mkdir()
        subprocess.run(["git", "init", "-b", "main", str(work)], check=True, capture_output=True)
        subprocess.run(["git", "-C", str(work), "config", "user.name", "Test"], check=True, capture_output=True)
        subprocess.run(["git", "-C", str(work), "config", "user.email", "0+test@users.noreply.github.com"], check=True, capture_output=True)
        (work / "sample.txt").write_text(f"{name}\n", encoding="utf-8")
        subprocess.run(["git", "-C", str(work), "add", "sample.txt"], check=True, capture_output=True)
        subprocess.run(["git", "-C", str(work), "commit", "-m", "init"], check=True, capture_output=True)
        sha = subprocess.check_output(["git", "-C", str(work), "rev-parse", "HEAD"], text=True).strip()
        subprocess.run(["git", "clone", "--bare", "--branch", "main", str(work), str(bare)], check=True, capture_output=True)
        for d in ("hooks", "info", "refs/tags"):
            shutil.rmtree(bare / d, ignore_errors=True)
        return bare, sha

    def test_extra_source_packages_and_derives_and_rejects_bad_inputs(self):
        layer_out = self.root / "worker-layer.tar"
        res = run_tool(
            TOOLS / "worker_image_layers.py",
            "worker",
            "--agentd", self.agentd,
            "--agentd-sha256", WORKER_PIN,
            "--source", self.primary,
            "--source-commit", self.primary_sha,
            "--goroot", self.goroot,
            "--extra-source", f"BoPoMoFo.git={self.extra}:{self.extra_sha}",
            "--output", layer_out,
        )
        self.assertEqual(res.returncode, 0, res.stderr)
        receipt = json.loads(res.stdout)
        self.assertEqual(receipt["extra_sources"], {"BoPoMoFo.git": self.extra_sha})

        oci_out = self.root / "derived.tar"
        dres = run_tool(
            TOOLS / "worker_image_derive.py",
            "--base", self.root / "base.tar",
            "--base-manifest", self.base_manifest,
            "--layer", layer_out,
            "--output", oci_out,
            "--reference", REFERENCE,
            "--agentd-sha256", WORKER_PIN,
            "--source-commit", self.primary_sha,
            "--extra-source", f"BoPoMoFo.git={self.extra_sha}",
        )
        self.assertEqual(dres.returncode, 0, dres.stderr)
        self.assertEqual(json.loads(dres.stdout)["extra_sources"], {"BoPoMoFo.git": self.extra_sha})

        with self.assertRaises(ValueError):
            image.check_layer(layer_out, WORKER_PIN, self.primary_sha, extra_repositories={"BoPoMoFo.git": "b" * 40})
        with self.assertRaises(ValueError):
            image.check_layer(layer_out, WORKER_PIN, self.primary_sha, extra_repositories={"../evil.git": self.extra_sha})
