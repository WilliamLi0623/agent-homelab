#!/usr/bin/env python3
"""Offline linux/amd64 build recipe and two-directory reproducibility verifier.

Only explicit source, toolchain and module-cache inputs are used. No installation,
network, runtime probes, deployment configuration or credential lookup.
"""
import argparse
import base64
import hashlib
import io
import json
import os
from pathlib import Path, PurePosixPath
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile
import zipfile


NAMES = ("homelab-ops-mcp", "homelab-run-agent")
PINNED_GO = "go1.24.11"  # Existing Linux toolchain policy; go.mod minimum is 1.22.
FIXED_ENV = {
    "CGO_ENABLED": "0", "GOOS": "linux", "GOARCH": "amd64", "GOAMD64": "v1",
    "GOFLAGS": "-mod=readonly", "GOTOOLCHAIN": "local", "GOWORK": "off",
    "GOENV": "off", "GOPROXY": "off", "GOSUMDB": "off", "GOVCS": "*:off",
    "GOTELEMETRY": "off", "GOEXPERIMENT": "", "LC_ALL": "C", "TZ": "UTC",
}


class BuildError(Exception):
    """A fixed diagnostic category, without ambient paths or subprocess output."""


def sha256(data):
    return hashlib.sha256(data).hexdigest()


def digest_file(path):
    digest = hashlib.sha256()
    size = 0
    if path.is_symlink() or not path.is_file():
        raise BuildError("artifact_missing_or_unsafe")
    with path.open("rb") as stream:
        for chunk in iter(lambda: stream.read(1024 * 1024), b""):
            digest.update(chunk)
            size += len(chunk)
    return {"size": size, "sha256": digest.hexdigest()}


def canonical(value):
    return (json.dumps(value, sort_keys=True, indent=2, ensure_ascii=True) + "\n").encode("ascii")


def command(args, cwd, env):
    try:
        return subprocess.run(args, cwd=cwd, env=env, check=True, stdout=subprocess.PIPE,
                              stderr=subprocess.PIPE, timeout=600, umask=0o022).stdout
    except (OSError, subprocess.SubprocessError) as exc:
        raise BuildError("command_failed") from exc


def build_environment(work, module_cache):
    # Do not inherit GOFLAGS, GOENV, GOWORK, credentials, Git overrides or cgo flags.
    work = work.resolve()
    work.mkdir(parents=True, exist_ok=True)
    for name in ("cache", "tmp", "gopath"):
        (work / name).mkdir(exist_ok=True)
    return dict(FIXED_ENV, PATH=os.defpath, GOMODCACHE=str(module_cache.resolve()),
                GOCACHE=str(work / "cache"), TMPDIR=str(work / "tmp"),
                GOTMPDIR=str(work / "tmp"), GOPATH=str(work / "gopath"))


def version_string(revision):
    if re.fullmatch(r"(?:[a-f0-9]{40}|[a-f0-9]{64})", revision) is None:
        raise BuildError("source_revision")
    return "0.0.0+git." + revision


def build_flags(revision):
    return ["-trimpath", "-buildvcs=false", "-pgo=off",
            "-ldflags=-buildid= -X main.version=" + version_string(revision)]


def check_toolchain(go, source, env):
    actual = command([go, "env", "GOVERSION", "GOHOSTOS", "GOHOSTARCH"], source, env).decode().splitlines()
    if actual != [PINNED_GO, "linux", "amd64"]:
        raise BuildError("toolchain_policy")
    module = json.loads(command([go, "mod", "edit", "-json"], source, env))
    minimum = tuple(int(n) for n in module["Go"].split("."))
    if minimum > (1, 24, 11) or module.get("Toolchain") not in (None, "", PINNED_GO):
        raise BuildError("toolchain_policy")
    if module.get("Replace") or module.get("Exclude"):
        raise BuildError("unsupported_module_override")
    return module


def build_once(source, output, revision, go, module_cache):
    env = build_environment(output.parent / "environment", module_cache)
    check_toolchain(go, source, env)
    output.mkdir()  # Never reuse outputs from a previous attempt.
    before = {name: (source / name).read_bytes() for name in ("go.mod", "go.sum")}
    for name in NAMES:
        command([go, "build", *build_flags(revision), "-o", str(output / name), "./cmd/" + name], source, env)
    if any((source / name).read_bytes() != data for name, data in before.items()):
        raise BuildError("module_files_changed")


def compare_outputs(left, right):
    records = []
    for name in sorted(NAMES):
        first, second = digest_file(left / name), digest_file(right / name)
        if first != second:
            raise BuildError("non_reproducible")
        records.append(dict(name=name, **first))
    return records


def double_build(source, work, revision, go, module_cache, builder=build_once):
    work.mkdir()
    outputs = []
    for name in ("first", "second"):
        attempt = work / name
        attempt.mkdir()
        snapshot = attempt / "source"
        shutil.copytree(source, snapshot)
        output = attempt / "output"
        builder(snapshot, output, revision, go, module_cache)
        outputs.append(output)
    return outputs[0], compare_outputs(*outputs)


def git_environment():
    # Apply before even metadata discovery. An empty allowlist denies every
    # transport (including file/ext/helpers), regardless of repository config.
    # The transport fence also protects Git versions without NO_LAZY_FETCH.
    return {"PATH": os.defpath, "LC_ALL": "C", "GIT_CONFIG_NOSYSTEM": "1",
            "GIT_CONFIG_SYSTEM": os.devnull, "GIT_CONFIG_GLOBAL": os.devnull,
            "GIT_NO_REPLACE_OBJECTS": "1", "GIT_NO_LAZY_FETCH": "1",
            "GIT_TERMINAL_PROMPT": "0", "GIT_ALLOW_PROTOCOL": "",
            "GIT_PROTOCOL_FROM_USER": "0", "GIT_OPTIONAL_LOCKS": "0"}


def snapshot(source, destination):
    env = git_environment()
    def git(*args):
        return command(["git", "-c", "core.fsmonitor=false", "-c", "core.hooksPath=" + os.devnull,
                        "-c", "protocol.allow=never", "-C", str(source), *args], source, env)
    # Inspect metadata only, before status/tree traversal/export. Read effective
    # local config (including includes/worktree config), never ambient config.
    # Read only NUL-terminated keys, without parsing or retaining command values.
    # Refuse drivers regardless of values or current attributes: status can run
    # clean/process helpers selected by any attribute source, outside Git's
    # transport fence. System/global config is already disabled in env.
    for entry in git("config", "--includes", "--null", "--name-only", "--list").split(b"\0"):
        key = entry.lower()
        if key.startswith(b"filter.") and key.endswith((b".clean", b".smudge", b".process", b".required")):
            raise BuildError("source_filter_config")
        if (key == b"extensions.partialclone" or
                (key.startswith(b"remote.") and key.endswith((b".promisor", b".partialclonefilter")))):
            raise BuildError("source_incomplete")
    # rev-parse accounts for .git indirection and linked worktrees' common store.
    objects = source / os.fsdecode(git("rev-parse", "--git-path", "objects").rstrip(b"\n"))
    if (any((objects / "pack").glob("*.promisor")) or
            (objects / "info/alternates").exists()):
        # Alternate stores could conceal promisor packs; require self-contained
        # inputs rather than silently depend on a second mutable object store.
        raise BuildError("source_incomplete")
    revision = git("rev-parse", "--verify", "HEAD").decode().strip()
    version_string(revision)
    # Check the entire selected tree, even blobs excluded by archive attributes.
    objects = git("rev-list", "--objects", "--no-object-names", "--missing=print", "--no-walk", revision)
    if any(line.startswith(b"?") for line in objects.splitlines()):
        raise BuildError("source_incomplete")
    if git("status", "--porcelain", "--untracked-files=all"):
        raise BuildError("source_not_clean")
    # Reject submodules and symlinks rather than silently omit build inputs.
    for record in git("ls-tree", "-rz", revision).split(b"\0"):
        if record and record.split(b" ", 1)[0] not in (b"100644", b"100755"):
            raise BuildError("unsupported_source_entry")
    archive = git("archive", "--format=tar", revision)
    destination.mkdir()
    with tarfile.open(fileobj=io.BytesIO(archive), mode="r:") as stream:
        for member in stream:
            parts = PurePosixPath(member.name).parts
            if not parts or member.name.startswith("/") or ".." in parts:
                raise BuildError("unsafe_source_archive")
            path = destination.joinpath(*parts)
            if member.isdir():
                path.mkdir(parents=True, exist_ok=True)
            elif member.isfile():
                path.parent.mkdir(parents=True, exist_ok=True)
                with stream.extractfile(member) as contents:
                    path.write_bytes(contents.read())
                path.chmod(member.mode & 0o777)
            else:
                raise BuildError("unsupported_source_entry")
    if git("rev-parse", "HEAD").decode().strip() != revision or git("status", "--porcelain", "--untracked-files=all"):
        raise BuildError("source_changed")
    return revision, sha256(archive)


def verify_recipe(source):
    # A different/older source tree may not implement the embedded version or
    # probe contract. Never label its output with this recipe's guarantees.
    recipe = source / "tools/provisioning/build_binaries.py"
    if not recipe.is_file() or recipe.read_bytes() != Path(__file__).read_bytes():
        raise BuildError("recipe_source_mismatch")


def encoded_notice(name, data):
    # Lossless encoding preserves legal text, including any attribution links,
    # while generated JSON has no URL, hostname, email or local path strings.
    return {"file_b64": base64.b64encode(name.encode()).decode("ascii"),
            "text_b64": base64.b64encode(data).decode("ascii"), "sha256": sha256(data)}


def module_escape(value):
    return "".join("!" + c.lower() if c.isupper() else c for c in value)


def module_notices(source, module, module_cache, goroot):
    sums = {}
    for line in (source / "go.sum").read_text().splitlines():
        path, version, checksum = line.split()
        sums[(path, version)] = checksum
    modules = []
    for req in sorted(module.get("Require") or [], key=lambda r: r["Path"]):
        path, version = req["Path"], req["Version"]
        checksum = sums.get((path, version))
        if checksum is None:
            raise BuildError("missing_module_checksum")
        archive = module_cache / "cache/download" / module_escape(path) / "@v" / (module_escape(version) + ".zip")
        notices = []
        digest = hashlib.sha256()
        prefix = path + "@" + version + "/"
        with zipfile.ZipFile(archive) as zipped:
            names = sorted(zipped.namelist())
            if len(names) != len(set(names)):
                raise BuildError("invalid_module_archive")
            for name in names:
                if not name.startswith(prefix) or "\n" in name:
                    raise BuildError("invalid_module_archive")
                data = zipped.read(name)
                digest.update((sha256(data) + "  " + name + "\n").encode())
                relative = name[len(prefix):]
                if PurePosixPath(relative).name.upper().startswith(("LICENSE", "LICENCE", "COPYING", "NOTICE", "PATENTS", "AUTHORS", "COPYRIGHT")):
                    notices.append(encoded_notice(relative, data))
        if "h1:" + base64.b64encode(digest.digest()).decode("ascii") != checksum:
            raise BuildError("module_checksum_mismatch")
        if not notices:
            raise BuildError("module_licence_missing")
        modules.append({"module_path_b64": base64.b64encode(path.encode()).decode("ascii"),
                        "version": version, "go_sum": checksum, "notices": notices})
    return {"encoding": "base64; decode file_b64 and text_b64 without altering bytes",
            "scope": "all go.mod requirements, including indirect; cached archives checked against go.sum",
            "project": encoded_notice("LICENSE", (source / "LICENSE").read_bytes()),
            "toolchain": encoded_notice("LICENSE", (goroot / "LICENSE").read_bytes()),
            "modules": modules}


def environment_record(source, revision, archive_hash, go, env):
    module = check_toolchain(go, source, env)
    goroot = Path(command([go, "env", "GOROOT"], source, env).decode().strip())
    tool_dir = goroot / "pkg/tool/linux_amd64"
    tools = {name: digest_file(path) for name, path in (
        ("go", Path(go)), ("compile", tool_dir / "compile"), ("link", tool_dir / "link"))}
    return {"toolchain": PINNED_GO, "go_mod_minimum": module["Go"], "host": "linux/amd64",
            "target": "linux/amd64", "environment": FIXED_ENV, "tools": tools,
            "flags": build_flags(revision), "source_archive_sha256": archive_hash,
            "go_mod_sha256": sha256((source / "go.mod").read_bytes()),
            "go_sum_sha256": sha256((source / "go.sum").read_bytes())}, module, goroot


def write_records(output, revision, summaries, environment, notices):
    version = version_string(revision)
    notice_data = canonical(notices)
    (output / "notices.json").write_bytes(notice_data)
    records = []
    for summary in sorted(summaries, key=lambda r: r["name"]):
        name = summary["name"]
        recipe_name = name + ".recipe.json"
        recipe = {"recipe_revision": 1, "source_revision": revision,
                  "artifact": dict(summary, version=version), "environment": environment,
                  "recipe": "tools/provisioning/build_binaries.py",
                  "command": "python3 tools/provisioning/build_binaries.py reproduce --offline --source SOURCE --module-cache MODULE_CACHE --output OUTPUT",
                  "inputs": "clean source at source_revision; pinned local Go; pre-populated modules matching go.mod/go.sum",
                  "comparison": "two fresh source directories and independent empty Go build caches; sha256 and size equal"}
        recipe_data = canonical(recipe)
        (output / recipe_name).write_bytes(recipe_data)
        records.append({"id": name, "consumer": name, "status": "resolved", "version": version,
                        "revision": revision, "os": "ubuntu-24.04", "architecture": "amd64",
                        "file": name, "sha256": summary["sha256"],
                        "build_recipe": {"file": recipe_name, "sha256": sha256(recipe_data)},
                        "provenance": {"upstream": "git:" + revision,
                                       "notice": {"file": "notices.json", "sha256": sha256(notice_data)}},
                        "requires": []})
    (output / "artifacts.json").write_bytes(canonical(records))
    return records


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__, allow_abbrev=False)
    parser.add_argument("mode", choices=("build", "reproduce"))
    parser.add_argument("--offline", required=True, action="store_true")
    parser.add_argument("--source", required=True, type=Path)
    parser.add_argument("--module-cache", required=True, type=Path)
    parser.add_argument("--output", required=True, type=Path)
    parser.add_argument("--go", default="go")
    args = parser.parse_args(argv)
    try:
        source, output, cache = args.source.resolve(), args.output.absolute(), args.module_cache.resolve()
        go = shutil.which(args.go)
        if sys.platform != "linux" or go is None:
            raise BuildError("toolchain_unavailable")
        go = str(Path(go).resolve())
        if output.exists() or output.is_symlink() or not output.parent.is_dir():
            raise BuildError("output_must_be_new")
        # Resolve the existing parent before containment checks and keep this
        # validated destination for staging and publication, not the alias.
        output = output.parent.resolve(strict=True) / output.name
        if source == output or source in output.parents:
            raise BuildError("output_must_be_outside_source")
        # Same-filesystem staging: publish the directory only after all checks.
        with tempfile.TemporaryDirectory(prefix="w10a-", dir=output.parent) as tmp:
            work = Path(tmp)
            revision, archive_hash = snapshot(source, work / "snapshot")
            src = work / "snapshot"
            verify_recipe(src)
            env = build_environment(work / "metadata", cache)
            environment, module, goroot = environment_record(src, revision, archive_hash, go, env)
            notices = module_notices(src, module, cache, goroot)
            command([go, "mod", "verify"], src, env)
            if args.mode == "reproduce":
                binaries, summaries = double_build(src, work / "builds", revision, go, cache)
                write_records(binaries, revision, summaries, environment, notices)
            else:
                binaries = work / "output"
                build_once(src, binaries, revision, go, cache)
            command([go, "mod", "verify"], src, env)
            binaries.rename(output)
        print(json.dumps({"status": "reproduced" if args.mode == "reproduce" else "built",
                          "revision": revision}, sort_keys=True))
        return 0
    except (BuildError, OSError, ValueError, zipfile.BadZipFile, tarfile.TarError) as exc:
        category = str(exc) if isinstance(exc, BuildError) else "local_input_error"
        print(json.dumps({"status": "failed", "category": category}, sort_keys=True))
        return 1


if __name__ == "__main__":
    sys.exit(main())
