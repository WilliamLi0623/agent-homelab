#!/usr/bin/env python3
"""Create a new private OCI image from a pinned base and a reviewed raw tar layer.

No image is started or imported by this program. Existing artifacts are never
overwritten. The base must be an exported linux/amd64 image with verified blobs.
"""
# Imported unchanged from the revival lane's reviewed helper derive_image.py
# (review v4, sha256 cf9a17d1584f28919aa41d646d59a931a92874c04aeccb40f6d07cb3a848ff7c).
# Run as: python3 -I tools/provisioning/worker_image_derive.py --base ... (same options).
import argparse
import copy
import gzip
import hashlib
import io
import json
import os
from pathlib import Path, PurePosixPath
import re
import tarfile
import tempfile

DIGEST = re.compile(r"sha256:[0-9a-f]{64}\Z")
REFERENCE = re.compile(r"localhost/codex-worker:[a-z0-9][a-z0-9_.-]{0,127}\Z")
# The worker's restricted PATH cannot use relocated trimpath Go binaries.
# These regular files select only the installed toolchain, without PATH lookup.
GO_WRAPPERS = {
    "go": b'#!/bin/sh\nexport GOROOT=/usr/local/go\nexec /usr/local/go/bin/go "$@"\n',
    "gofmt": b'#!/bin/sh\nexport GOROOT=/usr/local/go\nexec /usr/local/go/bin/gofmt "$@"\n',
}
SAFE_BARE_CONFIG = b"[core]\n\trepositoryformatversion = 0\n\tfilemode = true\n\tbare = true\n[pack]\n\tthreads = 1\n"


def encoded(value):
    return json.dumps(value, sort_keys=True, separators=(",", ":")).encode()


def digest(data):
    return "sha256:" + hashlib.sha256(data).hexdigest()


def read_blob(archive, value, limit=1 << 20):
    if not DIGEST.fullmatch(value):
        raise ValueError("invalid blob identity")
    member = archive.getmember("blobs/sha256/" + value[7:])
    if not member.isfile() or member.size > limit:
        raise ValueError("invalid metadata blob")
    data = archive.extractfile(member).read(limit + 1)
    if len(data) != member.size or digest(data) != value:
        raise ValueError("metadata identity mismatch")
    return data


def add_bytes(archive, name, value):
    member = tarfile.TarInfo(name)
    member.size = len(value)
    member.mode = 0o644
    member.mtime = 0
    archive.addfile(member, io.BytesIO(value))


def check_layer(path, expected_agentd, source_commit=None):
    if source_commit is not None and not re.fullmatch(r"[0-9a-f]{40}", source_commit):
        raise ValueError("invalid repository commit pin")
    repository = "opt/codex-repositories/agent-homelab.git"
    source_files = {}
    go_tools = set()
    allowed_dirs = {"usr", "usr/local", "usr/local/bin", "var", "var/lib", "var/lib/codex-worker", "var/lib/codex-worker/control", "var/lib/codex-worker/source", "etc", "etc/codex-worker", "opt", "opt/codex-repositories"}
    names = set()
    with tarfile.open(path, "r:") as archive:
        for member in archive:
            name = member.name.removeprefix("./").rstrip("/")
            p = PurePosixPath(name)
            if p.is_absolute() or ".." in p.parts or str(p) != name or name in names:
                raise ValueError("unsafe or duplicate layer path")
            names.add(name)
            if not (member.isfile() or member.isdir()) or member.uid != 0 or member.gid != 0 or member.mode & 0o7000:
                raise ValueError("unsupported layer member")
            repository_member = name == repository or name.startswith(repository + "/")
            if repository_member:
                if source_commit is None:
                    raise ValueError("repository overlay requires an explicit commit pin")
                relative = name[len(repository):].lstrip("/")
                if member.isdir():
                    if relative not in {"", "objects", "objects/pack", "objects/info", "refs", "refs/heads"} and not re.fullmatch(r"objects/[0-9a-f]{2}", relative):
                        raise ValueError("unexpected bare repository directory")
                elif relative in {"HEAD", "config", "refs/heads/main"}:
                    if member.size > 1024:
                        raise ValueError("oversized repository metadata")
                    source_files[relative] = archive.extractfile(member).read()
                elif not re.fullmatch(r"objects/(?:[0-9a-f]{2}/[0-9a-f]{38}|pack/pack-[0-9a-f]{40}\.(?:pack|idx))", relative):
                    raise ValueError("unexpected repository metadata or hook")
            if not (repository_member or name in {"usr/local/bin/codex-agentd", "usr/local/bin/go", "usr/local/bin/gofmt"} or name == "usr/local/go" or name.startswith("usr/local/go/") or (member.isdir() and name in allowed_dirs)):
                raise ValueError("layer exceeds worker artifact scope")
            if name in {"var/lib/codex-worker/control", "var/lib/codex-worker/source", "etc/codex-worker"} and member.mode != 0o700:
                raise ValueError("worker private directory is not private")
            if name in {"usr/local/bin/go", "usr/local/bin/gofmt", "usr/local/go/bin/go", "usr/local/go/bin/gofmt"}:
                if not member.isfile() or member.mode != 0o755:
                    raise ValueError("invalid approved-PATH Go executable")
                go_tools.add(name)
                if name.startswith("usr/local/bin/"):
                    expected = GO_WRAPPERS[p.name]
                    if member.size != len(expected) or archive.extractfile(member).read(len(expected) + 1) != expected:
                        raise ValueError("approved-PATH Go wrapper differs from fixed content")
            if name == "usr/local/bin/codex-agentd":
                if not member.isfile() or member.mode != 0o755:
                    raise ValueError("invalid worker executable member")
                h = hashlib.sha256()
                with archive.extractfile(member) as source:
                    for block in iter(lambda: source.read(1 << 20), b""):
                        h.update(block)
                if h.hexdigest() != expected_agentd:
                    raise ValueError("worker executable hash mismatch")
        if "usr/local/bin/codex-agentd" not in names:
            raise ValueError("worker executable missing")
        required = {"usr/local/bin/go", "usr/local/bin/gofmt", "usr/local/go/bin/go", "usr/local/go/bin/gofmt"}
        if go_tools != required:
            raise ValueError("approved-PATH Go wrappers or toolchain executables missing")
        if source_commit is not None:
            expected = {"HEAD": b"ref: refs/heads/main\n", "refs/heads/main": (source_commit + "\n").encode(), "config": SAFE_BARE_CONFIG}
            if source_files != expected:
                raise ValueError("repository pin or safe bare configuration mismatch")


def derive(base_path, base_digest, layer_path, output, reference, expected_agentd, source_commit=None):
    output = Path(output)
    if not REFERENCE.fullmatch(reference) or output.exists():
        raise ValueError("invalid reference or existing output")
    if not re.fullmatch(r"[0-9a-f]{64}", expected_agentd):
        raise ValueError("invalid worker executable pin")
    check_layer(layer_path, expected_agentd, source_commit)
    with tempfile.TemporaryDirectory(dir=output.parent, prefix=".derive-worker-") as scratch:
        packed = Path(scratch) / "layer.gz"
        raw_hash = hashlib.sha256()
        with open(layer_path, "rb") as source, packed.open("xb") as out:
            with gzip.GzipFile(filename="", mode="wb", compresslevel=6, fileobj=out, mtime=0) as zipped:
                for block in iter(lambda: source.read(1 << 20), b""):
                    raw_hash.update(block)
                    zipped.write(block)
        packed_hash = hashlib.sha256()
        with packed.open("rb") as source:
            for block in iter(lambda: source.read(1 << 20), b""):
                packed_hash.update(block)
        layer_digest = "sha256:" + packed_hash.hexdigest()
        diff_id = "sha256:" + raw_hash.hexdigest()
        pending = output.with_name(output.name + ".pending")
        if pending.exists():
            raise ValueError("pending output exists; inspect before retry")
        with tarfile.open(base_path, "r:") as base:
            manifest = json.loads(read_blob(base, base_digest))
            config = json.loads(read_blob(base, manifest["config"]["digest"]))
            if config.get("os") != "linux" or config.get("architecture") != "amd64" or config.get("rootfs", {}).get("type") != "layers":
                raise ValueError("base platform mismatch")
            if len(config["rootfs"]["diff_ids"]) != len(manifest["layers"]):
                raise ValueError("base layer identity mismatch")
            new_config = copy.deepcopy(config)
            new_config["rootfs"]["diff_ids"].append(diff_id)
            runtime = new_config.setdefault("config", {})
            env = runtime.get("Env", [])
            for item in env:
                key, _, value = item.partition("=")
                if value and any(word in key.upper() for word in ["TOKEN", "PASSWORD", "API_KEY", "SECRET"]):
                    raise ValueError("base has a credential environment setting")
            path_value = next((x[5:] for x in env if x.startswith("PATH=")), "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin")
            runtime["Env"] = [x for x in env if not x.startswith("PATH=")] + ["PATH=/usr/local/go/bin:" + path_value]
            runtime["Entrypoint"] = ["/usr/local/bin/codex-agentd"]
            runtime["Cmd"] = []
            runtime.pop("Healthcheck", None)
            new_config["created"] = "1970-01-01T00:00:00Z"
            new_config.setdefault("history", []).append({"created": "1970-01-01T00:00:00Z", "created_by": "install reviewed Controller worker artifacts"})
            config_bytes = encoded(new_config)
            config_digest = digest(config_bytes)
            new_manifest = copy.deepcopy(manifest)
            new_manifest["config"] = {"mediaType": manifest["config"]["mediaType"], "digest": config_digest, "size": len(config_bytes)}
            layer_type = "application/vnd.docker.image.rootfs.diff.tar.gzip" if manifest.get("mediaType", "").startswith("application/vnd.docker") else "application/vnd.oci.image.layer.v1.tar+gzip"
            new_manifest["layers"].append({"mediaType": layer_type, "digest": layer_digest, "size": packed.stat().st_size})
            manifest_bytes = encoded(new_manifest)
            manifest_digest = digest(manifest_bytes)
            media_type = manifest.get("mediaType", "application/vnd.oci.image.manifest.v1+json")
            index = {"schemaVersion": 2, "manifests": [{"mediaType": media_type, "digest": manifest_digest, "size": len(manifest_bytes), "platform": {"os": "linux", "architecture": "amd64"}, "annotations": {"io.containerd.image.name": reference, "org.opencontainers.image.ref.name": reference}}]}
            with pending.open("xb") as target:
                with tarfile.open(fileobj=target, mode="w", format=tarfile.PAX_FORMAT) as result:
                    for directory in ["blobs", "blobs/sha256"]:
                        member = tarfile.TarInfo(directory)
                        member.type = tarfile.DIRTYPE
                        member.mode = 0o755
                        result.addfile(member)
                    add_bytes(result, "oci-layout", encoded({"imageLayoutVersion": "1.0.0"}))
                    add_bytes(result, "index.json", encoded(index))
                    copied = set()
                    for descriptor in manifest["layers"]:
                        identity = descriptor["digest"]
                        if identity in copied:
                            continue
                        if not DIGEST.fullmatch(identity):
                            raise ValueError("invalid base layer digest")
                        member = base.getmember("blobs/sha256/" + identity[7:])
                        if not member.isfile() or member.size != descriptor["size"]:
                            raise ValueError("base layer descriptor mismatch")
                        check = hashlib.sha256()
                        with base.extractfile(member) as source:
                            for block in iter(lambda: source.read(1 << 20), b""):
                                check.update(block)
                        if "sha256:" + check.hexdigest() != identity:
                            raise ValueError("base layer digest mismatch")
                        with base.extractfile(member) as source:
                            result.addfile(member, source)
                        copied.add(identity)
                    add_bytes(result, "blobs/sha256/" + config_digest[7:], config_bytes)
                    add_bytes(result, "blobs/sha256/" + manifest_digest[7:], manifest_bytes)
                    member = tarfile.TarInfo("blobs/sha256/" + layer_digest[7:])
                    member.size = packed.stat().st_size
                    member.mode = 0o644
                    with packed.open("rb") as source:
                        result.addfile(member, source)
                target.flush()
                os.fsync(target.fileno())
            os.link(pending, output)
            pending.unlink()
            directory = os.open(output.parent, os.O_RDONLY | os.O_DIRECTORY)
            os.fsync(directory)
            os.close(directory)
        return {"reference": reference, "manifest": manifest_digest, "base_manifest": base_digest, "config": config_digest, "layer": layer_digest, "diff_id": diff_id, "agentd_sha256": expected_agentd, "source_commit": source_commit, "output": str(output)}


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    for arg in ["base", "base-manifest", "layer", "output", "reference", "agentd-sha256"]:
        parser.add_argument("--" + arg, required=True)
    parser.add_argument("--source-commit")
    args = parser.parse_args()
    os.umask(0o077)
    print(json.dumps(derive(args.base, args.base_manifest, args.layer, args.output, args.reference, args.agentd_sha256, args.source_commit)))
