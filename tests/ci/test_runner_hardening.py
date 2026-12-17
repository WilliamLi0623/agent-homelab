"""Offline runner controls: contracts, mutation checks and fake-PVE behavior.

Discovered by the existing tests/ci job; no workflow changes are needed.
These checks never contact PVE, load a firewall, or claim live acceptance.
"""
import importlib.util
import ipaddress
import multiprocessing
import os
from pathlib import Path
import re
import signal
import shutil
import socket
import subprocess
import tempfile
import time
import unittest
import unittest.mock

from runner_test_clock import script_clock, set_time

ROOT = Path(__file__).resolve().parents[2]
DEPLOY = ROOT / "deploy/runner"
# Process-local immutable templates are shared by behavior cases and mutants.
# Every case still gets private mutable state, config, scripts and command logs.
FIXTURE_STUBS = None
SOURCE_CACHE = {}
# Harness watchdogs, not safety bounds. Some reset paths launch over sixty
# fake commands; interpreter/IO scheduling under CPU and dsync load must leave
# enough time to reach the behavioral assertions. Production bounds stay in
# the source and their dedicated controlled-clock/expiry oracles.
COMMAND_TIMEOUT = 60
POOL_TIMEOUT = 600


def contract_pool_size(sharded=4):
    # The launcher reserves four slots for dedicated pool-bearing modules and
    # one slot for single-worker modules. Standalone discovery keeps four workers.
    return sharded if os.environ.get('HOMELAB_CI_SHARD') == '1' else 4


def source_text(name):
    if name not in SOURCE_CACHE:
        SOURCE_CACHE[name] = (DEPLOY / name).read_text()
    return SOURCE_CACHE[name]


def identity_fixture(base):
    install = base / 'runner'
    (install / 'bin').mkdir(parents=True, exist_ok=True)
    (install / 'externals').mkdir(exist_ok=True)
    for name in ('Runner.Worker', 'Runner.Listener'):
        shutil.copy2('/usr/bin/true', install / 'bin' / name)
    config = base / 'identity.conf'
    config.write_text(f'RUNNER_DIR={install}\nRUNNER_UID={os.getuid() or 1001}\n')
    config.chmod(0o600)
    helper = base / 'worker_identity.py'
    body = source_text('worker_identity.py')
    body = body.replace("CONFIG = Path('/etc/homelab-runner/identity.conf')", f'CONFIG = Path({str(config)!r})')
    body = body.replace('info.st_uid != 0', 'info.st_uid != os.getuid()')
    body = body.replace('for item in (path, *path.parents):', 'for item in (path,):')
    helper.write_text(body)
    return helper, install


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
        'trusted_path "$CONFIG"', 'flock -n 9 || die \'another reset is running\'',
        'trusted_path "$STATE_DIR"', 'sync -f "$PENDING" || exit 1',
        'validate_config "$config" current', 'validate_config "$snapshot_config" snapshot',
        'validate_target', 'intent shutdown', 'intent rollback', 'intent start',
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
DROP_RULES += ["ip6 daddr $ULA6 counter drop", "ip6 daddr fe80::/10 meta l4proto != ipv6-icmp counter drop",
               "ip6 daddr ff00::/8 meta l4proto != ipv6-icmp counter drop", "ip6 daddr != 2000::/3 meta l4proto != ipv6-icmp counter drop",
               "ip6 daddr 2001::/23 counter drop", "ip6 daddr 2001:db8::/32 counter drop",
               "ip6 daddr 2002::/16 counter drop", "ip6 daddr 3fff::/20 counter drop",
               "meta l4proto { tcp, udp } th dport 53 counter drop", "counter drop"]

REQUIRED_COUNTS = {
    ("runner-reset.sh", "set -euo pipefail"): 2,
    ("runner-reset.sh", "validate_target"): 3,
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
    sources = {}
    def test_units_do_not_hide_runner_home(self):
        # First live start failed readlink -e for RUNNER_DIR under /home:
        # ProtectHome=yes (and tmpfs) hides the install from the witness.
        for name in ('homelab-runner-witness.service', 'homelab-runner-egress.service',
                     'homelab-runner-reset.service'):
            with self.subTest(unit=name):
                values = re.findall(r'^\s*ProtectHome\s*=\s*(.*?)\s*$',
                                    source_text(name), re.MULTILINE)
                self.assertTrue(all(value == 'read-only' for value in values), values)
        unit = source_text('homelab-runner-witness.service').splitlines()
        for directive in ('ProtectHome=read-only', 'ProtectSystem=strict',
                          'NoNewPrivileges=yes', 'Type=notify', 'NotifyAccess=main',
                          'WatchdogSec=10', 'ReadWritePaths=/var/lib/homelab-runner-witness'):
            self.assertIn(directive, unit)

    def test_home_hiding_unit_mutations_are_rejected(self):
        name = 'homelab-runner-witness.service'
        original = source_text(name)
        self.assertEqual(original.count('ProtectHome=read-only'), 1)
        for value in ('yes', 'tmpfs', 'no'):
            with self.subTest(value=value), unittest.mock.patch.dict(
                    SOURCE_CACHE, {name: original.replace('ProtectHome=read-only',
                                                         'ProtectHome=' + value)}):
                outcome = unittest.TestResult()
                RunnerArtifacts('test_units_do_not_hide_runner_home').run(outcome)
                self.assertEqual(outcome.errors, [])
                self.assertTrue(outcome.failures, 'home-hiding mutant survived')

    def test_required_artifacts_and_shell_syntax(self):
        for name in ("egress.nft", "install-egress.sh", "verify-egress.sh",
                     "runner-reset.sh", "job-witness.sh", "homelab-runner-witness.service", "common.sh", "render-egress.py",
                     "verify-egress.py", "homelab-runner-egress.service",
                     "homelab-runner-reset.service", "homelab-runner-reset.timer"):
            with self.subTest(name=name):
                self.assertTrue((DEPLOY / name).is_file(), name)
                if name.endswith(".sh"):
                    result = subprocess.run(["bash", "-n", str(DEPLOY / name)],
                                            capture_output=True, text=True)
                    self.assertEqual(result.returncode, 0, result.stderr)
        self.assertTrue((ROOT / "docs/runbooks/runner-reset-egress.md").is_file())

    def test_source_contract_and_listed_deletions(self):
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
        self.assertIn("BindsTo=homelab-runner-egress.service", install)
        self.assertIn("After=homelab-runner-egress.service", install)
        self.assertIn("runner-reset.sh --dry-run", (DEPLOY / "homelab-runner-reset.service").read_text())
        self.assertIn("OnUnitInactiveSec=1min", (DEPLOY / "homelab-runner-reset.timer").read_text())
        for path in DEPLOY.glob("*.sh"):
            text = path.read_text()
            self.assertNotRegex(text, r"rm\s+-rf|\.credentials|\.runner|\.credentials_rsaparams")
        reset = (DEPLOY / "runner-reset.sh").read_text()
        for line in reset.splitlines():
            if not line.lstrip().startswith("log ") and re.search(r"\bpct (config|status|exec|shutdown|stop|rollback|start) ", line):
                self.assertRegex(line, r'pct \w+ "\$VMID"')
        self.assertNotRegex(reset, r"\b(qm|ssh|curl|wget)\b")

    def test_scripts_refuse_non_root_before_external_actions(self):
        if os.geteuid() == 0:
            self.skipTest("non-root refusal probe requires non-root test process")
        for name in ("install-egress.sh", "runner-reset.sh", "job-witness.sh"):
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
        script = self.sources.get("runner-reset.sh", (DEPLOY / "runner-reset.sh").read_text())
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
# files have no test bypass. Host sync/journal/sleep are stubbed protocol calls;
# no real pct/systemctl/nft is invoked. Witness fsync is exercised separately.
# This fake uses only the stdlib. Isolated startup avoids ambient site hooks
# and their repeated interpreter cost across thousands of protocol calls.
FAKE_PCT = r'''#!/usr/bin/python3 -IS
import json, os, pathlib, sys
base = pathlib.Path(os.environ['RUNNER_CASE'])
scenario = os.environ.get('RUNNER_SCENARIO', '')
stuck_case = scenario.startswith('stuck-')
if stuck_case: scenario = scenario.removeprefix('stuck-')
args = sys.argv[1:]
with (base / 'calls').open('a') as f: f.write(json.dumps(args) + '\n')
with (base / 'events').open('a') as f: f.write('pct ' + json.dumps(args) + '\n')
assert args[1] == '900001', args
command = args[0]
if command == 'config':
    if scenario == 'missing-snapshot' and '--snapshot' in args: sys.exit(2)
    if scenario == 'not-lxc': sys.exit(2)
    if scenario == 'target-changed' and '--snapshot' not in args:
        seen = base / 'target-seen'
        if seen.exists(): sys.exit(2)
        seen.touch()
    fixture = base / ('snapshot-config' if '--snapshot' in args else 'current-config')
    print(fixture.read_text() if fixture.exists() else 'rootfs: synthetic:volume\nunprivileged: 1\nhostname: ' + ('wrong' if scenario == 'wrong-host' else 'example.invalid'))
elif command == 'status':
    if scenario == 'status-error': sys.exit(2)
    if scenario == 'status-garbage': print('unknown'); sys.exit(0)
    state = (base / 'state').read_text() if (base / 'state').exists() else 'running'
    if scenario == 'initial-stopped': state = 'stopped'
    print('status: ' + state)
elif command == 'exec':
    sub = args[3:]
    if sub[:3] == ['/bin/bash', '-p', '-c']:
        countfile = base / 'probes'
        count = int(countfile.read_text()) + 1 if countfile.exists() else 1
        countfile.write_text(str(count))
        if stuck_case and scenario != 'clean': print('busy'); sys.exit(0)
        if scenario == 'probe-error': print('absent'); sys.exit(1)
        if scenario == 'probe-garbage': print('unknown'); sys.exit(0)
        print('busy' if scenario == 'worker-remains' or scenario == 'busy' or (scenario == 'late-worker' and count > 2) else 'absent')
        sys.exit(0)
    if sub[0] == '/usr/bin/python3' and sub[3].endswith('/admission.py'):
        action = sub[4]
        session = 'b' * 64 if (base / 'restored').exists() else 'a' * 64
        if action == '--session': print(session)
        elif action == '--status':
            release = base / 'release-binding'
            print('released:' + release.read_text() if release.exists() else 'held:' + session)
        elif action == '--release':
            assert not (base / 'state-dir/pending').read_text().endswith('step=start\n')
            if scenario == 'release-error': sys.exit(2)
            (base / 'release-binding').write_text(':'.join(sub[5:]))
        elif action == '--hold':
            records = {}
            for name in ('pending', 'stuck', 'admission-veto'):
                path = base / 'state-dir' / name
                records[name] = path.read_text() if path.exists() else None
            (base / 'stop-records').write_text(json.dumps(records))
            (base / 'runner-stopped').touch()
            if scenario == 'stop-error': sys.exit(2)
            if scenario == 'stop-timeout': sys.exit(124)
            if scenario == 'stop-delay':
                import signal
                (base / 'timeout-ready').touch()
                while True: signal.pause()
            print('closed')
        else: sys.exit(99)
        sys.exit(0)
    if sub[0].endswith('/job-witness.sh'):
        if sub[1] == '--read-admission': print('1'); sys.exit(0)
        if scenario in ('dirty-error', 'witness-missing', 'witness-unreadable', 'witness-inactive', 'witness-marker-missing', 'witness-stalled') and not (base / 'restored').exists(): sys.exit(2)
        if scenario == 'witness-garbage': print('garbage')
        elif scenario == 'witness-gap' and not (base / 'restored').exists(): print('observation-gap')
        elif scenario == 'baseline-mismatch': print('baseline-mismatch')
        elif scenario == 'restored-dirty' or not (base / 'restored').exists() and scenario != 'clean': print('1')
        else: print('0')
    elif sub[1] == 'stop':
        records = {}
        for name in ('pending', 'stuck'):
            path = base / 'state-dir' / name
            records[name] = path.read_text() if path.exists() else None
        (base / 'stop-records').write_text(json.dumps(records))
        (base / 'runner-stopped').touch()
        if scenario == 'stop-error': sys.exit(2)
        if scenario == 'stop-timeout': sys.exit(124)
        if scenario == 'stop-delay':
            import signal
            (base / 'timeout-ready').touch()
            while True: signal.pause()
    elif sub[1] == 'show':
        if scenario == 'service-error': sys.exit(2)
        if scenario == 'service-garbage': print('unknown'); sys.exit(0)
        print('active' if scenario == 'still-active' else 'inactive')
    elif sub[1] == 'start': pass
    elif sub[1] == 'is-active' and '--quiet' not in sub:
        inactive = base / 'runner-inactive'
        print(inactive.read_text() if inactive.exists() else 'active')
        sys.exit(3 if inactive.exists() else 0)
    elif sub[1] == 'is-active': sys.exit(1 if scenario == 'not-ready' else 0)
    else: sys.exit(99)
elif command == 'shutdown':
    if scenario == 'shutdown-delay':
        import signal
        (base / 'outstanding-task').touch()
        (base / 'timeout-ready').touch()
        while True: signal.pause()
    if scenario in ('shutdown-error', 'shutdown-timeout', 'shutdown-failed-stopped'):
        if scenario == 'shutdown-timeout': (base / 'outstanding-task').touch()
        if scenario == 'shutdown-failed-stopped': (base / 'state').write_text('stopped')
        sys.exit(124 if scenario == 'shutdown-timeout' else 2)
    if scenario == 'shutdown-still-running': sys.exit(0)
    (base / 'state').write_text('stopped')
elif command == 'stop': (base / 'state').write_text('stopped')
elif command == 'rollback':
    if scenario == 'rollback-error': sys.exit(2)
    (base / 'restored').touch()
    if scenario == 'rollback-running': (base / 'state').write_text('running')
elif command == 'start':
    if scenario == 'start-error': sys.exit(2)
    (base / 'state').write_text('stopped' if scenario == 'start-stopped' else 'running')
else: sys.exit(99)
'''


# Timeout is a transport boundary in these offline host tests. Expire it only
# after the fake command has recorded submission; startup latency cannot turn
# an intended UNKNOWN result into a command that never ran. Real process
# termination and exit 124 are retained. Ordinary commands keep GNU timeout.
FAKE_TIMEOUT = r'''#!/bin/bash
scenario=${RUNNER_SCENARIO#stuck-}
if [[ $scenario == shutdown-delay && $2 == pct && $3 == shutdown ]] ||
   [[ $scenario == stop-delay && $2 == pct && $3 == exec && " $* " == *" --hold "* ]]; then
    exec python3 - "$@" <<'PY'
import os, pathlib, signal, subprocess, sys, time
base = pathlib.Path(os.environ['RUNNER_CASE'])
args = sys.argv[1:]
ready = base / 'timeout-ready'
ready.unlink(missing_ok=True)
process = subprocess.Popen(args[1:], start_new_session=True)
try:
    deadline = time.monotonic() + 30
    while not ready.exists():
        if process.poll() is not None: sys.exit(process.returncode)
        if time.monotonic() >= deadline: raise RuntimeError('no timeout submission handshake')
        time.sleep(.005)
    (base / 'timeout-expired').write_text(args[0] + '\n')
    os.killpg(process.pid, signal.SIGTERM)
    process.wait(timeout=30)
finally:
    if process.poll() is None:
        os.killpg(process.pid, signal.SIGKILL)
        process.wait(timeout=30)
sys.exit(124)
PY
fi
exec /usr/bin/timeout "$@"
'''


# The diagnostic differential compares against the actual 999b222 resetter.
# Reverse exactly the diagnostic hunks and verify the git blob ID, so the
# preimage arm can never silently drift from the reviewed base.
PREIMAGE_RESET_BLOB = 'a4afc40cb00b75af17e5b93e820c847bdb444ca9'
PREIMAGE_RESET_HUNKS = [
    ('2>/dev/null) || { probe_transport=$?; admission_close; log "diagnostic read=worker-probe transport=$probe_transport" || true; refuse',
     '2>/dev/null) || { admission_close; refuse'),
    ('    # Diagnostics only (above and below): after the closure, status discarded.\n', ''),
    ("*) admission_close; log 'diagnostic read=worker-probe transport=0' || true; refuse", '*) admission_close; refuse'),
]
# The one allowed diagnostic record, as a complete stderr line and as a
# complete journal entry of the fixture's logger stub.
DIAGNOSTIC_RECORD = (r'\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ runner-reset vmid=900001 '
                     r'diagnostic read=worker-probe transport=(0|[1-9][0-9]{0,2})')
DIAGNOSTIC_STDERR = re.compile('^' + DIAGNOSTIC_RECORD + '$')
DIAGNOSTIC_JOURNAL = re.compile('^journal -t homelab-runner-reset -- ' + DIAGNOSTIC_RECORD + '$')


def preimage_reset_source():
    import hashlib
    text = (ROOT / 'tests/ci/fixtures/runner-reset-before-cifix.sh').read_text()
    for new, old in PREIMAGE_RESET_HUNKS:
        text = text.replace(new, old)
    data = text.encode()
    blob = hashlib.sha1(b'blob %d\0' % len(data) + data).hexdigest()
    if blob != PREIMAGE_RESET_BLOB:
        raise AssertionError('reconstructed preimage is not the 999b222 runner-reset.sh blob')
    return text


def diagnostic_view(run):
    """Comparable view of one resetter run: (diagnostics, everything else).

    Only the exact allowed diagnostic record is separated out. Normalized:
    log timestamps, the random 6-character mktemp suffix (its purpose prefix
    is kept) and release tokens identified by their protocol position (the
    --release call argument and completed-/release- receipt names), each
    mapped consistently by first appearance. Nothing else is rewritten.
    """
    import json
    result, calls, events, state = run
    tokens = []
    for args in calls:
        if '--release' in args:
            tokens.append(args[args.index('--release') + 2])
    for name in sorted(state):
        match = re.fullmatch(r'(?:completed|release)-([0-9a-f]{64})', name)
        if match: tokens.append(match.group(1))
    mapping = {}
    for token in tokens:
        if re.fullmatch(r'[0-9a-f]{64}', token): mapping.setdefault(token, f'<release-token-{len(mapping)}>')
    suffix = re.compile(r'(/\.[a-z]+\.)[A-Za-z0-9]{6}(?![A-Za-z0-9])')
    def norm(text):
        for token, label in mapping.items(): text = text.replace(token, label)
        return suffix.sub(r'\1XXXXXX', text)
    stamp = re.compile(r'^(journal -t homelab-runner-reset -- )?\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ ')
    def split(text, record):
        found, rest = [], []
        for line in text.splitlines():
            match = record.match(line)
            if match: found.append(match.group(1))
            else: rest.append(norm(stamp.sub(lambda m: m.group(1) or '', line)))
        return found, rest
    stderr_diag, stderr = split(result.stderr, DIAGNOSTIC_STDERR)
    journal_diag, events = split(events, DIAGNOSTIC_JOURNAL)
    view = {'returncode': result.returncode, 'stdout': norm(result.stdout), 'stderr': stderr,
            'events': events, 'calls': norm(json.dumps(calls)),
            'state': sorted((norm(name), norm(data.decode())) for name, data in state.items())}
    return (stderr_diag, journal_diag), view


class ResetBehavior(unittest.TestCase):
    sources = {}
    guard_statement = ""  # Mutants select relevant subcases; control runs all.

    def relevant(self, message):
        return not self.guard_statement or message in self.guard_statement

    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.base = Path(self.temp.name)
        self.bin = self.base / "bin"
        if FIXTURE_STUBS is None:
            self.bin.mkdir()
        else:
            shutil.copytree(FIXTURE_STUBS, self.bin)
        self.state = self.base / "state-dir"
        self.state.mkdir()
        common = self.sources.get("common.sh", source_text("common.sh")).replace("(( EUID == 0 ))", "true")
        common = common.replace("PATH=/usr/sbin:/usr/bin:/sbin:/bin", f"PATH={self.bin}:/usr/sbin:/usr/bin:/sbin:/bin")
        (self.base / "common.sh").write_text(common)
        script = self.sources.get("runner-reset.sh", source_text("runner-reset.sh"))
        script = script.replace("/etc/homelab-runner/reset.conf", str(self.base / "reset.conf"))
        script = script.replace("/var/lib/homelab-runner-reset", str(self.state))
        (self.base / "runner-reset.sh").write_text(script)
        self.initial_script = script
        (self.base / 'host-admission.sh').write_text(
            self.sources.get('host-admission.sh', source_text('host-admission.sh')))
        self.config = ("VMID=900001\nSNAPSHOT=clean-synthetic\nGUEST_SERVICE=runner-test.service\n"
                       "RUNNER_DIR=/opt/runner\nIDLE_SECONDS=1\nEXPECT_HOSTNAME=example.invalid\n"
                       f"RUNNER_UID={os.getuid() or 1001}\nLOCKFILE={self.state}/reset.lock\n")
        (self.base / "reset.conf").write_text(self.config)
        stubs = {"pct": FAKE_PCT, "timeout": FAKE_TIMEOUT,
                 "stat": "#!/bin/bash\nif [[ $2 == %a ]]; then /usr/bin/stat \"$@\"; else printf '0 700\\n'; fi\n",
                 "logger": '#!/bin/bash\nprintf "journal %s\\n" "$*" >> "$RUNNER_CASE/events"\n',
                 "sleep": "#!/bin/bash\nexit 0\n",
                 "sync": '#!/bin/bash\nprintf "sync %s\\n" "$*" >> "$RUNNER_CASE/events"\n'}
        for name, body in stubs.items():
            path = self.bin / name
            if not path.exists():
                path.write_text(body)
                path.chmod(0o755)

    def run_case(self, scenario="", mode="--live", confirmation=None, timeout=COMMAND_TIMEOUT):
        env = dict(os.environ, RUNNER_CASE=str(self.base), RUNNER_SCENARIO=scenario)
        args = ["bash", str(self.base / "runner-reset.sh")]
        if mode is not None:
            args.append(mode)
        if confirmation is not None:
            args.append(confirmation)
        result = subprocess.run(args, env=env,
                                capture_output=True, text=True, timeout=timeout)
        import json
        path = self.base / "calls"
        calls = [json.loads(line) for line in path.read_text().splitlines()] if path.exists() else []
        return result, calls

    @staticmethod
    def mutations(calls):
        return [a for a in calls if a[0] in ("shutdown", "stop", "rollback", "start") or
                (a[0] == "exec" and (a[3:5] in (["systemctl", "stop"], ["systemctl", "start"]) or
                 any(op in a for op in ('--hold', '--release'))))]

    def test_live_success_order_and_target(self):
        result, calls = self.run_case()
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertEqual([a[0] for a in self.mutations(calls)], ["exec", "shutdown", "rollback", "start", "exec", "exec"])
        self.assertTrue(all(a[1] == "900001" for a in calls))
        self.assertIn(["rollback", "900001", "clean-synthetic"], calls)
        self.assertIn(["shutdown", "900001", "--timeout", "60", "--forceStop", "0"], calls)
        self.assertFalse((self.state / "pending").exists())

    def configure_vmid(self, vmid, forbid_calls=False):
        (self.base / 'reset.conf').write_text(self.config.replace('900001', str(vmid)))
        pct = FAKE_PCT.replace("assert args[1] == '900001', args",
                               f"assert args[1] == '{vmid}', args")
        if forbid_calls:
            pct = pct.replace('command = args[0]',
                              "raise AssertionError('protected target reached pct')")
        (self.bin / 'pct').write_text(pct)
        # Even an unexpected direct systemctl call must be recorded and fail.
        (self.bin / 'systemctl').write_text('''#!/bin/sh
printf '["systemctl"]\\n' >> "$RUNNER_CASE/calls"
exit 99
''')
        (self.bin / 'systemctl').chmod(0o755)
        good = 'rootfs: synthetic:volume\nunprivileged: 1\nhostname: example.invalid\n'
        for side in ('current', 'snapshot'):
            (self.base / (side + '-config')).write_text(good)

    def test_protected_vmids_refuse_before_external_calls(self):
        for vmid in (101, 210, 3900, 3902, 3990, 3999, 4000, 4500, 4999):
            for mode in (None, '--dry-run', '--status', '--live', '--clear-pending'):
                with self.subTest(vmid=vmid, mode=mode):
                    self.fresh()
                    self.configure_vmid(vmid, forbid_calls=True)
                    pending = self.state / 'pending'
                    confirmation = None
                    if mode == '--clear-pending':
                        pending.write_text(f'vmid={vmid}\nsnapshot=clean-synthetic\n'
                                           'hostname=example.invalid\nstep=shutdown\n')
                        confirmation = '--confirm-reconciled'
                    result, calls = self.run_case(mode=mode, confirmation=confirmation)
                    self.assertNotEqual(result.returncode, 0)
                    self.assertEqual(calls, [], 'protected target reached an external command')
                    self.assertIn('REFUSE: protected VMID', result.stderr)
                    self.assertEqual(pending.exists(), mode == '--clear-pending')

    def test_unprotected_vmid_neighbours_keep_working(self):
        for vmid in (3899, 5000, 100, 102, 209, 211):
            with self.subTest(vmid=vmid):
                self.fresh()
                self.configure_vmid(vmid)
                result, calls = self.run_case()
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual([a[0] for a in self.mutations(calls)],
                                 ['exec', 'shutdown', 'rollback', 'start', 'exec', 'exec'])
                self.assertTrue(all(a[1] == str(vmid) for a in calls))
                self.assertFalse((self.state / 'pending').exists())

    def test_dry_run_and_status_never_mutate(self):
        for mode in (None, "--dry-run", "--status"):
            result, calls = self.run_case(mode=mode)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertIn("dirty=dirty idle=yes", result.stderr)
            self.assertEqual(self.mutations(calls), [])

    def test_clean_and_busy_never_mutate(self):
        # W11 closes admission while busy; shutdown still requires idle.
        for scenario in ('clean', 'busy'):
            self.fresh()
            result, calls = self.run_case(scenario)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(len(self.mutations(calls)), 0 if scenario == 'clean' else 1)
            self.assertFalse(any(c[0] == 'shutdown' for c in calls))

    def seed_busy_limit(self):
        (self.base / 'reset.conf').write_text(self.config + 'DIRTY_BUSY_TICKS=2\n')
        record = self.state / 'dirty-busy'
        record.write_text('vmid=900001\nsnapshot=clean-synthetic\nhostname=example.invalid\n1\n')
        record.chmod(0o600)

    def assert_single_stuck_stop(self, calls):
        self.assertEqual(self.mutations(calls),
                         [['exec', '900001', '--', '/usr/bin/python3', '-I', '-S', '/usr/local/lib/homelab-runner/admission.py', '--hold']])
        self.assertTrue((self.state / 'stuck').is_file())

    def assert_latched_without_calls(self, before):
        records = {p.name: p.read_bytes() for p in self.state.iterdir() if p.name != 'reset.lock'}
        for mode in (None, '--status', '--dry-run', '--live'):
            result, calls = self.run_case('clean', mode=mode)
            self.assertNotEqual(result.returncode, 0, mode)
            self.assertEqual(calls, before, mode)
            self.assertEqual({p.name: p.read_bytes() for p in self.state.iterdir()
                              if p.name != 'reset.lock'}, records)

    def test_stuck_stop_once_after_durable_intent_and_before_readback(self):
        import json
        self.seed_busy_limit()
        result, calls = self.run_case('stuck-success')
        self.assertNotEqual(result.returncode, 0, 'STUCK must remain an alert')
        self.assert_single_stuck_stop(calls)
        self.assertFalse((self.state / 'pending').exists(), result.stderr)
        self.assertIn('admission CLOSED: managed runner inactive', result.stderr)
        records = json.loads((self.base / 'stop-records').read_text())
        self.assertEqual(records['pending'], 'vmid=900001\nsnapshot=clean-synthetic\n'
                         'hostname=example.invalid\nstep=stop-runner\n')
        self.assertIsNone(records['stuck'], 'first dirty stop must precede STUCK escalation')
        events = (self.base / 'events').read_text().splitlines()
        stop = events.index('pct ' + json.dumps(self.mutations(calls)[0]))
        intent_log = next(i for i, e in enumerate(events) if e.startswith('journal ') and 'intent=stop-runner' in e)
        sync_file = events.index(f'sync -f {self.state}/pending')
        sync_dir = next(i for i in range(sync_file + 1, len(events)) if events[i] == f'sync -f {self.state}')
        self.assertTrue(any(e.startswith(f'sync -f {self.state}/.pending.') for e in events[:sync_file]))
        self.assertLess(sync_file, sync_dir)
        self.assertLess(sync_dir, intent_log)
        self.assertLess(intent_log, stop)
        # Stop confirmation is read from the service and then the Worker probe.
        stop_index = calls.index(self.mutations(calls)[0])
        self.assertEqual(calls[stop_index + 1], ['exec', '900001', '--', 'systemctl',
                                              'show', '-p', 'ActiveState', '--value', '--', 'runner-test.service'])
        self.assertIn('--status', calls[stop_index + 2])
        self.assert_latched_without_calls(calls)

    def test_stuck_unknown_stop_and_readback_never_retry(self):
        # Stop uncertainty occurs before busy sampling, so the UNKNOWN veto
        # precedes STUCK. No original stop is repeated by any later tick.
        for scenario in ('stop-error', 'stop-timeout', 'stop-delay', 'service-error',
                         'service-garbage', 'still-active'):
            with self.subTest(scenario=scenario):
                self.fresh()
                self.seed_busy_limit()
                result, calls = self.run_case('stuck-' + scenario)
                self.assertNotEqual(result.returncode, 0)
                if scenario == 'stop-delay':
                    self.assertEqual((self.base / 'timeout-expired').read_text(), '100\n')
                self.assertEqual(len(self.mutations(calls)), 1)
                self.assertIn('step=stop-runner', (self.state / 'pending').read_text())
                self.assertEqual((self.state / 'pending').stat().st_mode & 0o777, 0o600)
                self.assertNotIn('admission CLOSED', result.stderr)
                self.assert_latched_without_calls(calls)
                result, _ = self.run_case(mode='--status')
                self.assertIn('UNKNOWN', result.stderr)
                self.assertIn('unconfirmed step=stop-runner', result.stderr)

    def test_stuck_intent_sync_failure_never_submits(self):
        self.seed_busy_limit()
        sync = self.bin / 'sync'
        sync.write_text(sync.read_text() + '\n[[ $2 != "$RUNNER_CASE/state-dir/pending" ]]\n')
        result, calls = self.run_case('stuck-success')
        self.assertNotEqual(result.returncode, 0)
        self.assertTrue((self.state / 'pending').exists())
        self.assertFalse((self.state / 'stuck').exists())
        self.assertTrue((self.state / 'admission-veto').exists())
        self.assertEqual(self.mutations(calls), [])
        self.assert_latched_without_calls(calls)

    def test_stuck_observers_do_not_change_counter_or_latches(self):
        for mode in (None, '--status', '--dry-run'):
            for scenario in ('busy', 'clean', ''):
                for seeded in (False, True):
                    with self.subTest(mode=mode, scenario=scenario, seeded=seeded):
                        self.fresh()
                        (self.base / 'reset.conf').write_text(self.config + 'DIRTY_BUSY_TICKS=1\n')
                        if seeded:
                            self.seed_busy_limit()
                        before = {p.name: p.read_bytes() for p in self.state.iterdir() if p.name != 'reset.lock'}
                        result, calls = self.run_case(scenario, mode=mode)
                        self.assertEqual(result.returncode, 0, result.stderr)
                        self.assertEqual(self.mutations(calls), [])
                        after = {p.name: p.read_bytes() for p in self.state.iterdir() if p.name != 'reset.lock'}
                        self.assertEqual(after, before, 'observer mutated escalation state')

    def test_stuck_clean_or_idle_breaks_streak(self):
        for scenario in ('clean', 'stuck-clean', ''):
            with self.subTest(scenario=scenario):
                self.fresh()
                self.seed_busy_limit()
                result, calls = self.run_case(scenario)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertFalse((self.state / 'dirty-busy').exists())
                self.assertFalse((self.state / 'stuck').exists())
                if scenario in ('clean', 'stuck-clean'):
                    self.assertEqual(self.mutations(calls), [])
                else:
                    self.assertEqual([c[0] for c in self.mutations(calls)], ['exec', 'shutdown', 'rollback', 'start', 'exec', 'exec'])

    def test_stuck_without_pending_never_submits_on_later_runs(self):
        # Old-script STUCK or interruption after STUCK but before stop intent.
        self.seed_busy_limit()
        record = self.state / 'stuck'
        record.write_bytes((self.state / 'dirty-busy').read_bytes())
        record.chmod(0o600)
        self.assert_latched_without_calls([])

    def test_stuck_identity_checks_before_stop(self):
        for scenario in ('missing-snapshot', 'wrong-host', 'target-changed'):
            with self.subTest(scenario=scenario):
                self.fresh()
                self.seed_busy_limit()
                result, calls = self.run_case('stuck-' + scenario)
                self.assertNotEqual(result.returncode, 0)
                self.assertEqual(self.mutations(calls), [])
        for side in ('current', 'snapshot'):
            with self.subTest(side=side):
                self.fresh()
                self.seed_busy_limit()
                fixture = self.base / (side + '-config')
                fixture.write_text('rootfs: synthetic:volume\nunprivileged: 1\nhostname: wrong\n')
                result, calls = self.run_case('stuck-success')
                self.assertNotEqual(result.returncode, 0)
                self.assertEqual(self.mutations(calls), [])
                fixture.unlink()
        for vmid in (101, 210, 3900, 3990, 4000, 4999):
            with self.subTest(vmid=vmid):
                self.fresh()
                self.seed_busy_limit()
                self.configure_vmid(vmid, forbid_calls=True)
                result, calls = self.run_case('stuck-success')
                self.assertNotEqual(result.returncode, 0)
                self.assertIn('protected VMID', result.stderr)
                self.assertEqual(calls, [])

    def test_stuck_pending_clear_preserves_stuck_and_never_restarts(self):
        self.seed_busy_limit()
        result, calls = self.run_case('stuck-stop-error')
        self.assertNotEqual(result.returncode, 0)
        # Simulate a retained older STUCK latch during explicit recovery.
        (self.state / 'stuck').write_bytes((self.state / 'dirty-busy').read_bytes())
        (self.state / 'stuck').chmod(0o600)
        self.assert_single_stuck_stop(calls)
        for scenario in ('missing-snapshot', 'wrong-host'):
            result, _ = self.run_case(scenario, '--clear-pending', '--confirm-reconciled')
            self.assertNotEqual(result.returncode, 0)
            self.assertTrue((self.state / 'pending').exists())
        result, calls = self.run_case(mode='--clear-pending', confirmation='--confirm-reconciled')
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertFalse((self.state / 'pending').exists())
        self.assert_single_stuck_stop(calls)
        self.assert_latched_without_calls(calls)

    def test_dirty_busy_records_and_bound(self):
        (self.base / 'reset.conf').write_text(self.config + 'DIRTY_BUSY_TICKS=2\n')
        result, calls = self.run_case('busy')
        self.assertEqual(result.returncode, 0, result.stderr)
        record = self.state / 'dirty-busy'
        self.assertTrue(record.exists(), 'busy streak was not persisted')
        self.assertTrue(record.read_text().endswith('\n1\n'))
        self.assertEqual(record.stat().st_mode & 0o777, 0o600)
        # A known clean/idle live observation breaks the consecutive streak;
        # elapsed wall time and read-only observations do not. The host
        # closed this guest, so the clean tick takes the full reset (F1).
        result, calls = self.run_case('clean')
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertFalse(record.exists())
        self.assertIn(['rollback', '900001', 'clean-synthetic'], calls)
        # Model a later unreleased guest with a dirty counter again.
        (self.base / 'restored').unlink()
        (self.base / 'release-binding').unlink()
        (self.base / 'calls').unlink()
        result, calls = self.run_case('busy')
        self.assertEqual(result.returncode, 0, result.stderr)
        result, calls = self.run_case('busy')
        self.assertNotEqual(result.returncode, 0)
        self.assertIn('STUCK', result.stderr)
        self.assert_single_stuck_stop(calls)
        self.assertTrue((self.state / 'stuck').exists(), 'stuck marker was not persisted')
        self.assertEqual((self.state / 'stuck').stat().st_mode & 0o777, 0o600)
        before = len(calls)
        result, calls = self.run_case('clean', mode='--status')
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(len(calls), before)

    def test_dirty_busy_record_trust(self):
        result, _ = self.run_case('busy')
        self.assertEqual(result.returncode, 0, result.stderr)
        common = self.base / 'common.sh'
        common.write_text(common.read_text().replace('local item=$1 metadata owner mode',
            '[[ $1 != "' + str(self.state / 'dirty-busy') + '" ]] || die "untrusted busy record"\n    local item=$1 metadata owner mode'))
        (self.base / 'calls').unlink()
        result, calls = self.run_case('clean')
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(calls, [])

    def test_dirty_busy_unknown_preserves_streak_and_lower_limit_saturates(self):
        record = self.state / 'dirty-busy'
        result, _ = self.run_case('busy')
        self.assertEqual(result.returncode, 0, result.stderr)
        saved = record.read_text()
        result, calls = self.run_case('probe-error')
        self.assertNotEqual(result.returncode, 0)
        self.assertTrue(record.exists(), 'unknown probe erased the streak')
        self.assertEqual(record.read_text(), saved)
        self.assertEqual(len(self.mutations(calls)), 1)
        (self.base / 'reset.conf').write_text(self.config + 'DIRTY_BUSY_TICKS=1\n')
        result, calls = self.run_case('busy')
        self.assertNotEqual(result.returncode, 0)
        self.assertIn('STUCK', result.stderr)
        self.assertEqual(record.read_text(), saved)
        self.assertEqual((self.state / 'stuck').read_text(), saved)
        self.assert_single_stuck_stop(calls)

    def test_dirty_busy_threshold_validation(self):
        for value in ('0', '00', '01', '-1', '+1', '10000', '1+1', 'x', '1 ', '$(false)'):
            with self.subTest(value=value):
                (self.base / 'reset.conf').write_text(self.config + f'DIRTY_BUSY_TICKS={value}\n')
                result, calls = self.run_case('busy')
                self.assertNotEqual(result.returncode, 0)
                self.assertEqual(calls, [])
        for value in ('1', '9999', None):
            with self.subTest(value=value):
                self.fresh()
                (self.base / 'reset.conf').write_text(self.config +
                    (f'DIRTY_BUSY_TICKS={value}\n' if value else ''))
                # Seed one tick below the bound; no thousands of subprocesses.
                limit = int(value or '60')
                record = self.state / 'dirty-busy'
                if limit > 1:
                    record.write_text(f'vmid=900001\nsnapshot=clean-synthetic\nhostname=example.invalid\n{limit - 1}\n')
                    record.chmod(0o600)
                result, calls = self.run_case('busy')
                self.assertNotEqual(result.returncode, 0)
                self.assertIn('STUCK', result.stderr)
                self.assertTrue((self.state / 'stuck').exists())
                self.assert_single_stuck_stop(calls)
                record.unlink()
                (self.state / 'stuck').unlink()

    def test_dirty_busy_damaged_record_refuses(self):
        for damage in ('garbage', 'identity', 'mode', 'symlink'):
            with self.subTest(damage=damage):
                self.fresh()
                record = self.state / 'dirty-busy'
                record.unlink(missing_ok=True)
                result, _ = self.run_case('busy')
                self.assertEqual(result.returncode, 0, result.stderr)
                if damage == 'garbage':
                    record.write_text('nonsense\n')
                elif damage == 'identity':
                    record.write_text(record.read_text().replace('900001', '900002'))
                elif damage == 'mode':
                    record.chmod(0o644)
                else:
                    original = self.state / 'original'
                    record.rename(original)
                    record.symlink_to(original)
                (self.base / 'calls').unlink()
                result, calls = self.run_case('clean')
                self.assertNotEqual(result.returncode, 0)
                self.assertEqual(calls, [])
                record.unlink()

    def test_precondition_and_observation_errors_never_mutate(self):
        expected = {"missing-snapshot": "snapshot does not exist", "not-lxc": "not a readable LXC container", "status-error": "container state unknown",
                    "status-garbage": "container state unknown", "probe-error": "Worker probe unknown",
                    "probe-garbage": "Worker probe unknown", "baseline-mismatch": "witness baseline mismatch"}
        for scenario in ("missing-snapshot", "not-lxc", "wrong-host", "status-error", "status-garbage", "probe-error", "probe-garbage", "baseline-mismatch"):
            if not self.relevant(expected.get(scenario, 'hostname mismatch')):
                continue
            self.fresh()
            result, calls = self.run_case(scenario)
            self.assertNotEqual(result.returncode, 0, scenario)
            self.assertEqual(len(self.mutations(calls)), 1 if scenario in ('probe-error', 'probe-garbage', 'baseline-mismatch') else 0, scenario)
            if scenario in expected:
                self.assertIn(expected[scenario], result.stderr)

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
        self.assertTrue((self.state / 'admission-veto').exists())
        self.assertFalse((self.state / 'pending').exists())

    def test_identity_rechecked_before_first_mutation(self):
        result, calls = self.run_case("target-changed")
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(self.mutations(calls), [])
        self.assertFalse((self.state / "pending").exists())

    def test_thirty_second_idle_window_uses_thirty_completed_sample_intervals(self):
        (self.base / 'reset.conf').write_text(self.config.replace('IDLE_SECONDS=1', 'IDLE_SECONDS=30'))
        (self.bin / 'sleep').write_text(
            '#!/bin/bash\nprintf "%s\\n" "$*" >> "$RUNNER_CASE/idle-intervals"\n')
        result, calls = self.run_case()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual((self.base / 'idle-intervals').read_text().splitlines(), ['1'] * 30)
        # One further probe revalidates absence just before shutdown.
        self.assertEqual(int((self.base / 'probes').read_text()), 32)
        self.assertEqual([c[0] for c in self.mutations(calls)],
                         ['exec', 'shutdown', 'rollback', 'start', 'exec', 'exec'])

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

    def fresh(self):
        # Each adversarial fixture is independent; no earlier latch can hide a mutant.
        for name in ("calls", "state", "target-seen", "probes", "restored", "outstanding-task",
                     "runner-stopped", "stop-records", "events", "release-binding"):
            (self.base / name).unlink(missing_ok=True)
        for name in ('pending', 'dirty-busy', 'stuck', 'admission-veto'):
            (self.state / name).unlink(missing_ok=True)
        for pattern in ('completed-*', 'release-*'):
            for path in self.state.glob(pattern): path.unlink()

    def test_slow_failure_and_outer_timeout_never_advance(self):
        for scenario in ("shutdown-error", "shutdown-timeout", "shutdown-failed-stopped", "shutdown-still-running", "shutdown-delay"):
            with self.subTest(scenario=scenario):
                self.fresh()
                # Transport expiry is triggered after submission, independent
                # of startup time. The configured production cap stays intact.
                result, calls = self.run_case(scenario)
                self.assertNotEqual(result.returncode, 0)
                self.assertEqual([a[0] for a in self.mutations(calls)], ["exec", "shutdown"])
                self.assertTrue((self.state / "pending").exists())
                self.assertIn("shutdown", result.stderr)
                if scenario in ("shutdown-timeout", "shutdown-delay"):
                    self.assertTrue((self.base / "outstanding-task").exists())
                if scenario == 'shutdown-delay':
                    self.assertEqual((self.base / 'timeout-expired').read_text(), '75\n')
                before = len(calls)
                result, calls = self.run_case(mode="--status")
                self.assertNotEqual(result.returncode, 0)
                self.assertEqual(len(calls), before)
                self.assertIn("unconfirmed step=shutdown", result.stderr)
                self.assertIn("--clear-pending --confirm-reconciled", result.stderr)

    def test_current_and_snapshot_preconditions(self):
        good = "rootfs: synthetic:volume\nunprivileged: 1\nhostname: example.invalid\n"
        variants = [
            (good + "template: 1\n", "template"),
            (good.replace("unprivileged: 1", "unprivileged: 0"), "unprivileged"),
            (good.replace("hostname: example.invalid", "hostname: wrong"), "hostname"),
            (good.replace("rootfs: synthetic:volume\n", ""), "rootfs"),
            (good.replace("unprivileged: 1", "unprivileged: 10"), "unprivileged"),
            (good.replace("rootfs:", "fake_rootfs:"), "rootfs"),
            (good.replace("rootfs: synthetic:volume", "rootfs:"), "rootfs"),
            (good + "hostname: example.invalid\n", "duplicate"),
            (good + "garbage\n", "malformed"),
            (good.replace("unprivileged: 1\n", ""), "unprivileged"),
            (good.replace("hostname: example.invalid\n", ""), "hostname"),
        ]
        for side in ("current", "snapshot"):
            for bad, message in variants:
                if self.guard_statement and not self.guard_statement.startswith('validate_config ') and not self.relevant(message):
                    continue
                with self.subTest(side=side, message=message):
                    self.fresh()
                    fixture = self.base / (side + "-config")
                    fixture.write_text(bad)
                    result, calls = self.run_case()
                    self.assertNotEqual(result.returncode, 0)
                    self.assertEqual(self.mutations(calls), [])
                    self.assertIn(message, result.stderr)
                    fixture.unlink()

    def test_added_mounts_refused_in_current_and_snapshot(self):
        good = 'rootfs: synthetic:volume\nunprivileged: 1\nhostname: example.invalid\n'
        for side in ('current', 'snapshot'):
            for key in ('mp0', 'mp1', 'mp17', 'mp999'):
                for mode in ('--live', '--clear-pending'):
                    with self.subTest(side=side, key=key, mode=mode):
                        self.fresh()
                        fixture = self.base / (side + '-config')
                        fixture.write_text(good + f'{key}: /synthetic/data,mp=/data\n')
                        confirmation = None
                        if mode == '--clear-pending':
                            (self.state / 'pending').write_text(
                                'vmid=900001\nsnapshot=clean-synthetic\n'
                                'hostname=example.invalid\nstep=shutdown\n')
                            confirmation = '--confirm-reconciled'
                        result, calls = self.run_case(mode=mode, confirmation=confirmation)
                        self.assertNotEqual(result.returncode, 0)
                        self.assertIn(f'{side} added mount points forbidden', result.stderr)
                        self.assertEqual(self.mutations(calls), [])
                        self.assertEqual((self.state / 'pending').exists(), mode == '--clear-pending')
                        fixture.unlink()

    def test_added_mount_drift_refused_before_first_mutation(self):
        for side in ('current', 'snapshot'):
            with self.subTest(side=side):
                self.fresh()
                # The second config read for this side introduces a mount.
                pct = FAKE_PCT.replace("if command == 'config':", f'''if command == 'config':
    if ('snapshot' if '--snapshot' in args else 'current') == {side!r}:
        seen = base / 'target-seen'
        if seen.exists(): print('mp0: /synthetic/data,mp=/data')
        seen.touch()''')
                (self.bin / 'pct').write_text(pct)
                result, calls = self.run_case()
                self.assertNotEqual(result.returncode, 0)
                self.assertIn(f'{side} added mount points forbidden', result.stderr)
                self.assertEqual(self.mutations(calls), [])
                self.assertFalse((self.state / 'pending').exists())

    def test_witness_unavailable_is_dirty_and_loud(self):
        for scenario in ("witness-missing", "witness-unreadable", "witness-inactive", "witness-garbage",
                         "witness-marker-missing", "witness-stalled", "witness-gap"):
            self.fresh()
            result, calls = self.run_case(scenario, "--status")
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertIn("witness unavailable", result.stderr)
            self.assertIn("dirty=dirty", result.stderr)
            self.assertEqual(self.mutations(calls), [])

    def test_observer_uncertainty_resets_when_idle(self):
        for scenario in ("witness-marker-missing", "witness-stalled", "witness-gap", "witness-inactive"):
            self.fresh()
            result, calls = self.run_case(scenario)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertIn("DIRTY", result.stderr)
            self.assertEqual([a[0] for a in self.mutations(calls)], ["exec", "shutdown", "rollback", "start", "exec", "exec"])

    def test_restored_counter_must_be_zero(self):
        result, calls = self.run_case("restored-dirty")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("baseline mismatch or early job", result.stderr)
        self.assertTrue((self.state / "pending").exists())

    def test_clear_pending_requires_confirmation_and_revalidates_identity(self):
        result, calls = self.run_case(mode="--clear-pending", confirmation="--confirm-reconciled")
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("no regular pending record", result.stderr)
        self.assertEqual(calls, [])
        result, calls = self.run_case("shutdown-error")
        self.assertNotEqual(result.returncode, 0)
        before = len(calls)
        result, calls = self.run_case(mode="--clear-pending")
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(len(calls), before)
        for scenario in ("missing-snapshot", "wrong-host", "not-lxc"):
            result, calls = self.run_case(scenario, "--clear-pending", "--confirm-reconciled")
            self.assertNotEqual(result.returncode, 0)
            self.assertTrue((self.state / "pending").exists())
        pending = self.state / 'pending'
        saved = pending.read_text()
        pending.write_text(saved.replace('900001', '900002'))
        before = len(calls)
        result, calls = self.run_case(mode='--clear-pending', confirmation='--confirm-reconciled')
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(len(calls), before)
        pending.write_text(saved)
        (self.base / "reset.conf").write_text(self.config.replace("900001", "900002"))
        before = len(calls)
        result, calls = self.run_case(mode="--clear-pending", confirmation="--confirm-reconciled")
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(len(calls), before)
        (self.base / "reset.conf").write_text(self.config)
        result, calls = self.run_case(mode="--clear-pending", confirmation="--confirm-reconciled")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertFalse((self.state / "pending").exists())
        self.assertEqual(self.mutations(calls)[-1][0], "shutdown")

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
        self.assertFalse(any("--release" in call for call in calls))
        self.assertFalse(any(call[3:5] == ["systemctl", "start"] for call in calls))

    def test_failed_command_messages(self):
        for scenario, message in (("stop-error", "runner stop outcome unknown"),
                                  ("service-error", "service state unknown"),
                                  ("rollback-error", "rollback outcome unknown"),
                                  ("start-error", "start outcome unknown")):
            if not self.relevant(message):
                continue
            self.fresh()
            result, calls = self.run_case(scenario)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn(message, result.stderr)
            self.assertTrue((self.state / "pending").exists())

    # Diagnostics for inconclusive Worker probes (2026-11 latches): exactly one
    # journal line, after admission closure. Every other observable (exit,
    # stdout, other stderr/journal lines, platform calls, host state bytes,
    # recorded sleeps) must equal the actual 999b222 preimage.
    PROBE_HOOK = "        if stuck_case and scenario != 'clean': print('busy'); sys.exit(0)\n"
    WITNESS_HOOK = "        if sub[1] == '--read-admission': print('1'); sys.exit(0)\n"
    DEFAULT_LOGGER = '#!/bin/bash\nprintf "journal %s\\n" "$*" >> "$RUNNER_CASE/events"\n'

    def diagnostic_pct(self, probe='', witness=''):
        pct = FAKE_PCT
        self.assertEqual(pct.count(self.PROBE_HOOK), 1)
        self.assertEqual(pct.count(self.WITNESS_HOOK), 1)
        pct = pct.replace(self.PROBE_HOOK, self.PROBE_HOOK + probe)
        pct = pct.replace(self.WITNESS_HOOK, self.WITNESS_HOOK + witness)
        (self.bin / 'pct').write_text(pct)
        # Record idle cadence; the default stub returns silently.
        (self.bin / 'sleep').write_text('#!/bin/bash\nprintf "sleep %s\\n" "$*" >> "$RUNNER_CASE/events"\n')

    def set_logger(self, body):
        (self.bin / 'logger').write_text(body)
        self.addCleanup((self.bin / 'logger').write_text, self.DEFAULT_LOGGER)

    def guest_helper(self, code):
        # Run the REAL inline guest script; only the identity helper is a stub.
        # Each call gets its own directory, so cases cannot overwrite each other.
        stubs = Path(tempfile.mkdtemp(dir=self.base, prefix='guest-bin-'))
        (stubs / 'python3').write_text(f'#!/bin/bash\nexit {code}\n')
        (stubs / 'python3').chmod(0o755)
        return ("        import subprocess\n"
                f"        sub = [a.replace('PATH=/usr/sbin:/usr/bin:/sbin:/bin', 'PATH={stubs}:/usr/bin:/bin') for a in sub]\n"
                "        sys.exit(subprocess.run(sub).returncode)\n")

    def install_reset(self, source):
        script = source.replace("/etc/homelab-runner/reset.conf", str(self.base / "reset.conf"))
        (self.base / 'runner-reset.sh').write_text(script.replace("/var/lib/homelab-runner-reset", str(self.state)))

    def reset_arm(self, source):
        self.fresh()
        for name in ('stalled', 'release-sink', 'at-diagnostic'): (self.base / name).unlink(missing_ok=True)
        shutil.rmtree(self.state)
        self.state.mkdir()
        self.install_reset(source)

    def collect_arm(self, result):
        import json
        path = self.base / 'calls'
        calls = [json.loads(line) for line in path.read_text().splitlines()] if path.exists() else []
        events = (self.base / 'events').read_text() if (self.base / 'events').exists() else ''
        state = {p.name: p.read_bytes() for p in sorted(self.state.iterdir()) if p.name != 'reset.lock'}
        return result, calls, events, state

    def run_arm(self, source, mode, scenario, env=None):
        self.reset_arm(source)
        environment = dict(os.environ, RUNNER_CASE=str(self.base), RUNNER_SCENARIO=scenario, **(env or {}))
        result = subprocess.run(['bash', str(self.base / 'runner-reset.sh'), mode], env=environment,
                                capture_output=True, text=True, timeout=COMMAND_TIMEOUT)
        return self.collect_arm(result)

    def assert_matches_preimage(self, expected, mode='--live', scenario='', env=None, runner=None):
        runner = runner or self.run_arm
        candidate = runner(source_text('runner-reset.sh'), mode, scenario, env)
        preimage = runner(preimage_reset_source(), mode, scenario, env)
        self.install_reset(source_text('runner-reset.sh'))
        candidate_diag, candidate_view = diagnostic_view(candidate)
        preimage_diag, preimage_view = diagnostic_view(preimage)
        self.assertEqual(preimage_diag, ([], []))
        self.assertEqual(candidate_diag, (expected, expected))
        if expected == ['2'] and mode == '--live':
            # Persistent handled errors now add bounded reads; mutation/state
            # and diagnostic behavior must still match the original refusal.
            self.assertEqual(candidate_view['state'], preimage_view['state'])
            self.assertEqual(candidate_view['stderr'], preimage_view['stderr'])
            self.assertEqual(candidate_view['stdout'], preimage_view['stdout'])
            self.assertEqual(candidate_view['returncode'], preimage_view['returncode'])
            self.assertEqual(self.mutations(candidate[1]), self.mutations(preimage[1]))
        else:
            self.assertEqual(candidate_view, preimage_view)
        return candidate

    def assert_diagnostic_after_closure(self, events):
        lines = events.splitlines()
        diag = next(i for i, line in enumerate(lines) if DIAGNOSTIC_JOURNAL.match(line))
        closed = max(i for i, line in enumerate(lines) if 'admission CLOSED' in line)
        self.assertLess(closed, diag)
        self.assertIn('ALERT: Worker probe unknown', lines[diag + 1])

    def assert_probe_transport_status_matches_preimage(self, scenario, mode):
        # Host-observed status of the bounded guest exec, for every class of
        # reply; conclusive replies log nothing.
        cases = [('0-busy', "        print('busy'); sys.exit(0)\n", []),
                 ('0-absent', "        print('absent'); sys.exit(0)\n", []),
                 ('0-garbage', "        print('unknown'); sys.exit(0)\n", ['0']),
                 ('0-empty', '        sys.exit(0)\n', ['0'])]
        cases += [(f'exit-{code}', f'        sys.exit({code})\n', [str(code)]) for code in (1, 2, 10, 124, 137, 255)]
        cases += [('absent-then-1', "        print('absent'); sys.exit(1)\n", ['1'])]
        cases += [(f'helper-{code}', code, [] if code in (0, 10) else ['2']) for code in (0, 10, 1, 2, 126)]
        for label, probe, expected in cases:
            with self.subTest(case=label, witness=scenario or 'dirty', mode=mode):
                body = self.guest_helper(probe) if isinstance(probe, int) else probe
                self.diagnostic_pct(probe=body)
                result, calls, events, state = self.assert_matches_preimage(expected, mode, scenario)
                if expected:
                    self.assertEqual(result.returncode, 1, result.stderr)
                    self.assertIn('REFUSE: Worker probe unknown', result.stderr)
                    if mode == '--live':
                        self.assertIn('admission-veto', state)
                        self.assert_diagnostic_after_closure(events)

    # Keep all 16 replies x 2 witness states x 2 modes x 2 source arms.
    # Four independently scheduled fixtures avoid a 128-invocation serial tail
    # in the two-worker contract pool. The watchdog and worker budget stay fixed.
    def test_probe_transport_status_matches_preimage_dirty_live(self):
        self.assert_probe_transport_status_matches_preimage('', '--live')

    def test_probe_transport_status_matches_preimage_clean_live(self):
        self.assert_probe_transport_status_matches_preimage('clean', '--live')

    def test_probe_transport_status_matches_preimage_dirty_dry_run(self):
        self.assert_probe_transport_status_matches_preimage('', '--dry-run')

    def test_probe_transport_status_matches_preimage_clean_dry_run(self):
        self.assert_probe_transport_status_matches_preimage('clean', '--dry-run')

    def test_witness_reads_add_no_diagnostic(self):
        # dirty_state is byte-identical to the base: no line, same behavior.
        for label, body in (('error', 'sys.exit(2)'), ('timeout', 'sys.exit(124)'),
                            ('garbage', "print('x'); sys.exit(0)"), ('count', "print('7'); sys.exit(0)")):
            for mode in ('--live', '--dry-run'):
                with self.subTest(case=label, mode=mode):
                    self.diagnostic_pct(witness=f"        if not (base / 'restored').exists(): {body}\n")
                    result, _, _, _ = self.assert_matches_preimage([], mode)
                    self.assertEqual(result.returncode, 0, result.stderr)

    def test_diagnostic_logger_failure_is_ignored(self):
        # The journal sink fails only for the diagnostic entry, also with
        # errexit inherited into command substitutions (POSIX mode).
        self.set_logger(self.DEFAULT_LOGGER + 'case "$*" in *" diagnostic read="*) exit 13 ;; esac\n')
        for env in ({}, {'POSIXLY_CORRECT': '1'}):
            for label, probe, scenario, expected in (
                    ('probe-dirty', '        sys.exit(1)\n', '', ['1']),
                    ('probe-clean', '        sys.exit(124)\n', 'clean', ['124']),
                    ('probe-garbage', "        print('unknown'); sys.exit(0)\n", 'clean', ['0'])):
                for mode in ('--dry-run', '--live'):
                    with self.subTest(env=env, case=label, mode=mode):
                        self.diagnostic_pct(probe=probe)
                        result, _, _, _ = self.assert_matches_preimage(expected, mode, scenario, env)
                        self.assertEqual(result.returncode, 1, result.stderr)
                        self.assertIn('REFUSE: Worker probe unknown', result.stderr)

    STALLING_LOGGER = '''#!/bin/bash
printf "journal %s\\n" "$*" >> "$RUNNER_CASE/events"
if [[ -n ${STALL_ON:-} && $* == *"$STALL_ON"* && ! -e $RUNNER_CASE/stalled ]]; then
    state="$RUNNER_CASE/state-dir"
    { [[ -f $state/admission-veto ]] && echo veto=yes || echo veto=no
      grep -c -- '--hold' "$RUNNER_CASE/calls" || true; } > "$RUNNER_CASE/stalled.tmp"
    mv -- "$RUNNER_CASE/stalled.tmp" "$RUNNER_CASE/stalled"
    for ((i = 0; i < 3000; i++)); do [[ -e $RUNNER_CASE/release-sink ]] && exit 0; /usr/bin/sleep 0.01; done
    exit 1
fi
'''

    def stalled_run(self, source, mode, scenario, env):
        # The sink stalls on the first entry containing STALL_ON. Optionally
        # the reader then closes stderr, so the next stderr write gets SIGPIPE.
        self.reset_arm(source)
        environment = dict(os.environ, RUNNER_CASE=str(self.base), RUNNER_SCENARIO=scenario, **env)
        close = environment.pop('CLOSE_STDERR', '') == '1'
        process = subprocess.Popen(['bash', str(self.base / 'runner-reset.sh'), mode], env=environment,
                                   stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
        stderr = out = ''
        try:
            deadline = time.monotonic() + COMMAND_TIMEOUT
            while not (self.base / 'stalled').exists():
                self.assertIsNone(process.poll(), 'sink never stalled on ' + env['STALL_ON'])
                self.assertLess(time.monotonic(), deadline)
                time.sleep(0.01)
            self.stall_snapshot = (self.base / 'stalled').read_text().split()
            self.assertIsNone(process.poll(), 'sink did not block')
            if close:
                process.stderr.close()
                (self.base / 'release-sink').touch()
                out = process.stdout.read()
                process.wait(timeout=COMMAND_TIMEOUT)
            else:
                (self.base / 'release-sink').touch()
                out, stderr = process.communicate(timeout=COMMAND_TIMEOUT)
        finally:
            if process.poll() is None:
                process.kill(); process.wait()
        return self.collect_arm(subprocess.CompletedProcess(process.args, process.returncode, out, stderr))

    def test_stalled_diagnostic_sink_follows_durable_veto(self):
        self.set_logger(self.STALLING_LOGGER)
        for scenario in ('', 'clean'):
            with self.subTest(witness=scenario or 'dirty'):
                self.diagnostic_pct(probe='        sys.exit(1)\n')
                candidate = self.stalled_run(source_text('runner-reset.sh'), '--live', scenario,
                                             {'STALL_ON': ' diagnostic read=worker-probe'})
                self.assertEqual(self.stall_snapshot, ['veto=yes', '1'])
                self.assertEqual(candidate[0].returncode, 1)
                self.assertIn('REFUSE: Worker probe unknown', candidate[0].stderr)

    def test_closed_stderr_matches_preimage(self):
        # The reader closes stderr while the sink is stalled on a given entry;
        # the next stderr write dies of SIGPIPE in both arms at the same point.
        self.set_logger(self.STALLING_LOGGER)
        cases = [('probe-clean', '        sys.exit(1)\n', '', 'clean', 'admission CLOSED'),
                 ('probe-clean', '        sys.exit(1)\n', '', 'clean', 'intent=stop-runner'),
                 ('probe-dirty', '        sys.exit(124)\n', '', '', 'admission CLOSED'),
                 ('probe-garbage', "        print('x'); sys.exit(0)\n", '', 'clean', 'admission CLOSED'),
                 ('witness', '', "        if not (base / 'restored').exists(): sys.exit(2)\n", '', 'WARNING: witness unavailable')]
        for env in ({}, {'POSIXLY_CORRECT': '1'}):
            for label, probe, witness, scenario, trigger in cases:
                with self.subTest(case=label, trigger=trigger, env=env):
                    self.diagnostic_pct(probe=probe, witness=witness)
                    arm_env = dict(env, STALL_ON=trigger, CLOSE_STDERR='1')
                    candidate = self.assert_matches_preimage(
                        [], '--live', scenario, arm_env,
                        runner=lambda source, mode, scenario, environment: self.stalled_run(
                            source, mode, scenario, dict(environment)))
                    self.assertEqual(candidate[0].returncode, -signal.SIGPIPE)
                    if trigger == 'admission CLOSED':
                        self.assertIn('admission-veto', candidate[3])

    def test_diagnostic_view_negative_controls(self):
        # The comparison must DETECT disclosure-shaped extra lines, another
        # durability target and a different fixed digest, while equating only
        # the identified random release token and mktemp suffix.
        def run(stderr='', events='', calls=(), state=None):
            return (subprocess.CompletedProcess([], 1, '', stderr), list(calls), events, dict(state or {}))
        stamp = '2026-11-30T00:00:00Z runner-reset vmid=900001 '
        diag = stamp + 'diagnostic read=worker-probe transport=1'
        base_run = run(stderr=stamp + 'REFUSE: x\n', events='sync -f /s/.admission.Ab12Cd\n',
                       calls=[['exec', '900001', '--release', 'a' * 64, 'e' * 64, '1']],
                       state={'completed-' + 'e' * 64: b'release=' + b'e' * 64 + b'\ndigest=' + b'c' * 64})
        same = run(stderr=diag + '\n' + stamp + 'REFUSE: x\n', events='sync -f /s/.admission.Zz99Yy\n',
                   calls=[['exec', '900001', '--release', 'a' * 64, 'f' * 64, '1']],
                   state={'completed-' + 'f' * 64: b'release=' + b'f' * 64 + b'\ndigest=' + b'c' * 64})
        self.assertEqual(diagnostic_view(same)[1], diagnostic_view(base_run)[1])
        self.assertEqual(diagnostic_view(same)[0], (['1'], []))
        mutants = {
            'extra-stderr': run(stderr=stamp + 'REFUSE: x\nsynthetic-secret diagnostic read=unexpected\n',
                                events=base_run[2], calls=base_run[1], state=base_run[3]),
            'prefixed-record': run(stderr='x' + diag + '\n' + stamp + 'REFUSE: x\n', events=base_run[2],
                                   calls=base_run[1], state=base_run[3]),
            'other-sync-target': run(stderr=base_run[0].stderr, events='sync -f /s/.pending.Ab12Cd\n',
                                     calls=base_run[1], state=base_run[3]),
            'other-digest': run(stderr=base_run[0].stderr, events=base_run[2], calls=base_run[1],
                                state={'completed-' + 'e' * 64: b'release=' + b'e' * 64 + b'\ndigest=' + b'd' * 64}),
            'other-session': run(stderr=base_run[0].stderr, events=base_run[2],
                                 calls=[['exec', '900001', '--release', 'b' * 64, 'e' * 64, '1']], state=base_run[3]),
        }
        for name, mutant in mutants.items():
            with self.subTest(mutant=name):
                self.assertNotEqual(diagnostic_view(mutant)[1], diagnostic_view(base_run)[1])

    def test_source_differs_from_preimage_only_after_probe_closure(self):
        # Items fixed by review: dirty_state, the inline guest script and all
        # code up to the admission closure are byte-identical to 999b222.
        import difflib
        candidate = (ROOT / 'tests/ci/fixtures/runner-reset-before-cifix.sh').read_text().splitlines()
        preimage = preimage_reset_source().splitlines()
        changed = [line for line in difflib.ndiff(preimage, candidate) if line[:2] in ('- ', '+ ')]
        self.assertEqual([line[2:].strip() for line in changed if line.startswith('+ ')], [
            "fi' _ \"$RUNNER_DIR\" \"$RUNNER_UID\" 2>/dev/null) || { probe_transport=$?; admission_close; "
            "log \"diagnostic read=worker-probe transport=$probe_transport\" || true; refuse 'Worker probe unknown'; }",
            '# Diagnostics only (above and below): after the closure, status discarded.',
            "case \"$result\" in busy) return 1 ;; absent) return 0 ;; *) admission_close; "
            "log 'diagnostic read=worker-probe transport=0' || true; refuse 'Worker probe unknown' ;; esac"])
        self.assertEqual(len([line for line in changed if line.startswith('- ')]), 2)

    def test_guest_worker_probe_protocol(self):
        script = (self.base / 'runner-reset.sh').read_text()
        guest = script.split("-- /bin/bash -p -c '\n", 1)[1].split("' _ ", 1)[0]
        guest = guest.replace('PATH=/usr/sbin:/usr/bin:/sbin:/bin', f'PATH={self.bin}:/usr/bin:/bin')
        for code, expected in ((0, 'busy'), (10, 'absent'), (1, ''), (2, '')):
            pgrep = self.bin / 'python3'
            pgrep.write_text(f'#!/bin/sh\nexit {code}\n')
            pgrep.chmod(0o755)
            result = subprocess.run(['bash', '-c', guest, '_', '/opt/runner', str(os.getuid() or 1001)],
                                    capture_output=True, text=True)
            self.assertEqual(result.stdout, expected)
            self.assertEqual(result.returncode, 0 if code in (0, 10) else 2)

    def test_config_guard_cases(self):
        cases = [(self.config + "VMID=900002\n", "duplicate or empty"),
                 (self.config + "BOGUS=value\n", "unknown config key"),
                 (self.config + "malformed\n", "key=value")]
        for old, new, message in (
            ("VMID=900001", "VMID=bad", "invalid VMID"),
            ("SNAPSHOT=clean-synthetic", "SNAPSHOT=current", "invalid snapshot"),
            ("GUEST_SERVICE=runner-test.service", "GUEST_SERVICE=--bad", "invalid guest service"),
            ("RUNNER_DIR=/opt/runner", "RUNNER_DIR=/opt/../runner", "invalid runner install"),
            (f"RUNNER_UID={os.getuid() or 1001}", "RUNNER_UID=0", "invalid runner UID"),
            ("IDLE_SECONDS=1", "IDLE_SECONDS=0", "invalid idle interval"),
            ("IDLE_SECONDS=1", "IDLE_SECONDS=1\nDIRTY_BUSY_TICKS=0", "invalid dirty busy tick limit"),
            (f"LOCKFILE={self.state}/reset.lock", f"LOCKFILE={self.base}/reset.lock", "lock must be"),
            ("EXPECT_HOSTNAME=example.invalid", "EXPECT_HOSTNAME=bad!", "invalid expected hostname")):
            cases.append((self.config.replace(old, new), message))
        for content, message in cases:
            if not self.relevant(message):
                continue
            self.fresh()
            (self.base / "reset.conf").write_text(content)
            result, calls = self.run_case()
            self.assertNotEqual(result.returncode, 0)
            self.assertEqual(calls, [])
            self.assertIn(message, result.stderr)
        (self.base / "reset.conf").write_text(self.config)
        self.fresh()
        result, calls = self.run_case(mode="--unknown-mode")
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(calls, [])
        self.assertIn("usage:", result.stderr)
        (self.base / "reset.conf").unlink()
        (self.base / "reset.conf").mkdir()
        result, calls = self.run_case()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("regular file", result.stderr)

    def test_common_path_guards(self):
        # Call the actual helper, with stat emulating root ownership only.
        config = self.base / "reset.conf"
        tests = [(str(config), "1000 600", "root-owned"),
                 (str(config), "0 620", "group/other writable"),
                 (str(self.base / "../config"), "0 600", "unsafe path")]
        link = self.base / "linked-config"
        link.symlink_to(config)
        tests.append((str(link), "0 600", "symlink"))
        for path, metadata, message in tests:
            if not self.relevant(message):
                continue
            (self.bin / "stat").write_text(f"#!/bin/bash\nprintf '{metadata}\\n'\n")
            result = subprocess.run(['bash', '-c', 'source "$1"; trusted_path "$2"',
                                     'probe', str(self.base / 'common.sh'), path],
                                    capture_output=True, text=True, timeout=10)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn(message, result.stderr)

    def test_trusted_path_calls(self):
        # Instrument helper ENTRY in scratch, rather than bypassing its caller.
        # Refusal is observable before PVE even with otherwise valid fixture metadata.
        common = self.base / "common.sh"
        text = common.read_text()
        text = text.replace('local item=$1 metadata owner mode', '''
    if [[ $1 == "${REJECT_TRUST_PATH:-}" ]]; then
        count=0
        [[ ! -e $TRUST_COUNT_FILE ]] || read -r count < "$TRUST_COUNT_FILE"
        count=$((count + 1))
        printf '%s\\n' "$count" > "$TRUST_COUNT_FILE"
        [[ $count != "$REJECT_TRUST_OCCURRENCE" ]] || die "untrusted fixture path"
    fi
    local item=$1 metadata owner mode''')
        common.write_text(text)
        pending = self.state / "pending"
        for path, recovery, occurrences in ((self.base / "reset.conf", False, 1), (self.state, False, 2),
                                            (self.state / "reset.lock", False, 1), (self.base / 'host-admission.sh', False, 1), (pending, True, 2)):
            for occurrence in range(1, occurrences + 1):
                self.fresh()
                (self.base / "trust-count").unlink(missing_ok=True)
                (self.state / "reset.lock").touch()
                if recovery:
                    pending.write_text("vmid=900001\nsnapshot=clean-synthetic\nhostname=example.invalid\nstep=shutdown\n")
                with unittest.mock.patch.dict(os.environ, REJECT_TRUST_PATH=str(path),
                                              TRUST_COUNT_FILE=str(self.base / "trust-count"),
                                              REJECT_TRUST_OCCURRENCE=str(occurrence)):
                    result, calls = self.run_case(mode="--clear-pending" if recovery else "--live",
                                                 confirmation="--confirm-reconciled" if recovery else None)
                self.assertNotEqual(result.returncode, 0)
                self.assertEqual(calls, [])
                self.assertIn("untrusted fixture path", result.stderr)

    def test_validation_occurrences(self):
        # Drift at initial observation, before hold, and before shutdown must
        # be caught at each boundary, not hidden by an earlier failing probe.
        for changed_at, allowed in ((1, 0), (2, 0), (3, 1)):
            self.fresh()
            (self.base / 'validation-count').unlink(missing_ok=True)
            pct = FAKE_PCT.replace("if command == 'config':", f"""if command == 'config':
    if '--snapshot' not in args:
        path = base / 'validation-count'
        count = int(path.read_text()) + 1 if path.exists() else 1
        path.write_text(str(count))
        if count >= {changed_at}: sys.exit(2)""")
            (self.bin / 'pct').write_text(pct)
            result, calls = self.run_case()
            self.assertNotEqual(result.returncode, 0)
            self.assertEqual(len(self.mutations(calls)), allowed)
            self.assertIn('not a readable LXC container', result.stderr)

    def test_state_guard_cases(self):
        for scenario, message, allowed in (
            ('initial-stopped', 'already be running', []),
            ('shutdown-still-running', 'not stopped', ['exec', 'shutdown']),
            ('shutdown-error', 'shutdown failed', ['exec', 'shutdown']),
            ('rollback-running', 'post-rollback', ['exec', 'shutdown', 'rollback']),
            ('start-stopped', 'start not confirmed', ['exec', 'shutdown', 'rollback', 'start'])):
            if not self.relevant(message):
                continue
            self.fresh()
            result, calls = self.run_case(scenario)
            self.assertNotEqual(result.returncode, 0)
            self.assertIn(message, result.stderr)
            self.assertEqual([a[0] for a in self.mutations(calls)], allowed)



class InstallBehavior(unittest.TestCase):
    sources = {}
    def setUp(self):
        ResetBehavior.setUp(self)
        for name in ("egress.nft", "render-egress.py", "verify-egress.sh", "verify-egress.py",
                     "homelab-runner-egress.service"):
            (self.base / name).write_text((DEPLOY / name).read_text())
        identity_fixture(self.base)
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
if name == 'id': print(os.getuid() or 1001); sys.exit(0)
if name == 'systemctl' and args[:3] == ['show', '-p', 'User']: print('runner-fixture'); sys.exit(0)
if name == 'systemctl' and args[0] == 'show': print(os.environ.get('RUNNER_SERVICE_STATE', 'inactive'))
if name == 'install':
    clean = []
    while args:
        arg = args.pop(0)
        if arg in ('-o', '-g'): args.pop(0)
        else: clean.append(arg)
    os.execv('/usr/bin/install', ['install'] + clean)
'''
        for name in ("install", "nft", "systemctl", "chown", "id"):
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
        self.assertEqual(len(calls), 3)
        self.assertEqual(calls[:2], ["systemctl show -p User --value -- runner-test.service", "id -u -- runner-fixture"])
        self.assertTrue(calls[2].startswith("nft -c -f "))
        self.assertFalse((self.base / "etc/homelab-runner/egress-applied.nft").exists())

    def test_dry_run_checks_without_installing(self):
        result, calls = self.run_install("--dry-run")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(len(calls), 3)
        self.assertEqual(calls[:2], ["systemctl show -p User --value -- runner-test.service", "id -u -- runner-fixture"])
        self.assertTrue(calls[2].startswith("nft -c -f "))

    def test_active_runner_prevents_install(self):
        result, calls = self.run_install("--apply", RUNNER_SERVICE_STATE="active")
        self.assertNotEqual(result.returncode, 0)
        self.assertFalse(any(c.startswith("install ") for c in calls))

    def test_apply_requires_filter_before_runner_and_reads_back(self):
        result, calls = self.run_install("--apply")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertTrue(calls[2].startswith("nft -c -f "))
        installed = self.base / "etc/homelab-runner/egress-applied.nft"
        self.assertTrue(installed.is_file())
        self.assertEqual(installed.stat().st_mode & 0o777, 0o644)
        dropin = self.base / "etc/systemd/system/runner-test.service.d/20-egress.conf"
        self.assertIn("BindsTo=homelab-runner-egress.service homelab-runner-witness.service", dropin.read_text())
        self.assertIn("After=homelab-runner-egress.service homelab-runner-witness.service", dropin.read_text())
        self.assertIn("systemctl is-active --quiet homelab-runner-egress.service", calls)
        self.assertEqual(calls[-1], "nft list table inet homelab_runner_egress")


class PacketPolicy:
    """Small, fail-closed interpreter for this ruleset subset, not an nft emulator.

    Consumes rendered rules in order. Unsupported syntax is an error, not a
    silent no-match. Packet expectations below are independent of the renderer.
    """
    def __init__(self, rendered):
        definitions = {}
        self.rules = []
        in_chain = False
        for raw in rendered.splitlines():
            line = raw.split("#", 1)[0].strip()
            if line.startswith("define "):
                name, value = line[7:].split(" = ", 1)
                definitions[name] = value
            elif line == "chain output {":
                in_chain = True
            elif in_chain and line == "}":
                in_chain = False
            elif in_chain and line and not line.startswith("type filter"):
                line = re.sub(r"\$(\w+)", lambda m: definitions[m[1]], line)
                match = re.fullmatch(r"(?:(.*?) )?counter (accept|drop)", line)
                if not match:
                    raise AssertionError("unsupported rule: " + line)
                self.rules.append((match[1] or "", match[2]))
        if not self.rules:
            raise AssertionError("missing output rules")

    @staticmethod
    def values(text):
        return [v.strip() for v in text.strip("{} ").split(",")]

    def matches(self, predicate, packet):
        if not predicate:
            return True
        if predicate == 'oifname "lo"':
            return packet.get("oif") == "lo"
        if predicate == "ct state established,related":
            return packet.get("state") in ("established", "related")
        address = ipaddress.ip_address(packet["dst"])
        match = re.match(r"^(ip6|ip) daddr (!= )?(\{[^}]+\}|[^ ]+)(?: (.*))?$", predicate)
        if match:
            family, negated, networks, rest = match.groups()
            member = any(address in ipaddress.ip_network(n) for n in self.values(networks))
            # Parse the remaining predicate even when the address does not match.
            remainder = self.matches(rest, packet) if rest else True
            return address.version == (6 if family == "ip6" else 4) and member != bool(negated) and remainder
        if predicate == "meta l4proto != ipv6-icmp":
            return packet["proto"] != "icmpv6"
        if predicate == "meta l4proto { tcp, udp } th dport 53":
            return packet["proto"] in ("tcp", "udp") and packet.get("port") == 53
        if predicate == "ip6 hoplimit 255 icmpv6 type { nd-router-solicit, nd-neighbor-solicit, nd-neighbor-advert }":
            return packet["proto"] == "icmpv6" and packet.get("hoplimit") == 255 and packet.get("icmp_type") in (
                "nd-router-solicit", "nd-neighbor-solicit", "nd-neighbor-advert")
        match = re.fullmatch(r"tcp dport (\{[^}]+\}|[0-9]+)", predicate)
        if match:
            return packet["proto"] == "tcp" and packet.get("port") in map(int, self.values(match[1]))
        raise AssertionError("unsupported predicate: " + predicate)

    def evaluate(self, dst, proto="tcp", port=443, **extra):
        packet = dict(dst=dst, proto=proto, port=port, **extra)
        for predicate, verdict in self.rules:
            if self.matches(predicate, packet):
                return verdict
        return "accept"  # Actual base-chain policy, so lost terminal drop is observable.

    def check_accept_order(self):
        dns = {f"{family} daddr {{ {addr} }} meta l4proto {{ tcp, udp }} th dport 53"
               for family, addr in (("ip", "192.0.2.53"), ("ip6", "2001:db8::53"))}
        ordinary = {'oifname "lo"', "ct state established,related", "tcp dport { 80, 443 }"} | dns
        # ND may accept only AFTER every destination deny rule. Non-ND ICMPv6
        # falls to the terminal deny; an extra early accept is never permitted.
        nd = "ip6 daddr { fe80::/10, ff02::/16 } ip6 hoplimit 255 icmpv6 type { nd-router-solicit, nd-neighbor-solicit, nd-neighbor-advert }"
        for index, (predicate, verdict) in enumerate(self.rules):
            if verdict != "accept" or predicate in ordinary:
                continue
            if predicate != nd or any(v == "drop" for _, v in self.rules[index + 1:-1]):
                raise AssertionError("unexpected accept before destination drops")
        public = self.rules.index(("tcp dport { 80, 443 }", "accept"))
        if any(verdict == "drop" for _, verdict in self.rules[public + 1:-1]):
            raise AssertionError("public accept precedes destination drops")


def assert_packet_policy(test, template):
    rendered = load_renderer().render(template, "define RESOLVERS = { 192.0.2.53, 2001:db8::53 }\n")
    policy = PacketPolicy(rendered)
    policy.check_accept_order()
    # Construct standard-range addresses without embedding deployment literals.
    denied4 = [0x00000001, 0x0A000001, 0x64400001, 0x7F000001, 0xA9FEA9FE,
               0xAC100001, 0xC0000001, 0xC0000201, 0xC0586301, 0xC0A80001,
               0xC6120001, 0xC6336401, 0xCB007101, 0xE0000001, 0xFFFFFFFF]
    denied6 = [str(ipaddress.IPv6Address((252 << 120) + 1)), "fe80::1", "ff02::1", "::1",
               "::ffff:192.0.2.1", "64:ff9b::c000:201", "2002:c000:201::1",
               "2001::1", "2001:db8::1", "3fff::1"]
    for dst in [str(ipaddress.ip_address(n)) for n in denied4] + denied6:
        for port in (80, 443):
            test.assertEqual(policy.evaluate(dst, port=port), "drop", (dst, port))
        test.assertEqual(policy.evaluate(dst, oif="lo"), "accept")
        for state in ("established", "related"):
            test.assertEqual(policy.evaluate(dst, state=state), "accept")
    # Synthetic public-policy samples; no packets or DNS requests are sent.
    public = [str(ipaddress.ip_address(0x08080808)), "2600::1234"]
    for dst in public:
        for port in (80, 443):
            test.assertEqual(policy.evaluate(dst, port=port), "accept")
        for proto, port in (("tcp", 22), ("tcp", 53), ("udp", 53), ("tcp", 123), ("udp", 123), ("udp", 443)):
            test.assertEqual(policy.evaluate(dst, proto, port), "drop")
    for dst in ("192.0.2.53", "2001:db8::53"):
        for proto in ("tcp", "udp"):
            test.assertEqual(policy.evaluate(dst, proto, 53), "accept")
        test.assertEqual(policy.evaluate(dst), "drop")
    for dst in ("fe80::1", "ff02::1"):
        test.assertEqual(policy.evaluate(dst, "icmpv6", icmp_type="nd-neighbor-solicit", hoplimit=255), "accept")
        test.assertEqual(policy.evaluate(dst, "icmpv6", icmp_type="nd-neighbor-solicit", hoplimit=64), "drop")


class PolicyBehavior(unittest.TestCase):
    def test_packets_and_rule_order(self):
        assert_packet_policy(self, (DEPLOY / "egress.nft").read_text())

    def test_early_accept_mutant_is_rejected_by_packet_oracle(self):
        template = (DEPLOY / "egress.nft").read_text()
        mutant = template.replace("        ct state", "        counter accept\n        ct state", 1)
        with self.assertRaises(AssertionError):
            assert_packet_policy(self, mutant)
        rendered = load_renderer().render(mutant, "define RESOLVERS = { 192.0.2.53 }\n")
        self.assertEqual(PacketPolicy(rendered).evaluate("169.254.169.254"), "accept")


class WitnessBehavior(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.base = Path(self.temp.name)
        self.state = self.base / "witness"
        self.state.mkdir(mode=0o700)
        self.proc = self.base / "proc"
        self.proc.mkdir()
        self.bin = self.base / "bin"
        self.bin.mkdir()
        stub = self.bin / "systemctl"
        stub.write_text("#!/bin/sh\nprintf '%s\\n' \"${WITNESS_SERVICE_STATE:-active}\"\n")
        stub.chmod(0o755)
        # Execute the shipped Python body with scratch /proc/state, UID/GID and
        # systemctl only. No privileged ownership or live service is exercised.
        body = source_text("job-witness.sh").split("<<'PYTHON'\n", 1)[1].rsplit("\nPYTHON", 1)[0]
        helper, self.install = identity_fixture(self.base)
        body = body.replace("/usr/local/lib/homelab-runner/worker_identity.py", str(helper))
        body = body.replace("(0, 0)", "(os.getuid(), os.getgid())")
        body = body.replace("proc = Path('/proc')", f"proc = Path({str(self.proc)!r})")
        # Fail if a future implementation starts using wall-clock decisions.
        body = body.replace("state = Path(sys.argv[1])", "time.time = lambda: sys.exit('wall clock consulted')\nstate = Path(sys.argv[1])")
        self.clock = self.base / 'clock'
        self.set_progress_time(10_000_000_000)
        body = script_clock(body, 'try:\n    baseline_mode', self.clock,
                            advance_retry="args[:1] == ['--read-observation']")
        self.script = self.base / "witness.py"
        self.script.write_text(body)
        self.native_body = body
        self.put("jobs-seen", "0\n")
        self.put("clean-baseline", "clean-synthetic\n0\n")
        self.put("generation", "0\n")
        self.env = dict(os.environ, PATH=f"{self.bin}:/usr/bin:/bin")
        # Socket API fixture: execute the production notify function, recording
        # datagrams without requiring sandbox socket permission or live systemd.
        # The fake address is supplied through the real NOTIFY_SOCKET interface.
        self.env["NOTIFY_SOCKET"] = "@synthetic-witness"
        notification_fixture = '''
import socket
class NotifySocket:
    def __init__(self, family, kind):
        assert family == socket.AF_UNIX and kind == socket.SOCK_DGRAM
    def __enter__(self): return self
    def __exit__(self, *args): pass
    def connect(self, address):
        assert address == '\\0synthetic-witness'
    def sendall(self, payload):
        assert payload in (b'READY=1', b'WATCHDOG=1')
        with (state.parent / 'notifications').open('a') as log:
            log.write(payload.decode() + '\\n')
socket.socket = NotifySocket
'''
        self.script.write_text(self.script.read_text().replace(
            "try:\n    baseline_mode", notification_fixture + "\ntry:\n    baseline_mode"))

    def notifications(self):
        path = self.base / "notifications"
        return path.read_text().splitlines() if path.exists() else []

    def fixed_progress_clock(self):
        # Every witness fixture now starts controlled, including baseline/READY.
        self.set_progress_time(10_000_000_000)

    def set_progress_time(self, now):
        self.now = now
        set_time(self.clock, now)

    def await_condition(self, condition, message):
        deadline = time.monotonic() + 5
        while time.monotonic() < deadline:
            if condition():
                return
            time.sleep(.02)
        self.fail(message)

    def start_daemon(self):
        daemon = subprocess.Popen(["python3", "-I", "-S", str(self.script), str(self.state)],
                                  env=self.env, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
        def cleanup():
            if daemon.poll() is None:
                daemon.kill()
            daemon.communicate(timeout=5)
        self.addCleanup(cleanup)
        return daemon

    def start_ready(self):
        before = self.notifications().count("READY=1")
        daemon = self.start_daemon()
        self.await_condition(lambda: self.notifications().count("READY=1") > before,
                             "observer never reported READY")
        return daemon

    def assert_dirty(self):
        result = self.run_witness("--read-counter", "clean-synthetic")
        self.assertFalse(result.returncode == 0 and result.stdout == "0\n", result)
        return result

    def remove_worker(self, pid):
        # Hide the entire process before slow physical cleanup. Otherwise a
        # concurrent scan can legitimately refuse a half-deleted fake process.
        exited = self.base / f'exited-worker-{pid}'
        (self.proc / str(pid)).rename(exited)
        shutil.rmtree(exited)

    def test_worker_removal_is_atomic_to_concurrent_scans(self):
        self.worker(301)
        path = self.base / 'worker_identity.py'
        spec = importlib.util.spec_from_file_location('exit_fixture', path)
        helper = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(helper)
        original = shutil.rmtree
        def partial_delete(path):
            # Pause physical deletion after one metadata file disappears.
            # The real scanner must already see the process as wholly absent.
            (path / 'stat').unlink()
            try:
                try:
                    observed = helper.workers(proc=self.proc)
                except (OSError, ValueError) as error:
                    self.fail('fixture published a partial process exit: ' + str(error))
                self.assertEqual(observed, set())
            finally:
                original(path)
        with unittest.mock.patch.object(shutil, 'rmtree', partial_delete):
            self.remove_worker(301)

    def scan_fixture(self, fault='', sleeps=1):
        # Deterministic monotonic time: exercise the real daemon loop, writes
        # and notify ordering without adding sleeps to the contract suite.
        fixture = """
_fixture_ns = 10_000_000_000
_fixture_sleeps = 0
_fixture_attempts = 0
_real_workers = workers
time.monotonic_ns = lambda: _fixture_ns
def _fixture_sleep(seconds):
    global _fixture_ns, _fixture_sleeps, stopping
    _fixture_ns += int(seconds * 1_000_000_000)
    _fixture_sleeps += 1
    if _fixture_sleeps >= SLEEPS:
        stopping = True
time.sleep = _fixture_sleep
def workers():
    global _fixture_attempts, _fixture_ns
    _fixture_attempts += 1
    with (state.parent / 'attempts').open('a') as log:
        log.write(str(_fixture_attempts) + '\\n')
FAULT
    return _real_workers()
""".replace('SLEEPS', str(sleeps)).replace('FAULT', fault)
        self.script.write_text(self.script.read_text().replace(
            'try:\n    baseline_mode', fixture + '\ntry:\n    baseline_mode'))

    def attempts(self):
        return (self.base / 'attempts').read_text().splitlines()

    def assert_scan_refused(self, result):
        self.assertNotEqual(result.returncode, 0, result.stderr)
        self.assertIn('REFUSE: witness', result.stderr)
        self.assertTrue((self.state / 'observer-active').exists())
        self.assertFalse((self.state / 'scan-progress').exists())
        self.assertEqual(self.notifications(), [])
        self.assertEqual((self.state / 'jobs-seen').read_text(), '0\n')
        self.assert_dirty()

    def test_scan_transients_retry_before_ready_and_watchdog(self):
        self.worker(301)
        self.scan_fixture("""    if _fixture_attempts <= 2:
        assert not (state.parent / 'notifications').exists()
        assert not (state / 'scan-progress').exists()
        _fixture_ns += 200_000_000
        error = ValueError if _fixture_attempts == 1 else OSError
        raise error('synthetic transient')""")
        result = self.run_witness()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.attempts(), ['1', '2', '3'])
        self.assertIn('ValueError: synthetic transient', result.stderr)
        self.assertIn('OSError: synthetic transient', result.stderr)
        self.assertEqual(self.notifications(), ['READY=1', 'WATCHDOG=1'])
        self.assertEqual((self.state / 'jobs-seen').read_text(), '1\n')
        self.assertFalse((self.state / 'gap').exists())
        # The scan start stays conservative across retries.
        self.assertEqual((self.state / 'scan-progress').read_text(), '1\n10000000000\n')

    def test_scan_retry_bound_refuses_before_fourth_attempt(self):
        # A fourth attempt would succeed: unbounded retry must fail this test
        # by assertion, not by a timeout or a harness exception.
        self.scan_fixture("""    if _fixture_attempts <= 3:
        raise OSError('synthetic persistent failure')""")
        result = self.run_witness()
        self.assert_scan_refused(result)
        self.assertEqual(self.attempts(), ['1', '2', '3'])
        self.assertGreaterEqual(result.stderr.count('OSError: synthetic persistent failure'), 3)

    def test_scan_retry_stops_at_one_second_budget(self):
        self.scan_fixture("""    if _fixture_attempts == 1:
        _fixture_ns += 1_000_000_000
        raise ValueError('synthetic exhausted budget')""")
        result = self.run_witness()
        self.assert_scan_refused(result)
        self.assertEqual(self.attempts(), ['1'])

    def test_scan_system_exit_is_never_retried(self):
        self.scan_fixture("    fail('synthetic refusal')")
        result = self.run_witness()
        self.assert_scan_refused(result)
        self.assertEqual(self.attempts(), ['1'])

    def test_scan_late_recovery_records_gap_before_notify(self):
        self.scan_fixture("""    _fixture_ns += 600_000_000
    if _fixture_attempts == 1:
        raise OSError('synthetic slow transient')""")
        result = self.run_witness()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.attempts(), ['1', '2'])
        self.assertTrue((self.state / 'gap').is_file(), 'observation gap was not recorded')
        self.assertEqual((self.state / 'gap').read_text(), '1\n')
        self.assertGreater(int((self.state / 'jobs-seen').read_text()), 0)
        self.assertEqual(self.notifications(), ['READY=1', 'WATCHDOG=1'])
        self.assertEqual(self.assert_dirty().stdout, 'observation-gap\n')

    def test_loop_period_over_one_second_records_gap(self):
        self.scan_fixture(sleeps=2)
        self.script.write_text(self.script.read_text().replace(
            '_fixture_ns += int(seconds * 1_000_000_000)',
            '_fixture_ns += 1_100_000_000'))
        result = self.run_witness()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.attempts(), ['1', '2'])
        self.assertTrue((self.state / 'gap').is_file(), 'observation gap was not recorded')
        self.assertEqual((self.state / 'gap').read_text(), '1\n')
        self.assertEqual(self.assert_dirty().stdout, 'observation-gap\n')

    def test_scan_progress_write_error_is_diagnosed_without_watchdog(self):
        self.scan_fixture()
        self.script.write_text(self.script.read_text().replace(
            'def write(name, value):', """def write(name, value):
    if name == 'scan-progress':
        raise OSError('synthetic durable write failure')"""))
        result = self.run_witness()
        self.assert_scan_refused(result)
        self.assertIn('OSError: synthetic durable write failure', result.stderr)
        self.assertEqual(self.attempts(), ['1'])

    def test_outage_worker_and_recovery_before_timer_tick_stay_dirty(self):
        # Deliberately do not read while down: a minute timer misses this outage.
        daemon = self.start_ready()
        daemon.kill()
        daemon.communicate(timeout=5)
        self.worker(301)
        self.set_progress_time(self.now + 1_200_000_000)
        self.remove_worker(301)
        self.start_ready()
        self.assert_dirty()
        self.assertEqual((self.state / "jobs-seen").read_text(), "1\n")
        self.assertEqual((self.state / "gap").read_text(), "2\n")
        self.assertEqual((self.state / "observer-active").read_text(), "2\n")
        for path in self.state.iterdir():
            self.assertEqual((path.stat().st_uid, path.stat().st_gid), (os.getuid(), os.getgid()))
            self.assertEqual(path.stat().st_mode & 0o777, 0o600)

    def test_ready_waits_for_validated_state_lock_marker_and_initial_scan(self):
        self.fixed_progress_clock()
        # Delay the initial scan itself; READY cannot precede its completion.
        body = self.script.read_text().replace("def workers():", """def workers():
    (state.parent / 'scan-entered').touch()
    while not (state.parent / 'release-scan').exists():
        time.sleep(.02)""")
        self.script.write_text(body)
        self.worker(302)
        self.start_daemon()
        self.await_condition(lambda: (self.base / 'scan-entered').exists(),
                             'initial scan did not enter its barrier')
        self.assertEqual(self.notifications(), [])
        self.assert_dirty()
        (self.base / "release-scan").touch()
        self.await_condition(lambda: "READY=1" in self.notifications(), "READY missing after initial scan")
        self.assertEqual((self.state / "jobs-seen").read_text(), "1\n")
        self.assertTrue((self.state / "observer-active").exists())
        # A competing daemon must fail on the lock, without another READY.
        other = self.run_witness()
        self.assertNotEqual(other.returncode, 0)
        self.assertEqual(self.notifications().count("READY=1"), 1)

    def test_stalled_active_observer_sends_no_watchdog_and_recovers_dirty(self):
        daemon = self.start_ready()
        result = self.run_witness("--read-counter", "clean-synthetic")
        self.assertEqual((result.returncode, result.stdout), (0, "0\n"), result.stderr)
        daemon.send_signal(signal.SIGSTOP)
        os.waitpid(daemon.pid, os.WUNTRACED)
        before = self.notifications()
        self.worker(303)
        self.set_progress_time(self.now + 1_200_000_000)
        self.remove_worker(303)
        self.assertEqual(self.notifications(), before)
        self.assert_dirty()  # systemctl fixture still reports active
        daemon.send_signal(signal.SIGCONT)
        self.await_condition(lambda: (self.state / "gap").exists(), "resumed stall lost uncertainty")
        self.assert_dirty()
        # Emulate the manager's watchdog kill/restart as well; no live systemd.
        daemon.kill()
        daemon.communicate(timeout=5)
        self.start_ready()
        self.assert_dirty()

    def stalled_read_barrier(self):
        daemon = self.start_ready()
        clean = self.run_witness('--read-counter', 'clean-synthetic')
        self.assertEqual((clean.returncode, clean.stdout), (0, '0\n'), clean.stderr)
        daemon.send_signal(signal.SIGSTOP)
        os.waitpid(daemon.pid, os.WUNTRACED)
        self.set_progress_time(self.now + 1_200_000_000)
        self.assertIn('scan stalled', self.assert_dirty().stderr)
        self.assertFalse((self.state / 'gap').exists())
        self.assertEqual((self.state / 'jobs-seen').read_text(), '0\n')
        # Advance time while stopped; only the production daemon writes recovery.
        # Pause AFTER gap_present has captured its first absent observation.
        barrier = '''
if args[:1] == ['--read-counter']:
    _original_gap_present = gap_present
    _paused = False
    def gap_present():
        global _paused
        value = _original_gap_present()
        if not _paused:
            _paused = True
            (state.parent / 'reader-paused').touch()
            deadline = _host_time.monotonic() + 30
            while not (state.parent / 'release-reader').exists():
                if _host_time.monotonic() >= deadline:
                    raise RuntimeError('reader barrier timed out')
                _host_time.sleep(.01)
        return value
'''
        self.script.write_text(self.script.read_text().replace(
            'try:\n    baseline_mode', barrier + '\ntry:\n    baseline_mode'))
        return daemon

    def release_after_stall_recovery(self, daemon):
        self.await_condition(lambda: (self.base / 'reader-paused').exists(),
                             'reader did not reach scheduling barrier')
        old_progress = (self.state / 'scan-progress').read_text()
        daemon.send_signal(signal.SIGCONT)
        self.await_condition(lambda: (self.state / 'gap').exists() and
                             int((self.state / 'jobs-seen').read_text()) > 0 and
                             (self.state / 'scan-progress').read_text() != old_progress,
                             'daemon did not commit gap, counter and fresh progress')
        self.assertIsNone(daemon.poll())
        (self.base / 'release-reader').touch()

    def track_reader(self, command, env):
        reader = subprocess.Popen(command, env=env, stdout=subprocess.PIPE,
                                  stderr=subprocess.PIPE, text=True)
        def cleanup():
            if reader.poll() is None:
                reader.kill()
            reader.communicate(timeout=5)
        self.addCleanup(cleanup)
        return reader

    def test_read_counter_stall_recovery_is_coherent(self):
        daemon = self.stalled_read_barrier()
        reader = self.track_reader(['python3', '-I', '-S', str(self.script),
                                   str(self.state), '--read-counter', 'clean-synthetic'], self.env)
        self.release_after_stall_recovery(daemon)
        output, error = reader.communicate(timeout=5)
        self.assertNotEqual(reader.returncode, 0, (output, error))
        self.assertEqual(output, '')
        self.assertIn('REFUSE: witness observation changed', error)
        gap = self.run_witness('--read-counter', 'clean-synthetic')
        self.assertEqual((gap.returncode, gap.stdout), (0, 'observation-gap\n'), gap.stderr)
        mismatch = self.run_witness('--read-counter', 'wrong-snapshot')
        self.assertEqual((mismatch.returncode, mismatch.stdout), (0, 'baseline-mismatch\n'))

    def test_restored_witness_race_keeps_pending(self):
        daemon = self.stalled_read_barrier()
        reset = ResetBehavior()
        reset.setUp()
        self.addCleanup(reset.doCleanups)
        pct = reset.bin / 'pct'
        pct.write_text(pct.read_text().replace(
            "    if sub[0].endswith('/job-witness.sh'):", f'''
    if sub[0].endswith('/job-witness.sh') and (base / 'restored').exists():
        import subprocess
        sys.exit(subprocess.run(['python3', '-I', '-S', {str(self.script)!r},
                                {str(self.state)!r}, *sub[1:]],
                               env=dict(os.environ, PATH={self.env['PATH']!r})).returncode)
    if sub[0].endswith('/job-witness.sh'):'''))
        reader = self.track_reader(['bash', str(reset.base / 'runner-reset.sh'), '--live'],
                                   dict(os.environ, RUNNER_CASE=str(reset.base)))
        self.release_after_stall_recovery(daemon)
        output, error = reader.communicate(timeout=5)
        self.assertNotEqual(reader.returncode, 0, (output, error))
        self.assertIn('restored witness is not zero/available', error)
        self.assertNotIn('reset complete', output + error)
        self.assertTrue((reset.state / 'pending').read_text().endswith('step=start\n'))
        before = (reset.base / 'calls').read_text()
        retry, _ = reset.run_case()
        self.assertNotEqual(retry.returncode, 0)
        self.assertEqual((reset.base / 'calls').read_text(), before)

    def test_read_counter_revalidates_each_observation_field(self):
        original = self.script.read_text()
        for field, value in (('gap', '1\n'), ('jobs-seen', '1\n'),
                             ('generation', '2\n'), ('observer-active', '2\n'),
                             ('clean-baseline', 'other-snapshot\n0\n')):
            with self.subTest(field=field):
                (self.state / 'gap').unlink(missing_ok=True)
                self.put('jobs-seen', '0\n')
                self.put('generation', '1\n')
                self.put('observer-active', '1\n')
                self.put('clean-baseline', 'clean-synthetic\n0\n')
                self.put('scan-progress', f'1\n{self.now}\n')
                # Change exactly one field after progress has been captured.
                injection = f'''
_original_read = read
def read(name):
    value = _original_read(name)
    if name == 'scan-progress':
        write({field!r}, {value!r})
    return value
'''
                self.script.write_text(original.replace(
                    'try:\n    baseline_mode', injection + '\ntry:\n    baseline_mode'))
                result = self.run_witness('--read-counter', 'clean-synthetic')
                self.assertNotEqual(result.returncode, 0, result)
                self.assertEqual(result.stdout, '')
                self.assertIn('REFUSE: witness', result.stderr)

    def test_graceful_term_and_int_are_not_gaps_but_kill_is(self):
        self.fixed_progress_clock()
        for stop_signal in (signal.SIGTERM, signal.SIGINT):
            daemon = self.start_ready()
            daemon.send_signal(stop_signal)
            _, error = daemon.communicate(timeout=5)
            self.assertEqual(daemon.returncode, 0, error)
            self.assertFalse((self.state / "observer-active").exists())
            self.assertFalse((self.state / "gap").exists())
        daemon = self.start_ready()
        daemon.kill()
        daemon.communicate(timeout=5)
        self.assertTrue((self.state / "observer-active").exists())
        self.start_ready()
        self.assert_dirty()

    def test_gap_marker_generation_and_directory_validation(self):
        daemon = self.start_ready()
        daemon.send_signal(signal.SIGSTOP)
        os.waitpid(daemon.pid, os.WUNTRACED)
        for name, value in (("gap", "1\n"), ("gap", "garbage\n"),
                            ("observer-active", "garbage\n"), ("generation", "garbage\n")):
            with self.subTest(name=name, value=value):
                saved = (self.state / name).read_bytes() if (self.state / name).exists() else None
                self.put(name, value)
                self.assert_dirty()
                if saved is None:
                    (self.state / name).unlink()
                else:
                    self.put(name, saved.decode())
        for name in ('jobs-seen', 'clean-baseline', 'generation', 'observer-active', 'scan-progress'):
            path = self.state / name
            path.chmod(0o644)
            self.assertIn('ownership/type/mode invalid', self.assert_dirty().stderr)
            path.chmod(0o600)
        daemon.kill()
        daemon.communicate(timeout=5)
        (self.state / "observer-active").unlink()
        self.assert_dirty()
        for mode in (0o755, 0o770, 0o777):
            self.state.chmod(mode)
            self.assert_dirty()
        self.state.chmod(0o700)
        # UID/GID substitution is only for the fixture. A foreign expected owner
        # must fail; direct job-user access is excluded by exact 0700/0600 bits.
        self.script.write_text(self.script.read_text().replace(
            "(os.getuid(), os.getgid())", "(os.getuid() + 1, os.getgid())"))
        self.assert_dirty()

    def test_failed_initialization_and_garbage_baseline_never_ready(self):
        self.put('clean-baseline', 'garbage\n')
        self.assertNotEqual(self.run_witness().returncode, 0)
        self.assertIn('baseline invalid', self.assert_dirty().stderr)
        self.assertEqual(self.notifications(), [])
        self.assertFalse((self.state / 'observer-active').exists())

    def test_notify_datagrams_on_unix_socket_when_permitted(self):
        try:
            receiver = socket.socket(socket.AF_UNIX, socket.SOCK_DGRAM)
            self.addCleanup(receiver.close)
            address = str(self.base / 'notify')
            receiver.bind(address)
        except PermissionError:
            self.skipTest('sandbox denies AF_UNIX; socket API fixture covers the notification protocol')
        receiver.settimeout(5)
        self.env['NOTIFY_SOCKET'] = address
        self.script.write_text(self.native_body)  # No socket substitution here.
        self.worker(304)
        self.start_daemon()
        self.assertEqual(receiver.recv(256), b'READY=1')
        self.assertEqual((self.state / 'jobs-seen').read_text(), '1\n')
        self.assertEqual(receiver.recv(256), b'WATCHDOG=1')

    def test_baseline_clears_sticky_gap_and_marker_only_when_confirmed(self):
        self.put("jobs-seen", "5\n")
        self.put("gap", "1\n")
        self.put("observer-active", "1\n")
        args = ("--set-clean-baseline", "clean-synthetic", "runner-test.service")
        for confirmed, service in ((False, "inactive"), (True, "active")):
            result = self.run_witness(*args, *(["--confirm-runner-stopped"] if confirmed else []),
                                      WITNESS_SERVICE_STATE=service)
            self.assertNotEqual(result.returncode, 0)
            self.assertTrue((self.state / "gap").exists())
            self.assertTrue((self.state / "observer-active").exists())
        result = self.run_witness(*args, "--confirm-runner-stopped", WITNESS_SERVICE_STATE="inactive")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertFalse((self.state / "gap").exists())
        self.assertFalse((self.state / "observer-active").exists())
        self.start_ready()
        result = self.run_witness("--read-counter", "clean-synthetic")
        self.assertEqual((result.returncode, result.stdout), (0, "0\n"), result.stderr)

    def put(self, name, value):
        path = self.state / name
        if path.exists():
            path.chmod(0o600)
        path.write_text(value)
        path.chmod(0o600)

    def run_witness(self, *args, **env):
        return subprocess.run(["python3", "-I", "-S", str(self.script), str(self.state), *args],
                              env=dict(self.env, **env), capture_output=True, text=True, timeout=10)

    def wait_count(self, expected):
        import time
        deadline = time.monotonic() + 5
        while time.monotonic() < deadline:
            if (self.state / "jobs-seen").read_text() == f"{expected}\n":
                return
            time.sleep(.05)
        self.fail("counter did not reach expected value")

    def worker(self, pid, comm="Runner.Worker"):
        # Publish complete synthetic proc entries. A live scanner must not
        # mistake test-host descheduling between mkdir/stat/exe for a real
        # unreadable process or witness gap.
        path = self.base / f'worker-{pid}'
        path.mkdir()
        (path / "comm").write_text(comm + "\n")
        (path / 'exe').symlink_to(self.install / 'bin' / ('Runner.Worker' if comm == 'Runner.Worker' else 'Runner.Listener'))
        (path / 'stat').write_text(f'{pid} ({comm}) S 99 ' + '0 ' * 17 + '1\n')
        parent = self.proc / '99'
        if not parent.exists():
            staging = self.base / 'listener-99'
            staging.mkdir()
            (staging / 'exe').symlink_to(self.install / 'bin/Runner.Listener')
            (staging / 'stat').write_text('99 (Runner.Listener) S 1 ' + '0 ' * 17 + '1\n')
            staging.rename(parent)
        path.rename(self.proc / str(pid))

    def test_new_worker_pids_increment_once_and_logs_clock_do_not_matter(self):
        # This oracle counts distinct Workers and ignores log mtimes. Host
        # scheduling must not add a legitimate gap to that expected count.
        # Scan stalls/freshness are covered by the separate gap regressions.
        self.fixed_progress_clock()
        self.worker(101)
        self.worker(102, "Runner.WorkerX")
        daemon = subprocess.Popen(["python3", "-I", "-S", str(self.script), str(self.state)], env=self.env,
                                  stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
        try:
            self.wait_count(1)
            self.worker(103)
            self.wait_count(2)
            observed = len(self.notifications())
            self.await_condition(lambda: len(self.notifications()) >= observed + 3,
                                 'witness did not finish three more scans')
            self.assertEqual((self.state / "jobs-seen").read_text(), "2\n")
            log = self.base / "Worker_synthetic.log"
            log.write_text("synthetic completed job")
            os.utime(log, (1, 1))
            for deleted in (False, True):
                if deleted:
                    log.unlink()
                result = self.run_witness("--read-counter", "clean-synthetic")
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(result.stdout, "2\n")
            self.assertEqual(self.state.stat().st_mode & 0o777, 0o700)
            self.assertEqual((self.state / "jobs-seen").stat().st_mode & 0o777, 0o600)
        finally:
            daemon.terminate()
            daemon.communicate(timeout=5)

    def test_missing_garbage_unreadable_counter_inactive_service_and_mismatch(self):
        for value in ("", "garbage\n", "-1\n", "00\n", "0\n1\n"):
            self.put("jobs-seen", value)
            self.assertNotEqual(self.run_witness("--read-counter", "clean-synthetic").returncode, 0)
        (self.state / "jobs-seen").unlink()
        self.assertNotEqual(self.run_witness("--read-counter", "clean-synthetic").returncode, 0)
        self.put("jobs-seen", "0\n")
        (self.state / "jobs-seen").chmod(0)
        self.assertNotEqual(self.run_witness("--read-counter", "clean-synthetic").returncode, 0)
        self.put("jobs-seen", "0\n")
        result = self.run_witness("--read-counter", "clean-synthetic", WITNESS_SERVICE_STATE="inactive")
        self.assertNotEqual(result.returncode, 0)
        result = self.run_witness("--read-counter", "wrong-snapshot")
        self.assertEqual(result.stdout, "baseline-mismatch\n")
        # Actual read failure, independently of metadata validation.
        self.script.write_text(self.script.read_text().replace("with path.open() as stream:", "raise PermissionError()\n    with path.open() as stream:"))
        self.assertNotEqual(self.run_witness("--read-counter", "clean-synthetic").returncode, 0)

    def test_baseline_requires_stopped_services_no_worker_and_confirmation(self):
        args = ("--set-clean-baseline", "clean-synthetic", "runner-test.service")
        self.assertNotEqual(self.run_witness(*args).returncode, 0)
        self.assertNotEqual(self.run_witness(*args, "--confirm-runner-stopped").returncode, 0)
        self.worker(201)
        self.assertNotEqual(self.run_witness(*args, "--confirm-runner-stopped", WITNESS_SERVICE_STATE="inactive").returncode, 0)
        self.remove_worker(201)
        self.put("jobs-seen", "25\n")
        result = self.run_witness(*args, "--confirm-runner-stopped", WITNESS_SERVICE_STATE="inactive")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual((self.state / "jobs-seen").read_text(), "0\n")
        self.assertEqual((self.state / "clean-baseline").read_text(), "clean-synthetic\n0\n")

    def test_counter_write_fsyncs_before_rename_and_syncs_directory(self):
        # Trace actual filesystem operations in the baseline command; still no root.
        body = self.script.read_text()
        tracing = '''
real_fsync, real_replace = os.fsync, os.replace
trace = state.parent / 'durability-trace'
def trace_fsync(fd):
    with trace.open('a') as log:
        log.write(('directory' if stat.S_ISDIR(os.fstat(fd).st_mode) else 'file') + '\\n')
    real_fsync(fd)
def trace_replace(src, dst):
    with trace.open('a') as log:
        log.write('rename\\n')
    real_replace(src, dst)
os.fsync, os.replace = trace_fsync, trace_replace
'''
        body = body.replace("try:\n    baseline_mode", tracing + "\ntry:\n    baseline_mode")
        self.script.write_text(body)
        result = self.run_witness("--set-clean-baseline", "clean-synthetic", "runner-test.service",
                                  "--confirm-runner-stopped", WITNESS_SERVICE_STATE="inactive")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual((self.base / 'durability-trace').read_text().splitlines(),
                         ['directory'] + ['file', 'rename', 'directory'] * 3)

    def test_gap_survives_interrupted_startup_before_counter_and_marker(self):
        daemon = self.start_ready()
        daemon.kill()
        daemon.communicate(timeout=5)
        original = self.script.read_text()
        # Crash after the durable gap write but before counter increment. On
        # retry both sticky uncertainty and the old marker must still exist.
        self.script.write_text(original.replace("count = next_number(count)",
                                                "sys.exit('synthetic startup interruption')", 1))
        result = self.run_witness()
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual((self.state / 'gap').read_text(), '2\n')
        self.assertEqual((self.state / 'jobs-seen').read_text(), '0\n')
        self.assertEqual((self.state / 'observer-active').read_text(), '1\n')
        self.assert_dirty()
        self.script.write_text(original)
        self.start_ready()
        self.assert_dirty()

    def test_service_runs_root_and_runner_requires_it(self):
        unit = (DEPLOY / "homelab-runner-witness.service").read_text()
        for directive in ("User=root", "Group=root", "Type=notify", "NotifyAccess=main", "WatchdogSec=10", "Restart=always"):
            self.assertIn(directive, unit)
        install = (DEPLOY / "install-egress.sh").read_text()
        for directive in ("BindsTo=homelab-runner-egress.service homelab-runner-witness.service",
                          "After=homelab-runner-egress.service homelab-runner-witness.service"):
            self.assertIn(directive, install)
        reset = (DEPLOY / "runner-reset.sh").read_text()
        self.assertNotIn("_diag", reset)
        self.assertNotIn("-newer", reset)


def mutation_worker_init(stubs, sources):
    global FIXTURE_STUBS
    FIXTURE_STUBS = Path(stubs)
    SOURCE_CACHE.update(sources)


def run_reset_control(method):
    outcome = unittest.TestResult()
    ResetBehavior(method).run(outcome)
    if outcome.testsRun != 1:
        raise RuntimeError('reset control did not execute exactly one test')
    return ([detail for _, detail in outcome.failures],
            [detail for _, detail in outcome.errors],
            [reason for _, reason in outcome.skipped])


class ResetControlSuite(unittest.TestSuite):
    """Parallel private fixtures; replay every result under its original name."""
    def run(self, result, debug=False):
        if debug:
            return super().run(result, debug=True)
        cases = list(self)
        fixture = ResetBehavior()
        fixture.setUp()
        try:
            sources = {name: source_text(name) for name in ('runner-reset.sh', 'host-admission.sh', 'common.sh')}
            with multiprocessing.get_context('spawn').Pool(
                    processes=contract_pool_size(), initializer=mutation_worker_init,
                    initargs=(str(fixture.bin), sources)) as pool:
                outcomes = pool.map_async(run_reset_control,
                    [case._testMethodName for case in cases], chunksize=1).get(timeout=POOL_TIMEOUT)
        finally:
            fixture.doCleanups()
        if len(outcomes) != len(cases):
            raise RuntimeError('reset control pool lost results')
        for case, (failures, errors, skips) in zip(cases, outcomes):
            if result.shouldStop:
                break
            result.startTest(case)
            for detail in failures:
                result.addFailure(case, (AssertionError, AssertionError(detail), None))
            for detail in errors:
                result.addError(case, (RuntimeError, RuntimeError(detail), None))
            for reason in skips:
                result.addSkip(case, reason)
            if not (failures or errors or skips):
                result.addSuccess(case)
            result.stopTest(case)
        return result


def load_tests(loader, tests, pattern):
    # Only ResetBehavior controls are parallelized. Mutants keep their own pool;
    # daemon/watchdog tests remain serial. unittest -k filtering is preserved.
    groups = []
    for group in tests:
        cases = list(group)
        groups.append(ResetControlSuite(cases) if cases and
                      all(isinstance(case, ResetBehavior) for case in cases) else group)
    return unittest.TestSuite(groups)


def run_guard_mutant(target):
    name, index, replacement, behavior = target
    lines = source_text(name).splitlines()
    statement = lines[index].strip()
    lines[index] = replacement
    mutant = '\n'.join(lines) + '\n'
    syntax = subprocess.run(['bash', '-n'], input=mutant, capture_output=True, text=True)
    case = ResetBehavior(behavior)
    # The extracted status capture no longer contains the refusal text used
    # by grouped fixtures to select their relevant scenario.
    case.guard_statement = ('Worker probe unknown' if statement == 'worker_probe 30 || probe_transport=$?'
                            else statement)
    case.sources = {name: mutant}
    outcome = unittest.TestResult()
    outcome.failfast = True  # One assertion kills a mutant; controls keep every case.
    case.run(outcome)
    return syntax.returncode, len(outcome.failures), [detail for _, detail in outcome.errors]


class GuardMutations(unittest.TestCase):
    def test_target_guards_against_behavioral_fixtures(self):
        # Each mutant executes the real shell in a NEW scratch fixture. A
        # nonzero shell exit alone is not a kill: the behavioral test must fail.
        # Keep source-contract deletion tests separate from this execution gate.
        source = source_text("runner-reset.sh")
        common = source_text("common.sh")
        targets = []
        # Executable mapping, documented in runner-reset-egress.md. Each guard
        # runs only its relevant behavior method, never full-suite discovery.
        for index, line in enumerate(source.splitlines()):
            stripped = line.strip()
            test = None
            if stripped == '[[ $rc == 10 ]] || exit 2':
                test = 'test_guest_worker_probe_protocol'
            elif 'protected VMID' in stripped:
                test = 'test_protected_vmids_refuse_before_external_calls'
            elif 'added mount points forbidden' in stripped:
                test = 'test_added_mounts_refused_in_current_and_snapshot'
            elif stripped.startswith('[[ ') and '|| die ' in stripped:
                test = 'test_config_guard_cases'
            elif stripped.startswith('service_name "$GUEST_SERVICE"'):
                test = 'test_config_guard_cases'
            elif stripped.startswith('case "$key"') and 'die ' in stripped:
                test = 'test_config_guard_cases'
            elif stripped.startswith('[[ ') and '|| refuse "$label' in stripped:
                test = 'test_current_and_snapshot_preconditions'
            elif stripped.startswith('validate_config '):
                test = 'test_current_and_snapshot_preconditions'
            elif stripped.startswith('config=$(timeout') or stripped.startswith('snapshot_config=$(timeout'):
                test = 'test_precondition_and_observation_errors_never_mutate'
            elif stripped == 'flock -n 9 || die \'another reset is running\'':
                test = 'test_lock_contention'
            elif stripped == '[[ $mode == --clear-pending || $mode == --reconcile-admission ]] || exit 1':
                test = 'test_unknown_rollback_cannot_be_retried_by_next_timer'
            elif stripped.startswith('[[ $dirty ==') or stripped.startswith('if ! worker_absent;'):
                test = 'test_clean_and_busy_never_mutate'
            elif stripped.startswith('[[ $mode == --live ]]'):
                test = 'test_dry_run_and_status_never_mutate'
            elif stripped == 'validate_target':
                test = ('test_stuck_identity_checks_before_stop' if line.startswith('            ')
                        else 'test_clear_pending_requires_confirmation_and_revalidates_identity' if line.startswith('    ')
                        else 'test_validation_occurrences')
            elif stripped.startswith('[[ $(guest_state) == running ]]'):
                test = 'test_state_guard_cases'
            elif stripped.startswith('[[ $(guest_state) == stopped ]]') or stripped.startswith('timeout 75 pct shutdown'):
                test = 'test_state_guard_cases'
            elif stripped.startswith('state=$(timeout') or stripped.startswith('case "$state"') or stripped.startswith('case "$worker_reply" in busy)'):
                test = 'test_precondition_and_observation_errors_never_mutate'
            elif stripped.startswith('timeout 90 pct exec') or stripped.startswith('service_state=$(timeout') or stripped.startswith('timeout 180 pct rollback') or stripped.startswith('timeout 90 pct start'):
                test = 'test_failed_command_messages'
            elif stripped.startswith('[[ $dirty != mismatch ]]'):
                test = 'test_precondition_and_observation_errors_never_mutate'
            elif stripped.startswith('[[ $service_state == inactive '):
                test = 'test_inactive_service_is_required_after_stop'
            elif stripped.startswith('worker_absent ||'):
                test = 'test_late_worker_keeps_latch_and_never_shutdown'
            elif stripped.startswith('[[ $ready =='):
                test = 'test_boot_readiness_timeout_retains_latch'
            elif stripped.startswith('[[ $(dirty_state) == clean ]]'):
                test = 'test_restored_counter_must_be_zero'
            elif stripped == 'trusted_path "$file"':
                test = 'test_dirty_busy_record_trust'
            elif stripped.startswith('trusted_path ') or '|| trusted_path ' in stripped:
                test = 'test_trusted_path_calls'
            elif 'no regular pending record to clear' in stripped or 'pending identity does not match' in stripped:
                test = 'test_clear_pending_requires_confirmation_and_revalidates_identity'
            if test:
                # Deletion as a no-op keeps function/branch bodies valid shell.
                targets.append(('runner-reset.sh', index, 'if false; then' if stripped.startswith('if ! worker_absent;') else '' if stripped.startswith('baseline-mismatch)') else ': # removed guard', test))
            elif ('|| die ' in stripped or '|| refuse ' in stripped or stripped.startswith('trusted_path ')) and not stripped.startswith('#'):
                # Multiline Worker transport guard is mapped explicitly below.
                self.assertEqual(stripped, "fi' _ \"$RUNNER_DIR\" \"$RUNNER_UID\" 2>/dev/null) || { probe_transport=$?; admission_close; log \"diagnostic read=worker-probe transport=$probe_transport\" || true; refuse 'Worker probe unknown'; }",
                                 'unmapped guard: ' + stripped)
        for index, line in enumerate(common.splitlines()):
            if any(message in line for message in ('unsafe path', 'symlink in trusted path',
                                                  'path must be root-owned', 'path must not be group/other writable')):
                targets.append(('common.sh', index, ': # removed guard', 'test_common_path_guards'))
        special = [
            ('if [[ -e $PENDING || -L $PENDING ]]; then', 'if false; then',
             'test_unknown_rollback_cannot_be_retried_by_next_timer'),
            ('worker_probe 30 || probe_transport=$?', 'worker_probe 30 || true',
             'test_precondition_and_observation_errors_never_mutate'),
        ]
        for needle, replacement, test in special:
            matches = [i for i, line in enumerate(source.splitlines()) if line.strip() == needle]
            self.assertEqual(len(matches), 1)
            targets.append(('runner-reset.sh', matches[0], replacement, test))
        print(f"Executing {len(targets)} scratch guard mutants against behavioral tests", flush=True)
        self.assertGreaterEqual(len(targets), 66)  # Stop/release guards moved to AdmissionMutations; retained guards stay mapped.
        self.assertEqual(len({(name, index) for name, index, _, _ in targets}), len(targets))
        for _, _, _, behavior in targets:
            self.assertTrue(callable(getattr(ResetBehavior, behavior, None)), 'unmapped behavior: ' + behavior)
        # Build command fixtures once; private copies keep failures independent.
        fixture = ResetBehavior()
        fixture.setUp()
        try:
            with multiprocessing.get_context('spawn').Pool(
                    processes=contract_pool_size(), initializer=mutation_worker_init,
                    initargs=(str(fixture.bin), {'runner-reset.sh': source, 'common.sh': common})) as pool:
                outcomes = pool.map_async(run_guard_mutant, targets, chunksize=1).get(timeout=POOL_TIMEOUT)
        finally:
            fixture.doCleanups()
        # map preserves source order, so reports are deterministic across workers.
        for (name, index, _, behavior), (syntax, failures, errors) in zip(targets, outcomes):
            with self.subTest(file=name, line=index + 1, behavior=behavior):
                self.assertEqual(syntax, 0, 'invalid mutant syntax is not a behavioral kill')
                self.assertEqual(errors, [], 'harness errors are not behavioral kills')
                self.assertGreater(failures, 0, f'surviving guard {name}:{index + 1}')
        killed = sum(syntax == 0 and failures > 0 and not errors for syntax, failures, errors in outcomes)
        print(f'Guard mutants: {killed} killed, {len(targets) - killed} unresolved', flush=True)




class ProbeReobservation(unittest.TestCase):
    """Compare the deployed probe contract to the bounded source fix."""
    def arm(self, source, outcomes, status="held", mode="--live", scenario=""):
        case = ResetBehavior()
        case.setUp()
        self.addCleanup(case.doCleanups)
        case.install_reset(source)
        # This stub returns raw transport statuses, never executes guest code.
        probe = "        sequence = " + repr(outcomes) + "\n"
        probe += "        answer = sequence[min(count - 1, len(sequence) - 1)]\n"
        probe += "        if isinstance(answer, int): sys.exit(answer)\n"
        probe += "        print(answer); sys.exit(0)\n"
        case.diagnostic_pct(probe)
        if status != 'held':
            script = case.bin / 'pct'
            script.write_text(script.read_text().replace(
                "print('released:' + release.read_text() if release.exists() else 'held:' + session)",
                "seen = base / 'status-reads'\n"
                "            n = int(seen.read_text()) + 1 if seen.exists() else 1\n"
                "            seen.write_text(str(n))\n"
                "            print('held:' + session if n == 1 else " + repr(status) + ")"))
        result, calls = case.run_case(scenario, mode=mode)
        return case, result, calls

    def test_transient_exit_two_after_stop_is_settled_by_readback_only(self):
        old = (ROOT / 'tests/ci/fixtures/runner-reset-before-cifix.sh').read_text()
        for answer in ('absent', 'busy'):
            with self.subTest(answer=answer):
                before, failed, calls = self.arm(old, [2, answer])
                self.assertNotEqual(failed.returncode, 0)
                case, result, calls = self.arm(source_text('runner-reset.sh'), [2, answer])
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(sum('--hold' in c for c in calls), 1)
                self.assertEqual(any(c[0] == 'shutdown' for c in calls), answer == 'absent')
                self.assertIn('Worker probe re-observation', result.stderr)

    def test_conclusive_and_nonretryable_outcomes_match_baseline(self):
        old = (ROOT / 'tests/ci/fixtures/runner-reset-before-cifix.sh').read_text()
        for answer in ('busy', 'absent', 'garbage', '', 1, 10, 124, 137, 255):
            for mode in ('--live', '--status', '--dry-run'):
                with self.subTest(answer=answer, mode=mode):
                    left = self.arm(old, [answer], mode=mode)
                    right = self.arm(source_text('runner-reset.sh'), [answer], mode=mode)
                    self.assertEqual(left[1].returncode, right[1].returncode)
                    def view(arm):
                        import json
                        result = diagnostic_view(arm[0].collect_arm(arm[1]))[1]
                        return json.dumps(result, sort_keys=True).replace(str(arm[0].base), '<fixture>')
                    self.assertEqual(view(left), view(right))
                    for name in ('pending', 'admission-veto', 'dirty-busy', 'stuck'):
                        a, b = left[0].state / name, right[0].state / name
                        self.assertEqual(a.read_bytes() if a.exists() else None,
                                         b.read_bytes() if b.exists() else None)

    def test_persistent_unknown_and_observers_never_reset(self):
        for mode in ('--live', '--status', '--dry-run'):
            case, result, calls = self.arm(source_text('runner-reset.sh'), [2], mode=mode)
            self.assertNotEqual(result.returncode, 0)
            self.assertEqual(int((case.base / 'probes').read_text()), 3 if mode == '--live' else 1)
            self.assertFalse(any(c[0] == 'shutdown' for c in calls))
            self.assertEqual(sum('--hold' in c for c in calls), int(mode == '--live'))

    def test_clean_tick_transient_requires_reset_before_admission(self):
        case, result, calls = self.arm(source_text('runner-reset.sh'), [2, 'absent'], scenario='clean')
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(sum(c[0] == 'rollback' for c in calls), 1)
        self.assertLess(next(i for i,c in enumerate(calls) if c[0] == 'rollback'),
                        next(i for i,c in enumerate(calls) if '--release' in c))

    def test_wrong_session_or_unstopped_unit_cannot_authorize_reprobe(self):
        for status in ('held:' + 'f' * 64, 'running:' + 'a' * 64, 'garbage', ''):
            case, result, calls = self.arm(source_text('runner-reset.sh'), [2, 'absent'], status=status, scenario='clean')
            self.assertNotEqual(result.returncode, 0)
            self.assertFalse(any(c[0] == 'shutdown' for c in calls))
            self.assertEqual(int((case.base / 'probes').read_text()), 1)
            self.assertIn('admission CLOSED', result.stderr)

    def test_retry_session_guard_has_native_counterexample(self):
        source = source_text('runner-reset.sh')
        guard = '                [[ $result == "held:$admission_session" || $result == "held-unreconciled:$admission_session" ]] || break'
        self.assertEqual(source.count(guard), 1)
        mutant = source.replace(guard, '                : # removed stopped-session guard')
        for body, removed in ((source, False), (mutant, True)):
            case, result, calls = self.arm(body, [2, 'absent'], status='held:' + 'f' * 64, scenario='clean')
            self.assertEqual(int((case.base / 'probes').read_text()) > 1, removed)
            if not removed:
                self.assertNotEqual(result.returncode, 0)
                self.assertFalse(any(c[0] == 'shutdown' for c in calls))

    def test_preexisting_veto_does_not_gain_automatic_recovery(self):
        case = ResetBehavior()
        case.setUp()
        self.addCleanup(case.doCleanups)
        case.diagnostic_pct('        sys.exit(2)\n')
        first, calls = case.run_case()
        self.assertNotEqual(first.returncode, 0)
        count = int((case.base / 'probes').read_text())
        second, calls = case.run_case()
        self.assertNotEqual(second.returncode, 0)
        self.assertEqual(int((case.base / 'probes').read_text()) - count, 1)
        self.assertEqual(sum('--hold' in c for c in calls), 1)


    def test_reprobe_allowance_is_shared_across_idle_samples(self):
        case, result, calls = self.arm(source_text('runner-reset.sh'), [2, 'absent', 2, 'absent', 2, 'absent'])
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(int((case.base / 'probes').read_text()), 5)
        self.assertFalse(any(c[0] == 'shutdown' for c in calls))


if __name__ == "__main__":
    unittest.main()
