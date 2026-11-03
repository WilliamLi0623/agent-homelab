#!/usr/bin/env python3
"""Offline, read-only W12 template evidence checks (Linux; Python stdlib only).

Explicit inputs only. Never execute rootfs content, invoke sshd/systemd, read
ambient configuration, follow links, write files, or contact a network service.
The only links interpreted as policy data are masks and wants/requires/upholds entries.
"""
import argparse
from contextlib import contextmanager
import hashlib
import json
import os
import re
import stat
import sys


MAX_BYTES = 1024 * 1024
MAX_ENTRIES = 200000
MAX_DEPTH = 128
DIRECTORY_FLAGS = (os.O_RDONLY | getattr(os, "O_DIRECTORY", 0)
                   | getattr(os, "O_NOFOLLOW", 0) | getattr(os, "O_CLOEXEC", 0))
FILE_FLAGS = (os.O_RDONLY | getattr(os, "O_NOFOLLOW", 0)
              | getattr(os, "O_NONBLOCK", 0) | getattr(os, "O_CLOEXEC", 0))
AUTHORIZED_KEYS = "/etc/homelab-worker/authorized_keys"
DROPIN = "/etc/ssh/sshd_config.d/10-homelab-worker.conf"
SKELETON_PATH = os.path.join(os.path.dirname(os.path.dirname(os.path.dirname(
    os.path.abspath(__file__)))), "deploy/worker/sshd_config.d/10-homelab-worker.conf.example")
SKELETON_SHA256 = "451d7c10161e7fffc272658f99b048374c59a9fc9fc802c5c9f8e8a4e0e77e32"
REQUIRED = {
    "authenticationmethods": "publickey", "pubkeyauthentication": "yes",
    "passwordauthentication": "no", "kbdinteractiveauthentication": "no",
    "hostbasedauthentication": "no", "gssapiauthentication": "no",
    "kerberosauthentication": "no", "permitemptypasswords": "no", "usepam": "no",
    "permituserenvironment": "no", "permituserrc": "no",
    "authorizedkeysfile": AUTHORIZED_KEYS, "authorizedkeyscommand": "none",
    "authorizedprincipalsfile": "none", "authorizedprincipalscommand": "none",
    "trustedusercakeys": "none", "permittty": "no", "disableforwarding": "yes",
    "permittunnel": "no", "exposeauthinfo": "no", "strictmodes": "yes",
}
# Closed candidate grammar for other fields in a complete sshd -T capture.
# These fields are parsed, not relied upon as proof of an additional policy.
# Pinned sshd output compatibility is OPEN until the owner's S0-R rehearsal.
OPTIONAL = {}
for _key in ("port logingracetime maxauthtries maxsessions clientaliveinterval "
             "clientalivecountmax streamlocalbindmask rekeylimit").split():
    OPTIONAL[_key] = r"[0-9]+(?: [0-9]+)?"
for _key in ("ignorerhosts ignoreuserknownhosts hostbasedusesnamefrompacketonly "
             "gssapicleanupcredentials gssapistrictacceptorcheck gssapikeyexchange "
             "gssapistorecredentialsonrekey kerberosorlocalpasswd kerberosticketcleanup "
             "kerberosgetafstoken usedns printmotd printlastlog x11forwarding "
             "x11uselocalhost tcpkeepalive permitopen "
             "permitlisten allowagentforwarding fingerprinthash gatewayports "
             "allowtcpforwarding allowstreamlocalforwarding streamlocalbindunlink "
             "pubkeyauthoptions loglevel syslogfacility permitrootlogin compression "
             "addressfamily ipqos maxstartups persourcemaxstartups persourcenetblocksize "
             "persourcepenalties persourcepenaltyexemptlist unusedconnectiontimeout "
             "channeltimeout xauthlocation x11displayoffset pidfile modulifile "
             "authorizedkeyscommanduser authorizedprincipalscommanduser hostkeyagent "
             "hostkeyalgorithms hostbasedacceptedalgorithms pubkeyacceptedalgorithms "
             "casignaturealgorithms kexalgorithms ciphers macs revokedkeys securitykeyprovider "
             "versionaddendum banner logverbose debianbanner gssapikexalgorithms "
             "allowusers denyusers allowgroups denygroups requiredrsasize "
             "chrootdirectory hostcertificate pamservicename refuseconnection "
             "sshdauthpath sshdsessionpath").split():
    OPTIONAL[_key] = r"[A-Za-z0-9@+._:/,*?!=%\[\]-]+(?: [A-Za-z0-9@+._:/,*?!=%\[\]-]+)*"
OPTIONAL.update(hostkey=r"/[A-Za-z0-9_./-]+", listenaddress=r"[A-Za-z0-9.:%\[\]-]+",
                subsystem=r"[A-Za-z0-9_.-]+ (?:/[A-Za-z0-9_./-]+|internal-sftp)(?: [A-Za-z0-9_./-]+)*")
REPEATED = frozenset(("hostkey", "listenaddress", "subsystem"))
CATEGORIES = frozenset((
    "usage", "unsupported_platform", "input_file", "input_size", "input_changed",
    "binding", "skeleton", "tree_file", "tree_changed", "tree_limit",
    "socket_mask", "service_mask", "socket_wants", "host_key", "authorized_keys",
    "credential", "tools", "account", "home", "sshrc", "dropin",
    "capture_shape", "capture_policy", "internal",
))


class Refusal(Exception):
    def __init__(self, category):
        self.category = category if category in CATEGORIES else "internal"
        super().__init__(self.category)


def require(condition, category):
    if not condition:
        raise Refusal(category)


def snapshot(info):
    return (info.st_dev, info.st_ino, info.st_size, info.st_mode, info.st_uid,
            info.st_gid, info.st_nlink, info.st_mtime_ns, info.st_ctime_ns)


def literal_path(path, category, absolute=False):
    # Check before abspath: never erase a symlink/.. component by normalization.
    require(type(path) is str and 0 < len(path) <= 4096
            and not path.startswith("//") and "\\" not in path
            and all(32 <= ord(c) < 127 for c in path)
            and all(p not in ("", ".", "..") for p in path.lstrip("/").split("/"))
            and (not absolute or path.startswith("/")), category)
    return path


@contextmanager
def directory(start, parts, category, trusted=False, check_changes=True):
    """Hold directory descriptors throughout the check; never resolve symlinks."""
    held = []
    try:
        fd = start
        for part in (None, *parts):
            fd = os.dup(start) if part is None else os.open(part, DIRECTORY_FLAGS, dir_fd=fd)
            try:
                info = os.fstat(fd)
            except BaseException:
                os.close(fd)
                raise
            held.append((fd, info))
            require(stat.S_ISDIR(info.st_mode), category)
            if trusted:
                require(info.st_uid == 0 and not info.st_mode & 0o7022, category)
        yield fd
        if check_changes:
            for handle, before in held:
                require(snapshot(before) == snapshot(os.fstat(handle)), "tree_changed")
    except OSError:
        raise Refusal(category) from None
    finally:
        for handle, _ in held:
            os.close(handle)


@contextmanager
def external_directory(path):
    literal_path(path, "input_file")
    start = None
    try:
        start = os.open("/", DIRECTORY_FLAGS)
        # Sibling creation under /tmp or an evidence parent changes its directory
        # metadata, not the opened evidence. Hold descriptors for safe traversal
        # but do not require unrelated external ancestors to be quiescent.
        with directory(start, os.path.abspath(path).split("/")[1:], "input_file",
                       check_changes=False) as fd:
            yield fd
    except OSError:
        raise Refusal("input_file") from None
    finally:
        if start is not None:
            os.close(start)


def read_file(parent, name, category, changed, owner=None, mode=None):
    leaf = None
    try:
        leaf = os.open(name, FILE_FLAGS, dir_fd=parent)
        before = os.fstat(leaf)
        require(stat.S_ISREG(before.st_mode) and before.st_nlink == 1
                and not before.st_mode & 0o7000, category)
        require(owner is None or before.st_uid == owner, category)
        require(mode is None or stat.S_IMODE(before.st_mode) == mode, category)
        require(before.st_size <= MAX_BYTES, "input_size")
        chunks, size = [], 0
        while True:
            chunk = os.read(leaf, min(65536, MAX_BYTES + 1 - size))
            if not chunk:
                break
            chunks.append(chunk)
            size += len(chunk)
            require(size <= MAX_BYTES, "input_size")
        require(snapshot(before) == snapshot(os.fstat(leaf)) and size == before.st_size, changed)
        return b"".join(chunks)
    except OSError:
        raise Refusal(category) from None
    finally:
        if leaf is not None:
            os.close(leaf)


def read_external(path):
    literal_path(path, "input_file")
    parent, name = os.path.split(os.path.abspath(path))
    # The root directory itself is allowed here, but never as a supplied rootfs.
    if parent == "/":
        fd = os.open("/", DIRECTORY_FLAGS)
        try:
            return read_file(fd, name, "input_file", "input_changed")
        finally:
            os.close(fd)
    with external_directory(parent) as fd:
        return read_file(fd, name, "input_file", "input_changed")


def unique_object(pairs):
    value = {}
    for key, item in pairs:
        require(key not in value, "binding")
        value[key] = item
    return value


def nonfinite(_):
    raise Refusal("binding")


def binding_policy(payload):
    try:
        binding = json.loads(payload.decode("utf-8"), object_pairs_hook=unique_object,
                             parse_constant=nonfinite)
    except (ValueError, UnicodeError, RecursionError):
        raise Refusal("binding") from None
    require(type(binding) is dict and set(binding) == {"schema_version", "placeholders"}
            and type(binding["schema_version"]) is int and binding["schema_version"] == 1, "binding")
    values = binding["placeholders"]
    require(type(values) is dict and set(values) == {"<run-account>", "<worker-tools>"}, "binding")
    account, tools = values["<run-account>"], values["<worker-tools>"]
    require(type(account) is str and re.fullmatch(r"[a-z_][a-z0-9_-]{0,31}", account)
            and account != "root", "binding")
    literal_path(tools, "binding", absolute=True)
    require(re.fullmatch(r"/[A-Za-z0-9_./-]+/homelab-worker-tools", tools), "binding")
    return account, tools


def reviewed_dropin(account, tools):
    skeleton = read_external(SKELETON_PATH)
    require(hashlib.sha256(skeleton).hexdigest() == SKELETON_SHA256, "skeleton")
    return skeleton.replace(b"<run-account>", account.encode("ascii")).replace(
        b"<worker-tools>", tools.encode("ascii"))


def tree_read(root, path, category, mode=0o644):
    parts = path.lstrip("/").split("/")
    with directory(root, parts[:-1], category, trusted=True) as fd:
        return read_file(fd, parts[-1], category, "tree_changed", owner=0, mode=mode)


def run_home(passwd, account):
    try:
        text = passwd.decode("ascii")
    except UnicodeError:
        raise Refusal("account") from None
    require(text.endswith("\n") and all(c == "\n" or 32 <= ord(c) < 127 for c in text), "account")
    selected, names = [], set()
    for line in text.splitlines():
        fields = line.split(":")
        require(len(fields) == 7 and fields[0] not in names
                and re.fullmatch(r"[a-z_][a-z0-9_-]{0,31}", fields[0])
                and all(re.fullmatch(r"(?:0|[1-9][0-9]{0,9})", v) for v in fields[2:4]), "account")
        names.add(fields[0])
        if fields[0] == account:
            selected.append(fields)
    require(len(selected) == 1, "account")
    fields = selected[0]
    require(fields[2] != "0" and fields[6] == "/bin/sh", "account")
    return literal_path(fields[5], "account", absolute=True)


def mask(root, unit, category):
    try:
        with directory(root, ["etc", "systemd", "system"], category, trusted=True) as fd:
            before = os.stat(unit, dir_fd=fd, follow_symlinks=False)
            require(stat.S_ISLNK(before.st_mode) and before.st_uid == 0, category)
            require(os.readlink(unit, dir_fd=fd) == "/dev/null", category)
            require(snapshot(before) == snapshot(os.stat(unit, dir_fd=fd, follow_symlinks=False)),
                    "tree_changed")
    except OSError:
        raise Refusal(category) from None


def scan_tree(root, home):
    """Bounded metadata census. Unrelated symlinks remain opaque leaf entries."""
    remaining = MAX_ENTRIES
    root_device = os.fstat(root).st_dev
    home_dirty = False

    def scan(fd, parts):
        nonlocal remaining, home_dirty
        require(len(parts) <= MAX_DEPTH, "tree_limit")
        before = os.fstat(fd)
        names = []
        with os.scandir(fd) as entries:
            for entry in entries:
                remaining -= 1
                require(remaining >= 0, "tree_limit")
                names.append(entry.name)
        for name in sorted(names):
            child_parts = (*parts, name)
            path = "/" + "/".join(child_parts)
            info = os.stat(name, dir_fd=fd, follow_symlinks=False)
            if parts == ("etc", "ssh"):
                require(not name.startswith("ssh_host_"), "host_key")
            require(path != AUTHORIZED_KEYS, "authorized_keys")
            if path.startswith(home + "/"):
                require(name not in ("authorized_keys", "authorized_keys2"), "authorized_keys")
                home_dirty = True
            require(path not in ("/etc/homelab-worker/credential.env", "/etc/homelab-worker/pins.env"),
                    "credential")
            require(path != "/etc/ssh/sshrc", "sshrc")
            if name.endswith((".wants", ".requires", ".upholds")):
                require(stat.S_ISDIR(info.st_mode), "socket_wants")
            if parts and parts[-1].endswith((".wants", ".requires", ".upholds")):
                require(name != "ssh.socket", "socket_wants")
                if stat.S_ISLNK(info.st_mode):
                    target = os.readlink(name, dir_fd=fd)
                    require(target.rsplit("/", 1)[-1] != "ssh.socket", "socket_wants")
            if stat.S_ISDIR(info.st_mode):
                child = os.open(name, DIRECTORY_FLAGS, dir_fd=fd)
                try:
                    require(snapshot(info) == snapshot(os.fstat(child)), "tree_changed")
                    require(info.st_dev == root_device, "tree_file")
                    scan(child, child_parts)
                finally:
                    os.close(child)
            require(snapshot(info) == snapshot(os.stat(name, dir_fd=fd, follow_symlinks=False)),
                    "tree_changed")
        require(snapshot(before) == snapshot(os.fstat(fd)), "tree_changed")

    try:
        scan(root, ())
    except OSError:
        raise Refusal("tree_file") from None
    require(not home_dirty, "home")


def check_tree(root, account, tools, expected_dropin):
    # The tool is checked as data, never executed or claimed to be a pinned ELF.
    parts = tools[1:].split("/")
    with directory(root, parts[:-1], "tools", trusted=True) as fd:
        leaf = None
        try:
            leaf = os.open(parts[-1], FILE_FLAGS, dir_fd=fd)
            before = os.fstat(leaf)
            require(stat.S_ISREG(before.st_mode) and before.st_uid == 0
                    and stat.S_IMODE(before.st_mode) == 0o755 and before.st_nlink == 1, "tools")
            require(snapshot(before) == snapshot(os.fstat(leaf)), "tree_changed")
        except OSError:
            raise Refusal("tools") from None
        finally:
            if leaf is not None:
                os.close(leaf)
    home = run_home(tree_read(root, "/etc/passwd", "account"), account)
    require(tree_read(root, DROPIN, "dropin") == expected_dropin, "dropin")
    with directory(root, ["etc", "homelab-worker"], "authorized_keys", trusted=True):
        pass
    with directory(root, home[1:].split("/"), "home", trusted=True):
        pass
    mask(root, "ssh.socket", "socket_mask")
    mask(root, "ssh.service", "service_mask")
    scan_tree(root, home)


def check_capture(payload, tools):
    try:
        text = payload.decode("ascii")
    except UnicodeError:
        raise Refusal("capture_shape") from None
    require(text and text.endswith("\n")
            and all(c == "\n" or 32 <= ord(c) < 127 for c in text), "capture_shape")
    required = dict(REQUIRED, forcecommand=tools + " exec")
    seen, rows = {}, set()
    for line in text.splitlines():
        require(" " in line and line == line.strip(), "capture_shape")
        key, value = line.split(" ", 1)
        require(key not in ("acceptenv", "setenv"), "capture_policy")
        require(key in required or key in OPTIONAL, "capture_shape")
        require(line not in rows and (key in REPEATED or key not in seen), "capture_shape")
        rows.add(line)
        if key in required:
            require(value == required[key], "capture_policy")
        else:
            require(re.fullmatch(OPTIONAL[key], value) is not None, "capture_shape")
        seen[key] = value
    require(required.keys() <= seen.keys(), "capture_policy")


class Parser(argparse.ArgumentParser):
    def error(self, message):
        raise Refusal("usage")


class Once(argparse.Action):
    def __call__(self, parser, namespace, values, option_string=None):
        require(getattr(namespace, self.dest, None) is None, "usage")
        setattr(namespace, self.dest, values)


def main(argv=None):
    receipt = {"alias": "WORKER-TEMPLATE-A", "ok": False, "categories": []}
    code = 1
    try:
        parser = Parser(prog="check-worker-template", add_help=False, allow_abbrev=False)
        for name in ("rootfs", "binding", "sshd-capture"):
            parser.add_argument("--" + name, required=True, action=Once)
        args = parser.parse_args(argv)
        require(sys.platform == "linux" and all(getattr(os, name, 0) for name in (
            "O_DIRECTORY", "O_NOFOLLOW", "O_NONBLOCK", "O_CLOEXEC")), "unsupported_platform")
        account, tools = binding_policy(read_external(args.binding))
        capture = read_external(args.sshd_capture)
        expected = reviewed_dropin(account, tools)
        with external_directory(args.rootfs) as root:
            check_tree(root, account, tools, expected)
        check_capture(capture, tools)
        receipt["ok"] = True
        code = 0
    except Refusal as exc:
        receipt["categories"] = [exc.category]
        code = 2 if exc.category == "usage" else 1
    except Exception:
        # Never expose values, argv, paths, input text, OS errors or tracebacks.
        receipt["categories"] = ["internal"]
    print(json.dumps(receipt, sort_keys=True, separators=(",", ":")))
    return code


if __name__ == "__main__":
    sys.exit(main())
