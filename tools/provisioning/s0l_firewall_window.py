#!/usr/bin/env -S python3 -I
"""Owner-run, single-node S0-L candidate. See the runbook before any live use.

Only run() starts external commands. Paths/runner/clock/uid are injectable for
unprivileged offline tests. Recovery uses a frozen copy of this file and a
private plan, and shares the writer's flock (inherited for synchronous cleanup).
"""
import argparse
import ctypes
import fcntl
import ipaddress
import json
import os
from pathlib import Path
import re
import signal
import socket
import stat
import subprocess
import sys
import time
import uuid

BRIDGE = "vmbrs0r"
GATEWAY = "192.0.2.1"
GUEST = "192.0.2.10"
OTHER = "192.0.2.99"
SUBNET = "192.0.2.0/24"
UNIT = "s0l-fw-rollback"
LISTENER = "s0l-listen"
COMMAND_TIMEOUT = 5.0
FORWARD_SECONDS = 180.0
WINDOW_SECONDS = 240.0
RECOVERY_SECONDS = 50.0
TIMER_SECONDS = 300
QUIESCE_SECONDS = 1.0
TASK_WAIT_SECONDS = 2.0
EVENTS = frozenset("INTENT ARM ATTACH ADDRESS LINK LISTENER FILE ENABLE PROBE SOURCE RESTORE CLEANUP RETIRED CLEAN DISARM FAILED UNKNOWN".split())
MEANINGS = ("PASS", "NOT_ENFORCED_CLEAN", "REFUSED", "FAILED_CLEAN", "UNKNOWN", "TERMINATED_CLEAN")
HOST_RULES = b"[OPTIONS]\nenable: 0\n"
GUEST_RULES = b"[OPTIONS]\nenable: 1\npolicy_in: DROP\n\n[RULES]\nGROUP s0l-test\n"
LISTENER_CODE = (
    "import socket,time; s=socket.socket(); "
    "s.setsockopt(socket.SOL_SOCKET,socket.SO_REUSEADDR,1); "
    "s.bind(('0.0.0.0',2222)); s.listen(32); time.sleep(600)"
)


class Failure(Exception):
    """Fixed internal reason; raw external errors never enter receipts."""


class Terminated(BaseException):
    pass


class Unquiesced(Failure):
    """The local command may still have a writer; recovery must stay held."""


def require(condition, reason):
    if not condition:
        raise Failure(reason)


def group_members(pgid):
    """Successful /proc scan, including zombies; unreadability is not empty."""
    members = []
    for path in Path('/proc').iterdir():
        if not path.name.isdecimal():
            continue
        try:
            fields = (path / 'stat').read_text().rsplit(')', 1)[1].split()
        except (FileNotFoundError, ProcessLookupError):
            continue
        if int(fields[2]) == pgid:
            members.append(int(path.name))
    return members


def child_identity(pid):
    fields = Path(f'/proc/{pid}/stat').read_text().rsplit(')', 1)[1].split()
    return int(fields[1]), int(fields[19])


def direct_children():
    """Subreaper children with generation pins, without following sampled ancestry."""
    found = {}
    for task in Path('/proc/self/task').iterdir():
        for value in (task / 'children').read_text().split():
            pid = int(value)
            try:
                parent, start = child_identity(pid)
            except (FileNotFoundError, ProcessLookupError):
                continue
            if parent == os.getpid():
                found[pid] = start
    return found


def command_children(prior_children):
    return {pid: start for pid, start in direct_children().items()
            if prior_children.get(pid) != start}


def quiesce(process, prior_children=None):
    # Never condition killpg on the leader's poll(): pipes and descendants can
    # outlive that leader. Subreaper adoption lets us reap orphaned group members.
    if prior_children is None:
        prior_children = process.s0l_prior_children
    deadline = time.monotonic() + QUIESCE_SECONDS
    if process is not None:
        try:
            os.killpg(process.pid, signal.SIGKILL)
        except ProcessLookupError:
            pass
    while True:
        if process is not None:
            process.poll()
        # A child can setsid/setpgid before the leader dies. Adopt and kill each
        # successive generation too. Never signal/reap pre-existing children.
        for pid, start in command_children(prior_children).items():
            try:
                fd = os.pidfd_open(pid)
                try:
                    if child_identity(pid) == (os.getpid(), start):
                        signal.pidfd_send_signal(fd, signal.SIGKILL)
                finally:
                    os.close(fd)
                if process is None or pid != process.pid:
                    os.waitpid(pid, os.WNOHANG)
            except (FileNotFoundError, ProcessLookupError):
                continue
        if process is not None:
            process.poll()
        if ((process is None or not group_members(process.pid)) and
                not command_children(prior_children)):
            return
        if time.monotonic() >= deadline:
            raise Unquiesced('command_group_live')
        time.sleep(0.01)


def run(argv, timeout):
    """One external-command boundary; kill/reap the process group on interruption.

    The sole inherited descriptor is an already-held recovery lock. Output is
    strict UTF-8, captured rather than streamed. A socket timeout inside --probe
    is an observation; a timeout of this runner is always an execution failure.
    """
    require(0 < timeout <= RECOVERY_SECONDS, "timeout_bound")
    require(sys.platform == 'linux' and hasattr(os, 'pidfd_open') and
            hasattr(signal, 'pidfd_send_signal'), 'linux_process_boundary')
    inherited = ()
    if "--lock-fd" in argv:
        inherited = (int(argv[argv.index("--lock-fd") + 1]),)
    libc = ctypes.CDLL(None, use_errno=True)
    previous = ctypes.c_int()
    require(libc.prctl(37, ctypes.byref(previous), 0, 0, 0) == 0 and
            libc.prctl(36, 1, 0, 0, 0) == 0, 'subreaper')
    process = None
    try:
        prior_children = direct_children()
        # This CLI is a single writer with one external command at a time.
        # Refuse unrelated children rather than risk adopting their descendants.
        require(not prior_children, 'command_child_baseline')
        try:
            process = subprocess.Popen(
                argv, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                stderr=subprocess.PIPE, start_new_session=True, pass_fds=inherited,
                env={"PATH": "/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL": "C"},
            )
            process.s0l_prior_children = prior_children
            out, err = process.communicate(timeout=timeout)
            require(not group_members(process.pid) and not command_children(prior_children), 'command_descendants')
            return process.returncode, out.decode("utf-8", "strict"), err.decode("utf-8", "strict")
        finally:
            try:
                # Also drain when an interruption occurs inside Popen before
                # Python can assign the handle: subreaper children still belong
                # to this command, and no pre-existing child was admitted.
                quiesce(process, prior_children)
            except BaseException as exc:
                raise Unquiesced('command_quiescence_unknown') from exc
    finally:
        if process is not None:
            process.stdout.close()
            process.stderr.close()
        if libc.prctl(36, previous.value, 0, 0, 0) != 0:
            raise Unquiesced('subreaper_restore')


def entries(path):
    return sorted(p.name for p in path.iterdir())


def present(path):
    try:
        path.lstat()
        return True
    except FileNotFoundError:
        return False


def read_bytes(path):
    fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    with os.fdopen(fd, "rb") as stream:
        require(stat.S_ISREG(os.fstat(stream.fileno()).st_mode), "regular_file")
        return stream.read()


def sync_directory(path):
    fd = os.open(path, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    try:
        os.fsync(fd)
    finally:
        os.close(fd)


def writable(path):
    """Read-only preflight; the actual durable append must still succeed."""
    if present(path):
        st = path.lstat()
        return (stat.S_ISREG(st.st_mode) and st.st_uid == os.geteuid()
                and bool(st.st_mode & 0o200) and os.access(path, os.W_OK))
    return path.parent.is_dir() and os.access(path.parent, os.W_OK | os.X_OK)


def append_record(path, token):
    require(token in EVENTS, "event_token")
    payload = (token + "\n").encode("ascii")
    fd = os.open(path, os.O_RDWR | os.O_APPEND | os.O_CREAT | os.O_NOFOLLOW | os.O_NONBLOCK, 0o600)
    with os.fdopen(fd, "r+b") as stream:
        st = os.fstat(stream.fileno())
        require(stat.S_ISREG(st.st_mode) and st.st_uid == os.geteuid()
                and st.st_nlink == 1 and st.st_mode & 0o077 == 0,
                "private_log")
        offset = stream.seek(0, os.SEEK_END)
        require(stream.write(payload) == len(payload), "log_write")
        stream.flush()
        os.fsync(stream.fileno())
        sync_directory(path.parent)
        stream.seek(offset)
        require(stream.read() == payload, "log_readback")


def create_file(path, payload, durable=True):
    fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600)
    with os.fdopen(fd, "wb") as stream:
        require(stream.write(payload) == len(payload), "file_write")
        stream.flush()
        if durable:
            os.fsync(stream.fileno())
    if durable:
        sync_directory(path.parent)
    require(read_bytes(path) == payload, "file_readback")


def identity(path):
    st = path.lstat()
    require(stat.S_ISREG(st.st_mode), "owned_regular")
    return [st.st_dev, st.st_ino]


def encode(value):
    return (json.dumps(value, sort_keys=True, separators=(",", ":")) + "\n").encode("ascii")


class Paths:
    def __init__(self, home=None, pve=Path("/etc/pve"), sysnet=Path("/sys/class/net"),
                 lock=Path("/run/lock")):
        self.operator_dir = Path(os.environ.get("HOME", "")) if home is None else Path(home)
        self.pve, self.sysnet, self.lock = Path(pve), Path(sysnet), Path(lock)
        self.nodes = self.pve / "nodes"
        self.firewall = self.pve / "firewall"
        self.evidence = self.operator_dir / "w12-evidence-s0l"
        self.intent = self.operator_dir / "intent-w12-token.log"
        self.marker = self.operator_dir / "s0l-fw-rollback.json"

    def export(self):
        return {"home": str(self.operator_dir),
                **{k: str(getattr(self, k)) for k in ("pve", "sysnet", "lock")}}


class Lock:
    """Lock an existing directory inode, creating nothing during preflight.

    All invocations on the host use /run/lock, regardless of HOME. Never unlink
    or replace this inode. Recovery either inherits that open description or
    acquires it itself; it cannot race a live writer.
    """
    def __init__(self, path, inherited_fd=None):
        self.path, self.inherited_fd, self.fd = path, inherited_fd, None

    def __enter__(self):
        self.fd = (os.dup(self.inherited_fd) if self.inherited_fd is not None else
                   os.open(self.path, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW))
        try:
            st, expected = os.fstat(self.fd), self.path.stat()
            require(stat.S_ISDIR(st.st_mode) and (st.st_dev, st.st_ino) ==
                    (expected.st_dev, expected.st_ino), "lock_identity")
            fcntl.flock(self.fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BaseException:
            os.close(self.fd)
            self.fd = None
            raise
        return self

    def __exit__(self, *args):
        # Closing a duplicate must NOT unlock the parent's shared description.
        os.close(self.fd)
        self.fd = None


def group_rules(source):
    return ("[OPTIONS]\nenable: 1\n\n[group s0l-test]\n"
            f"IN ACCEPT -source {source} -p tcp -dport 22\n").encode("ascii")


def parse_config(text):
    config = {}
    for line in text.splitlines():
        if not line or line.startswith("#"):
            continue
        key, separator, value = line.partition(":")
        require(separator and key not in config and value.strip(), "config_parse")
        config[key] = value.strip()
    require(bool(config), "config_empty")
    return config


def parse_net(value):
    pairs = [part.split("=", 1) for part in value.split(",")]
    require(all(len(p) == 2 and all(p) for p in pairs), "net_parse")
    require(len({p[0] for p in pairs}) == len(pairs), "net_duplicate")
    values = dict(pairs)
    if "hwaddr" in values:
        values["hwaddr"] = values["hwaddr"].lower()
    return values


class Window:
    def __init__(self, vmid, paths=None, runner=run, uid=os.geteuid, clock=time.monotonic):
        self.vmid, self.paths = vmid, paths or Paths()
        self.run, self.uid, self.clock = runner, uid, clock
        self.started = False
        self.preflight_only = False
        self.plan = {}
        self.owned = {"files": {}, "listener": False, "firewall": False,
                      "operations": [], "quiescence_unknown": False}
        started = clock()
        # Leave the final local process drain inside the overall window budget.
        self.end = started + WINDOW_SECONDS - QUIESCE_SECONDS
        self.limit = started + FORWARD_SECONDS
        self.lock = None
        self.result = {name: False for name in (
            "baseline_open", "group_allows_host_source", "other_port_blocked",
            "other_source_group_blocks", "restored_source_allows", "cleanup_ok",
            "A33_named_group_enforced")}

    def capture_task(self, record, *outputs):
        """Only an ID from the original reply can identify delegated work."""
        for output in outputs:
            if isinstance(output, bytes):
                output = output.decode('utf-8', 'strict')
            if not isinstance(output, str) or 'UPID:' not in output:
                continue
            ids = re.findall(r'(?<!\S)(UPID:[A-Za-z0-9_.-]+:[0-9A-Fa-f]+:'
                             r'[0-9A-Fa-f]+:[0-9A-Fa-f]+:[A-Za-z0-9_-]+:'
                             r'[A-Za-z0-9_-]*:[A-Za-z0-9_.@!-]+:)(?!\S)', output)
            require(len(ids) == output.count('UPID:') == 1, 'task_reply')
            require(ids[0].split(':')[1] == self.plan['node'], 'task_node')
            require(record['upid'] in (None, ids[0]), 'task_identity')
            record['upid'] = ids[0]
            self.save_owned()

    def join_task(self, record):
        require(record['upid'] is not None, 'original_operation_unresolved')
        end = min(self.limit - self.clock(), TASK_WAIT_SECONDS) + time.monotonic()
        while time.monotonic() < end:
            upid = record['upid']
            value = json.loads(self.command([
                'pvesh', 'get', f"/nodes/{self.plan['node']}/tasks/{upid}/status",
                '--output-format', 'json']))
            require(isinstance(value, dict) and value.get('upid') == upid, 'task_identity')
            if value.get('status') == 'stopped':
                require(isinstance(value.get('exitstatus'), str) and value['exitstatus'], 'task_terminal')
                record['state'] = 'complete'
                self.save_owned()
                return value['exitstatus'] == 'OK'
            require(value.get('status') == 'running', 'task_state')
            time.sleep(0.05)
        raise Failure('original_operation_unresolved')

    def settle_originals(self):
        # Reload the journal written by synchronous recovery. A clean config
        # snapshot, or even an empty local process group, cannot exhaust an
        # unidentified platform delegate. Such records remain held for the owner.
        require(not self.owned['quiescence_unknown'], 'command_quiescence_unknown')
        self.owned = json.loads(read_bytes(self.paths.evidence / 'ownership.json'))
        require(not self.owned['quiescence_unknown'], 'command_quiescence_unknown')
        for record in self.owned['operations']:
            require(record['state'] in ('pending', 'complete'), 'operation_state')
            if record['state'] == 'pending':
                self.join_task(record)

    def command(self, argv, maximum=COMMAND_TIMEOUT, operation=None):
        remaining = self.limit - self.clock()
        require(remaining > 0, "deadline")
        record = None
        if operation is not None:
            self.settle_originals()
            record = dict(operation=operation, state='pending', upid=None)
            self.owned['operations'].append(record)
            self.save_owned()  # Durable intent BEFORE submission, including undo.
        try:
            rc, out, err = self.run(list(argv), min(maximum, remaining))
        except Unquiesced:
            self.owned['quiescence_unknown'] = True
            if not self.preflight_only and self.paths.evidence.exists():
                self.save_owned()
            raise
        except (OSError, TimeoutError, subprocess.SubprocessError, UnicodeError) as exc:
            if record is not None and isinstance(exc, subprocess.TimeoutExpired):
                self.capture_task(record, exc.output, exc.stderr)
            raise Failure("command") from exc
        require(isinstance(out, str) and isinstance(err, str), "command_output")
        if record is not None:
            self.capture_task(record, out, err)
            if record['upid'] is not None:
                require(self.join_task(record), 'task_failed')
            elif rc == 0:
                record['state'] = 'complete'
                self.save_owned()
        require(rc == 0, "command_rc")
        require(self.clock() < self.limit, "deadline")
        return out

    def guest(self, *argv, operation=None):
        return self.command(["pct", "exec", self.vmid, "--", *argv], operation=operation)

    def config(self):
        return parse_config(self.command(["pct", "config", self.vmid]))

    def resources(self):
        rows = json.loads(self.command(["pvesh", "get", "/cluster/resources", "--type", "vm", "--output-format", "json"]))
        require(isinstance(rows, list) and all(isinstance(r, dict) for r in rows), "resources_parse")
        rows = [row for row in rows if row.get("vmid") == int(self.vmid)]
        require(len(rows) == 1, "resource_unique")
        row = rows[0]
        require(row.get("type") == "lxc" and row.get("node") == self.plan["node"] and not row.get("pool"), "resource_scope")

    def unit(self, name, guest=False):
        argv = ["systemctl", "show", "--all", "--property=LoadState,ActiveState,SubState,Result", name]
        output = self.guest(*argv) if guest else self.command(argv)
        fields = {}
        for line in output.splitlines():
            key, separator, value = line.partition("=")
            require(separator and key not in fields, "unit_parse")
            fields[key] = value
        require(set(fields) == {"LoadState", "ActiveState", "SubState", "Result"}, "unit_fields")
        return fields

    @staticmethod
    def stopped(unit):
        return (unit["LoadState"] in ("loaded", "not-found") and unit["ActiveState"] == "inactive"
                and unit["SubState"] == "dead" and unit["Result"] in ("", "success"))

    @staticmethod
    def absent(unit):
        return Window.stopped(unit) and unit["LoadState"] == "not-found"

    def firewall_status(self):
        value = self.command(["pve-firewall", "status"]).strip()
        match = re.fullmatch(r"Status: (enabled|disabled)/(running|stopped)", value)
        require(match is not None, "firewall_status_parse")
        return match.groups()

    def rules(self, enabled):
        for executable in ("iptables-save", "ip6tables-save"):
            text = self.command([executable])
            if text == "" and not enabled:
                # nf_tables backend with no iptables-nft table prints nothing
                # (warnings go to stderr): no PVEFW chains, not a malformed read.
                continue
            require("*filter\n" in text and "\nCOMMIT\n" in text, "rules_parse")
            chains = set(re.findall(r"^:([^ ]+) ", text, re.MULTILINE))
            if enabled:
                require(any(c.startswith("PVEFW-") for c in chains) and
                        f"veth{self.vmid}i0-IN" in chains, "rules_applied")
            else:
                require(not any(c.startswith("PVEFW-") or c.startswith(f"veth{self.vmid}i0-")
                                for c in chains), "rules_removed")

    def link(self):
        rows = json.loads(self.command(["ip", "-j", "-d", "link", "show", "dev", BRIDGE]))
        require(isinstance(rows, list) and len(rows) == 1, "link_parse")
        link = rows[0]
        require(link.get("ifname") == BRIDGE and link.get("linkinfo", {}).get("info_kind") == "bridge"
                and isinstance(link.get("flags"), list) and isinstance(link.get("ifindex"), int)
                and isinstance(link.get("address"), str), "link_bridge")
        return {"index": link["ifindex"], "mac": link["address"], "up": "UP" in link["flags"]}

    def addresses(self):
        rows = json.loads(self.command(["ip", "-j", "address", "show", "dev", BRIDGE]))
        require(isinstance(rows, list) and len(rows) == 1 and rows[0].get("ifname") == BRIDGE
                and isinstance(rows[0].get("addr_info"), list), "addresses_parse")
        result = []
        for item in rows[0]["addr_info"]:
            address = ipaddress.ip_address(item["local"])
            require(item["family"] == ("inet" if address.version == 4 else "inet6")
                    and type(item["prefixlen"]) is int and 0 <= item["prefixlen"] <= address.max_prefixlen,
                    "address_parse")
            result.append([item["family"], str(address), item["prefixlen"]])
        return sorted(result)

    def health(self, both=True):
        require(self.command(["pct", "status", self.vmid]).strip() == "status: running", "guest_running")
        endpoints = set()
        for line in self.guest("ss", "-H", "-ltn").splitlines():
            fields = line.split()
            require(len(fields) >= 5 and fields[0] == "LISTEN", "listeners_parse")
            endpoints.add(fields[3])
        for port in ((22, 2222) if both else (22,)):
            require(bool(endpoints & {f"0.0.0.0:{port}", f"*:{port}", f"[::]:{port}", f"{GUEST}:{port}"}), "listener_ready")
        if both:
            unit = self.unit(LISTENER + ".service", guest=True)
            require(unit["LoadState"] == "loaded" and unit["ActiveState"] == "active"
                    and unit["SubState"] == "running" and unit["Result"] == "success", "listener_active")

    @property
    def brif(self):
        return self.paths.sysnet / BRIDGE / "brif"

    @property
    def hostfw(self):
        return self.paths.nodes / self.plan["node"] / "host.fw"

    def preflight(self):
        require(self.uid() == 0, "root")
        home = self.paths.operator_dir.lstat()
        require(stat.S_ISDIR(home.st_mode) and home.st_uid == os.geteuid()
                and home.st_mode & 0o077 == 0 and self.paths.operator_dir.is_absolute(), "private_home")
        require(re.fullmatch(r"[1-9][0-9]{2,8}", self.vmid) is not None, "vmid_canonical")
        require(int(self.vmid) not in (101, 210) and not 3000 <= int(self.vmid) <= 4999, "vmid_reserved")
        node = self.command(["hostname"]).strip()
        require(re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9.-]*", node) is not None, "node_parse")
        require(entries(self.paths.nodes) == [node] and (self.paths.nodes / node).is_dir(), "single_node")
        self.plan["node"] = node
        require(self.command(["pveversion"]).startswith("pve-manager/9.2."), "pve_version")
        for executable in ("iptables", "ip6tables"):
            require("(nf_tables)" in self.command([executable, "--version"]), "backend")
        self.resources()
        config = self.config()
        require(set(config.get("tags", "").split(";")) == {"w12-rehearsal"}, "exact_tags")
        require(not any(re.fullmatch(r"net[0-9]+", key) for key in config), "no_interfaces")
        self.health(both=False)
        require((self.paths.sysnet / BRIDGE / "bridge").is_dir(), "bridge_directory")
        require(entries(self.brif) == [], "bridge_empty")
        link = self.link()
        addresses = self.addresses()
        require(all(family == 'inet6' and ipaddress.ip_address(address).is_link_local
                    for family, address, _ in addresses), 'address_free_baseline')
        routes = json.loads(self.command(["ip", "-j", "route", "show", "table", "all", "exact", SUBNET]))
        require(routes == [], "no_route")
        enabled, daemon = self.firewall_status()
        require(enabled == "disabled", "firewall_disabled")
        self.rules(False)
        require(entries(self.paths.firewall) == [], "firewall_empty")
        require(not present(self.hostfw), "no_host_file")
        require(not any(name.startswith("s0l-fw-rollback") for name in entries(self.paths.operator_dir)),
                "no_stale_rollback")
        require(not present(self.paths.evidence), "new_evidence")
        for name in (UNIT + ".timer", UNIT + ".service"):
            require(self.absent(self.unit(name)), "rollback_unit_absent")
        require(self.absent(self.unit(LISTENER + ".service", guest=True)), "listener_unit_absent")
        require(writable(self.paths.intent) and writable(self.paths.evidence), "intent_writable")
        self.plan.update(vmid=self.vmid, paths=self.paths.export(), config=config,
                         link=link, daemon=daemon, addresses=addresses)
        # Explicit hardware address makes pct's normalized readback comparable.
        mac = "02:" + ":".join(f"{b:02x}" for b in uuid.uuid4().bytes[:5])
        self.plan["net"] = dict(name="eth0", bridge=BRIDGE, ip=GUEST + "/24", gw=GATEWAY,
                                type="veth", firewall="1", hwaddr=mac)

    def event(self, token):
        append_record(self.paths.intent, token)
        append_record(self.paths.evidence / "events.log", token)

    def save_owned(self):
        path = self.paths.evidence / "ownership.json"
        payload = encode(self.owned)
        temporary = path.with_suffix(".next")
        create_file(temporary, payload)
        os.replace(temporary, path)
        sync_directory(path.parent)
        require(read_bytes(path) == payload, "ownership_readback")

    def prepare(self):
        # Both durable logs precede recovery artifacts and any live submission.
        append_record(self.paths.intent, "INTENT")
        self.paths.evidence.mkdir(mode=0o700)
        sync_directory(self.paths.evidence.parent)
        append_record(self.paths.evidence / "events.log", "INTENT")
        create_file(self.paths.evidence / "recovery.py", read_bytes(Path(__file__)))
        create_file(self.paths.evidence / "plan.json", encode(self.plan))
        self.save_owned()
        marker = encode({"plan": str(self.paths.evidence / "plan.json")})
        create_file(self.paths.marker, marker)
        self.owned["marker"] = {"identity": identity(self.paths.marker), "bytes": marker.decode("ascii")}
        self.save_owned()

    def arm(self):
        self.event("ARM")
        self.started = True  # A submission can take effect even when its return fails.
        self.command(["systemd-run", "--quiet", "--collect", "--unit=" + UNIT,
                      f"--on-active={TIMER_SECONDS}s", "--timer-property=AccuracySec=1s",
                      "--property=Type=oneshot", "--property=TimeoutStartSec=60s",
                      "python3", "-I", str(self.paths.evidence / "recovery.py"),
                      "--rollback", str(self.paths.evidence / "plan.json")], operation='arm')
        timer = self.unit(UNIT + ".timer")
        require(timer["LoadState"] == "loaded" and timer["ActiveState"] == "active"
                and timer["SubState"] == "waiting" and timer["Result"] == "success", "timer_armed")
        require(self.stopped(self.unit(UNIT + ".service")), "rollback_not_running")

    def check_target(self):
        self.resources()
        config = self.config()
        original = {k: v for k, v in config.items() if k != "net0"}
        require(original == self.plan["config"], "guest_identity")
        if "net0" in config:
            require(parse_net(config["net0"]) == self.plan["net"], "net_owned")
        link = self.link()
        # A bridge adopts a port's MAC on attachment. Keep it in the receipt,
        # but only the interface index identifies the bridge across mutations.
        require(link["index"] == self.plan["link"]["index"], "bridge_identity")
        return config

    def bridge_attached(self):
        # PVE can insert its firewall bridge pair when firewall=1 is set.
        ports = entries(self.brif)
        return ports in ([f"veth{self.vmid}i0"], [f"fwpr{self.vmid}p0"])

    def attach(self):
        self.event("ATTACH")
        self.check_target()
        value = ",".join(k + "=" + v for k, v in self.plan["net"].items())
        self.command(["pct", "set", self.vmid, "--net0", value], operation='attach')
        require("net0" in self.check_target(), "net_attached")
        require(self.bridge_attached(), "bridge_attachment")
        self.event("ADDRESS")
        self.command(["ip", "addr", "add", GATEWAY + "/24", "dev", BRIDGE], operation='address_add')
        require(["inet", GATEWAY, 24] in self.addresses(), "address_added")
        self.event("LINK")
        self.command(["ip", "link", "set", BRIDGE, "up"], operation='link_up')
        require(self.link()["up"], "link_up")
        self.event("LISTENER")
        self.owned["listener"] = True
        self.save_owned()
        self.guest("systemd-run", "--quiet", "--collect", "--service-type=exec", "--unit=" + LISTENER,
                   "python3", "-I", "-c", LISTENER_CODE, operation='listener_start')
        self.health()

    def write_firewall(self, path, payload):
        self.event("FILE")
        self.owned["firewall"] = True
        self.save_owned()
        key = str(path)
        if key not in self.owned["files"]:
            # Persist inode ownership before writing. A crash in the small
            # exclusive-open/journal gap is UNKNOWN, never permission to unlink.
            fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600)
            try:
                self.owned["files"][key] = {"identity": identity(path), "payloads": [""]}
                self.save_owned()
            finally:
                os.close(fd)
        record = self.owned["files"][key]
        require(identity(path) == record["identity"] and read_bytes(path).decode("ascii") in record["payloads"], "file_owned")
        record["payloads"].append(payload.decode("ascii"))
        self.save_owned()
        fd = os.open(path, os.O_WRONLY | os.O_NOFOLLOW)
        with os.fdopen(fd, "wb") as stream:
            st = os.fstat(stream.fileno())
            require([st.st_dev, st.st_ino] == record["identity"], "file_descriptor_owned")
            stream.truncate(0)
            require(stream.write(payload) == len(payload), "firewall_write")
            stream.flush()
        require(read_bytes(path) == payload, "firewall_readback")

    def enable(self):
        self.event("ENABLE")
        self.command(["pve-firewall", "restart"], operation='restart')
        require(self.firewall_status() == ("enabled", "running"), "firewall_enabled")
        self.rules(True)

    def probe(self, port, index):
        self.health()
        self.check_target()
        require(self.bridge_attached() and self.link()["up"]
                and ["inet", GATEWAY, 24] in self.addresses(), "probe_path")
        self.event("PROBE")
        # Six distinct local ports, reserved by bind in a NEW process/socket;
        # bind failure is error, never a reused established connection or drop.
        value = self.command(["python3", "-I", str(self.paths.evidence / "recovery.py"),
                              "--probe", str(port), str(45000 + index)]).strip()
        require(value in ("open", "dropped", "refused"), "probe_result")
        self.health()
        return value

    def exercise(self):
        self.attach()
        baseline = [self.probe(22, 0), self.probe(2222, 1)]
        self.result["baseline_open"] = baseline == ["open", "open"]
        if not self.result["baseline_open"]:
            return False
        self.write_firewall(self.hostfw, HOST_RULES)
        self.write_firewall(self.paths.firewall / (self.vmid + ".fw"), GUEST_RULES)
        self.write_firewall(self.paths.firewall / "cluster.fw", group_rules(GATEWAY))
        self.enable()
        self.result["group_allows_host_source"] = self.probe(22, 2) == "open"
        self.result["other_port_blocked"] = self.probe(2222, 3) == "dropped"
        self.event("SOURCE")
        self.write_firewall(self.paths.firewall / "cluster.fw", group_rules(OTHER))
        self.enable()
        self.result["other_source_group_blocks"] = self.probe(22, 4) == "dropped"
        self.event("RESTORE")
        self.write_firewall(self.paths.firewall / "cluster.fw", group_rules(GATEWAY))
        self.enable()
        self.result["restored_source_allows"] = self.probe(22, 5) == "open"
        return all(value for name, value in self.result.items()
                   if name not in ("cleanup_ok", "A33_named_group_enforced"))

    def verify_clean(self):
        require(self.firewall_status() == ("disabled", self.plan["daemon"]), "clean_firewall")
        require(entries(self.paths.firewall) == [] and not present(self.hostfw), "clean_files")
        self.rules(False)
        require("net0" not in self.check_target(), "clean_net")
        require(entries(self.brif) == [], "clean_bridge")
        require(self.addresses() == self.plan["addresses"], "clean_addresses")
        link = self.link()
        require(link["index"] == self.plan["link"]["index"], "bridge_identity")
        require(link["up"] == self.plan["link"]["up"], "clean_link")
        require(self.stopped(self.unit(LISTENER + ".service", guest=True)), "clean_listener")

    def undo(self):
        self.settle_originals()
        self.check_target()
        removed = False
        for name, record in self.owned["files"].items():
            path = Path(name)
            if present(path):
                require(identity(path) == record["identity"] and
                        read_bytes(path).decode("ascii") in record["payloads"], "cleanup_file_owned")
                path.unlink()
                removed = True
                require(not present(path), "file_removed")
        if self.owned["firewall"]:
            # Reconcile a later timer firing against actual configuration and
            # kernel state. Never replay an already-completed restart blindly.
            needs_restart = removed or self.firewall_status()[0] != "disabled"
            if not needs_restart:
                try:
                    self.rules(False)
                except Failure as exc:
                    if str(exc) != "rules_removed":
                        raise
                    needs_restart = True
            if needs_restart:
                self.command(["pve-firewall", "restart"], operation='cleanup_restart')
                require(self.firewall_status()[0] == "disabled", "cleanup_disabled")
                self.rules(False)
            if self.plan["daemon"] == "stopped" and self.firewall_status()[1] != "stopped":
                self.command(["pve-firewall", "stop"], operation='firewall_stop')
        if self.owned["listener"]:
            state = self.unit(LISTENER + ".service", guest=True)
            if not self.stopped(state):
                require(state == dict(LoadState='loaded', ActiveState='active',
                                      SubState='running', Result='success'), 'listener_transition')
                self.guest("systemctl", "stop", LISTENER + ".service", operation='listener_stop')
            require(self.stopped(self.unit(LISTENER + ".service", guest=True)), "listener_stopped")
        if "net0" in self.check_target():
            self.command(["pct", "set", self.vmid, "--delete", "net0"], operation='detach')
            require("net0" not in self.config(), "net_removed")
        for family, address, prefix in self.addresses():
            if [family, address, prefix] in self.plan['addresses']:
                continue
            require((family, address, prefix) == ("inet", GATEWAY, 24) or
                    (family == "inet6" and ipaddress.ip_address(address).is_link_local), "address_owned")
            self.command(["ip", "addr", "del", f"{address}/{prefix}", "dev", BRIDGE], operation='address_del')
        if self.link()["up"] != self.plan["link"]["up"]:
            self.command(["ip", "link", "set", BRIDGE, "up" if self.plan["link"]["up"] else "down"], operation='link_restore')
        self.verify_clean()

    def retire(self):
        marker = self.owned["marker"]
        require(identity(self.paths.marker) == marker["identity"] and
                read_bytes(self.paths.marker) == marker["bytes"].encode("ascii"), "marker_owned")
        self.event("RETIRED")
        self.paths.marker.unlink()
        sync_directory(self.paths.marker.parent)
        require(not present(self.paths.marker), "marker_retired")
        # Frozen recovery code/plan remain private evidence, usable by the
        # still-armed timer even after the active marker has been retired.

    def cleanup(self):
        self.limit = self.end
        remaining = self.end - self.clock()
        require(remaining > 0, "cleanup_deadline")
        signal.setitimer(signal.ITIMER_REAL, remaining)
        require(self.stopped(self.unit(UNIT + ".service")), "cleanup_service_idle")
        timer = self.unit(UNIT + ".timer")
        require(self.absent(timer) or (timer["LoadState"] == "loaded" and
                timer["ActiveState"] == "active" and timer["SubState"] == "waiting"), "cleanup_timer_known")
        # Logging failure must not prevent the actual rollback attempt.
        logging_ok = True
        try:
            self.event("CLEANUP")
        except (OSError, Failure):
            logging_ok = False
        self.command(["python3", "-I", str(self.paths.evidence / "recovery.py"),
                      "--rollback", str(self.paths.evidence / "plan.json"),
                      "--lock-fd", str(self.lock.fd)], maximum=RECOVERY_SECONDS)
        self.settle_originals()
        self.verify_clean()
        require(logging_ok, "cleanup_evidence")
        require(self.stopped(self.unit(UNIT + ".service")), "cleanup_service_joined")
        self.retire()
        self.event("CLEAN")
        self.event("DISARM")
        if not self.absent(timer):
            self.command(["systemctl", "stop", UNIT + ".timer", UNIT + ".service"], operation='disarm')
        require(self.absent(self.unit(UNIT + ".timer")) and
                self.absent(self.unit(UNIT + ".service")), "timer_gone")
        self.settle_originals()
        self.verify_clean()
        self.result["cleanup_ok"] = True

    def execute(self, preflight_only=False):
        self.preflight_only = preflight_only
        handlers = {}
        old_alarm = signal.getitimer(signal.ITIMER_REAL)
        old_alarm_handler = signal.getsignal(signal.SIGALRM)
        alarm_started = time.monotonic()
        code = 2
        def expired(signum, frame):
            raise Failure("deadline")
        def interrupted(signum, frame):
            raise Terminated()
        try:
            signal.signal(signal.SIGALRM, expired)
            signal.setitimer(signal.ITIMER_REAL, max(0.001, self.limit - self.clock()))
            for sig in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP):
                handlers[sig] = signal.signal(sig, interrupted)
            with Lock(self.paths.lock) as self.lock:
                try:
                    self.preflight()
                    if preflight_only:
                        code = 0
                    else:
                        self.prepare()
                        self.arm()
                        code = 0 if self.exercise() else 1
                except Terminated:
                    code = 5 if self.started else 2
                except (Failure, OSError, ValueError, KeyError, TypeError):
                    code = 3 if self.started else 2
                except BaseException:
                    code = 5 if self.started else 2
                finally:
                    if self.started:
                        # A second termination request cannot interrupt recovery.
                        for sig in handlers:
                            signal.signal(sig, signal.SIG_IGN)
                        try:
                            self.cleanup()
                        except Exception:
                            code = 4
                            try:
                                self.event("UNKNOWN")
                            except Exception:
                                pass  # Exit remains UNKNOWN; never disarm on log failure.
        except (OSError, Failure, Terminated):
            code = 4 if self.started else 2
        finally:
            signal.setitimer(signal.ITIMER_REAL, 0)
            signal.signal(signal.SIGALRM, old_alarm_handler)
            if old_alarm[0]:
                signal.setitimer(signal.ITIMER_REAL,
                                max(0.001, old_alarm[0] - (time.monotonic() - alarm_started)), old_alarm[1])
            for sig, handler in handlers.items():
                signal.signal(sig, handler)
        self.result["A33_named_group_enforced"] = code == 0 and self.result["cleanup_ok"]
        return code


def rollback(plan_path, runner=run, inherited_fd=None, clock=time.monotonic):
    """Actual recovery entry, also used by the fake runner; returns its own rc.

    Never disarms the timer itself. A standalone fired timer leaves a receipt;
    the owner must reconcile expiry and unit state before another invocation.
    """
    try:
        plan = json.loads(read_bytes(plan_path))
        paths = Paths(**plan["paths"])
        with Lock(paths.lock, inherited_fd):
            window = Window(plan["vmid"], paths, runner, clock=clock)
            window.plan = plan
            window.owned = json.loads(read_bytes(paths.evidence / "ownership.json"))
            window.limit = clock() + RECOVERY_SECONDS - 2
            logged = True
            try:
                window.event("CLEANUP")
            except (OSError, Failure):
                logged = False
            window.undo()
            require(logged, "recovery_evidence")
            window.event("CLEAN")
        return 0
    except Exception:
        return 4


def socket_probe(port, source_port):
    """Only connect timeout is a drop. Bind, route and execution errors are errors."""
    try:
        with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as sock:
            sock.settimeout(2.0)
            sock.setsockopt(socket.SOL_SOCKET, socket.SO_BINDTODEVICE, (BRIDGE + "\0").encode("ascii"))
            sock.bind((GATEWAY, source_port))
            try:
                sock.connect((GUEST, port))
            except (socket.timeout, TimeoutError):
                return "dropped"
            except ConnectionRefusedError:
                return "refused"
            return "open"
    except OSError:
        return "error"


def print_result(result, code, stream=None):
    stream = sys.stdout if stream is None else stream
    print(" ".join(f"{name}={str(value).lower()}" for name, value in result.items()) +
          " exit=" + MEANINGS[code], file=stream)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("vmid", nargs="?")
    parser.add_argument("--home", type=Path, default=None, dest="operator_dir",
                        help="private operator directory (default: HOME); evidence must be new")
    parser.add_argument("--preflight-only", action="store_true",
                        help="check window admission without writing or starting a window")
    parser.add_argument("--rollback", type=Path, help=argparse.SUPPRESS)
    parser.add_argument("--lock-fd", type=int, help=argparse.SUPPRESS)
    parser.add_argument("--probe", nargs=2, type=int, help=argparse.SUPPRESS)
    args = parser.parse_args(argv)
    if args.preflight_only and (args.rollback is not None or args.probe is not None):
        parser.error("--preflight-only cannot be combined with --rollback or --probe")
    if args.probe is not None:
        print(socket_probe(*args.probe))
        return 0
    if args.rollback is not None:
        return rollback(args.rollback, inherited_fd=args.lock_fd)
    window = Window(args.vmid or "", Paths(home=args.operator_dir))
    code = window.execute(preflight_only=args.preflight_only)
    if args.preflight_only and code == 0:
        print("PREFLIGHT_OK")
    else:
        print_result(window.result, code)
    return code


if __name__ == "__main__":
    sys.exit(main())
