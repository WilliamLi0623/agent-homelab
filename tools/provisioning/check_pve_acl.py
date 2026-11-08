#!/usr/bin/env python3
"""Offline, value-free comparison of explicitly supplied PVE ACL evidence.

Linux, Python stdlib only. No network, subprocess, environment configuration,
credential lookup or writes. These candidate schemas are NOT live PVE evidence.
"""
import argparse
import json
import os
import re
import stat
import sys


MAX_BYTES = 1024 * 1024
MAX_AGE = 90 * 86400
NEVER = (
    "Permissions.Modify", "VM.Config.Disk", "VM.Config.Network", "VM.Config.CPU",
    "VM.Config.Memory", "VM.Config.HWType", "VM.Console", "VM.Monitor",
    "VM.Snapshot*", "Datastore.Allocate",
)
# Pin the entire versioned contract, including documentation-only conditions.
# Neither the private binding nor a modified sheet can approve more privileges.
SHEET = {
    "schema_version": 1,
    "alias": "PVE-TOKEN-A",
    "status": "candidate-until-pinned-PVE-I3-I4",
    "paths": [
        {"path": "/vms", "propagate": 1, "privileges": ["VM.Audit"]},
        {"path": "/pool/<worker-pool>", "propagate": 1,
         "privileges": ["VM.Allocate", "VM.Config.Options", "VM.PowerMgmt", "VM.Audit"]},
        {"path": "/vms/<standard-template>", "propagate": 1,
         "privileges": ["VM.Clone", "VM.Audit"]},
        {"path": "/storage/<worker-storage>", "propagate": 1,
         "privileges": ["Datastore.AllocateSpace"]},
    ],
    "optional_paths": [
        {"path": "<bridge>", "propagate": 1, "privileges": ["SDN.Use"],
         "status": "to-verify", "enabled": False},
    ],
    "never_granted": list(NEVER),
    "conditional_privileges": [
        {"privilege": "Pool.Allocate", "condition": "I3-proof-and-owner-sign-off",
         "enabled": False},
        {"privilege": "Sys.*", "condition": "I3-own-task-read-only-and-owner-sign-off",
         "enabled": False},
    ],
    "identity": {"realm": "pve", "enable": 1, "privsep": 1,
                 "password_login": False, "user_acls_equal_token_acls": True,
                 "max_expiry_days": 90},
    "limits": {"MAX_LARGE": 0},
    "other_guest_permissions": ["VM.Audit"],
    "forbidden_acl_roots": ["/", "/nodes", "/sdn", "/access"],
}
CHECKS = (
    "input_files", "sheet", "binding", "token_identity", "privsep", "token_expiry",
    "user_identity", "user_enabled", "user_expiry", "no_password_hint", "no_group_hint",
    "census", "worker_pool", "standard_template", "worker_storage", "other_guests",
    "bridge_disabled", "effective_exact", "acl_equal", "acl_exact",
)
CATEGORIES = frozenset((
    "usage", "unsupported_platform", "input_file", "input_size", "input_changed",
    "json", "duplicate_key", "shape", "sheet", "binding", "bridge_unverified",
    "user_realm", "token_identity", "privsep", "token_expiry", "user_identity",
    "user_disabled", "user_expiry", "user_groups", "never_granted", "owner_review_required",
    "effective_path", "effective_mismatch", "protected_scope", "acl_path", "acl_equality",
    "acl_mismatch", "duplicate_record", "role_reference", "internal",
))


class Refusal(Exception):
    def __init__(self, category):
        # Even unexpected internal callers cannot turn exception text into output.
        self.category = category if category in CATEGORIES else "internal"
        super().__init__(self.category)


def require(condition, category):
    if not condition:
        raise Refusal(category)


def fields(value, required, optional=()):
    require(type(value) is dict, "shape")
    require(set(required) <= value.keys() <= set(required) | set(optional), "shape")


def integer(value, low=0, high=2**53 - 1):
    require(type(value) is int and low <= value <= high, "shape")


def text(value, pattern=r"[A-Za-z0-9][A-Za-z0-9_.@!:+/-]{0,255}"):
    require(type(value) is str and re.fullmatch(pattern, value) is not None, "shape")


def records(value):
    require(type(value) is list, "shape")
    return value


def unique_object(pairs):
    obj = {}
    for key, value in pairs:
        require(key not in obj, "duplicate_key")
        obj[key] = value
    return obj


def nonfinite(_):
    raise Refusal("json")


def snapshot(info):
    return (info.st_dev, info.st_ino, info.st_size, info.st_mode, info.st_uid,
            info.st_gid, info.st_nlink, info.st_mtime_ns, info.st_ctime_ns)


def read_json(path):
    """Walk each component without symlinks; check and read the same descriptor."""
    parent = leaf = None
    try:
        # Validate before abspath: never normalize away a symlink/.. component.
        require(type(path) is str and path and not path.startswith("//")
                and "\\" not in path and all(ord(c) >= 32 and ord(c) != 127 for c in path)
                and all(p not in ("", ".", "..") for p in path.lstrip("/").split("/")),
                "input_file")
        parts = os.path.abspath(path).split("/")[1:]
        directory_flags = os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW | os.O_CLOEXEC
        parent = os.open("/", directory_flags)
        for part in parts[:-1]:
            child = os.open(part, directory_flags, dir_fd=parent)
            os.close(parent)
            parent = child
        leaf = os.open(parts[-1], os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK | os.O_CLOEXEC,
                       dir_fd=parent)
        before = os.fstat(leaf)
        require(stat.S_ISREG(before.st_mode) and before.st_nlink == 1, "input_file")
        require(before.st_size <= MAX_BYTES, "input_size")
        chunks = []
        size = 0
        while True:
            chunk = os.read(leaf, min(65536, MAX_BYTES + 1 - size))
            if not chunk:
                break
            chunks.append(chunk)
            size += len(chunk)
            require(size <= MAX_BYTES, "input_size")
        after = os.fstat(leaf)
        require(snapshot(before) == snapshot(after) and size == before.st_size, "input_changed")
        try:
            return json.loads(b"".join(chunks).decode("utf-8"), object_pairs_hook=unique_object,
                              parse_constant=nonfinite)
        except (ValueError, UnicodeError, RecursionError):
            raise Refusal("json") from None
    except OSError:
        raise Refusal("input_file") from None
    finally:
        if leaf is not None:
            os.close(leaf)
        if parent is not None:
            os.close(parent)


def bound_policy(sheet, binding):
    # JSON comparison distinguishes booleans from integer flags, unlike dict ==.
    require(json.dumps(sheet, sort_keys=True) == json.dumps(SHEET, sort_keys=True), "sheet")
    fields(binding, ("schema_version", "user_id", "token_id", "placeholders"))
    integer(binding["schema_version"], 1, 1)
    text(binding["user_id"], r"[A-Za-z0-9][A-Za-z0-9_.-]{0,63}@[A-Za-z0-9_.-]{1,64}")
    require(binding["user_id"].endswith("@pve"), "user_realm")
    text(binding["token_id"], r"[A-Za-z0-9][A-Za-z0-9_.-]{0,63}")
    placeholders = binding["placeholders"]
    require(type(placeholders) is dict and set(placeholders) == {
        "<worker-pool>", "<standard-template>", "<worker-storage>", "<bridge>"}, "binding")
    for key in ("<worker-pool>", "<worker-storage>"):
        value = placeholders[key]
        require(type(value) is str and re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9_-]{0,95}", value),
                "binding")
    require(placeholders["<standard-template>"] == "3900", "binding")
    require(placeholders["<bridge>"] is None, "bridge_unverified")
    expected = {}
    for entry in sheet["paths"]:
        path = entry["path"]
        for key, value in placeholders.items():
            if value is not None:
                path = path.replace(key, value)
        expected[path] = dict.fromkeys(entry["privileges"], entry["propagate"])
    return expected


def check_identity(binding, tokens, users, now):
    for token in records(tokens):
        fields(token, ("tokenid", "privsep", "expire"), ("comment",))
        text(token["tokenid"])
        integer(token["privsep"], 0, 1)
        integer(token["expire"])
        if "comment" in token:
            require(type(token["comment"]) is str, "shape")
    require(len(tokens) == 1 and tokens[0]["tokenid"] == binding["token_id"], "token_identity")
    token = tokens[0]
    require(token["privsep"] == 1, "privsep")
    require(now < token["expire"] <= now + MAX_AGE, "token_expiry")
    selected = []
    seen = set()
    # Raw cluster-wide exports may contain unrelated users. Validate every
    # row before selecting the bound identity; no other user's grants apply.
    for user in records(users):
        fields(user, ("userid", "enable", "expire"), ("groups", "comment", "email", "realm-type"))
        text(user["userid"])
        integer(user["enable"], 0, 1)
        integer(user["expire"])
        for field in ("groups", "comment", "email", "realm-type"):
            if field in user:
                require(type(user[field]) is str, "shape")
        require(user["userid"] not in seen, "user_identity")
        seen.add(user["userid"])
        if user["userid"] == binding["user_id"]:
            selected.append(user)
    require(len(selected) == 1, "user_identity")
    user = selected[0]
    require(user.get("realm-type", "pve") == "pve", "user_realm")
    require(user["enable"] == 1, "user_disabled")
    require(user["expire"] == 0 or user["expire"] >= token["expire"], "user_expiry")
    require(user.get("groups", "") == "", "user_groups")
    # No password field is accepted. Absence of a hint is NOT proof that no
    # password exists; that fact requires separate owner evidence at L1.


def privilege_policy(privileges):
    for privilege in privileges:
        require(privilege not in NEVER and not privilege.startswith("VM.Snapshot"), "never_granted")
        require(privilege != "Pool.Allocate" and not privilege.startswith("Sys."), "owner_review_required")


def path_policy(path, privileges, expected, category):
    if path in expected:
        return
    if re.fullmatch(r"/vms/[1-9][0-9]{0,8}", path):
        require(set(privileges) == {"VM.Audit"}, "protected_scope")
        return
    # Includes all protected roots, their descendants and every unlisted scope.
    raise Refusal(category)


def check_effective(permissions, expected):
    require(type(permissions) is dict, "shape")
    for path, privileges in permissions.items():
        text(path, r"/[A-Za-z0-9_./-]{0,255}")
        require(type(privileges) is dict, "shape")
        for privilege, flag in privileges.items():
            text(privilege, r"[A-Za-z][A-Za-z0-9_.-]{0,95}")
            integer(flag, 0, 1)
        # A zero is a non-propagating grant, NOT a denial; never filter it out.
        privilege_policy(privileges)
    for path, privileges in permissions.items():
        path_policy(path, privileges, expected, "effective_path")
        require(privileges == expected.get(path, {"VM.Audit": 1}), "effective_mismatch")
    require(expected.keys() <= permissions.keys(), "effective_mismatch")


def check_acls(binding, acls, roles, expected):
    role_map = {}
    for role in records(roles):
        fields(role, ("roleid", "privs"), ("special",))
        if "special" in role:
            integer(role["special"], 0, 1)
        text(role["roleid"])
        require(type(role["privs"]) is str, "shape")
        privileges = role["privs"].split(",") if role["privs"] else []
        for privilege in privileges:
            text(privilege, r"[A-Za-z][A-Za-z0-9_.-]{0,95}")
        require(len(set(privileges)) == len(privileges), "duplicate_record")
        require(role["roleid"] not in role_map, "duplicate_record")
        role_map[role["roleid"]] = set(privileges)
    assignments = {"user": set(), "token": set()}
    grants = {"user": {}, "token": {}}
    seen = set()
    for acl in records(acls):
        fields(acl, ("path", "propagate", "roleid", "type", "ugid"))
        text(acl["path"], r"/[A-Za-z0-9_./-]{0,255}")
        integer(acl["propagate"], 0, 1)
        text(acl["roleid"])
        require(acl["type"] in ("user", "token", "group"), "shape")
        text(acl["ugid"])
        key = tuple(acl[field] for field in ("path", "propagate", "roleid", "type", "ugid"))
        require(key not in seen, "duplicate_record")
        seen.add(key)
        require(acl["roleid"] in role_map, "role_reference")
        kind = acl["type"]
        identity = binding["user_id"] + ("!" + binding["token_id"] if kind == "token" else "")
        if kind == "group" or acl["ugid"] != identity:
            continue
        privileges = role_map[acl["roleid"]]
        privilege_policy(privileges)
        path_policy(acl["path"], privileges, expected, "acl_path")
        assignments[kind].add((acl["path"], acl["propagate"], acl["roleid"]))
        flags = grants[kind].setdefault(acl["path"], {})
        for privilege in privileges:
            require(privilege not in flags or flags[privilege] == acl["propagate"], "acl_mismatch")
            flags[privilege] = acl["propagate"]
    require(assignments["user"] == assignments["token"], "acl_equality")
    for kind in ("user", "token"):
        require(expected.keys() <= grants[kind].keys(), "acl_mismatch")
        for path, privileges in grants[kind].items():
            require(privileges == expected.get(path, {"VM.Audit": 1}), "acl_mismatch")


class Parser(argparse.ArgumentParser):
    def error(self, message):
        raise Refusal("usage")


class Once(argparse.Action):
    def __call__(self, parser, namespace, values, option_string=None):
        require(getattr(namespace, self.dest, None) is None, "usage")
        setattr(namespace, self.dest, values)


def main(argv=None):
    receipt = {"alias": "PVE-TOKEN-A", "ok": False, "categories": [],
               "checks": dict.fromkeys(CHECKS, False),
               "counts": {"effective_paths": 0, "unrelated_users": 0}}
    code = 1
    try:
        parser = Parser(prog="check-pve-acl", add_help=False, allow_abbrev=False)
        names = ("sheet", "binding", "permissions", "tokens", "users", "acls", "roles")
        for name in (*names, "now"):
            parser.add_argument("--" + name, required=True, action=Once)
        args = parser.parse_args(argv)
        require(re.fullmatch(r"[1-9][0-9]{0,15}", args.now) is not None, "usage")
        now = int(args.now)
        require(sys.platform == "linux", "unsupported_platform")
        inputs = {name: read_json(getattr(args, name)) for name in names}
        receipt["checks"]["input_files"] = True
        expected = bound_policy(inputs["sheet"], inputs["binding"])
        check_identity(inputs["binding"], inputs["tokens"], inputs["users"], now)
        check_effective(inputs["permissions"], expected)
        check_acls(inputs["binding"], inputs["acls"], inputs["roles"], expected)
        receipt["checks"] = dict.fromkeys(CHECKS, True)
        receipt["counts"]["effective_paths"] = len(inputs["permissions"])
        receipt["counts"]["unrelated_users"] = len(inputs["users"]) - 1
        receipt["ok"] = True
        code = 0
    except Refusal as exc:
        receipt["categories"] = [exc.category]
        code = 2 if exc.category == "usage" else 1
    except Exception:
        # A new interpreter/OS/parser failure must never expose input values,
        # exception messages, argv, paths or a traceback. No retry and no writes.
        receipt["categories"] = ["internal"]
    print(json.dumps(receipt, sort_keys=True, separators=(",", ":")))
    return code


if __name__ == "__main__":
    sys.exit(main())
