#!/usr/bin/env python3
"""Create a new private OCI image from a pinned base and a reviewed raw tar layer.

No image is started or imported by this program. Existing artifacts are never
overwritten. The base must be an exported linux/amd64 image with verified blobs.
"""
# Imported from the revival lane's reviewed helper derive_image.py (review v4,
# sha256 cf9a17d1584f28919aa41d646d59a931a92874c04aeccb40f6d07cb3a848ff7c).
# Run as: python3 -I tools/provisioning/worker_image_derive.py --base ... (same options).
# v5 (worker image procedure 0.5): optional pinned Git layer, inserted before the
# worker layer with --git-layer, --git-layer-sha256 and --git-version (all or none).
# Without them the behaviour and the output are exactly v4's.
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
EXTRA_REPO_NAME = re.compile(r"[A-Za-z0-9._-]+\.git\Z")
COMMIT_SHA = re.compile(r"[0-9a-f]{40}\Z")
# The worker's restricted PATH cannot use relocated trimpath Go binaries.
# These regular files select only the installed toolchain, without PATH lookup.
GO_WRAPPERS = {
    "go": b'#!/bin/sh\nexport GOROOT=/usr/local/go\nexec /usr/local/go/bin/go "$@"\n',
    "gofmt": b'#!/bin/sh\nexport GOROOT=/usr/local/go\nexec /usr/local/go/bin/gofmt "$@"\n',
}
SAFE_BARE_CONFIG = b"[core]\n\trepositoryformatversion = 0\n\tfilemode = true\n\tbare = true\n[pack]\n\tthreads = 1\n"
GIT_VERSION = re.compile(r"[0-9]{1,4}(?:\.[0-9]{1,4}){1,3}\Z")
GIT_HISTORY = "install pinned Git "
GIT_OPAQUE_MARKERS = ("usr/lib/git-core/.wh..wh..opq", "usr/share/git-core/templates/.wh..wh..opq")
GIT_TREES = ("usr/lib/git-core", "usr/share/git-core")
GIT_FILES = {"usr/bin/" + name for name in ("git", "git-receive-pack", "git-shell", "git-upload-archive", "git-upload-pack", "git-cvsserver", "scalar")} | {"usr/share/bash-completion/completions/git"}
GIT_PARENTS = {"usr", "usr/bin", "usr/lib", "usr/share", "usr/share/bash-completion", "usr/share/bash-completion/completions"}
GIT_DIRECTORIES = {"usr/lib/git-core", "usr/share/git-core", "usr/share/git-core/templates"}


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


def normalize_extra_repositories(extra_repositories):
    if not extra_repositories:
        return {}
    normalized = {}
    for name, commit in extra_repositories.items():
        if not isinstance(name, str) or not EXTRA_REPO_NAME.fullmatch(name) or name == "agent-homelab.git" or name.startswith("."):
            raise ValueError("invalid extra repository directory name")
        if not isinstance(commit, str) or not COMMIT_SHA.fullmatch(commit):
            raise ValueError("invalid extra repository commit pin")
        normalized[name] = commit
    return normalized


def check_layer(path, expected_agentd, source_commit=None, extra_repositories=None):
    if source_commit is not None and not COMMIT_SHA.fullmatch(source_commit):
        raise ValueError("invalid repository commit pin")
    extra_pins = normalize_extra_repositories(extra_repositories)
    repositories = {"opt/codex-repositories/agent-homelab.git": source_commit}
    for repo_name, repo_commit in extra_pins.items():
        repositories["opt/codex-repositories/" + repo_name] = repo_commit
    source_files = {repo: {} for repo in repositories}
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
            matched_repo = next((repo for repo in repositories if name == repo or name.startswith(repo + "/")), None)
            if matched_repo is not None:
                if repositories[matched_repo] is None:
                    raise ValueError("repository overlay requires an explicit commit pin")
                relative = name[len(matched_repo):].lstrip("/")
                if member.isdir():
                    if matched_repo != "opt/codex-repositories/agent-homelab.git" and relative == "" and member.mode != 0o700:
                        raise ValueError("worker repository directory is not private")
                    if relative not in {"", "objects", "objects/pack", "objects/info", "refs", "refs/heads"} and not re.fullmatch(r"objects/[0-9a-f]{2}", relative):
                        raise ValueError("unexpected bare repository directory")
                elif relative in {"HEAD", "config", "refs/heads/main"}:
                    if member.size > 1024:
                        raise ValueError("oversized repository metadata")
                    source_files[matched_repo][relative] = archive.extractfile(member).read()
                elif not re.fullmatch(r"objects/(?:[0-9a-f]{2}/[0-9a-f]{38}|pack/pack-[0-9a-f]{40}\.(?:pack|idx))", relative):
                    raise ValueError("unexpected repository metadata or hook")
            if not (matched_repo is not None or name in {"usr/local/bin/codex-agentd", "usr/local/bin/go", "usr/local/bin/gofmt"} or name == "usr/local/go" or name.startswith("usr/local/go/") or (member.isdir() and name in allowed_dirs)):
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
        for repo, commit_pin in repositories.items():
            if commit_pin is not None:
                expected = {"HEAD": b"ref: refs/heads/main\n", "refs/heads/main": (commit_pin + "\n").encode(), "config": SAFE_BARE_CONFIG}
                if source_files[repo] != expected:
                    raise ValueError("repository pin or safe bare configuration mismatch")


def sha256_file(path):
    h = hashlib.sha256()
    with open(path, "rb") as source:
        for block in iter(lambda: source.read(1 << 20), b""):
            h.update(block)
    return h.hexdigest()


def check_git_layer(path, expected_sha256):
    """Accept only the pinned raw Git layer of the procedure (0.5, item 2)."""
    if not isinstance(expected_sha256, str) or not re.fullmatch(r"[0-9a-f]{64}", expected_sha256):
        raise ValueError("invalid Git layer pin")
    if sha256_file(path) != expected_sha256:
        raise ValueError("Git layer hash mismatch")
    names, markers, binaries = set(), set(), {}
    with tarfile.open(path, "r:") as archive:
        for member in archive:
            name = member.name.removeprefix("./").rstrip("/")
            p = PurePosixPath(name)
            if p.is_absolute() or ".." in p.parts or str(p) != name or name in names or "\n" in name:
                raise ValueError("unsafe or duplicate Git layer path")
            names.add(name)
            if member.type not in (tarfile.REGTYPE, tarfile.AREGTYPE, tarfile.DIRTYPE) or member.issparse() \
                    or member.uid != 0 or member.gid != 0 or member.mode & 0o7000:
                raise ValueError("unsupported Git layer member")
            if (name in GIT_DIRECTORIES or name in GIT_PARENTS) and not member.isdir():
                raise ValueError("Git layer directory is not a directory")
            in_tree = any(name == tree or name.startswith(tree + "/") for tree in GIT_TREES)
            if not (in_tree or (member.isfile() and name in GIT_FILES) or (member.isdir() and name in GIT_PARENTS)):
                raise ValueError("Git layer exceeds its scope")
            if any(part.startswith(".wh.") for part in p.parts):
                if name not in GIT_OPAQUE_MARKERS or not member.isfile():
                    raise ValueError("unexpected whiteout in the Git layer")
                if member.size != 0:
                    raise ValueError("Git layer opaque marker is not empty")
                if str(p.parent) not in names:
                    raise ValueError("Git layer opaque marker precedes its directory")
                markers.add(name)
            if name in ("usr/bin/git", "usr/bin/git-upload-pack"):
                h = hashlib.sha256()
                with archive.extractfile(member) as source:
                    for block in iter(lambda: source.read(1 << 20), b""):
                        h.update(block)
                binaries[name] = h.hexdigest()
    if markers != set(GIT_OPAQUE_MARKERS):
        raise ValueError("Git layer opaque marker missing")
    if len(binaries) != 2 or len(set(binaries.values())) != 1:
        raise ValueError("Git layer usr/bin/git and usr/bin/git-upload-pack missing or different")


def gzip_layer(layer_path, packed):
    """Gzip a raw layer as v4 did; returns (layer digest, diff_id)."""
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
    return "sha256:" + packed_hash.hexdigest(), "sha256:" + raw_hash.hexdigest()


def derive(base_path, base_digest, layer_path, output, reference, expected_agentd, source_commit=None, git_layer=None, git_layer_sha256=None, git_version=None, extra_repositories=None):
    output = Path(output)
    with_git = (git_layer, git_layer_sha256, git_version) != (None, None, None)
    if with_git and None in (git_layer, git_layer_sha256, git_version):
        raise ValueError("--git-layer, --git-layer-sha256 and --git-version are required together")
    if with_git and not GIT_VERSION.fullmatch(git_version):
        raise ValueError("invalid Git version")
    if not REFERENCE.fullmatch(reference) or output.exists():
        raise ValueError("invalid reference or existing output")
    if not re.fullmatch(r"[0-9a-f]{64}", expected_agentd):
        raise ValueError("invalid worker executable pin")
    extra_pins = normalize_extra_repositories(extra_repositories)
    check_layer(layer_path, expected_agentd, source_commit, extra_repositories=extra_pins)
    if with_git:
        check_git_layer(git_layer, git_layer_sha256)
    with tempfile.TemporaryDirectory(dir=output.parent, prefix=".derive-worker-") as scratch:
        packed = Path(scratch) / "layer.gz"
        layer_digest, diff_id = gzip_layer(layer_path, packed)
        if with_git:
            git_packed = Path(scratch) / "git-layer.gz"
            git_digest, git_diff_id = gzip_layer(git_layer, git_packed)
            if git_diff_id != "sha256:" + git_layer_sha256:
                raise ValueError("Git layer changed after its check")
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
            if with_git:
                new_config["rootfs"]["diff_ids"].append(git_diff_id)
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
            if with_git:
                new_config.setdefault("history", []).append({"created": "1970-01-01T00:00:00Z", "created_by": GIT_HISTORY + git_version})
            new_config.setdefault("history", []).append({"created": "1970-01-01T00:00:00Z", "created_by": "install reviewed Controller worker artifacts"})
            config_bytes = encoded(new_config)
            config_digest = digest(config_bytes)
            new_manifest = copy.deepcopy(manifest)
            new_manifest["config"] = {"mediaType": manifest["config"]["mediaType"], "digest": config_digest, "size": len(config_bytes)}
            layer_type = "application/vnd.docker.image.rootfs.diff.tar.gzip" if manifest.get("mediaType", "").startswith("application/vnd.docker") else "application/vnd.oci.image.layer.v1.tar+gzip"
            if with_git:
                if git_digest == layer_digest or any(d["digest"] == git_digest for d in manifest["layers"]):
                    raise ValueError("Git layer blob collides with another layer")
                new_manifest["layers"].append({"mediaType": layer_type, "digest": git_digest, "size": git_packed.stat().st_size})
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
                    if with_git:
                        member = tarfile.TarInfo("blobs/sha256/" + git_digest[7:])
                        member.size = git_packed.stat().st_size
                        member.mode = 0o644
                        with git_packed.open("rb") as source:
                            result.addfile(member, source)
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
        result = {"reference": reference, "manifest": manifest_digest, "base_manifest": base_digest, "config": config_digest, "layer": layer_digest, "diff_id": diff_id, "agentd_sha256": expected_agentd, "source_commit": source_commit, "output": str(output)}
        if with_git:
            result["git_layer"] = git_digest
            result["git_diff_id"] = git_diff_id
        if extra_pins:
            result["extra_sources"] = extra_pins
        return result


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    for arg in ["base", "base-manifest", "layer", "output", "reference", "agentd-sha256"]:
        parser.add_argument("--" + arg, required=True)
    parser.add_argument("--source-commit")
    parser.add_argument("--extra-source", action="append", default=[], help="Extra bare repository NAME=COMMIT embedded in layer")
    parser.add_argument("--git-layer", help="raw pinned Git layer (v5; requires --git-layer-sha256 and --git-version)")
    parser.add_argument("--git-layer-sha256")
    parser.add_argument("--git-version")
    args = parser.parse_args()
    git = (args.git_layer, args.git_layer_sha256, args.git_version)
    if git != (None, None, None) and None in git:
        parser.error("--git-layer, --git-layer-sha256 and --git-version are required together")
    extra_repos = {}
    for item in args.extra_source:
        name, sep, commit = item.partition("=")
        if not sep or not name or not commit or name in extra_repos:
            parser.error(f"invalid --extra-source specification: {item!r}")
        extra_repos[name] = commit
    os.umask(0o077)
    print(json.dumps(derive(args.base, args.base_manifest, args.layer, args.output, args.reference, args.agentd_sha256, args.source_commit, *git, extra_repositories=extra_repos or None)))
