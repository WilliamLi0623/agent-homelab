"""Offline runner controls: contracts, mutation checks and fake-PVE behavior.

Discovered by the existing tests/ci job; no workflow changes are needed.
These checks never contact PVE, load a firewall, or claim live acceptance.
"""
import importlib.util
import ipaddress
import os
from pathlib import Path
import re
import subprocess
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[2]
DEPLOY = ROOT / "deploy/runner"


def load_renderer():
    spec = importlib.util.spec_from_file_location("runner_renderer", DEPLOY / "render-egress.py")
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


# Exact safety-sensitive statements are a deliberately narrow source contract.
# Behavioral tests below exercise refusal/success paths, not just their presence.
SAFETY = {
    "common.sh": [
        'set -euo pipefail', 'PATH=/usr/sbin:/usr/bin:/sbin:/bin', 'umask 077',
        'require_root() { (( EUID == 0 )) || die \'root required\'; }',
        '[[ ! -L $item ]] || die \'symlink in trusted path\'',
        '[[ $owner == 0 && $mode =~ ^[0-7]{3,4}$ ]] || die \'path must be root-owned\'',
        '(( (8#$mode & 0022) == 0 )) || die \'path must not be group/other writable\'',
        'item=$(dirname -- "$item")',
    ],
    "runner-reset.sh": [
        'set -euo pipefail', 'require_root', 'mode=${1:---dry-run}',
        'trusted_path "$CONFIG"', '[[ -f $CONFIG ]] || die \'config must be a regular file\'',
        '[[ $VMID =~ ^[1-9][0-9]{2,8}$ ]] || die \'invalid VMID\'',
        '[[ $SNAPSHOT =~ ^[a-zA-Z][a-zA-Z0-9_-]{0,39}$ && $SNAPSHOT != current ]] || die \'invalid snapshot name\'',
        'service_name "$GUEST_SERVICE" || die \'invalid guest service\'',
        '[[ $RUNNER_DIR =~ ^/[a-zA-Z0-9_/-]+$ && $RUNNER_DIR != / && $RUNNER_DIR != */ ]] || die \'invalid runner install directory\'',
        '[[ $IDLE_SECONDS =~ ^[1-9][0-9]{0,3}$ ]] && (( IDLE_SECONDS <= 3600 )) || die \'invalid idle interval\'',
        '[[ $LOCKFILE =~ ^/var/lib/homelab-runner-reset/[a-zA-Z0-9_-]+\\.lock$ ]] || die \'lock must be in the root-owned reset state directory\'',
        'trusted_path "$(dirname -- "$LOCKFILE")"',
        '[[ ! -e $LOCKFILE && ! -L $LOCKFILE ]] || trusted_path "$LOCKFILE"',
        'flock -n 9 || die \'another reset is running\'', 'trusted_path "$STATE_DIR"',
        '[[ ! -e $PENDING && ! -L $PENDING ]] || die \'pending reset: reconcile authoritative PVE state before another run\'',
        'sync -f "$PENDING"', 'sync -f "$STATE_DIR"',
        'config=$(timeout 30 pct config "$VMID" 2>/dev/null) || refuse \'not a readable LXC container\'',
        '[[ $config == *\'rootfs: \'* && $config == *\'unprivileged: 1\'* ]] || refuse \'expected unprivileged LXC rootfs\'',
        '[[ -n $hostname && ( -z $EXPECT_HOSTNAME || $hostname == "$EXPECT_HOSTNAME" ) ]] || refuse \'hostname mismatch\'',
        'snapshot_config=$(timeout 30 pct config "$VMID" --snapshot "$SNAPSHOT" 2>/dev/null) || refuse \'snapshot does not exist\'',
        '[[ $snapshot_hostname == "$hostname" ]] || refuse \'snapshot hostname mismatch\'',
        'case "$result" in busy) return 1 ;; absent) return 0 ;; *) refuse \'Worker probe unknown\' ;; esac',
        '[[ $(stat -c \'%u:%a\' -- "$marker") == 0:644 ]]',
        'find "$diag" -maxdepth 1 -type f -name \'Worker_*.log\' -newer "$marker" -printf \'dirty\\n\' -quit',
        ') || refuse \'dirty observation unknown\'',
        'validate_target', '[[ $(guest_state) == running ]] || refuse \'container must already be running\'',
        'if ! worker_absent; then idle=no; break; fi',
        '[[ $dirty == dirty && $idle == yes ]] || exit 0',
        '[[ $mode == --live ]] || { log \'would stop runner, recheck Worker, shutdown, rollback, start, verify\'; exit 0; }',
        'intent stop-runner', 'intent shutdown', 'intent rollback', 'intent start', 'intent stop-after-timeout',
        '[[ $service_state == inactive ]] || refuse \'runner did not become inactive\'',
        'worker_absent || refuse \'Worker appeared after stopping runner; operator must reconcile\'',
        '(( shutdown_rc != 0 && elapsed >= 60 )) || refuse \'shutdown did not reach a known timeout\'',
        '[[ $(guest_state) == stopped ]] || refuse \'shutdown not confirmed\'',
        '[[ $(guest_state) == stopped ]] || refuse \'post-rollback state unexpected\'',
        '[[ $(guest_state) == running ]] || refuse \'start not confirmed\'',
        '[[ $ready == yes ]] || refuse \'runner service not active after start\'',
    ],
    "install-egress.sh": [
        'set -euo pipefail', 'require_root', 'mode=${1:---dry-run}',
        'service_name "${RUNNER_SERVICE:-}" || die \'set RUNNER_SERVICE to the runner systemd unit\'',
        'trusted_path "$vars"', 'trusted_path "$HERE"', 'trusted_path "$HERE/$file"',
        'nft -c -f "$candidate"', 'if [[ $mode == --dry-run ]]; then',
        '[[ $state == inactive ]] || die \'runner service must be inactive before install\'',
        '[[ ! -e $file && ! -L $file ]] || trusted_path "$file"',
        'install -o root -g root -m 0644 -- "$candidate" /etc/homelab-runner/egress-applied.nft',
        'systemctl is-active --quiet homelab-runner-egress.service',
    ],
    "verify-egress.sh": [
        'set -euo pipefail',
        '(( EUID != 0 )) || { printf \'FAIL: run verification as the non-root runner user\\n\' >&2; exit 1; }',
        'exec timeout 60 python3 -I -S "$HERE/verify-egress.py" "$@"',
    ],
}

DROP_RULES = [f"ip daddr ${name} counter drop" for name in (
    "UNSPECIFIED4", "RFC1918_10", "CGNAT", "LOOPBACK4", "LINK_LOCAL4", "RFC1918_172",
    "PROTOCOL4", "DOCUMENTATION4_A", "RELAY4", "RFC1918_192", "BENCHMARK4",
    "DOCUMENTATION4_B", "DOCUMENTATION4_C", "MULTICAST4", "RESERVED4")]
DROP_RULES += ["ip6 daddr $ULA6 counter drop", "ip6 daddr fe80::/10 counter drop",
               "ip6 daddr ff00::/8 counter drop", "ip6 daddr != 2000::/3 counter drop",
               "ip6 daddr 2001::/23 counter drop", "ip6 daddr 2001:db8::/32 counter drop",
               "ip6 daddr 2002::/16 counter drop", "ip6 daddr 3fff::/20 counter drop",
               "meta l4proto { tcp, udp } th dport 53 counter drop", "counter drop"]

REQUIRED_COUNTS = {
    ("runner-reset.sh", "set -euo pipefail"): 3,
    ("runner-reset.sh", "validate_target"): 2,
    ("runner-reset.sh", 'sync -f "$STATE_DIR"'): 2,
}


def contract(files):
    errors = []
    for name, required in SAFETY.items():
        lines = [line.strip() for line in files[name].splitlines()]
        errors.extend(f"{name}: safety statement removed" for line in required
                      if lines.count(line) != REQUIRED_COUNTS.get((name, line), 1))
    nft = files["egress.nft"]
    lines = [line.strip() for line in nft.splitlines() if not line.strip().startswith("#")]
    errors.extend("missing deny" for rule in DROP_RULES if rule not in lines)
    if "hook input" in nft or "flush ruleset" in nft:
        errors.append("unrelated firewall change")
    if "type filter hook output priority 0; policy accept;" not in lines:
        errors.append("output chain contract")
    if "ct state established,related counter accept" not in lines or 'oifname "lo" counter accept' not in lines:
        errors.append("admin/loopback continuity")
    if "ip6 hoplimit 255" not in nft or "ip6 daddr { fe80::/10, ff02::/16 }" not in nft:
        errors.append("ND scope")
    public = lines.index("tcp dport $ALLOWED_PUBLIC_TCP counter accept")
    if any(lines.index(rule) > public for rule in DROP_RULES if rule in lines and rule != "counter drop"):
        errors.append("private deny after public allow")
    if lines[-3:] != ["counter drop", "}", "}"]:
        errors.append("missing terminal deny")
    return errors


class RunnerArtifacts(unittest.TestCase):
    def test_required_artifacts_and_shell_syntax(self):
        for name in ("egress.nft", "install-egress.sh", "verify-egress.sh",
                     "runner-reset.sh", "common.sh", "render-egress.py",
                     "verify-egress.py", "homelab-runner-egress.service",
                     "homelab-runner-reset.service", "homelab-runner-reset.timer"):
            with self.subTest(name=name):
                self.assertTrue((DEPLOY / name).is_file(), name)
                if name.endswith(".sh"):
                    result = subprocess.run(["bash", "-n", str(DEPLOY / name)],
                                            capture_output=True, text=True)
                    self.assertEqual(result.returncode, 0, result.stderr)
        self.assertTrue((ROOT / "docs/runbooks/runner-reset-egress.md").is_file())

    def test_safety_contract_and_every_deleted_guard(self):
        files = {p.name: p.read_text() for p in DEPLOY.iterdir() if p.is_file()}
        self.assertEqual(contract(files), [])
        for name, statements in SAFETY.items():
            for statement in statements:
                for index, line in enumerate(files[name].splitlines()):
                    if line.strip() != statement:
                        continue
                    with self.subTest(file=name, removed=statement, index=index):
                        mutant = files.copy()
                        lines = files[name].splitlines()
                        del lines[index]
                        mutant[name] = "\n".join(lines)
                        self.assertTrue(contract(mutant))
        for statement in DROP_RULES:
            with self.subTest(drop=statement):
                mutant = files.copy()
                mutant["egress.nft"] = "\n".join(line for line in files["egress.nft"].splitlines() if line.strip() != statement)
                self.assertTrue(contract(mutant))

    def test_units_and_no_broad_delete_or_credential_read(self):
        unit = (DEPLOY / "homelab-runner-egress.service").read_text()
        self.assertIn("Before=network-pre.target shutdown.target", unit)
        self.assertIn("RemainAfterExit=yes", unit)
        self.assertNotIn("ExecStop=", unit)  # stopping unit alone never opens egress
        install = (DEPLOY / "install-egress.sh").read_text()
        self.assertIn("Requires=homelab-runner-egress.service", install)
        self.assertIn("After=homelab-runner-egress.service", install)
        self.assertIn("runner-reset.sh --dry-run", (DEPLOY / "homelab-runner-reset.service").read_text())
        self.assertIn("OnUnitInactiveSec=1min", (DEPLOY / "homelab-runner-reset.timer").read_text())
        for path in DEPLOY.glob("*.sh"):
            text = path.read_text()
            self.assertNotRegex(text, r"rm\s+-rf|\.credentials|\.runner|\.credentials_rsaparams")
        reset = (DEPLOY / "runner-reset.sh").read_text()
        for line in reset.splitlines():
            if re.search(r"\bpct (config|status|exec|shutdown|stop|rollback|start) ", line):
                self.assertRegex(line, r'pct \w+ "\$VMID"')
        self.assertNotRegex(reset, r"\b(qm|ssh|curl|wget)\b")

    def test_scripts_refuse_non_root_before_external_actions(self):
        if os.geteuid() == 0:
            self.skipTest("non-root refusal probe requires non-root test process")
        for name in ("install-egress.sh", "runner-reset.sh"):
            result = subprocess.run(["bash", str(DEPLOY / name)], capture_output=True, text=True)
            self.assertEqual(result.returncode, 1)
            self.assertIn("root required", result.stderr)

    def test_no_literal_deployment_addresses_or_target_defaults(self):
        documentation = tuple(ipaddress.ip_network(n) for n in (
            "192.0.2.0/24", "198.51.100.0/24", "203.0.113.0/24"))
        for path in DEPLOY.iterdir():
            if not path.is_file():
                continue
            text = path.read_text()
            for match in re.findall(r"(?<![\d.])(?:\d{1,3}\.){3}\d{1,3}(?![\d.])", text):
                address = ipaddress.ip_address(match)
                self.assertTrue(match == "169.254.169.254" or any(address in n for n in documentation), path.name)
            self.assertNotRegex(text, r"^VMID=[0-9]+", path.name)
        script = (DEPLOY / "runner-reset.sh").read_text()
        self.assertIn('VMID=${settings[VMID]:-}', script)
        self.assertIn('SNAPSHOT=${settings[SNAPSHOT]:-}', script)

    def test_render_dual_stack_and_strict_vars(self):
        render = load_renderer()
        template = (DEPLOY / "egress.nft").read_text()
        variables = "define RESOLVERS = { 192.0.2.53, 2001:db8::53 }\n"
        output = render.render(template, variables)
        self.assertNotIn("include ", "\n".join(l for l in output.splitlines() if not l.startswith("#")))
        self.assertIn("define ALLOWED_PUBLIC_TCP = { 80, 443 }", output)
        self.assertIn("ip daddr { 192.0.2.53 } meta l4proto { tcp, udp } th dport 53 counter accept", output)
        self.assertIn("ip6 daddr { 2001:db8::53 } meta l4proto { tcp, udp } th dport 53 counter accept", output)
        # Independent octet/prefix oracle, including metadata and broadcast coverage.
        expected = {"RFC1918_10": ((10, 0, 0, 0), 8), "RFC1918_172": ((172, 16, 0, 0), 12),
                    "RFC1918_192": ((192, 168, 0, 0), 16), "CGNAT": ((100, 64, 0, 0), 10),
                    "LINK_LOCAL4": ((169, 254, 0, 0), 16), "MULTICAST4": ((224, 0, 0, 0), 4),
                    "RESERVED4": ((240, 0, 0, 0), 4)}
        for name, (octets, prefix) in expected.items():
            wanted = ipaddress.ip_network((".".join(map(str, octets)), prefix))
            self.assertEqual(ipaddress.ip_network(render.NETWORKS[name]), wanted)
            self.assertIn(f"define {name} = {wanted}", output)
        self.assertEqual(render.NETWORKS["ULA6"], (252 * 2**120, 7))
        for bad in ("", "define RESOLVERS = { }", variables + variables,
                    variables + "flush ruleset\n", "define RESOLVERS = { example.invalid }",
                    variables + "define ALLOWED_PUBLIC_TCP = { 53 }",
                    variables + "define ALLOWED_PUBLIC_TCP = { 65536 }",
                    variables + "define ALLOWED_PUBLIC_TCP = { 443 }; flush ruleset",
                    "define RESOLVERS = { fe80::1%eth0 }"):
            with self.subTest(bad=bad), self.assertRaises((KeyError, ValueError)):
                render.render(template, bad)


# Fake commands implement only the protocol used by the reset script. Scratch
# copies substitute root checks/path ownership to run unprivileged; production
# files have no test bypass. No fake command invokes a real pct/systemctl/nft.
FAKE_PCT = r'''#!/usr/bin/python3
import json, os, pathlib, sys
base = pathlib.Path(os.environ['RUNNER_CASE'])
scenario = os.environ.get('RUNNER_SCENARIO', '')
args = sys.argv[1:]
with (base / 'calls').open('a') as f: f.write(json.dumps(args) + '\n')
assert args[1] == '900001', args
command = args[0]
if command == 'config':
    if scenario == 'missing-snapshot' and '--snapshot' in args: sys.exit(2)
    if scenario == 'not-lxc': sys.exit(2)
    if scenario == 'target-changed' and '--snapshot' not in args:
        seen = base / 'target-seen'
        if seen.exists(): sys.exit(2)
        seen.touch()
    print('rootfs: synthetic:volume\nunprivileged: 1\nhostname: ' + ('wrong' if scenario == 'wrong-host' else 'example.invalid'))
elif command == 'status':
    if scenario == 'status-error': sys.exit(2)
    state = (base / 'state').read_text() if (base / 'state').exists() else 'running'
    print('status: ' + state)
elif command == 'exec':
    sub = args[3:]
    if sub[:3] == ['/bin/bash', '-p', '-c']:
        countfile = base / 'probes'
        count = int(countfile.read_text()) + 1 if countfile.exists() else 1
        countfile.write_text(str(count))
        if scenario == 'probe-error': sys.exit(1)
        print('busy' if scenario == 'busy' or (scenario == 'late-worker' and count > 2) else 'absent')
        sys.exit(0)
    if sub[0] == '/bin/bash':
        sys.stdin.read()
        if scenario == 'dirty-error': sys.exit(2)
        if scenario != 'clean': print('dirty')
    elif sub[1] == 'stop':
        if scenario == 'stop-error': sys.exit(2)
    elif sub[1] == 'show': print('active' if scenario == 'still-active' else 'inactive')
    elif sub[1] == 'is-active': sys.exit(1 if scenario == 'not-ready' else 0)
    else: sys.exit(99)
elif command == 'shutdown':
    if scenario in ('shutdown-error', 'shutdown-timeout'): sys.exit(2)
    (base / 'state').write_text('stopped')
elif command == 'stop': (base / 'state').write_text('stopped')
elif command == 'rollback':
    if scenario == 'rollback-error': sys.exit(2)
elif command == 'start':
    if scenario == 'start-error': sys.exit(2)
    (base / 'state').write_text('running')
else: sys.exit(99)
'''


class ResetBehavior(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.base = Path(self.temp.name)
        self.bin = self.base / "bin"
        self.bin.mkdir()
        self.state = self.base / "state-dir"
        self.state.mkdir()
        common = (DEPLOY / "common.sh").read_text().replace("(( EUID == 0 ))", "true")
        common = common.replace("PATH=/usr/sbin:/usr/bin:/sbin:/bin", f"PATH={self.bin}:/usr/sbin:/usr/bin:/sbin:/bin")
        (self.base / "common.sh").write_text(common)
        script = (DEPLOY / "runner-reset.sh").read_text()
        script = script.replace("/etc/homelab-runner/reset.conf", str(self.base / "reset.conf"))
        script = script.replace("/var/lib/homelab-runner-reset", str(self.state))
        (self.base / "runner-reset.sh").write_text(script)
        self.config = ("VMID=900001\nSNAPSHOT=clean-synthetic\nGUEST_SERVICE=runner-test.service\n"
                       "RUNNER_DIR=/opt/runner\nIDLE_SECONDS=1\nEXPECT_HOSTNAME=example.invalid\n"
                       f"LOCKFILE={self.state}/reset.lock\n")
        (self.base / "reset.conf").write_text(self.config)
        stubs = {"pct": FAKE_PCT, "stat": "#!/bin/bash\nprintf '0 700\\n'\n",
                 "logger": "#!/bin/bash\nexit 0\n", "sleep": "#!/bin/bash\nexit 0\n"}
        for name, body in stubs.items():
            path = self.bin / name
            path.write_text(body)
            path.chmod(0o755)

    def run_case(self, scenario="", mode="--live"):
        env = dict(os.environ, RUNNER_CASE=str(self.base), RUNNER_SCENARIO=scenario)
        args = ["bash", str(self.base / "runner-reset.sh")]
        if mode is not None:
            args.append(mode)
        result = subprocess.run(args, env=env,
                                capture_output=True, text=True, timeout=15)
        import json
        path = self.base / "calls"
        calls = [json.loads(line) for line in path.read_text().splitlines()] if path.exists() else []
        return result, calls

    @staticmethod
    def mutations(calls):
        return [a for a in calls if a[0] in ("shutdown", "stop", "rollback", "start") or
                (a[0] == "exec" and a[3:5] == ["systemctl", "stop"])]

    def test_live_success_order_and_target(self):
        result, calls = self.run_case()
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertEqual([a[0] for a in self.mutations(calls)], ["exec", "shutdown", "rollback", "start"])
        self.assertTrue(all(a[1] == "900001" for a in calls))
        self.assertIn(["rollback", "900001", "clean-synthetic"], calls)
        self.assertFalse((self.state / "pending").exists())

    def test_dry_run_and_status_never_mutate(self):
        for mode in (None, "--dry-run", "--status"):
            result, calls = self.run_case(mode=mode)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertIn("dirty=dirty idle=yes", result.stdout)
            self.assertEqual(self.mutations(calls), [])

    def test_clean_and_busy_never_mutate(self):
        for scenario in ("clean", "busy"):
            result, calls = self.run_case(scenario)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(self.mutations(calls), [])

    def test_precondition_and_observation_errors_never_mutate(self):
        for scenario in ("missing-snapshot", "not-lxc", "wrong-host", "status-error", "probe-error", "dirty-error"):
            result, calls = self.run_case(scenario)
            self.assertNotEqual(result.returncode, 0, scenario)
            self.assertEqual(self.mutations(calls), [], scenario)

    def test_bad_config_is_not_shell(self):
        variants = [self.config + "VMID=900002\n", self.config + "BOGUS=value\n"]
        for old, new in (("VMID=900001", "VMID=bad"),
                         ("VMID=900001", "VMID=$(touch synthetic-marker)"),
                         ("IDLE_SECONDS=1", "IDLE_SECONDS=0"),
                         ("SNAPSHOT=clean-synthetic", "SNAPSHOT=--option"),
                         ("GUEST_SERVICE=runner-test.service", "GUEST_SERVICE=--bad"),
                         ("RUNNER_DIR=/opt/runner", "RUNNER_DIR=/opt/../runner")):
            variants.append(self.config.replace(old, new))
        for value in variants:
            (self.base / "reset.conf").write_text(value)
            result, calls = self.run_case()
            self.assertNotEqual(result.returncode, 0)
            self.assertEqual(calls, [])
            self.assertFalse((self.base / "synthetic-marker").exists())

    def test_late_worker_keeps_latch_and_never_shutdown(self):
        result, calls = self.run_case("late-worker")
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual([a[0] for a in self.mutations(calls)], ["exec"])
        self.assertTrue((self.state / "pending").exists())

    def test_identity_rechecked_before_first_mutation(self):
        result, calls = self.run_case("target-changed")
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(self.mutations(calls), [])
        self.assertFalse((self.state / "pending").exists())

    def test_early_shutdown_error_never_force_stops_or_rolls_back(self):
        result, calls = self.run_case("shutdown-error")
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual([a[0] for a in self.mutations(calls)], ["exec", "shutdown"])
        self.assertTrue((self.state / "pending").exists())

    def test_unknown_rollback_cannot_be_retried_by_next_timer(self):
        result, calls = self.run_case("rollback-error")
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual([a[0] for a in self.mutations(calls)], ["exec", "shutdown", "rollback"])
        before = len(calls)
        result, calls = self.run_case()
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(len(calls), before)
        self.assertIn("pending reset", result.stderr)

    def test_lock_contention(self):
        import fcntl
        with (self.state / "reset.lock").open("w") as lock:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
            result, calls = self.run_case()
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(calls, [])

    def test_force_stop_only_after_elapsed_timeout_and_running_readback(self):
        path = self.base / "runner-reset.sh"
        # Simulate elapsed time without a minute-long sleep in an offline test.
        path.write_text(path.read_text().replace("started=$SECONDS", "started=$((SECONDS - 60))"))
        result, calls = self.run_case("shutdown-timeout")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual([a[0] for a in self.mutations(calls)], ["exec", "shutdown", "stop", "rollback", "start"])
        stop = next(i for i, a in enumerate(calls) if a[0] == "stop")
        self.assertEqual(calls[stop - 1][0], "status")

    def test_untrusted_owner_and_writable_path_refused(self):
        for metadata in ("1000 600", "0 620", "0 602"):
            (self.bin / "stat").write_text(f"#!/bin/bash\nprintf '{metadata}\\n'\n")
            result, calls = self.run_case()
            self.assertNotEqual(result.returncode, 0)
            self.assertEqual(calls, [])

    def test_config_symlink_refused(self):
        config = self.base / "reset.conf"
        config.rename(self.base / "real.conf")
        config.symlink_to(self.base / "real.conf")
        result, calls = self.run_case()
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(calls, [])

    def test_runner_stop_failure_keeps_pending_before_shutdown(self):
        result, calls = self.run_case("stop-error")
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual([a[0] for a in self.mutations(calls)], ["exec"])
        self.assertTrue((self.state / "pending").exists())

    def test_start_failure_never_claims_completion(self):
        result, calls = self.run_case("start-error")
        self.assertNotEqual(result.returncode, 0)
        self.assertNotIn("reset complete", result.stdout)
        self.assertEqual([a[0] for a in self.mutations(calls)], ["exec", "shutdown", "rollback", "start"])
        self.assertTrue((self.state / "pending").exists())

    def test_inactive_service_is_required_after_stop(self):
        result, calls = self.run_case("still-active")
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual([a[0] for a in self.mutations(calls)], ["exec"])

    def test_boot_readiness_timeout_retains_latch(self):
        result, calls = self.run_case("not-ready")
        self.assertNotEqual(result.returncode, 0)
        self.assertNotIn("reset complete", result.stdout)
        self.assertTrue((self.state / "pending").exists())


class InstallBehavior(unittest.TestCase):
    def setUp(self):
        ResetBehavior.setUp(self)
        for name in ("egress.nft", "render-egress.py", "verify-egress.sh", "verify-egress.py",
                     "homelab-runner-egress.service"):
            (self.base / name).write_text((DEPLOY / name).read_text())
        script = (DEPLOY / "install-egress.sh").read_text()
        for prefix in ("/etc/", "/usr/local/"):
            script = script.replace(prefix, str(self.base) + prefix)
        (self.base / "install-egress.sh").write_text(script)
        for name in ("etc/homelab-runner", "etc/systemd/system", "usr/local/lib"):
            (self.base / name).mkdir(parents=True, exist_ok=True)
        (self.base / "etc/homelab-runner/egress-vars.nft").write_text("define RESOLVERS = { 192.0.2.53 }\n")
        stub = r'''#!/usr/bin/python3
import os, pathlib, sys
name = pathlib.Path(sys.argv[0]).name
args = sys.argv[1:]
with (pathlib.Path(os.environ['RUNNER_CASE']) / 'install-calls').open('a') as f:
    f.write(name + ' ' + ' '.join(args) + '\n')
if name == 'nft' and '-c' in args and os.environ.get('RUNNER_NFT_FAIL'): sys.exit(1)
if name == 'systemctl' and args[0] == 'show': print(os.environ.get('RUNNER_SERVICE_STATE', 'inactive'))
if name == 'install':
    clean = []
    while args:
        arg = args.pop(0)
        if arg in ('-o', '-g'): args.pop(0)
        else: clean.append(arg)
    os.execv('/usr/bin/install', ['install'] + clean)
'''
        for name in ("install", "nft", "systemctl", "chown"):
            (self.bin / name).write_text(stub)
            (self.bin / name).chmod(0o755)

    def run_install(self, mode, **extra):
        env = dict(os.environ, RUNNER_CASE=str(self.base), RUNNER_SERVICE="runner-test.service", **extra)
        result = subprocess.run(["bash", str(self.base / "install-egress.sh"), mode],
                                capture_output=True, text=True, env=env, timeout=15)
        path = self.base / "install-calls"
        calls = path.read_text().splitlines() if path.exists() else []
        return result, calls

    def test_validation_failure_prevents_install_and_service_changes(self):
        result, calls = self.run_install("--apply", RUNNER_NFT_FAIL="yes")
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(len(calls), 1)
        self.assertTrue(calls[0].startswith("nft -c -f "))
        self.assertFalse((self.base / "etc/homelab-runner/egress-applied.nft").exists())

    def test_dry_run_checks_without_installing(self):
        result, calls = self.run_install("--dry-run")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(len(calls), 1)
        self.assertTrue(calls[0].startswith("nft -c -f "))

    def test_active_runner_prevents_install(self):
        result, calls = self.run_install("--apply", RUNNER_SERVICE_STATE="active")
        self.assertNotEqual(result.returncode, 0)
        self.assertFalse(any(c.startswith("install ") for c in calls))

    def test_apply_requires_filter_before_runner_and_reads_back(self):
        result, calls = self.run_install("--apply")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertTrue(calls[0].startswith("nft -c -f "))
        installed = self.base / "etc/homelab-runner/egress-applied.nft"
        self.assertTrue(installed.is_file())
        self.assertEqual(installed.stat().st_mode & 0o777, 0o644)
        dropin = self.base / "etc/systemd/system/runner-test.service.d/20-egress.conf"
        self.assertIn("Requires=homelab-runner-egress.service", dropin.read_text())
        self.assertIn("systemctl is-active --quiet homelab-runner-egress.service", calls)
        self.assertEqual(calls[-1], "nft list table inet homelab_runner_egress")


if __name__ == "__main__":
    unittest.main()
