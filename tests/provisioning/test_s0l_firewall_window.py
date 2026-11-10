"""Offline S0-L safety regressions: no PVE, sockets, credentials or root needed."""
import copy
import functools
import importlib.util
import io
import json
import os
from pathlib import Path
import signal
import stat
import tempfile
import subprocess
import sys
import time
import traceback
import unittest
from unittest import mock

ROOT = Path(__file__).resolve().parents[2]
SOURCE = ROOT / "tools/provisioning/s0l_firewall_window.py"
FIXTURES = ROOT / "tests/provisioning/fixtures"
ATTACHED_LINK = FIXTURES / "s0l-bridge-link-attached.json"
ATTACHED_ADDRESSES = FIXTURES / "s0l-bridge-addresses-attached.json"
SPEC = importlib.util.spec_from_file_location("s0l_firewall_window", SOURCE)
fw = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(fw)


class FakePVE:
    """Commands change a model; observations derive from that state, not a transcript."""
    def __init__(self, root):
        self.paths = fw.Paths(home=root / "home", pve=root / "pve",
                              sysnet=root / "net", lock=root / "lock")
        self.paths.operator_dir.mkdir(mode=0o700)
        self.paths.firewall.mkdir(parents=True)
        (self.paths.nodes / "pve-node").mkdir(parents=True)
        (self.paths.sysnet / fw.BRIDGE / "bridge").mkdir(parents=True)
        (self.paths.sysnet / fw.BRIDGE / "brif").mkdir()
        self.paths.lock.mkdir()
        self.config = {"tags": "w12-rehearsal", "rootfs": "synthetic:volume"}
        self.resources = [{"vmid": 900, "type": "lxc", "node": "pve-node"}]
        self.running = True
        self.ssh = True
        self.listener = False
        self.listener_state = "absent"
        self.up = True
        self.bridge_index = 7
        self.port_mac = "02:00:00:00:00:01"
        self.addrs = []
        self.routes = []
        self.enabled = False
        self.daemon = "running"
        self.rules = False
        self.source = fw.GATEWAY
        self.timer = "absent"
        self.service = "absent"
        self.nft_unrelated = b"table inet unrelated { }\n"
        self.calls = []
        self.mutations = []
        self.probes = []
        self.ports = set()
        self.fault = None
        self.now = 0.0
        self.hook = None
        self.recovery = False
        self.task_id = "UPID:pve-node:00000001:00000002:00000003:vzconfig:900:user@realm:"
        self.task_state = "stopped"
        self.task_exit = "OK"

    def snapshot(self):
        return copy.deepcopy((self.config, self.running, self.ssh, self.listener,
                              self.listener_state, self.up, self.addrs, self.routes,
                              self.enabled, self.daemon, self.rules, self.timer,
                              self.service, self.nft_unrelated,
                              self.bridge_index, self.bridge_mac,
                              sorted(p.name for p in self.paths.firewall.iterdir()),
                              sorted(p.name for p in self.brif.iterdir()),
                              self.hostfw.exists(), self.paths.marker.exists()))

    @property
    def brif(self):
        return self.paths.sysnet / fw.BRIDGE / "brif"

    @property
    def bridge_mac(self):
        # Linux adopts a port's address on attachment and clears it on detach.
        return self.port_mac if any(self.brif.iterdir()) else "00:00:00:00:00:00"

    @property
    def hostfw(self):
        return self.paths.nodes / "pve-node" / "host.fw"

    def unit(self, state, timer=False):
        load, active, sub, result = {
            "absent": ("not-found", "inactive", "dead", "success"),
            "inactive": ("loaded", "inactive", "dead", "success"),
            "active": ("loaded", "active", "waiting" if timer else "running", "success"),
            "activating": ("loaded", "activating", "start", "success"),
            "deactivating": ("loaded", "deactivating", "stop", "success"),
            "reloading": ("loaded", "reloading", "reload", "success"),
            "failed": ("loaded", "failed", "failed", "exit-code"),
        }[state]
        return f"LoadState={load}\nActiveState={active}\nSubState={sub}\nResult={result}\n"

    def classify(self, a):
        if a[0] == "hostname": return "hostname"
        if a[0] == "pveversion": return "version"
        if a[0] == "pvesh": return "task_status" if "/tasks/" in a[2] else "resources"
        if a[:2] == ["pct", "config"]: return "config"
        if a[:2] == ["pct", "status"]: return "guest_status"
        if a[:2] == ["pct", "set"]: return "detach" if "--delete" in a else "attach"
        if a[0] == "pct":
            if "ss" in a: return "listeners"
            if "systemd-run" in a: return "listener_start"
            if "stop" in a: return "listener_stop"
            if "show" in a: return "listener_status"
        if a[:2] == ["pve-firewall", "status"]: return "firewall_status"
        if a[:2] == ["pve-firewall", "restart"]: return "cleanup_restart" if self.recovery else "restart"
        if a[:2] == ["pve-firewall", "stop"]: return "firewall_stop"
        if a[0] in ("iptables", "ip6tables"): return "backend"
        if a[0] in ("iptables-save", "ip6tables-save"): return a[0]
        if a[0] == "systemd-run": return "arm"
        if a[0] == "systemctl":
            if a[1] == "stop": return "disarm"
            return "timer" if a[-1].endswith(".timer") else "service"
        if a[0] == "ip":
            if "route" in a: return "route"
            if "addr" in a or "address" in a:
                if "add" in a: return "address_add"
                if "del" in a: return "address_del"
                return "addresses"
            if "set" in a: return "link_set"
            return "link"
        if "--rollback" in a: return "rollback"
        if "--probe" in a: return "probe"
        raise AssertionError("unexpected fake command")

    def run(self, argv, timeout):
        a = list(argv)
        label = self.classify(a)
        assert 0 < timeout <= fw.COMMAND_TIMEOUT or label == "rollback"
        self.calls.append((label, a, timeout))
        if self.hook:
            self.hook(label, a)
        if self.fault == label:
            return 1, "", "synthetic-sensitive-error\nsecond-line"
        if self.fault == label + "_unreadable":
            return 0, None, ""
        if self.fault == label + "_timeout":
            raise TimeoutError("synthetic-sensitive-timeout")
        if label == "hostname": return 0, "pve-node\n", ""
        if label == "version": return 0, "pve-manager/9.2.0/synthetic\n", ""
        if label == "backend": return 0, "iptables v1.8.11 (nf_tables)\n", ""
        if label == "task_status":
            return 0, json.dumps(dict(upid=self.task_id, status=self.task_state,
                                      exitstatus=self.task_exit)), ""
        if label == "resources": return 0, json.dumps(self.resources), ""
        if label == "config":
            return 0, "".join(f"{k}: {v}\n" for k, v in self.config.items()), ""
        if label == "guest_status": return 0, "status: " + ("running" if self.running else "stopped") + "\n", ""
        if label == "listeners":
            out = "LISTEN 0 128 0.0.0.0:22 0.0.0.0:*\n" if self.ssh else ""
            if self.listener: out += "LISTEN 0 128 0.0.0.0:2222 0.0.0.0:*\n"
            return 0, out, ""
        if label in ("timer", "service", "listener_status"):
            state = {"timer": self.timer, "service": self.service,
                     "listener_status": self.listener_state}[label]
            return 0, self.unit(state, label == "timer"), ""
        if label == "firewall_status": return 0, f"Status: {'enabled' if self.enabled else 'disabled'}/{self.daemon}\n", ""
        if label in ("iptables-save", "ip6tables-save"):
            chains = f":PVEFW-INPUT - [0:0]\n:veth{900}i0-IN - [0:0]\n" if self.rules else ""
            return 0, "*filter\n:INPUT ACCEPT [0:0]\n" + chains + "COMMIT\n", ""
        if label == "addresses":
            return 0, json.dumps([{"ifname": fw.BRIDGE, "addr_info": self.addrs}]), ""
        if label == "route": return 0, json.dumps(self.routes), ""
        if label == "link":
            return 0, json.dumps([{"ifname": fw.BRIDGE, "ifindex": self.bridge_index,
                                  "address": self.bridge_mac,
                                  "flags": ["BROADCAST", "UP"] if self.up else ["BROADCAST"],
                                  "linkinfo": {"info_kind": "bridge"}}]), ""
        if label == "probe":
            port, source_port = int(a[-2]), int(a[-1])
            if source_port in self.ports:
                # Reusing a prior accepted tuple simulates conntrack bypass.
                result = "open"
            else:
                self.ports.add(source_port)
                alive = self.running and (self.ssh if port == 22 else self.listener)
                result = "refused" if not alive else "open"
                if self.enabled and self.rules and (port != 22 or self.source != fw.GATEWAY):
                    result = "dropped"
            self.probes.append(result)
            return 0, result + "\n", ""
        self.mutations.append(label)
        if label == "attach":
            self.config["net0"] = a[-1]
            (self.brif / "veth900i0").touch()
        elif label == "detach":
            self.config.pop("net0", None)
            (self.brif / "veth900i0").unlink(missing_ok=True)
        elif label == "address_add":
            self.addrs.append({"family": "inet", "local": fw.GATEWAY, "prefixlen": 24, "scope": "global"})
        elif label == "address_del":
            self.addrs = [v for v in self.addrs if v["local"] != a[3].split("/")[0]]
        elif label == "link_set": self.up = a[-1] == "up"
        elif label == "listener_start":
            self.listener = True
            self.listener_state = "active"
        elif label == "listener_stop":
            self.listener = False
            self.listener_state = "absent"
        elif label in ("restart", "cleanup_restart"):
            self.enabled = (self.paths.firewall / "cluster.fw").exists()
            self.rules = self.enabled
            self.daemon = "running"
            if self.enabled:
                self.source = (fw.OTHER if fw.OTHER.encode() in
                               (self.paths.firewall / "cluster.fw").read_bytes() else fw.GATEWAY)
        elif label == "firewall_stop": self.daemon = "stopped"
        elif label == "arm": self.timer = "active"
        elif label == "disarm":
            self.timer = self.service = "absent"
        elif label == "rollback":
            self.recovery = True
            try:
                code = fw.rollback(Path(a[a.index("--rollback") + 1]), self.run,
                                   inherited_fd=int(a[-1]), clock=lambda: self.now)
                return code, "", ""
            finally:
                self.recovery = False
        else: raise AssertionError(label)
        return 0, "", ""


def isolated_runner_test(method):
    """Give the real single-command CLI boundary its own process, as in use.

    Other provisioning fixtures may retain children in the suite process. Do
    not reap or signal those children just to prepare a test. Fork also retains
    in-memory source mutations, unlike re-importing the unmodified module.
    """
    @functools.wraps(method)
    def isolated(self):
        pid = os.fork()
        if pid == 0:
            try:
                method(self)
            except BaseException:
                traceback.print_exc()
                os._exit(1)
            os._exit(0)
        _, status = os.waitpid(pid, 0)
        self.assertEqual(os.waitstatus_to_exitcode(status), 0, "isolated runner regression failed")
    return isolated


def descendant_command(marker, delay=0.5):
    # The leader exits immediately; its child holds the captured pipes open.
    return [sys.executable, "-I", "-c",
            "import os,time; from pathlib import Path; "
            "pid=os.fork(); "
            "os._exit(0) if pid else None; "
            f"time.sleep({delay}); Path({str(marker)!r}).write_text('late writer')"]


class WindowTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.fake = FakePVE(Path(self.temp.name))

    def window(self, vmid="900", uid=0):
        return fw.Window(vmid, self.fake.paths, self.fake.run,
                         uid=lambda: uid, clock=lambda: self.fake.now)

    def execute(self, **kwargs):
        self.window_instance = self.window(**kwargs)
        return self.window_instance.execute()

    def refuse(self, **kwargs):
        self.assertEqual(self.execute(**kwargs), 2)
        self.assertEqual(self.fake.mutations, [])
        self.assertFalse(self.fake.paths.evidence.exists())
        self.assertFalse(self.fake.paths.intent.exists())

    def test_happy_path_and_exact_restoration(self):
        before = self.fake.snapshot()
        self.assertEqual(self.execute(), 0)
        self.assertEqual(self.fake.probes, ["open", "open", "open", "dropped", "dropped", "open"])
        self.assertEqual(self.fake.snapshot(), before)
        self.assertTrue(all(self.window_instance.result.values()))

    def test_bridge_mac_changes_on_attach_and_detach(self):
        observations = []
        def hook(label, argv):
            if label == "link":
                observations.append((self.fake.bridge_index, self.fake.bridge_mac))
        self.fake.hook = hook
        self.assertEqual(self.execute(), 0)
        self.assertEqual(observations[0], (7, "00:00:00:00:00:00"))
        self.assertIn((7, "02:00:00:00:00:01"), observations)
        self.assertEqual(observations[-1], (7, "00:00:00:00:00:00"))
        self.assertEqual(self.fake.mutations.count("attach"), 1)
        self.assertEqual(self.fake.mutations.count("detach"), 1)
        self.assertTrue(self.window_instance.result["cleanup_ok"])

    def test_clean_verification_ignores_recorded_mac(self):
        window = self.window()
        window.preflight()
        # A retained receipt may contain a different historical MAC.
        window.plan["link"]["mac"] = "02:00:00:00:00:07"
        window.verify_clean()

    def test_bridge_index_change_is_refused_by_target_and_clean_checks(self):
        window = self.window()
        window.preflight()
        self.fake.bridge_index = 8
        for check in (window.check_target, window.verify_clean):
            with self.subTest(check=check.__name__):
                with self.assertRaisesRegex(fw.Failure, "bridge_identity"):
                    check()

    def test_clean_verification_refuses_index_change_on_final_link_read(self):
        window = self.window()
        window.preflight()
        reads = []
        def hook(label, argv):
            if label == "link":
                reads.append(label)
                if len(reads) == 2:
                    self.fake.bridge_index = 8
        self.fake.hook = hook
        with self.assertRaisesRegex(fw.Failure, "bridge_identity"):
            window.verify_clean()
        self.assertEqual(len(reads), 2)

    def test_bridge_index_change_after_attachment_is_unknown(self):
        def hook(label, argv):
            if label == "link" and "net0" in self.fake.config:
                self.fake.bridge_index = 8
        self.fake.hook = hook
        self.assertEqual(self.execute(), 4)
        self.assertIn("net0", self.fake.config)
        self.assertEqual(self.fake.timer, "active")
        self.assertEqual(self.fake.probes, [])
        self.assertNotIn("detach", self.fake.mutations)
        self.assertNotIn("disarm", self.fake.mutations)

    def test_bridge_index_change_before_cleanup_is_unknown(self):
        def hook(label, argv):
            if label == "rollback":
                self.fake.bridge_index = 8
        self.fake.hook = hook
        self.assertEqual(self.execute(), 4)
        self.assertEqual(len(self.fake.probes), 6)
        self.assertIn("net0", self.fake.config)
        self.assertEqual(self.fake.timer, "active")
        self.assertNotIn("detach", self.fake.mutations)
        self.assertNotIn("disarm", self.fake.mutations)

    def test_timer_recovery_accepts_mac_change_but_refuses_index_change(self):
        for changed_index in (False, True):
            with self.subTest(changed_index=changed_index), tempfile.TemporaryDirectory() as tmp:
                self.fake = FakePVE(Path(tmp))
                def hook(label, argv):
                    if label == "rollback":
                        raise fw.Failure("synthetic synchronous recovery failure")
                self.fake.hook = hook
                self.assertEqual(self.execute(), 4)
                self.assertEqual(len(self.fake.probes), 6)
                self.assertEqual(self.fake.bridge_mac, "02:00:00:00:00:01")
                self.fake.hook = None
                if changed_index:
                    self.fake.bridge_index = 8
                arm = next(a for label, a, _ in self.fake.calls if label == "arm")
                rollback_arg = arm.index("--rollback")
                spec = importlib.util.spec_from_file_location("s0l_frozen_recovery", arm[rollback_arg - 1])
                recovery = importlib.util.module_from_spec(spec)
                spec.loader.exec_module(recovery)
                start = len(self.fake.mutations)
                self.assertEqual(recovery.rollback(Path(arm[rollback_arg + 1]), self.fake.run),
                                 4 if changed_index else 0)
                if changed_index:
                    self.assertEqual(len(self.fake.mutations), start)
                    self.assertIn("net0", self.fake.config)
                else:
                    self.assertNotIn("net0", self.fake.config)
                    self.assertEqual(self.fake.bridge_mac, "00:00:00:00:00:00")
                    # Timer recovery leaves the timer/marker for owner reconciliation.
                    self.window_instance.verify_clean()
                    self.assertEqual(self.fake.mutations.count("detach"), 1)
                self.assertEqual(self.fake.timer, "active")
                self.assertTrue(self.fake.paths.marker.exists())
                self.assertNotIn("disarm", self.fake.mutations)

    def test_rollback_loads_literal_old_format_plan_with_mac(self):
        # Handwritten old schema, never produced by the current preflight/prepare.
        plan = json.loads('''{
            "node": "pve-node", "vmid": "900", "paths": {},
            "config": {"tags": "w12-rehearsal", "rootfs": "synthetic:volume"},
            "link": {"index": 7, "mac": "00:00:00:00:00:00", "up": true},
            "daemon": "running", "addresses": [["inet6", "fe80::1", 64]],
            "net": {"name": "eth0", "bridge": "vmbrs0r", "ip": "192.0.2.10/24",
                    "gw": "192.0.2.1", "type": "veth", "firewall": "1",
                    "hwaddr": "02:00:00:00:00:01"}
        }''')
        plan["paths"] = self.fake.paths.export()
        self.fake.addrs = [{"family": "inet6", "local": "fe80::1", "prefixlen": 64}]
        self.fake.config["net0"] = ",".join(k + "=" + v for k, v in plan["net"].items())
        (self.fake.brif / "veth900i0").touch()
        self.fake.timer = "active"
        self.fake.paths.evidence.mkdir(mode=0o700)
        plan_path = self.fake.paths.evidence / "plan.json"
        plan_path.write_text(json.dumps(plan))
        self.fake.paths.marker.write_text(json.dumps({"plan": str(plan_path)}))
        (self.fake.paths.evidence / "ownership.json").write_text('''{
            "files": {}, "listener": false, "firewall": false,
            "operations": [{"operation": "attach", "state": "complete", "upid": null}],
            "quiescence_unknown": false
        }''')
        self.assertEqual(self.window().link()["mac"], "02:00:00:00:00:01")
        marker_before = self.fake.paths.marker.read_bytes()
        self.assertEqual(fw.rollback(plan_path, self.fake.run), 0)
        self.assertEqual(self.fake.mutations, ["detach"])
        self.assertNotIn("net0", self.fake.config)
        self.assertEqual(self.window().link(), {"index": 7, "mac": "00:00:00:00:00:00", "up": True})
        self.assertEqual(self.window().addresses(), [["inet6", "fe80::1", 64]])
        self.assertEqual(self.fake.paths.marker.read_bytes(), marker_before)

    def test_recorded_attached_link_and_addresses_parse(self):
        documents = {
            ("ip", "-j", "-d", "link", "show", "dev", "vmbrs0r"): ATTACHED_LINK,
            ("ip", "-j", "address", "show", "dev", "vmbrs0r"): ATTACHED_ADDRESSES,
        }
        calls = []
        def recording(argv, timeout):
            calls.append(tuple(argv))
            return 0, documents[tuple(argv)].read_text(), ""
        window = fw.Window("900", self.fake.paths, recording)
        self.assertEqual(window.link(), {"index": 7, "mac": "02:00:00:00:00:01", "up": True})
        self.assertEqual(window.addresses(), [["inet6", "fe80::1", 64]])
        self.assertEqual(calls, list(documents))

    def test_fake_attached_state_uses_recorded_documents(self):
        self.fake.addrs = [{"family": "inet6", "local": "fe80::1", "prefixlen": 64}]
        original = self.fake.run
        seen = {}
        def attached(argv, timeout):
            result = original(argv, timeout)
            label = self.fake.classify(list(argv))
            if "net0" in self.fake.config and label in ("link", "addresses"):
                document = ATTACHED_LINK if label == "link" else ATTACHED_ADDRESSES
                seen[label] = document.read_text()
                return 0, seen[label], ""
            return result
        self.fake.run = attached
        window = self.window()
        window.preflight()
        self.assertEqual(window.plan["link"]["mac"], "00:00:00:00:00:00")
        window.prepare()
        value = ",".join(k + "=" + v for k, v in window.plan["net"].items())
        window.command(["pct", "set", "900", "--net0", value], operation="attach")
        self.assertEqual(window.link(), {"index": 7, "mac": "02:00:00:00:00:01", "up": True})
        self.assertEqual(window.addresses(), [["inet6", "fe80::1", 64]])
        self.assertEqual(seen, {"link": ATTACHED_LINK.read_text(), "addresses": ATTACHED_ADDRESSES.read_text()})
        self.assertIn("net0", window.check_target())
        self.assertEqual(fw.rollback(self.fake.paths.evidence / "plan.json", attached), 0)
        self.assertEqual(self.fake.mutations, ["attach", "detach"])
        window.verify_clean()

    def tree_snapshot(self, root):
        # Compare every name, byte, inode, mode and write-related timestamp.
        # Reads can update atime on the host mount; do not write to restore it.
        snapshot = {}
        for path in (root, *sorted(root.rglob("*"))):
            st = path.lstat()
            data = path.read_bytes() if stat.S_ISREG(st.st_mode) else None
            snapshot[str(path.relative_to(root))] = (
                st.st_mode, st.st_ino, st.st_mtime_ns, st.st_ctime_ns, data)
        return snapshot

    def preflight_cli(self, *extra):
        windows = []
        original = fw.Window.__init__
        def init(window, vmid, paths):
            original(window, vmid, self.fake.paths, self.fake.run,
                     uid=lambda: 0, clock=lambda: self.fake.now)
            windows.append(window)
        stdout = io.StringIO()
        with mock.patch.object(fw.Window, "__init__", init), \
                mock.patch.object(sys, "stdout", stdout):
            code = fw.main(["900", "--preflight-only", *extra])
        window, = windows
        self.assertFalse(window.started)
        self.assertFalse(any(window.result.values()))
        return code, stdout.getvalue()

    def assert_preflight_commands_read_only(self):
        # Independent, exact argv allowlist: no tool constants/classifier as oracle.
        allowed = {
            ("hostname",), ("pveversion",),
            ("iptables", "--version"), ("ip6tables", "--version"),
            ("pvesh", "get", "/cluster/resources", "--type", "vm", "--output-format", "json"),
            ("pct", "config", "900"), ("pct", "status", "900"),
            ("pct", "exec", "900", "--", "ss", "-H", "-ltn"),
            ("ip", "-j", "-d", "link", "show", "dev", "vmbrs0r"),
            ("ip", "-j", "address", "show", "dev", "vmbrs0r"),
            ("ip", "-j", "route", "show", "table", "all", "exact", "192.0.2.0/24"),
            ("pve-firewall", "status"), ("iptables-save",), ("ip6tables-save",),
            ("systemctl", "show", "--all", "--property=LoadState,ActiveState,SubState,Result", "s0l-fw-rollback.timer"),
            ("systemctl", "show", "--all", "--property=LoadState,ActiveState,SubState,Result", "s0l-fw-rollback.service"),
            ("pct", "exec", "900", "--", "systemctl", "show", "--all",
             "--property=LoadState,ActiveState,SubState,Result", "s0l-listen.service"),
        }
        self.assertTrue(self.fake.calls)
        for _, argv, _ in self.fake.calls:
            self.assertIn(tuple(argv), allowed)
        self.assertEqual(self.fake.mutations, [])

    def test_preflight_only_is_read_only_with_absent_or_existing_intent(self):
        for existing_intent in (False, True):
            with self.subTest(existing_intent=existing_intent), tempfile.TemporaryDirectory() as tmp:
                self.fake = FakePVE(Path(tmp))
                # Retained unrelated content must survive unchanged too.
                retained = self.fake.paths.operator_dir / "retained"
                retained.mkdir()
                (retained / "receipt").write_bytes(b"synthetic retained receipt\n")
                if existing_intent:
                    self.fake.paths.intent.write_bytes(b"CLEAN\n")
                    self.fake.paths.intent.chmod(0o600)
                before = self.tree_snapshot(Path(tmp))
                state = self.fake.snapshot()
                self.assertEqual(self.preflight_cli(), (0, "PREFLIGHT_OK\n"))
                self.assertEqual(self.tree_snapshot(Path(tmp)), before)
                self.assertEqual(self.fake.snapshot(), state)
                self.assert_preflight_commands_read_only()

    def test_preflight_only_refuses_legacy_backend_without_writes(self):
        original = self.fake.run
        def legacy(argv, timeout):
            result = original(argv, timeout)
            if argv == ["iptables", "--version"]:
                return 0, "iptables v1.8.11 (legacy)\n", ""
            return result
        self.fake.run = legacy
        before = self.tree_snapshot(Path(self.temp.name))
        code, output = self.preflight_cli()
        expected = io.StringIO()
        fw.print_result(self.window().result, 2, expected)
        self.assertEqual((code, output), (2, expected.getvalue()))
        self.assertEqual(self.tree_snapshot(Path(self.temp.name)), before)
        self.assert_preflight_commands_read_only()

    def test_preflight_only_refuses_held_lock_without_writes(self):
        before = self.tree_snapshot(Path(self.temp.name))
        with fw.Lock(self.fake.paths.lock):
            code, output = self.preflight_cli()
        self.assertEqual(code, 2)
        self.assertIn("exit=REFUSED\n", output)
        self.assertEqual(self.tree_snapshot(Path(self.temp.name)), before)
        self.assertEqual(self.fake.calls, [])

    def test_preflight_only_unquiesced_read_does_not_write_existing_evidence(self):
        self.fake.paths.evidence.mkdir(mode=0o700)
        (self.fake.paths.evidence / "ownership.json").write_bytes(b"retained old journal\n")
        def hook(label, argv):
            raise fw.Unquiesced("synthetic unreadable command boundary")
        self.fake.hook = hook
        before = self.tree_snapshot(Path(self.temp.name))
        code, output = self.preflight_cli()
        self.assertEqual(code, 2)
        self.assertIn("exit=REFUSED\n", output)
        self.assertEqual(self.tree_snapshot(Path(self.temp.name)), before)
        self.assert_preflight_commands_read_only()

    def test_preflight_only_cannot_combine_with_internal_modes(self):
        for extra in (("--rollback", "synthetic-plan.json"), ("--probe", "22", "45000")):
            with self.subTest(extra=extra), mock.patch.object(sys, "stderr", io.StringIO()), \
                    mock.patch.object(fw, "rollback") as rollback, \
                    mock.patch.object(fw, "socket_probe") as probe:
                with self.assertRaises(SystemExit) as raised:
                    fw.main(["--preflight-only", *extra])
                self.assertEqual(raised.exception.code, 2)
                rollback.assert_not_called()
                probe.assert_not_called()

    def test_nf_tables_backend_without_tables_prints_nothing(self):
        # With the nf_tables backend and no iptables-nft table, *-save is
        # empty. That is the absence of PVEFW chains, not a malformed read.
        original = self.fake.run
        def silent(argv, timeout):
            if self.fake.classify(list(argv)) in ("iptables-save", "ip6tables-save") and not self.fake.enabled:
                return 0, "", ""
            return original(argv, timeout)
        self.fake.run = silent
        before = self.fake.snapshot()
        self.assertEqual(self.execute(), 0)
        self.assertEqual(self.fake.snapshot(), before)

    def test_empty_rules_after_enable_are_not_applied(self):
        original = self.fake.run
        def silent(argv, timeout):
            if self.fake.classify(list(argv)) in ("iptables-save", "ip6tables-save") and self.fake.enabled:
                return 0, "", ""
            return original(argv, timeout)
        self.fake.run = silent
        self.assertEqual(self.execute(), 3)

    def test_originally_down_bridge(self):
        self.fake.up = False
        before = self.fake.snapshot()
        self.assertEqual(self.execute(), 0)
        self.assertEqual(self.fake.snapshot(), before)

    def test_originally_stopped_daemon(self):
        self.fake.daemon = "stopped"
        before = self.fake.snapshot()
        self.assertEqual(self.execute(), 0)
        self.assertEqual(self.fake.snapshot(), before)

    def test_root_required(self): self.refuse(uid=1000)

    def test_vmid_refusals(self):
        for value in ("", "90", "0900", "900x", "-900", "+900", "900\n", "９００", "1000000000",
                      "101", "210", "3000", "3899", "3900", "3990", "4000", "4999"):
            with self.subTest(value=value):
                self.fake.resources[0]["vmid"] = int(value) if value.isascii() and value.isdecimal() else 900
                self.refuse(vmid=value)

    def test_node_mismatch(self):
        (self.fake.paths.nodes / "pve-node").rename(self.fake.paths.nodes / "wrong-node")
        self.refuse()

    def test_multiple_nodes(self):
        (self.fake.paths.nodes / "another-node").mkdir()
        self.refuse()

    def test_resources_refusals(self):
        for rows in ([], self.fake.resources * 2,
                     [{"vmid": 900, "type": "qemu", "node": "pve-node"}],
                     [{"vmid": 900, "type": "lxc", "node": "another-node"}],
                     [{"vmid": 900, "type": "lxc", "node": "pve-node", "pool": "unrelated"}]):
            with self.subTest(rows=rows):
                self.fake.resources = rows
                self.refuse()

    def test_exact_tags(self):
        for tags in ("", "not-w12-rehearsal-extra", "w12-rehearsal;unrelated", "w12-rehearsal;codex-worker"):
            with self.subTest(tags=tags):
                self.fake.config["tags"] = tags
                self.refuse()

    def test_all_network_indices(self):
        for name in ("net0", "net1", "net99"):
            with self.subTest(name=name):
                self.fake.config[name] = "name=eth0"
                self.refuse()
                del self.fake.config[name]

    def test_stopped_guest(self):
        self.fake.running = False
        self.refuse()

    def test_missing_ssh(self):
        self.fake.ssh = False
        self.refuse()

    def test_non_bridge(self):
        (self.fake.paths.sysnet / fw.BRIDGE / "bridge").rmdir()
        self.refuse()

    def test_bridge_ports(self):
        (self.fake.brif / "foreign").touch()
        self.refuse()

    def test_bridge_addresses(self):
        for address in ({"family": "inet", "local": "192.0.2.12", "prefixlen": 24},
                        {"family": "inet6", "local": "2001:db8::12", "prefixlen": 64}):
            with self.subTest(address=address):
                self.fake.addrs = [address]
                self.refuse()

    def test_route_refusal(self):
        self.fake.routes = [{"dst": "192.0.2.0/24", "dev": "other"}]
        self.refuse()

    def test_enabled_firewall(self):
        self.fake.enabled = True
        self.refuse()

    def test_existing_firewall_files(self):
        (self.fake.paths.firewall / "unexpected.fw").touch()
        self.refuse()

    def test_host_file_including_dangling_symlink(self):
        self.fake.hostfw.symlink_to("missing")
        self.refuse()

    def test_stale_rollback_artifact(self):
        self.fake.paths.marker.symlink_to("missing")
        self.refuse()

    def test_legacy_rollback_script_is_stale_and_never_removed(self):
        legacy = self.fake.paths.operator_dir / "s0l-fw-rollback.sh"
        legacy.write_bytes(b"synthetic retained artifact\n")
        self.refuse()
        self.assertTrue(legacy.exists())

    def test_missing_bridge_ports_directory(self):
        self.fake.brif.rmdir()
        self.refuse()

    def test_unit_preconditions(self):
        for attr in ("timer", "service", "listener_state"):
            for state in ("active", "activating", "failed"):
                with self.subTest(unit=attr, state=state):
                    setattr(self.fake, attr, state)
                    self.refuse()
                    setattr(self.fake, attr, "absent")

    def test_command_read_failures_are_not_absence(self):
        for label in ("hostname", "version", "backend", "resources", "config", "guest_status", "listeners",
                      "firewall_status", "addresses", "link", "route", "timer", "service",
                      "listener_status", "iptables-save", "ip6tables-save"):
            for suffix in ("", "_unreadable", "_timeout"):
                with self.subTest(command=label + suffix):
                    self.fake.fault = label + suffix
                    self.refuse()

    def test_directory_read_failures(self):
        original = fw.entries
        for path in (self.fake.paths.nodes, self.fake.paths.firewall, self.fake.brif):
            with self.subTest(path=path.name):
                def read(p):
                    if p == path: raise PermissionError("synthetic")
                    return original(p)
                with mock.patch.object(fw, "entries", side_effect=read): self.refuse()

    def test_intent_unwritable(self):
        with mock.patch.object(fw, "writable", return_value=False): self.refuse()

    def test_intent_write_and_fsync_failure(self):
        for name in ("append_record", "sync_directory"):
            with self.subTest(name=name):
                with mock.patch.object(fw, name, side_effect=OSError("synthetic")):
                    self.assertEqual(self.execute(), 2)
                self.assertEqual(self.fake.mutations, [])

    def test_second_invocation_lock(self):
        with fw.Lock(self.fake.paths.lock): self.refuse()

    def test_forward_command_failures(self):
        for label in ("arm", "attach", "address_add", "link_set", "listener_start", "restart", "probe"):
            with self.subTest(command=label):
                with tempfile.TemporaryDirectory() as tmp:
                    self.fake = FakePVE(Path(tmp))
                    before = self.fake.snapshot()
                    fired = []
                    def hook(current, argv):
                        if current == label and not fired:
                            fired.append(True)
                            raise fw.Failure("command")
                    self.fake.hook = hook
                    self.assertEqual(self.execute(), 3 if label == "probe" else 4)
                    if label != "probe":
                        self.assertNotIn("disarm", self.fake.mutations)
                    if label == "probe":
                        self.assertEqual(self.fake.snapshot(), before)

    def test_partial_attach_reconciled_without_replay(self):
        original = self.fake.run
        def partial(argv, timeout):
            result = original(argv, timeout)
            if self.fake.classify(list(argv)) == "attach": return 1, self.fake.task_id, "synthetic"
            return result
        window = fw.Window("900", self.fake.paths, partial, uid=lambda: 0)
        self.assertEqual(window.execute(), 3)
        self.assertEqual(self.fake.mutations.count("attach"), 1)
        self.assertEqual(self.fake.mutations.count("detach"), 1)
        self.assertNotIn("net0", self.fake.config)

    def test_mutation_readbacks(self):
        for label in ("attach", "address_add", "link_set", "listener_start", "arm"):
            with self.subTest(command=label), tempfile.TemporaryDirectory() as tmp:
                self.fake = FakePVE(Path(tmp))
                self.fake.up = False
                original = self.fake.run
                def noop(argv, timeout):
                    if self.fake.classify(list(argv)) == label: return 0, "", ""
                    return original(argv, timeout)
                window = fw.Window("900", self.fake.paths, noop, uid=lambda: 0)
                self.assertEqual(window.execute(), 3)
                self.assertFalse(window.result["A33_named_group_enforced"])

    def test_firewall_bytes_include_trailing_newline(self):
        original = fw.read_bytes
        for suffix in (b"", b"\n\n", b"changed\n"):
            with self.subTest(suffix=suffix), tempfile.TemporaryDirectory() as tmp:
                self.fake = FakePVE(Path(tmp))
                corrupted = []
                def read(path):
                    data = original(path)
                    if path.name == "host.fw" and data and not corrupted:
                        corrupted.append(True)
                        return data.rstrip(b"\n") + suffix
                    return data
                with mock.patch.object(fw, "read_bytes", side_effect=read):
                    self.assertEqual(self.execute(), 3)
                self.assertEqual(self.fake.probes, ["open", "open"])

    def test_enabled_without_applied_rules(self):
        def hook(label, argv):
            if label in ("iptables-save", "ip6tables-save") and self.fake.enabled:
                self.fake.rules = False
        self.fake.hook = hook
        self.assertEqual(self.execute(), 3)

    def test_cleanup_failures_preserve_timer(self):
        for label in ("cleanup_restart", "listener_stop", "listener_status", "rollback",
                      "disarm", "config", "addresses", "link", "firewall_status", "iptables-save", "ip6tables-save", "timer", "service"):
            with self.subTest(command=label), tempfile.TemporaryDirectory() as tmp:
                self.fake = FakePVE(Path(tmp))
                def hook(current, argv):
                    if len(self.fake.probes) == 6 and current == label:
                        raise fw.Failure("command")
                self.fake.hook = hook
                self.assertEqual(self.execute(), 4)
                self.assertEqual(self.fake.timer, "active")
                self.assertFalse(self.window_instance.result["A33_named_group_enforced"])

    def test_rollback_nonzero_even_when_observed_clean(self):
        original = self.fake.run
        def nonzero(argv, timeout):
            result = original(argv, timeout)
            if self.fake.classify(list(argv)) == "rollback": return 1, "", "synthetic"
            return result
        window = fw.Window("900", self.fake.paths, nonzero, uid=lambda: 0)
        self.assertEqual(window.execute(), 4)
        self.assertEqual(self.fake.timer, "active")

    def test_failure_path_also_checks_rollback_status(self):
        original = self.fake.run
        def nonzero(argv, timeout):
            if self.fake.classify(list(argv)) == "restart" and not self.fake.recovery:
                return 1, "", "synthetic"
            result = original(argv, timeout)
            if self.fake.classify(list(argv)) == "rollback": return 1, "", "synthetic"
            return result
        window = fw.Window("900", self.fake.paths, nonzero, uid=lambda: 0)
        self.assertEqual(window.execute(), 4)
        self.assertEqual(self.fake.timer, "active")

    def test_endpoint_death_after_allow(self):
        def hook(label, argv):
            if len(self.fake.probes) == 3:
                self.fake.ssh = False
        self.fake.hook = hook
        self.assertEqual(self.execute(), 3)
        self.assertFalse(self.window_instance.result["A33_named_group_enforced"])

    def test_probe_error_is_not_drop(self):
        original = self.fake.run
        def probe_error(argv, timeout):
            if "--probe" in argv and len(self.fake.probes) == 3: return 0, "error\n", ""
            return original(argv, timeout)
        window = fw.Window("900", self.fake.paths, probe_error, uid=lambda: 0)
        self.assertEqual(window.execute(), 3)
        self.assertFalse(window.result["other_port_blocked"])

    def test_refused_is_not_drop(self):
        original = self.fake.run
        def refused(argv, timeout):
            result = original(argv, timeout)
            if "--probe" in argv and result[1] == "dropped\n": return 0, "refused\n", ""
            return result
        window = fw.Window("900", self.fake.paths, refused, uid=lambda: 0)
        self.assertEqual(window.execute(), 1)
        self.assertFalse(window.result["A33_named_group_enforced"])

    def test_fresh_connection_tuples_and_positive_control(self):
        self.assertEqual(self.execute(), 0)
        probe_commands = [a for label, a, _ in self.fake.calls if label == "probe"]
        self.assertEqual(len({a[-1] for a in probe_commands}), 6)
        self.assertEqual(self.fake.source, fw.GATEWAY)

    def test_signals_run_cleanup(self):
        for sig in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP):
            with self.subTest(signal=sig), tempfile.TemporaryDirectory() as tmp:
                self.fake = FakePVE(Path(tmp))
                fired = []
                def hook(label, argv):
                    if label == "probe" and not fired:
                        fired.append(True)
                        os.kill(os.getpid(), sig)
                self.fake.hook = hook
                self.assertEqual(self.execute(), 5)
                self.assertEqual(self.fake.timer, "absent")
                self.assertNotIn("net0", self.fake.config)

    def test_deadline_runs_failure_path_with_cleanup_reserve(self):
        def hook(label, argv):
            if label == "restart" and not self.fake.recovery:
                self.fake.now = fw.FORWARD_SECONDS + 1
        self.fake.hook = hook
        self.assertEqual(self.execute(), 3)
        self.assertEqual(self.fake.timer, "absent")

    def test_intent_durable_before_first_submission(self):
        observed = []
        synced = set()
        real_sync = os.fsync
        def sync(fd):
            st = os.fstat(fd)
            synced.add((st.st_dev, st.st_ino))
            real_sync(fd)
        def hook(label, argv):
            if label == "arm":
                for path in (self.fake.paths.intent, self.fake.paths.intent.parent,
                             self.fake.paths.evidence / "events.log", self.fake.paths.evidence):
                    st = path.stat()
                    self.assertIn((st.st_dev, st.st_ino), synced)
                observed.append(self.fake.paths.intent.read_text())
                self.assertIn("INTENT\n", observed[-1])
                self.assertTrue(self.fake.paths.evidence.exists())
        self.fake.hook = hook
        with mock.patch.object(os, "fsync", side_effect=sync) as sync_mock:
            self.assertEqual(self.execute(), 0)
            self.assertGreater(sync_mock.call_count, 3)
        self.assertEqual(len(observed), 1)

    def test_evidence_failure_after_mutation_rolls_back(self):
        original = fw.append_record
        failed = []
        def append(path, token):
            if self.fake.listener and not failed:
                failed.append(True)
                raise OSError("synthetic-sensitive")
            return original(path, token)
        with mock.patch.object(fw, "append_record", side_effect=append):
            self.assertEqual(self.execute(), 3)
        self.assertEqual(self.fake.timer, "absent")

    def test_logs_and_stdout_are_fixed_vocabulary(self):
        self.assertEqual(self.execute(), 0)
        for path in (self.fake.paths.intent, self.fake.paths.evidence / "events.log"):
            for line in path.read_text().splitlines():
                self.assertIn(line, fw.EVENTS)
        stream = io.StringIO()
        fw.print_result(self.window_instance.result, 0, stream)
        text = stream.getvalue()
        self.assertNotIn("900", text)
        self.assertNotIn(str(self.fake.paths.operator_dir), text)
        self.assertIn("exit=PASS", text)


    def test_missing_baseline_link_local_cannot_certify_clean(self):
        self.fake.addrs = [{"family": "inet6", "local": "fe80::1", "prefixlen": 64}]
        def hook(label, argv):
            if label == "rollback":
                self.fake.addrs = [v for v in self.fake.addrs if v["family"] != "inet6"]
        self.fake.hook = hook
        self.assertEqual(self.execute(), 4)
        self.assertEqual(self.fake.timer, "active")

    def test_link_local_side_effect_is_removed(self):
        def hook(label, argv):
            if label == "listener_start":
                self.fake.addrs.append({"family": "inet6", "local": "fe80::1", "prefixlen": 64})
        self.fake.hook = hook
        self.assertEqual(self.execute(), 0)
        self.assertEqual(self.fake.addrs, [])

    def test_foreign_firewall_replacement_not_deleted(self):
        def hook(label, argv):
            if label == "rollback":
                self.fake.hostfw.write_bytes(b"foreign\n")
        self.fake.hook = hook
        self.assertEqual(self.execute(), 4)
        self.assertEqual(self.fake.hostfw.read_bytes(), b"foreign\n")
        self.assertEqual(self.fake.timer, "active")

    def test_cleanup_directory_read_errors(self):
        original = fw.entries
        for name in ("firewall", "brif"):
            with self.subTest(directory=name), tempfile.TemporaryDirectory() as tmp:
                self.fake = FakePVE(Path(tmp))
                target = self.fake.paths.firewall if name == "firewall" else self.fake.brif
                def read(path):
                    if path == target and len(self.fake.probes) == 6:
                        raise PermissionError("synthetic")
                    return original(path)
                with mock.patch.object(fw, "entries", side_effect=read):
                    self.assertEqual(self.execute(), 4)
                self.assertEqual(self.fake.timer, "active")

    def test_unreadable_or_failed_listener_after_stop(self):
        def hook(label, argv):
            if label == "listener_status" and self.fake.recovery and not self.fake.listener:
                self.fake.listener_state = "failed"
        self.fake.hook = hook
        self.assertEqual(self.execute(), 4)
        self.assertEqual(self.fake.timer, "active")

    def test_rollback_service_race_is_unknown_without_forward_mutation(self):
        def hook(label, argv):
            if label == "timer" and self.fake.timer == "active":
                self.fake.service = "activating"
        self.fake.hook = hook
        self.assertEqual(self.execute(), 4)
        self.assertNotIn("attach", self.fake.mutations)
        self.assertNotIn("disarm", self.fake.mutations)
        self.assertNotIn("rollback", self.fake.mutations)

    def test_timer_stop_readback_catches_noop(self):
        original = self.fake.run
        def noop(argv, timeout):
            if self.fake.classify(list(argv)) == "disarm": return 0, "", ""
            return original(argv, timeout)
        window = fw.Window("900", self.fake.paths, noop, uid=lambda: 0)
        self.assertEqual(window.execute(), 4)
        self.assertEqual(self.fake.timer, "active")

    def test_ambiguous_stop_is_not_replayed_or_claimed_armed(self):
        original = self.fake.run
        def ambiguous(argv, timeout):
            result = original(argv, timeout)
            if self.fake.classify(list(argv)) == "disarm": return 1, "", "synthetic"
            return result
        window = fw.Window("900", self.fake.paths, ambiguous, uid=lambda: 0)
        self.assertEqual(window.execute(), 4)
        self.assertEqual(self.fake.mutations.count("disarm"), 1)
        self.assertFalse(window.result["cleanup_ok"])

    def test_baseline_failure_stops_before_enablement(self):
        original = self.fake.run
        def closed(argv, timeout):
            if "--probe" in argv: return 0, "refused\n", ""
            return original(argv, timeout)
        window = fw.Window("900", self.fake.paths, closed, uid=lambda: 0)
        self.assertEqual(window.execute(), 1)
        self.assertNotIn("restart", self.fake.mutations)

    def test_missing_positive_control_is_not_pass(self):
        original = self.fake.run
        def unreachable(argv, timeout):
            result = original(argv, timeout)
            if "--probe" in argv and len(self.fake.probes) == 6:
                return 0, "dropped\n", ""
            return result
        window = fw.Window("900", self.fake.paths, unreachable, uid=lambda: 0)
        self.assertEqual(window.execute(), 1)
        self.assertFalse(window.result["restored_source_allows"])

    def test_bypass_is_not_enforcement(self):
        original = self.fake.run
        def bypass(argv, timeout):
            result = original(argv, timeout)
            if "--probe" in argv: return 0, "open\n", ""
            return result
        window = fw.Window("900", self.fake.paths, bypass, uid=lambda: 0)
        self.assertEqual(window.execute(), 1)

    def test_partial_address_add_is_reconciled(self):
        original = self.fake.run
        def partial(argv, timeout):
            result = original(argv, timeout)
            if self.fake.classify(list(argv)) == "address_add": return 1, self.fake.task_id, "synthetic"
            return result
        window = fw.Window("900", self.fake.paths, partial, uid=lambda: 0)
        self.assertEqual(window.execute(), 3)
        self.assertEqual(self.fake.addrs, [])
        self.assertEqual(self.fake.mutations.count("address_add"), 1)

    def test_retirement_failure_keeps_recovery_executable_and_timer(self):
        original = Path.unlink
        def unlink(path, *args, **kwargs):
            if path == self.fake.paths.marker: raise OSError("synthetic")
            return original(path, *args, **kwargs)
        with mock.patch.object(Path, "unlink", unlink):
            self.assertEqual(self.execute(), 4)
        self.assertEqual(self.fake.timer, "active")
        self.assertTrue((self.fake.paths.evidence / "recovery.py").exists())
        self.assertTrue(self.fake.paths.marker.exists())

    def test_failing_signal_cleanup_is_unknown(self):
        fired = []
        def hook(label, argv):
            if label == "restart" and not fired:
                fired.append(True)
                os.kill(os.getpid(), signal.SIGTERM)
            if label == "rollback": raise fw.Failure("command")
        self.fake.hook = hook
        self.assertEqual(self.execute(), 4)
        self.assertEqual(self.fake.timer, "active")

    def test_internal_exception_is_termination_clean(self):
        def hook(label, argv):
            if label == "probe" and not self.fake.recovery: raise RuntimeError("synthetic-sensitive")
        self.fake.hook = hook
        self.assertEqual(self.execute(), 5)
        self.assertEqual(self.fake.timer, "absent")

    def test_total_deadline_never_disarms(self):
        def hook(label, argv):
            if label == "rollback": self.fake.now = fw.WINDOW_SECONDS + 1
        self.fake.hook = hook
        self.assertEqual(self.execute(), 4)
        self.assertNotIn("disarm", self.fake.mutations)

    def test_one_shot_delay_and_command_budgets(self):
        self.assertEqual(self.execute(), 0)
        arm = next(a for label, a, _ in self.fake.calls if label == "arm")
        self.assertIn(f"--on-active={fw.TIMER_SECONDS}s", arm)
        self.assertGreater(fw.TIMER_SECONDS, fw.WINDOW_SECONDS + 30)
        self.assertLessEqual(fw.WINDOW_SECONDS, 240)
        self.assertLessEqual(self.window_instance.end + fw.QUIESCE_SECONDS, fw.WINDOW_SECONDS)
        self.assertFalse(any("OnUnitActiveSec" in a or "OnCalendar" in a for a in arm))
        self.assertTrue(all(0 < timeout <= fw.RECOVERY_SECONDS for _, _, timeout in self.fake.calls))

    def test_rollback_takes_same_lock(self):
        self.assertEqual(self.execute(), 0)
        with fw.Lock(self.fake.paths.lock):
            self.assertEqual(fw.rollback(self.fake.paths.evidence / "plan.json", self.fake.run), 4)

    def test_recovery_after_completed_cleanup_only_reads(self):
        self.assertEqual(self.execute(), 0)
        before = len(self.fake.mutations)
        self.assertEqual(fw.rollback(self.fake.paths.evidence / "plan.json", self.fake.run), 0)
        self.assertEqual(len(self.fake.mutations), before)

    def test_timer_uses_frozen_recovery_copy(self):
        self.assertEqual(self.execute(), 0)
        recovery = self.fake.paths.evidence / "recovery.py"
        self.assertEqual(recovery.read_bytes(), SOURCE.read_bytes())
        arm = next(a for label, a, _ in self.fake.calls if label == "arm")
        self.assertIn(str(recovery), arm)
        self.assertNotIn("--lock-fd", arm)

    def test_private_home_and_existing_evidence(self):
        self.fake.paths.operator_dir.chmod(0o755)
        self.refuse()
        self.fake.paths.operator_dir.chmod(0o700)
        self.fake.paths.evidence.write_bytes(b"retained evidence\n")
        self.assertEqual(self.execute(), 2)
        self.assertEqual(self.fake.mutations, [])
        self.assertFalse(self.fake.paths.intent.exists())

    def test_malformed_observations_refuse(self):
        original = self.fake.run
        for label, value in (("config", ""), ("config", "tags: w12-rehearsal\ntags: other\n"),
                             ("resources", "{}"), ("addresses", "[]"), ("link", "[]"),
                             ("route", "null"), ("timer", "ActiveState=inactive\n"),
                             ("firewall_status", "not enabled or disabled"),
                             ("iptables-save", "garbage\n"), ("ip6tables-save", "# only a warning\ntext\n"), ("backend", "legacy"), ("version", "unknown")):
            with self.subTest(command=label, value=value):
                def malformed(argv, timeout):
                    if self.fake.classify(list(argv)) == label: return 0, value, ""
                    return original(argv, timeout)
                self.fake.run = malformed
                self.refuse()
                self.fake.run = original


    def test_intent_readback_difference_blocks_submission(self):
        original = fw.sync_directory
        damaged = []
        def sync(path):
            original(path)
            if self.fake.paths.intent.exists() and not damaged:
                damaged.append(True)
                self.fake.paths.intent.write_bytes(b"CORRUPTED\n")
        with mock.patch.object(fw, "sync_directory", side_effect=sync):
            self.assertEqual(self.execute(), 2)
        self.assertEqual(self.fake.mutations, [])
        self.assertFalse(self.fake.paths.evidence.exists())

    def test_recovery_copy_readback_difference_blocks_submission(self):
        original = fw.read_bytes
        def read(path):
            data = original(path)
            return data + b"corrupted" if path.name == "recovery.py" else data
        with mock.patch.object(fw, "read_bytes", side_effect=read):
            self.assertEqual(self.execute(), 2)
        self.assertEqual(self.fake.mutations, [])

    def test_each_attachment_readback_is_required_before_continuing(self):
        for missing, expected in (("net", "net_attached"), ("port", "bridge_attachment"),
                                  ("address", "address_added"), ("up", "link_up")):
            with self.subTest(missing=missing), tempfile.TemporaryDirectory() as tmp:
                self.fake = FakePVE(Path(tmp))
                self.fake.up = False
                original = self.fake.run
                def partial(argv, timeout):
                    label = self.fake.classify(list(argv))
                    result = original(argv, timeout)
                    if label == "attach" and missing == "net": self.fake.config.pop("net0")
                    if label == "attach" and missing == "port": (self.fake.brif / "veth900i0").unlink()
                    if label == "address_add" and missing == "address": self.fake.addrs = []
                    if label == "link_set" and missing == "up": self.fake.up = False
                    return result
                window = fw.Window("900", self.fake.paths, partial, uid=lambda: 0)
                window.preflight()
                window.prepare()
                with self.assertRaisesRegex(fw.Failure, expected): window.attach()
                self.assertEqual(self.fake.probes, [])

    def test_clean_verification_rejects_each_dirty_dimension(self):
        for dimension in ("firewall", "files", "rules", "net", "bridge", "addresses", "link", "listener"):
            with self.subTest(dimension=dimension), tempfile.TemporaryDirectory() as tmp:
                self.fake = FakePVE(Path(tmp))
                window = self.window()
                window.preflight()
                if dimension == "firewall": self.fake.enabled = True
                if dimension == "files": self.fake.hostfw.touch()
                if dimension == "rules": self.fake.rules = True
                if dimension == "net": self.fake.config["net0"] = ",".join(k+"="+v for k, v in window.plan["net"].items())
                if dimension == "bridge": (self.fake.brif / "foreign").touch()
                if dimension == "addresses": self.fake.addrs = [{"family": "inet", "local": fw.GATEWAY, "prefixlen": 24}]
                if dimension == "link": self.fake.up = False
                if dimension == "listener": self.fake.listener_state = "failed"
                with self.assertRaises(fw.Failure): window.verify_clean()

    def test_command_output_must_be_readable(self):
        for result in ((0, None, ""), (0, "", None), (0, b"", ""), (0, "", b"")):
            with self.subTest(result=result):
                window = fw.Window("900", self.fake.paths, lambda a, t: result)
                with self.assertRaises(fw.Failure): window.command(["synthetic-read"])

    def test_real_alarm_fences_non_command_work(self):
        fired = []
        def hook(label, argv):
            if label == "probe" and not fired:
                fired.append(True)
                signal.raise_signal(signal.SIGALRM)
        self.fake.hook = hook
        self.assertEqual(self.execute(), 3)
        self.assertEqual(self.fake.timer, "absent")

    def test_cleanup_service_join_is_required(self):
        original = self.fake.run
        def late_service(argv, timeout):
            result = original(argv, timeout)
            if self.fake.classify(list(argv)) == "rollback": self.fake.service = "activating"
            return result
        window = fw.Window("900", self.fake.paths, late_service, uid=lambda: 0)
        self.assertEqual(window.execute(), 4)
        self.assertEqual(self.fake.timer, "active")
        self.assertNotIn("disarm", self.fake.mutations)

    def test_cleanup_timer_unknown_is_not_inactive(self):
        def hook(label, argv):
            if len(self.fake.probes) == 6: self.fake.timer = "failed"
        self.fake.hook = hook
        self.assertEqual(self.execute(), 4)
        self.assertNotIn("rollback", self.fake.mutations)
        self.assertNotIn("disarm", self.fake.mutations)



    def test_listener_socket_without_active_unit_fails(self):
        def hook(label, argv):
            if label == "listener_status" and self.fake.listener:
                self.fake.listener_state = "inactive"
        self.fake.hook = hook
        self.assertEqual(self.execute(), 3)
        self.assertFalse(self.window_instance.result["A33_named_group_enforced"])

    def test_guest_replacement_after_baseline_is_retained(self):
        def hook(label, argv):
            if label == "config" and len(self.fake.probes) >= 2:
                self.fake.config["rootfs"] = "synthetic:replacement"
        self.fake.hook = hook
        self.assertEqual(self.execute(), 4)
        self.assertEqual(self.fake.config["rootfs"], "synthetic:replacement")
        self.assertEqual(self.fake.timer, "active")

    def test_foreign_file_before_source_update_is_not_overwritten(self):
        original = fw.Window.event
        target = self.fake.paths.firewall / "cluster.fw"
        def event(window, token):
            original(window, token)
            if token == "SOURCE":
                target.write_bytes(b"foreign replacement\n")
        with mock.patch.object(fw.Window, "event", event):
            self.assertEqual(self.execute(), 4)
        self.assertEqual(target.read_bytes(), b"foreign replacement\n")
        self.assertEqual(self.fake.timer, "active")

    def test_foreign_marker_before_retirement_is_not_deleted(self):
        original = fw.Window.retire
        def retire(window):
            window.paths.marker.write_bytes(b"foreign marker\n")
            original(window)
        with mock.patch.object(fw.Window, "retire", retire):
            self.assertEqual(self.execute(), 4)
        self.assertEqual(self.fake.paths.marker.read_bytes(), b"foreign marker\n")
        self.assertEqual(self.fake.timer, "active")

    def test_delayed_originals_keep_recovery_across_cleanup_and_disarm(self):
        for operation in ("attach", "address_add", "listener_start", "restart"):
            for boundary in ("rollback", "disarm"):
                with self.subTest(operation=operation, boundary=boundary), tempfile.TemporaryDirectory() as tmp:
                    self.fake = FakePVE(Path(tmp))
                    original = self.fake.run
                    pending = []
                    def delayed(argv, timeout):
                        label = self.fake.classify(list(argv))
                        if label == operation and not pending:
                            pending.append(list(argv))
                            raise TimeoutError("synthetic lost original reply")
                        if label == boundary and pending:
                            original(pending[0], timeout)
                        return original(argv, timeout)
                    window = fw.Window("900", self.fake.paths, delayed, uid=lambda: 0)
                    self.assertEqual(window.execute(), 4)
                    self.assertFalse(window.result["cleanup_ok"])
                    self.assertEqual(self.fake.timer, "active")
                    self.assertTrue(self.fake.paths.marker.exists())
                    self.assertNotIn("disarm", self.fake.mutations)
                    # The same pending operation can finish after the parent exits.
                    # Frozen recovery must still refuse to certify/replay it.
                    original(pending[0], fw.COMMAND_TIMEOUT)
                    count = self.fake.mutations.count(operation)
                    self.assertEqual(fw.rollback(self.fake.paths.evidence / "plan.json", original), 4)
                    self.assertEqual(self.fake.mutations.count(operation), count)

    def test_stale_attachment_inside_disarm_prevents_clean_claim(self):
        original = self.fake.run
        attachment = []
        cancellation_states = []
        def stale_during_disarm(argv, timeout):
            label = self.fake.classify(list(argv))
            if label == "attach":
                attachment.append(list(argv))
            if label == "disarm":
                cancellation_states.append(("net0" in self.fake.config, self.fake.timer))
                # Challenge an already-completed attachment with a stale effect
                # inside cancellation, after cleanup allowed disarm to start.
                original(attachment[0], timeout)
            return original(argv, timeout)
        self.fake.run = stale_during_disarm
        code = self.execute()
        self.assertEqual(cancellation_states, [(False, "active")])
        self.assertEqual(self.fake.mutations.count("disarm"), 1)
        self.assertEqual(self.fake.mutations.count("attach"), 2)
        self.assertEqual(self.fake.config["net0"], attachment[0][-1])
        self.assertEqual(self.fake.timer, "absent")
        self.assertEqual(self.fake.service, "absent")
        self.assertEqual(code, 4)
        self.assertFalse(self.window_instance.result["cleanup_ok"])
        self.assertFalse(self.window_instance.result["A33_named_group_enforced"])

    def test_stopped_loaded_listener_is_not_stopped_again(self):
        for lost_reply in (False, True):
            with self.subTest(lost_reply=lost_reply), tempfile.TemporaryDirectory() as tmp:
                self.fake = FakePVE(Path(tmp))
                original = self.fake.run
                def loaded(argv, timeout):
                    result = original(argv, timeout)
                    if self.fake.classify(list(argv)) == "listener_stop":
                        self.fake.listener_state = "inactive"
                        if lost_reply:
                            raise TimeoutError("synthetic lost stop reply")
                    return result
                self.fake.run = loaded
                window = self.window()
                self.assertEqual(window.execute(), 4 if lost_reply else 0)
                for _ in range(2):  # Explicit second rollback, then the timer path.
                    fw.rollback(self.fake.paths.evidence / "plan.json", loaded)
                    self.assertEqual(self.fake.mutations.count("listener_stop"), 1)

    def test_listener_transitions_do_not_authorize_stop(self):
        for state in ("activating", "deactivating", "reloading"):
            with self.subTest(state=state), tempfile.TemporaryDirectory() as tmp:
                self.fake = FakePVE(Path(tmp))
                def hook(label, argv):
                    if label == "rollback": self.fake.listener_state = state
                self.fake.hook = hook
                self.assertEqual(self.execute(), 4)
                self.assertNotIn("listener_stop", self.fake.mutations)
                self.assertEqual(self.fake.timer, "active")

    @isolated_runner_test
    def test_exited_leader_cannot_write_after_clean_disarm(self):
        original = self.fake.run
        marker = self.fake.paths.firewall / "cluster.fw"
        def escaped(argv, timeout):
            if "--probe" in argv:
                return fw.run(descendant_command(marker), 0.1)
            return original(argv, timeout)
        window = fw.Window("900", self.fake.paths, escaped, uid=lambda: 0)
        code = window.execute()
        time.sleep(0.6)
        self.assertEqual(code, 3)
        self.assertTrue(window.result["cleanup_ok"])
        self.assertEqual(self.fake.timer, "absent")
        self.assertFalse(marker.exists(), "writer survived verified cleanup")

    def test_link_local_baseline_is_preserved(self):
        self.fake.addrs = [{"family": "inet6", "local": "fe80::1", "prefixlen": 64}]
        before = self.fake.snapshot()
        self.assertEqual(self.execute(), 0)
        self.assertEqual(self.fake.snapshot(), before)



    def test_pending_task_is_joined_before_undo(self):
        original = self.fake.run
        pending = []
        observations = []
        def delayed(argv, timeout):
            label = self.fake.classify(list(argv))
            if label == "attach":
                pending.append(list(argv))
                raise subprocess.TimeoutExpired(argv, timeout, output=self.fake.task_id.encode())
            if label == "task_status":
                observations.append(True)
                if len(observations) == 1:
                    self.fake.task_state = "running"
                else:
                    original(pending[0], timeout)
                    self.fake.task_state = "stopped"
            return original(argv, timeout)
        window = fw.Window("900", self.fake.paths, delayed, uid=lambda: 0)
        # Recovery must use the same delegated-task fake, as a separate process would.
        self.fake.run = delayed
        self.assertEqual(window.execute(), 3)
        self.assertGreaterEqual(len(observations), 2)
        self.assertEqual(self.fake.mutations.count("attach"), 1)
        self.assertEqual(self.fake.mutations.count("detach"), 1)
        self.assertNotIn("net0", self.fake.config)
        self.assertEqual(self.fake.timer, "absent")

    def test_different_terminal_task_cannot_settle_pending_attachment(self):
        original = self.fake.run
        pending = []
        observations = []
        other_task = "UPID:pve-node:00000004:00000005:00000006:vzconfig:900:user@realm:"
        self.fake.task_state = "running"
        def wrong_terminal_task(argv, timeout):
            label = self.fake.classify(list(argv))
            if label == "attach":
                pending.append(list(argv))
                raise subprocess.TimeoutExpired(argv, timeout, output=self.fake.task_id.encode())
            if label == "task_status":
                observations.append(argv[2])
                return 0, json.dumps(dict(upid=other_task, status="stopped", exitstatus="OK")), ""
            return original(argv, timeout)
        # Recovery reads the same wrong-but-terminal reply as the forward path.
        self.fake.run = wrong_terminal_task
        code = self.execute()
        self.assertEqual(len(pending), 1)
        self.assertTrue(observations)
        self.assertEqual(set(observations), {f"/nodes/pve-node/tasks/{self.fake.task_id}/status"})
        self.assertNotIn("net0", self.fake.config)
        self.assertEqual(code, 4)
        self.assertFalse(self.window_instance.result["cleanup_ok"])
        self.assertEqual(self.fake.timer, "active")
        self.assertTrue(self.fake.paths.marker.exists())
        self.assertNotIn("disarm", self.fake.mutations)

        # The original can still complete after return. Its late attachment
        # must remain visible and unresolved by another task's successful reply.
        original(pending[0], fw.COMMAND_TIMEOUT)
        self.fake.task_state = "stopped"
        self.assertEqual(self.fake.config["net0"], pending[0][-1])
        self.assertEqual(fw.rollback(self.fake.paths.evidence / "plan.json", self.fake.run), 4)
        self.assertEqual(self.fake.config["net0"], pending[0][-1])
        self.assertEqual(self.fake.mutations.count("attach"), 1)
        self.assertNotIn("detach", self.fake.mutations)
        self.assertEqual(self.fake.timer, "active")
        self.assertTrue(self.fake.paths.marker.exists())

    def test_unresolved_or_unreadable_task_never_disarms(self):
        for observation in ("running", "unknown", "wrong_id", "read_error"):
            with self.subTest(observation=observation), tempfile.TemporaryDirectory() as tmp:
                self.fake = FakePVE(Path(tmp))
                original = self.fake.run
                def pending(argv, timeout):
                    label = self.fake.classify(list(argv))
                    if label == "attach":
                        return 0, self.fake.task_id, ""
                    if label == "task_status":
                        if observation == "read_error": raise TimeoutError("synthetic")
                        return 0, json.dumps(dict(upid="wrong" if observation == "wrong_id" else self.fake.task_id,
                                                  status=observation)), ""
                    return original(argv, timeout)
                self.fake.run = pending
                with mock.patch.object(fw, "TASK_WAIT_SECONDS", 0.06):
                    self.assertEqual(self.execute(), 4)
                self.assertEqual(self.fake.timer, "active")
                self.assertNotIn("disarm", self.fake.mutations)

    @isolated_runner_test
    def test_unquiesced_command_keeps_timer_and_durable_hold(self):
        original = self.fake.run
        popen = fw.subprocess.Popen
        processes = []
        def track(*args, **kwargs):
            process = popen(*args, **kwargs)
            processes.append(process)
            return process
        def escaped(argv, timeout):
            if "--probe" in argv:
                return fw.run(descendant_command(self.fake.paths.firewall / "cluster.fw", 30), 0.1)
            return original(argv, timeout)
        window = fw.Window("900", self.fake.paths, escaped, uid=lambda: 0)
        try:
            with mock.patch.object(fw.subprocess, "Popen", side_effect=track), \
                    mock.patch.object(fw.os, "killpg", return_value=None), \
                    mock.patch.object(fw.signal, "pidfd_send_signal", return_value=None), \
                    mock.patch.object(fw, "QUIESCE_SECONDS", 0.05):
                self.assertEqual(window.execute(), 4)
            self.assertFalse(window.result["cleanup_ok"])
            self.assertEqual(self.fake.timer, "active")
            self.assertTrue(self.fake.paths.marker.exists())
            self.assertEqual(fw.rollback(self.fake.paths.evidence / "plan.json", original), 4)
            self.assertNotIn("disarm", self.fake.mutations)
        finally:
            for process in processes:
                fw.quiesce(process)

    def test_signal_during_original_mutation_is_unknown(self):
        for sig in (signal.SIGINT, signal.SIGTERM, signal.SIGHUP):
            with self.subTest(signal=sig), tempfile.TemporaryDirectory() as tmp:
                self.fake = FakePVE(Path(tmp))
                def hook(label, argv):
                    if label == "attach": signal.raise_signal(sig)
                self.fake.hook = hook
                self.assertEqual(self.execute(), 4)
                self.assertEqual(self.fake.timer, "active")
                self.assertNotIn("disarm", self.fake.mutations)


class LocalBoundaryTests(unittest.TestCase):
    @isolated_runner_test
    def test_preexisting_child_is_refused_without_signalling_it(self):
        child = subprocess.Popen([sys.executable, "-I", "-c", "import time; time.sleep(30)"])
        try:
            with self.assertRaisesRegex(fw.Failure, "command_child_baseline"):
                fw.run([sys.executable, "-I", "-c", "pass"], 1)
            self.assertIsNone(child.poll())
        finally:
            child.kill()
            child.wait()

    @isolated_runner_test
    def test_interruption_between_spawn_and_handle_return_quiesces(self):
        popen = fw.subprocess.Popen
        spawned = []
        def interrupted(*args, **kwargs):
            process = popen(*args, **kwargs)
            process.s0l_prior_children = {}
            spawned.append(process)
            raise fw.Terminated()
        with tempfile.TemporaryDirectory() as tmp:
            marker = Path(tmp) / "late"
            try:
                with mock.patch.object(fw.subprocess, "Popen", side_effect=interrupted):
                    with self.assertRaises(fw.Terminated):
                        fw.run(descendant_command(marker), 2)
                time.sleep(0.7)
                self.assertFalse(marker.exists())
            finally:
                for process in spawned:
                    fw.quiesce(process)
                    process.stdout.close()
                    process.stderr.close()

    @isolated_runner_test
    def test_detached_descendant_is_also_reaped(self):
        with tempfile.TemporaryDirectory() as tmp:
            marker = Path(tmp) / "late"
            argv = descendant_command(marker)
            argv[-1] = argv[-1].replace("time.sleep(0.5)", "os.setsid(); time.sleep(0.5)")
            with self.assertRaises(subprocess.TimeoutExpired):
                fw.run(argv, 0.1)
            time.sleep(0.6)
            self.assertFalse(marker.exists())

    @isolated_runner_test
    def test_interruption_after_leader_exit_reaps_descendant(self):
        with tempfile.TemporaryDirectory() as tmp:
            marker = Path(tmp) / "late"
            argv = descendant_command(marker)
            argv[-1] = argv[-1].replace("time.sleep(0.5)",
                f"time.sleep(0.1); os.kill({os.getpid()}, {int(signal.SIGTERM)}); time.sleep(0.5)")
            def terminate(signum, frame):
                raise fw.Terminated()
            previous = signal.signal(signal.SIGTERM, terminate)
            try:
                with self.assertRaises(fw.Terminated):
                    fw.run(argv, 2)
            finally:
                signal.signal(signal.SIGTERM, previous)
            time.sleep(0.6)
            self.assertFalse(marker.exists())

    @isolated_runner_test
    def test_exited_leader_timeout_kills_delayed_writer(self):
        with tempfile.TemporaryDirectory() as tmp:
            marker = Path(tmp) / "late"
            with self.assertRaises(subprocess.TimeoutExpired):
                fw.run(descendant_command(marker), 0.1)
            time.sleep(0.6)
            self.assertFalse(marker.exists())

    @isolated_runner_test
    def test_runner_hard_timeout_and_decode_error(self):
        started = time.monotonic()
        with self.assertRaises(subprocess.TimeoutExpired):
            fw.run([sys.executable, "-I", "-c", "import time; time.sleep(30)"], 0.05)
        self.assertLess(time.monotonic() - started, 3)
        with self.assertRaises(UnicodeError):
            fw.run([sys.executable, "-I", "-c", "import os; os.write(1,b'\\xff')"], 1)

    def test_socket_outcomes_without_network(self):
        for error, expected in ((None, "open"), (TimeoutError(), "dropped"),
                                (ConnectionRefusedError(), "refused"), (OSError(), "error")):
            with self.subTest(expected=expected):
                sock = mock.MagicMock()
                sock.__enter__.return_value = sock
                sock.connect.side_effect = error
                with mock.patch.object(fw.socket, "socket", return_value=sock):
                    self.assertEqual(fw.socket_probe(22, 45000), expected)
                sock.bind.assert_called_once_with((fw.GATEWAY, 45000))
                sock.__exit__.assert_called_once()
        sock.bind.side_effect = TimeoutError()
        with mock.patch.object(fw.socket, "socket", return_value=sock):
            self.assertEqual(fw.socket_probe(22, 45000), "error")


if __name__ == "__main__":
    unittest.main()
