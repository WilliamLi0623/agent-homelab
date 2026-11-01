#!/usr/bin/env python3
"""Offline linux/amd64 build recipe and two-directory reproducibility verifier.

Only explicit source, toolchain and module-cache inputs are used. No installation,
network, runtime probes, deployment configuration or credential lookup.
"""
import argparse
import base64
import hashlib
import json
import os
from pathlib import Path, PurePosixPath
import re
import shutil
import subprocess
import sys
import stat
import struct
import tempfile
import unicodedata
import zipfile


NAMES = ("homelab-ops-launch", "homelab-ops-mcp", "homelab-run-agent")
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


def verify_static_elf(path):
    """Require ELF64 little-endian amd64 without interpreter/dynamic metadata.

    The recipe emits ordinary executables, not extended-numbering ELF files.
    Validate table bounds before inspecting entries; malformed output refuses
    with the same value-free category as dynamic linkage. Never execute it.
    """
    def refuse():
        raise BuildError("launcher_not_static_elf")

    if path.is_symlink() or not path.is_file():
        refuse()
    data = path.read_bytes()
    if len(data) < 64 or data[:7] != b"\x7fELF\x02\x01\x01":
        refuse()
    (_, kind, machine, version, _, phoff, shoff, _, ehsize,
     phsize, phnum, shsize, shnum, _) = struct.unpack_from("<16sHHIQQQIHHHHHH", data)
    if (kind != 2 or machine != 62 or version != 1 or ehsize != 64
            or phsize != 56 or not 0 < phnum < 65535
            or phoff < 64 or phoff + phsize * phnum > len(data)):
        refuse()
    program_types = []
    for i in range(phnum):
        (kind, flags, offset, vaddr, paddr, filesz, memsz, align) = struct.unpack_from(
            "<IIQQQQQQ", data, phoff + i * phsize)
        program_types.append(kind)
        # Python sums cannot wrap: this also rejects overflowing ELF64 ranges.
        if filesz and offset + filesz > len(data):
            refuse()
        if kind == 1:  # PT_LOAD file bytes must fit its memory image.
            if filesz > memsz:
                refuse()
            if align > 1 and (align & (align - 1) or vaddr % align != offset % align):
                refuse()
    if 1 not in program_types or any(kind in (2, 3) for kind in program_types):
        refuse()  # Require PT_LOAD; forbid PT_DYNAMIC and PT_INTERP.
    if shoff == 0:
        if shnum != 0:
            refuse()
    else:
        if (shoff < 64 or shsize != 64 or shnum == 0
                or shoff + shsize * shnum > len(data)):
            refuse()
        for i in range(shnum):
            (_, kind, _, _, offset, size, _, _, _, _) = struct.unpack_from(
                "<IIQQQQIIQQ", data, shoff + i * shsize)
            if kind == 6:
                refuse()  # SHT_DYNAMIC, even without a PT_DYNAMIC segment.
            if kind != 8 and size and offset + size > len(data):
                refuse()  # SHT_NOBITS has no bytes in the file.


def build_once(source, output, revision, go, module_cache):
    env = build_environment(output.parent / "environment", module_cache)
    check_toolchain(go, source, env)
    output.mkdir()  # Never reuse outputs from a previous attempt.
    before = {name: (source / name).read_bytes() for name in ("go.mod", "go.sum")}
    for name in NAMES:
        command([go, "build", *build_flags(revision), "-o", str(output / name), "./cmd/" + name], source, env)
        if name == "homelab-ops-launch":
            verify_static_elf(output / name)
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


def double_build(source, work, revision, go, module_cache, builder=build_once, expected_tree=None):
    algorithm = "sha1" if len(revision) == 40 else "sha256"
    expected_tree = expected_tree or tree_id(source, algorithm)
    work.mkdir()
    outputs = []
    for name in ("first", "second"):
        attempt = work / name
        attempt.mkdir()
        snapshot = attempt / "source"
        shutil.copytree(source, snapshot, symlinks=True)
        verify_tree(snapshot, algorithm, expected_tree)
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


def object_id(kind, data, algorithm):
    return hashlib.new(algorithm, kind + b" " + str(len(data)).encode() + b"\0" + data).hexdigest()


def source_entries(listing, algorithm):
    """Validate every path/prefix before writing anything, without normalization."""
    entries, prefixes = {}, {}
    length = hashlib.new(algorithm).digest_size * 2
    if listing and not listing.endswith(b"\0"):
        raise BuildError("invalid_source_tree")
    for record in listing.split(b"\0")[:-1]:
        metadata, raw_path = record.split(b"\t", 1)
        mode, kind, oid = metadata.split(b" ")
        if mode not in (b"100644", b"100755", b"120000") or kind != b"blob":
            raise BuildError("unsupported_source_entry")
        if re.fullmatch(rb"[a-f0-9]{%d}" % length, oid) is None:
            raise BuildError("invalid_source_tree")
        parts = raw_path.decode("utf-8").split("/")
        for i, part in enumerate(parts):
            folded = unicodedata.normalize("NFKC", part).casefold()
            if (folded in ("", ".", "..", ".git") or "/" in folded or "\\" in folded
                    or any(ord(c) < 32 or ord(c) == 127 for c in part)):
                raise BuildError("unsafe_source_path")
            prefix = tuple(parts[:i + 1])
            key = tuple(unicodedata.normalize("NFKC", c).casefold() for c in prefix)
            # Directories and files share a namespace; aliases at any depth fail.
            entry = (prefix, i == len(parts) - 1)
            if key in prefixes and (prefixes[key] != entry or entry[1]):
                raise BuildError("source_path_collision")
            prefixes[key] = entry
        entries["/".join(parts)] = (mode, oid.decode("ascii"))
    return entries


def tree_id(root, algorithm, expected=None, worktree=False):
    """Hash actual filesystem bytes using Git's blob/tree encoding, never Git IO.

    Symlinks are hashed as link text, never followed. Optional expected entries
    bind every leaf to ls-tree, in addition to the final recursive tree check.
    """
    seen = set()

    def visit(directory, prefix):
        items = []
        for path in directory.iterdir():
            if worktree and not prefix and path.name == ".git":
                continue
            name = os.fsencode(path.name)
            relative = prefix + path.name
            mode = path.lstat().st_mode
            if stat.S_ISDIR(mode):
                oid = visit(path, relative + "/")
                entry_mode, sort_key = b"40000", name + b"/"
            else:
                if stat.S_ISLNK(mode):
                    data = os.readlink(os.fsencode(path))
                    entry_mode = b"120000"
                elif stat.S_ISREG(mode):
                    # Refuse a concurrent replacement with a link or special file.
                    fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
                    with os.fdopen(fd, "rb") as stream:
                        if not stat.S_ISREG(os.fstat(stream.fileno()).st_mode):
                            raise BuildError("unsupported_source_entry")
                        data = stream.read()
                    entry_mode = b"100755" if mode & 0o111 else b"100644"
                else:
                    raise BuildError("unsupported_source_entry")
                oid = object_id(b"blob", data, algorithm)
                if expected is not None and expected.get(relative) != (entry_mode, oid):
                    raise BuildError("source_blob_mismatch")
                seen.add(relative)
                sort_key = name
            items.append((sort_key, entry_mode + b" " + name + b"\0" + bytes.fromhex(oid)))
        return object_id(b"tree", b"".join(item[1] for item in sorted(items)), algorithm)

    result = visit(root, "")
    if expected is not None and seen != set(expected):
        raise BuildError("source_tree_mismatch")
    return result


def verify_tree(source, algorithm, expected_tree, entries=None):
    if tree_id(source, algorithm, entries) != expected_tree:
        raise BuildError("source_tree_mismatch")


def check_worktree(source, algorithm, expected_tree):
    # Informational refusal only: neither the index, ignore rules, attributes nor
    # worktree bytes ever supply build inputs. Even ignored extras are refused.
    try:
        if tree_id(source, algorithm, worktree=True) == expected_tree:
            return
    except (BuildError, OSError, ValueError):
        pass
    raise BuildError("source_not_clean")


def snapshot(source, destination):
    env = git_environment()

    def git(*args):
        return command(["git", "-c", "core.fsmonitor=false", "-c", "core.hooksPath=" + os.devnull,
                        "-c", "core.attributesFile=" + os.devnull, "-c", "protocol.allow=never",
                        "-C", str(source), *args], source, env)

    def git_path(name):
        return source / os.fsdecode(git("rev-parse", "--git-path", name).rstrip(b"\n"))

    # Metadata checks retain the self-contained-store policy. None of the
    # plumbing below applies attributes or invokes clean/smudge/process filters.
    for entry in git("config", "--includes", "--null", "--name-only", "--list").split(b"\0"):
        key = entry.lower()
        if (key == b"extensions.partialclone" or
                (key.startswith(b"remote.") and key.endswith((b".promisor", b".partialclonefilter")))):
            raise BuildError("source_incomplete")
    objects = git_path("objects")
    if (any((objects / "pack").glob("*.promisor")) or
            (objects / "info/alternates").exists()):
        raise BuildError("source_incomplete")
    replacements = git_path("refs/replace")
    grafts = git_path("info/grafts")
    if (grafts.exists() or grafts.is_symlink() or
            (replacements.exists() and any(replacements.iterdir())) or
            git("for-each-ref", "--format=%(refname)", "refs/replace/")):
        raise BuildError("source_history_override")
    algorithm = git("rev-parse", "--show-object-format").decode().strip()
    if algorithm not in ("sha1", "sha256"):
        raise BuildError("unsupported_object_format")

    def read_object(kind, oid):
        try:
            data = git("cat-file", kind.decode("ascii"), oid)
        except BuildError as exc:
            raise BuildError("source_incomplete") from exc
        if object_id(kind, data, algorithm) != oid:
            raise BuildError("source_object_mismatch")
        return data

    try:
        revision = git("rev-parse", "--verify", "HEAD^{commit}").decode().strip()
        version_string(revision)
        committed_tree = git("rev-parse", "--verify", revision + "^{tree}").decode().strip()
        # Verify the commit itself as well as every blob; replacements cannot
        # silently redirect the commit-to-tree binding even on older Git.
        commit = read_object(b"commit", revision)
        if commit.split(b"\n", 1)[0] != b"tree " + committed_tree.encode("ascii"):
            raise BuildError("source_tree_mismatch")
        listing = git("ls-tree", "-r", "-z", "--full-tree", committed_tree)
    except BuildError as exc:
        if str(exc) == "command_failed":
            raise BuildError("source_incomplete") from exc
        raise
    entries = source_entries(listing, algorithm)
    if destination.exists() or destination.is_symlink():
        raise BuildError("snapshot_must_be_new")
    with tempfile.TemporaryDirectory(prefix="w10a-source-", dir=destination.parent) as tmp:
        scratch = Path(tmp) / "source"
        scratch.mkdir()
        links = []
        for relative, (mode, oid) in entries.items():
            path = scratch / relative
            data = read_object(b"blob", oid)
            path.parent.mkdir(parents=True, exist_ok=True)
            if mode == b"120000":
                # Symlinks may refer only to existing entries inside this tree.
                # Validate both lexical containment and the fully resolved chain.
                target = os.fsdecode(data)
                if (not target or "\0" in target or "\\" in target or os.path.isabs(target)
                        or not Path(os.path.abspath(path.parent / target)).is_relative_to(scratch)):
                    raise BuildError("unsafe_source_symlink")
                path.symlink_to(target)
                links.append(path)
            else:
                with path.open("xb") as stream:
                    stream.write(data)
                path.chmod(0o755 if mode == b"100755" else 0o644)
        for path in links:
            try:
                if not path.resolve(strict=True).is_relative_to(scratch):
                    raise BuildError("unsafe_source_symlink")
            except (OSError, RuntimeError, ValueError) as exc:
                raise BuildError("unsafe_source_symlink") from exc
        # Re-read the written bytes and modes, checking every blob and the entire
        # reconstructed tree. No archive, index or worktree hash is trusted.
        verify_tree(scratch, algorithm, committed_tree, entries)
        check_worktree(source, algorithm, committed_tree)
        if git("rev-parse", "--verify", "HEAD^{commit}").decode().strip() != revision:
            raise BuildError("source_changed")
        scratch.rename(destination)
    return revision, committed_tree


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


def environment_record(source, revision, committed_tree, go, env):
    module = check_toolchain(go, source, env)
    goroot = Path(command([go, "env", "GOROOT"], source, env).decode().strip())
    tool_dir = goroot / "pkg/tool/linux_amd64"
    tools = {name: digest_file(path) for name, path in (
        ("go", Path(go)), ("compile", tool_dir / "compile"), ("link", tool_dir / "link"))}
    return {"toolchain": PINNED_GO, "go_mod_minimum": module["Go"], "host": "linux/amd64",
            "target": "linux/amd64", "environment": FIXED_ENV, "tools": tools,
            "flags": build_flags(revision), "source_tree": committed_tree,
            "source_object_format": "sha1" if len(revision) == 40 else "sha256",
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
        recipe = {"recipe_revision": 2, "source_revision": revision,
                  "artifact": dict(summary, version=version), "environment": environment,
                  "recipe": "tools/provisioning/build_binaries.py",
                  "command": "python3 tools/provisioning/build_binaries.py reproduce --offline --source SOURCE --module-cache MODULE_CACHE --output OUTPUT",
                  "inputs": "verified Git object tree at source_revision; pinned local Go; pre-populated modules matching go.mod/go.sum",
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
            revision, committed_tree = snapshot(source, work / "snapshot")
            src = work / "snapshot"
            verify_recipe(src)
            env = build_environment(work / "metadata", cache)
            environment, module, goroot = environment_record(src, revision, committed_tree, go, env)
            notices = module_notices(src, module, cache, goroot)
            command([go, "mod", "verify"], src, env)
            if args.mode == "reproduce":
                binaries, summaries = double_build(src, work / "builds", revision, go, cache, expected_tree=committed_tree)
                write_records(binaries, revision, summaries, environment, notices)
            else:
                binaries = work / "output"
                verify_tree(src, "sha1" if len(revision) == 40 else "sha256", committed_tree)
                build_once(src, binaries, revision, go, cache)
            command([go, "mod", "verify"], src, env)
            binaries.rename(output)
        print(json.dumps({"status": "reproduced" if args.mode == "reproduce" else "built",
                          "revision": revision}, sort_keys=True))
        return 0
    except (BuildError, OSError, ValueError, zipfile.BadZipFile) as exc:
        category = str(exc) if isinstance(exc, BuildError) else "local_input_error"
        print(json.dumps({"status": "failed", "category": category}, sort_keys=True))
        return 1


if __name__ == "__main__":
    sys.exit(main())
