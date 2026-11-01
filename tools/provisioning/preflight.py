#!/usr/bin/env python3
"""Read-only D38 offline prerequisite reporting (Python standard library only).

No ambient configuration, credential lookup, network, subprocesses or installation.
Only the manifest, bundled schema and explicitly declared local bytes are read.
"""
import argparse
import errno
import hashlib
import json
import math
import os
from pathlib import Path, PurePosixPath
import re
import stat
import sys
from urllib.parse import urlsplit


REPO = Path(__file__).resolve().parents[2]
SCHEMA = json.loads((REPO / "artifacts/manifest.schema.json").read_text())
# Includes X1 trust-file and custody-directory input names. This offline
# declaration never reads private trust files; LoadConfig validates them locally.
OPS_INPUTS = SCHEMA["properties"]["site"]["properties"]["ops_inputs"]["items"]["enum"]
CONSUMERS = tuple(c for c in SCHEMA["$defs"]["artifact"]["properties"]["consumer"]["enum"]
                  if c != "dependency")
EXIT_CODES = {"ready": 0, "invalid": 2, "blocked": 3}


def _diagnostic(diagnostics, location, category):
    # Never include input values, unknown property names or exception messages.
    diagnostics.append({"location": location, "category": category})


def _validate(value, rule, location, diagnostics):
    """Evaluate only the JSON Schema vocabulary used by our bundled schema.

    References are local; there is no remote schema resolver or third-party module.
    Semantic checks below are also required; schema validation alone is insufficient.
    """
    if "$ref" in rule:
        rule = SCHEMA["$defs"][rule["$ref"].removeprefix("#/$defs/")]
    types = {"object": dict, "array": list, "string": str, "integer": int, "null": type(None)}
    expected = rule.get("type")
    if expected is not None:
        expected = [expected] if isinstance(expected, str) else expected
        if not any(type(value) is types[t] for t in expected):
            _diagnostic(diagnostics, location, "schema")
            return
    if "const" in rule and (type(value) is not type(rule["const"]) or value != rule["const"]):
        _diagnostic(diagnostics, location, "schema")
        return
    if "enum" in rule and value not in rule["enum"]:
        _diagnostic(diagnostics, location, "schema")
        return
    if isinstance(value, dict):
        properties = rule["properties"]
        if value.keys() - properties.keys():
            _diagnostic(diagnostics, location, "unknown_field")
        for key in rule["required"]:
            if key not in value:
                _diagnostic(diagnostics, location + "/" + key, "required_field")
        for key in sorted(value.keys() & properties.keys()):
            _validate(value[key], properties[key], location + "/" + key, diagnostics)
    elif isinstance(value, list) and "items" in rule:
        if len(value) > rule["maxItems"]:
            _diagnostic(diagnostics, location, "schema")
            return
        if rule.get("uniqueItems") and any(v in value[:i] for i, v in enumerate(value)):
            _diagnostic(diagnostics, location, "schema")
        for i, item in enumerate(value):
            _validate(item, rule["items"], location + "/" + str(i), diagnostics)
    elif isinstance(value, str):
        if (len(value) < rule.get("minLength", 0) or len(value) > rule.get("maxLength", 4096)
                or ("pattern" in rule and re.fullmatch(rule["pattern"], value) is None)):
            _diagnostic(diagnostics, location, "schema")
    elif type(value) is int and value < rule.get("minimum", value):
        _diagnostic(diagnostics, location, "schema")


def _absolute(path):
    return (path.startswith("/") and not path.startswith("//")
            and not any(ord(c) < 32 or ord(c) == 127 for c in path)
            and "\\" not in path and str(PurePosixPath(path)) == path
            and ".." not in PurePosixPath(path).parts)


def _overlap(a, b):
    return a == b or a in b.parents or b in a.parents


def _site_policy(site, artifact_dir, diagnostics):
    first, last = site["worker_vmids"]["first"], site["worker_vmids"]["last"]
    if not 3000 <= first <= last <= 3899:
        _diagnostic(diagnostics, "/site/worker_vmids", "vmid_range")
    limits = site["limits"]
    if (limits["max_workers"] > last - first + 1 or limits["max_large"] > limits["max_workers"]
            or limits["vm101_max_runs"] > 1):
        _diagnostic(diagnostics, "/site/limits", "ops_limits")
    if set(site["ops_inputs"]) != set(OPS_INPUTS):
        _diagnostic(diagnostics, "/site/ops_inputs", "ops_inputs")
    state = site["private_state"]
    directory = PurePosixPath(state["directory"])
    # Lexical declarations only. Never stat/open private state or inspect inventory.
    if (not _absolute(state["directory"]) or len(directory.parts) < 4
            or _overlap(directory, PurePosixPath(REPO))
            or _overlap(directory, PurePosixPath(artifact_dir))):
        _diagnostic(diagnostics, "/site/private_state/directory", "private_state_path")
    for key in ("state_path", "audit_path"):
        if (not _absolute(state[key]) or PurePosixPath(state[key]).parent != directory
                or not _local_path(PurePosixPath(state[key]).name)):
            _diagnostic(diagnostics, "/site/private_state/" + key, "private_state_path")
    if state["state_path"] == state["audit_path"]:
        _diagnostic(diagnostics, "/site/private_state", "private_state_path")


def _local_path(path):
    # Deny escapes and conventional credential names, even within the artifact root.
    parts = path.split("/")
    return (len(path) <= 4096 and all(
        re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9._-]*", part)
        and part.lower() not in {"auth.json", "credentials", "credentials.json", "id_rsa", "id_ed25519"}
        for part in parts))


def _upstream(reference, artifact):
    # Local source identity for the three in-repo binaries only. This is neither
    # a remote locator nor proof of authenticity; the exact revision must agree.
    if reference.startswith("git:"):
        return (artifact["consumer"] in ("homelab-ops-launch", "homelab-ops-mcp", "homelab-run-agent")
                and re.fullmatch(r"git:(?:[a-f0-9]{40}|[a-f0-9]{64})", reference) is not None
                and reference[4:] == artifact["revision"])
    try:
        url = urlsplit(reference)
        return (url.scheme == "https" and bool(url.hostname) and url.username is None
                and url.password is None and not url.query and not url.fragment
                and not any(c.isspace() or ord(c) < 32 for c in reference)
                and "\\" not in reference and url.port in (None, 443))
    except ValueError:
        return False


def _artifact_directory_path(path):
    """Validate the original spelling before making it lexically absolute."""
    path = os.fspath(path)
    parts = path.split("/")
    if parts[0] == "":
        parts = parts[1:]
    while parts and parts[-1] == "":
        parts.pop()
    # Allow an absolute root, dot components and trailing slashes. Never erase
    # a component via '..' before the no-symlink walk can inspect it.
    if (not path or path.startswith("//") or "\\" in path
            or any(ord(c) < 32 or ord(c) == 127 for c in path)
            or any(part in ("", "..") for part in parts)):
        raise ValueError("invalid artifact directory")
    return os.path.abspath(path)


def _directory(path):
    """Open a validated absolute path without following symlinks (Linux contract)."""
    fd = os.open("/", os.O_RDONLY | os.O_DIRECTORY)
    try:
        for part in Path(path).parts[1:]:
            child = os.open(part, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=fd)
            os.close(fd)
            fd = child
        return fd
    except BaseException:
        os.close(fd)
        raise


def _verify_file(root_fd, record, location, diagnostics):
    parent = os.dup(root_fd)
    fd = None
    try:
        parts = record["file"].split("/")
        for part in parts[:-1]:
            child = os.open(part, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=parent)
            os.close(parent)
            parent = child
        fd = os.open(parts[-1], os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK, dir_fd=parent)
        before = os.fstat(fd)
        if not stat.S_ISREG(before.st_mode) or before.st_nlink != 1:
            _diagnostic(diagnostics, location, "artifact_file_type")
            return "invalid"
        digest = hashlib.sha256()
        while True:
            chunk = os.read(fd, 1024 * 1024)
            if not chunk:
                break
            digest.update(chunk)
        after = os.fstat(fd)
        if (before.st_size, before.st_mtime_ns, before.st_ctime_ns) != (
                after.st_size, after.st_mtime_ns, after.st_ctime_ns):
            _diagnostic(diagnostics, location, "artifact_changed")
            return "blocked"
        if digest.hexdigest() != record["sha256"]:
            _diagnostic(diagnostics, location, "digest_mismatch")
            return "blocked"
        return "verified"
    except OSError as exc:
        if exc.errno in (errno.ELOOP, errno.ENOTDIR):
            _diagnostic(diagnostics, location, "artifact_file_type")
            return "invalid"
        _diagnostic(diagnostics, location, "artifact_missing" if exc.errno == errno.ENOENT else "artifact_unreadable")
        return "blocked"
    finally:
        if fd is not None:
            os.close(fd)
        os.close(parent)


def _result(status, diagnostics, plan=None):
    unique = {(d["location"], d["category"]) for d in diagnostics}
    return {"scope": "offline-prerequisites", "status": status,
            "diagnostics": [{"location": loc, "category": cat} for loc, cat in sorted(unique)],
            "plan": plan or [], "requirements": {
                "ops_inputs": sorted(OPS_INPUTS),
                "private_state": {"directory_mode": "0700", "file_mode": "0600", "owner": "service-account"},
                "clean_guest_validation": "required-separately"}}


def evaluate(manifest, artifact_dir):
    """Return deterministic diagnostics and a dependency-ordered verification plan."""
    diagnostics = []
    if sys.platform != "linux":
        return _result("invalid", [{"location": "/verifier", "category": "unsupported_verifier"}])
    _validate(manifest, SCHEMA, "", diagnostics)
    if diagnostics:
        return _result("invalid", diagnostics)
    try:
        artifact_dir = _artifact_directory_path(artifact_dir)
    except (OSError, ValueError):
        _diagnostic(diagnostics, "/artifact_directory", "artifact_directory")
        return _result("invalid", diagnostics)
    _site_policy(manifest["site"], artifact_dir, diagnostics)
    artifacts = manifest["artifacts"]
    indices = {}
    consumers = {}
    records = []
    for i, artifact in enumerate(artifacts):
        loc = "/artifacts/" + str(i)
        if artifact["id"] in indices:
            _diagnostic(diagnostics, loc, "duplicate_artifact")
        indices[artifact["id"]] = i
        consumer = artifact["consumer"]
        if consumer != "dependency" and consumer in consumers:
            _diagnostic(diagnostics, loc, "duplicate_consumer")
        consumers[consumer] = i
        local = [(artifact, loc)] if artifact["file"] is not None else []
        if artifact["build_recipe"] is not None:
            local.append((artifact["build_recipe"], loc + "/build_recipe"))
        if artifact["provenance"] is not None:
            provenance = artifact["provenance"]
            local.append((provenance["notice"], loc + "/provenance/notice"))
            if not _upstream(provenance["upstream"], artifact):
                _diagnostic(diagnostics, loc + "/provenance/upstream", "upstream_reference")
        for record, location in local:
            if not _local_path(record["file"]):
                _diagnostic(diagnostics, location + "/file", "artifact_path")
        records.append(local)
    # All dependencies must contribute to a required consumer. Unused entries
    # cannot silently smuggle in ignored configuration or unverified artifacts.
    reachable = set()
    todo = [i for i, a in enumerate(artifacts) if a["consumer"] != "dependency"]
    while todo:
        i = todo.pop()
        if i in reachable:
            continue
        reachable.add(i)
        todo.extend(indices[d] for d in artifacts[i]["requires"] if d in indices)
    for i in set(range(len(artifacts))) - reachable:
        _diagnostic(diagnostics, "/artifacts/" + str(i), "unused_artifact")
    if diagnostics:
        return _result("invalid", diagnostics)
    for consumer in CONSUMERS:
        if consumer not in consumers:
            category = {"homelab-run-agent": "runner_absent",
                        "hermes-environment": "hermes_environment_unresolved",
                        "hermes-launcher": "hermes_launcher_unresolved"}.get(consumer, "consumer_absent")
            _diagnostic(diagnostics, "/artifacts", category)
    try:
        root_fd = _directory(artifact_dir)
    except (OSError, ValueError):
        _diagnostic(diagnostics, "/artifact_directory", "artifact_directory")
        return _result("invalid", diagnostics)
    plan = []
    statuses = {}
    invalid = False
    remaining = set(range(len(artifacts)))
    try:
        while remaining:
            available = sorted(i for i in remaining if all(
                d not in indices or indices[d] not in remaining for d in artifacts[i]["requires"]))
            if not available:
                for i in sorted(remaining):
                    _diagnostic(diagnostics, "/artifacts/" + str(i), "dependency_cycle")
                available = sorted(remaining)
            for i in available:
                artifact = artifacts[i]
                loc = "/artifacts/" + str(i)
                unresolved = (artifact["status"] == "unresolved" or any(
                    artifact[k] is None for k in ("version", "revision", "file", "sha256", "build_recipe", "provenance")))
                state = "verified"
                if unresolved:
                    state = "unresolved"
                    _diagnostic(diagnostics, loc, "unresolved_metadata")
                    category = {"hermes-environment": "hermes_environment_unresolved",
                                "hermes-launcher": "hermes_launcher_unresolved",
                                "homelab-run-agent": "runner_unresolved"}.get(artifact["consumer"])
                    if category:
                        _diagnostic(diagnostics, loc, category)
                elif (artifact["consumer"] == "hermes-launcher"
                      and ("hermes-environment" not in consumers
                           or artifacts[consumers["hermes-environment"]]["id"] not in artifact["requires"])):
                    state = "blocked"
                    _diagnostic(diagnostics, loc, "hermes_environment_dependency")
                elif any(d not in indices or statuses.get(indices[d]) != "verified" for d in artifact["requires"]):
                    state = "blocked"
                    _diagnostic(diagnostics, loc, "dependency_unresolved")
                else:
                    for record, location in records[i]:
                        checked = _verify_file(root_fd, record, location, diagnostics)
                        invalid = invalid or checked == "invalid"
                        if checked != "verified":
                            state = "blocked"
                statuses[i] = state
                plan.append({"location": loc, "consumer": artifact["consumer"], "status": state})
                remaining.remove(i)
    finally:
        os.close(root_fd)
    return _result("invalid" if invalid else "blocked" if diagnostics else "ready", diagnostics, plan)


class _InputError(ValueError):
    pass


class _Parser(argparse.ArgumentParser):
    def error(self, message):
        raise _InputError()


def _object(pairs):
    result = {}
    for key, value in pairs:
        if key in result:
            raise _InputError()
        result[key] = value
    return result


def _number(raw):
    value = float(raw)
    if not math.isfinite(value):
        raise _InputError()
    return value


def _nonfinite(raw):
    raise _InputError()


def main(argv=None):
    parser = _Parser(description=__doc__, allow_abbrev=False)
    parser.add_argument("--offline", action="store_true", required=True)
    parser.add_argument("--manifest", required=True)
    parser.add_argument("--artifact-dir", required=True)
    try:
        args = parser.parse_args(argv)
    except _InputError:
        result = _result("invalid", [{"location": "/arguments", "category": "arguments"}])
    else:
        try:
            if sys.platform != "linux":
                result = evaluate(None, args.artifact_dir)
                print(json.dumps(result, sort_keys=True, separators=(",", ":")))
                return EXIT_CODES[result["status"]]
            # Explicit manifest input only; bounded and no special files/symlinks.
            fd = os.open(args.manifest, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
            with os.fdopen(fd, "rb") as stream:
                if not stat.S_ISREG(os.fstat(stream.fileno()).st_mode):
                    raise _InputError()
                payload = stream.read(1024 * 1024 + 1)
            if len(payload) > 1024 * 1024:
                raise _InputError()
            manifest = json.loads(payload, object_pairs_hook=_object,
                                  parse_constant=_nonfinite,
                                  parse_float=_number)
            result = evaluate(manifest, args.artifact_dir)
        except (OSError, ValueError, RecursionError):
            result = _result("invalid", [{"location": "/manifest", "category": "manifest_input"}])
    print(json.dumps(result, sort_keys=True, separators=(",", ":")))
    return EXIT_CODES[result["status"]]


if __name__ == "__main__":
    sys.exit(main())
