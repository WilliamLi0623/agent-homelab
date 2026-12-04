"""Regressions for the 2026-12-04 runner-stack audit (F1, F2, F4, F7, F9).

Fake PVE/systemd fixtures only; never contacts PVE or a guest. Probe IDs
R1-R5 name the auditor's failing probes, reproduced here as regressions.
"""
import contextlib
import io
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

import test_runner_admission as admission
import test_runner_hardening as hardening

BASE_COMMIT = '8a14cd6'
HOST_FILES = ('runner-reset.sh', 'host-admission.sh', 'common.sh')
FULL_RESET = ['exec', 'shutdown', 'rollback', 'start', 'exec', 'exec']

# Each rollback boots a fresh held session (hex letters a, b, c, ...), so
# repeated full resets in one case see distinct sessions as on a real guest.
SESSION_HOOK = "        session = 'b' * 64 if (base / 'restored').exists() else 'a' * 64\n"
SESSION_ROTATING = ("        rollbacks = base / 'rollbacks'\n"
                    "        session = 'abcdef'[int(rollbacks.read_text()) if rollbacks.exists() else 0] * 64\n")
ROLLBACK_HOOK = "    (base / 'restored').touch()\n"
ROLLBACK_COUNTING = (ROLLBACK_HOOK + "    rollbacks = base / 'rollbacks'\n"
                     "    rollbacks.write_text(str(int(rollbacks.read_text()) + 1 if rollbacks.exists() else 1))\n")
# The guest status reply can be overridden by the test: '<exit>\n<stdout>'.
STATUS_HOOK = "        elif action == '--status':\n"
STATUS_OVERRIDE = (STATUS_HOOK +
                   "            override = base / 'status-override'\n"
                   "            if override.exists():\n"
                   "                code, _, text = override.read_text().partition('\\n')\n"
                   "                print(text); sys.exit(int(code))\n")
# Persistent Worker probe failure with a clean counter (auditor probe R1).
PROBE_HOOK = "        if stuck_case and scenario != 'clean': print('busy'); sys.exit(0)\n"
PROBE_FAILING = (PROBE_HOOK +
                 "        if scenario in ('p2c', 'p124c'): sys.exit(2 if scenario == 'p2c' else 124)\n"
                 "        if scenario == 'busy-dirty': print('busy'); sys.exit(0)\n")
COUNTER_HOOK = ("elif scenario == 'restored-dirty' or not (base / 'restored').exists() and "
                "scenario != 'clean': print('1')")
COUNTER_CLEAN = ("elif scenario in ('restored-dirty', 'busy-dirty') or not (base / 'restored').exists() and "
                 "scenario not in ('clean', 'p2c', 'p124c'): print('1')")
# A hold closes the fake guest: its status then reads held, not released.
HOLD_HOOK = "        elif action == '--hold':\n"
HOLD_CLOSES = HOLD_HOOK + "            (base / 'release-binding').unlink(missing_ok=True)\n"
RELEASE_HOOK = "            if scenario == 'release-error': sys.exit(2)\n"
RELEASE_BUSY = (RELEASE_HOOK +
                "            busy = base / 'release-busy'\n"
                "            if scenario == 'release-busy' and not busy.exists():\n"
                "                busy.touch(); print('lock-busy:no-submission'); sys.exit(75)\n"
                "            if scenario == 'release-75': sys.exit(75)\n")


def fake_pct():
    text = hardening.FAKE_PCT
    for old, new in ((SESSION_HOOK, SESSION_ROTATING), (ROLLBACK_HOOK, ROLLBACK_COUNTING),
                     (STATUS_HOOK, STATUS_OVERRIDE), (PROBE_HOOK, PROBE_FAILING),
                     (COUNTER_HOOK, COUNTER_CLEAN), (RELEASE_HOOK, RELEASE_BUSY),
                     (HOLD_HOOK, HOLD_CLOSES)):
        assert text.count(old) == 1, old
        text = text.replace(old, new)
    return text


class HostCase:
    """One private fake-PVE host fixture (the shared ResetBehavior harness)."""

    def __init__(self, test, sources=None):
        harness = hardening.ResetBehavior('test_live_success_order_and_target')
        if sources is not None:
            harness.sources = sources
        harness.setUp()
        test.addCleanup(harness.doCleanups)
        (harness.bin / 'pct').write_text(fake_pct())
        self.harness = harness
        self.base = harness.base
        self.state = harness.state

    def tick(self, scenario='', mode='--live'):
        (self.base / 'calls').unlink(missing_ok=True)
        result, calls = self.harness.run_case(scenario=scenario, mode=mode)
        return result, calls, [c[0] for c in hardening.ResetBehavior.mutations(calls)]

    def status_reads(self, calls):
        return sum(1 for c in calls if c[0] == 'exec' and '--status' in c)

    def set_status(self, code, text):
        (self.base / 'status-override').write_text(f'{code}\n{text}')

    def clear_status(self):
        (self.base / 'status-override').unlink(missing_ok=True)

    def released(self):
        """Complete one ordinary live reset; the guest is then released and running."""
        result, _, mutations = self.tick()
        assert result.returncode == 0 and mutations == FULL_RESET, (result.stderr, mutations)

    def record(self, name):
        path = self.state / name
        return path.read_text() if path.exists() else None


class CleanTickAdmission(unittest.TestCase):
    """F1: a clean counter never hides a closed, held or stopped guest."""

    def assert_not_silent(self, result, mutations):
        self.assertFalse(result.returncode == 0 and not mutations and 'ALERT' not in result.stderr,
                         'clean tick stayed silent: ' + result.stderr)

    def test_r1_host_closed_clean_guest_is_reset_not_stranded(self):
        for first in ('p2c', 'p124c'):
            with self.subTest(first=first):
                host = HostCase(self)
                host.released()
                result, _, mutations = host.tick(first)
                self.assertEqual(result.returncode, 1)
                self.assertEqual(mutations, ['exec'])
                self.assertIn('REFUSE: Worker probe unknown', result.stderr)
                self.assertTrue(host.record('admission-veto').endswith('stop=CLOSED\n'))
                # The next clean tick (probe working again) takes the full reset.
                result, calls, mutations = host.tick('clean')
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(mutations, ['shutdown', 'rollback', 'start', 'exec', 'exec'])
                self.assertIn('admission held; runner not released; treating guest as DIRTY', result.stderr)
                self.assertIsNone(host.record('pending'))
                self.assertIsNone(host.record('admission-veto'))
                # The reset is complete: the following clean tick is quiet.
                result, calls, mutations = host.tick('clean')
                self.assertEqual((result.returncode, mutations), (0, []), result.stderr)
                self.assertNotIn('ALERT', result.stderr)

    def test_r1_closed_clean_guest_without_prior_release_is_reset(self):
        # The probe's own sequence: fresh host, closure on the first tick.
        host = HostCase(self)
        result, _, mutations = host.tick('p2c')
        self.assertEqual((result.returncode, mutations), (1, ['exec']))
        result, _, mutations = host.tick('clean')
        self.assert_not_silent(result, mutations)
        self.assertEqual((result.returncode, mutations), (0, FULL_RESET[1:]), result.stderr)
        result, _, mutations = host.tick('clean')
        self.assertEqual((result.returncode, mutations), (0, []), result.stderr)

    def test_r2_guest_veto_with_clean_counter_is_reset(self):
        # Guest half: the real gate vetoes an idle released runner, count 0.
        guest = admission.AdmissionGuest('test_recovery_and_marker_recreation_do_not_reopen')
        guest.set_up_fixture(self.addCleanup)
        guest.release()
        guest.active = True
        guest.gate.monitor()
        guest.now += 2_500_000_000
        guest.gate.monitor()
        record = guest.record()
        self.assertEqual((record['phase'], record['stop'], record['reason'], guest.active, guest.count),
                         ('VETO', 'CLOSED', 'marker-stale', False, 0))
        with contextlib.redirect_stdout(io.StringIO()) as output, \
                mock.patch.object(guest.gate.os, 'geteuid', lambda: 0):
            guest.gate.main(['--status'])
        self.assertEqual(output.getvalue(), 'held:' + guest.session + '\n')
        # Host half: after a live reset the guest reports that held state.
        host = HostCase(self)
        host.released()
        (host.base / 'release-binding').unlink()
        result, calls, mutations = host.tick('clean')
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(mutations, FULL_RESET)
        self.assertGreaterEqual(host.status_reads(calls), 1)
        result, calls, mutations = host.tick('clean')
        self.assertEqual((result.returncode, mutations), (0, []), result.stderr)

    def test_reboot_new_held_session_is_reset(self):
        host = HostCase(self)
        host.released()
        # A reboot: a new held boot session, runner disabled, counter clean.
        (host.base / 'release-binding').unlink()
        (host.base / 'rollbacks').write_text('2')
        result, calls, mutations = host.tick('clean')
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(mutations, FULL_RESET)

    def test_released_but_listener_stopped_is_reset(self):
        for state in ('inactive', 'failed'):
            with self.subTest(state=state):
                host = HostCase(self)
                host.released()
                (host.base / 'runner-inactive').write_text(state)
                result, _, mutations = host.tick('clean')
                (host.base / 'runner-inactive').unlink()
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertIn(f'admission released but runner {state}; treating guest as DIRTY', result.stderr)
                self.assertEqual(mutations, FULL_RESET)

    def test_inconclusive_read_refuses_with_alert_every_tick(self):
        cases = [(1, ''), (75, 'lock-busy:no-submission'), (124, ''), (0, 'unknown:' + 'a' * 64),
                 (0, 'finished:' + 'b' * 64 + ':' + 'c' * 64 + ':1'), (0, 'held:short'),
                 (0, 'released:' + 'b' * 64 + ':' + 'c' * 64 + ':1'), (0, '')]
        for code, text in cases:
            with self.subTest(code=code, text=text[:12]):
                host = HostCase(self)
                host.released()
                before = sorted(p.name for p in host.state.iterdir())
                host.set_status(code, text)
                for _ in range(3):
                    for mode in ('--live', '--dry-run'):
                        result, _, mutations = host.tick('clean', mode)
                        self.assertEqual(result.returncode, 1, result.stderr)
                        self.assertEqual(mutations, [])
                        self.assertIn('ALERT: clean witness', result.stderr)
                        self.assertIn('REFUSE: admission state unknown on clean witness', result.stderr)
                self.assertEqual(sorted(p.name for p in host.state.iterdir()), before)

    def test_inconclusive_runner_state_refuses_with_alert(self):
        host = HostCase(self)
        host.released()
        pct = host.harness.bin / 'pct'
        pct.write_text(pct.read_text().replace(
            "        print(inactive.read_text() if inactive.exists() else 'active')\n",
            "        print('activating'); sys.exit(3)\n"))
        result, _, mutations = host.tick('clean')
        self.assertEqual((result.returncode, mutations), (1, []))
        self.assertIn('ALERT: clean witness, admission released but runner state inconclusive', result.stderr)

    def test_host_unknown_stop_refuses_with_alert(self):
        host = HostCase(self)
        record = host.state / 'admission-veto'
        identity = ('vmid=900001\nsnapshot=clean-synthetic\nhostname=example.invalid\nservice=runner-test.service\n'
                    f'runner_dir=/opt/runner\nrunner_uid={os.getuid() or 1001}\n')
        record.write_text(identity + 'session=' + 'a' * 64 + '\nstop=UNKNOWN\n')
        record.chmod(0o600)
        for _ in range(2):
            result, calls, mutations = host.tick('clean')
            self.assertEqual((result.returncode, mutations), (1, []))
            self.assertIn('ALERT: clean witness but host admission stop UNKNOWN', result.stderr)
            self.assertEqual(host.status_reads(calls), 0)

    def test_host_closed_session_mismatch_refuses_with_alert(self):
        host = HostCase(self)
        host.tick('p2c')
        host.set_status(0, 'held:' + 'e' * 64)
        result, _, mutations = host.tick('clean')
        self.assertEqual((result.returncode, mutations), (1, []))
        self.assertIn('ALERT: clean witness but guest held in a session other than the host-closed one', result.stderr)

    # Positive controls.
    def test_released_running_guest_is_untouched(self):
        host = HostCase(self)
        host.released()
        for mode in ('--live', '--dry-run', '--status'):
            result, calls, mutations = host.tick('clean', mode)
            self.assertEqual((result.returncode, mutations), (0, []), result.stderr)
            self.assertEqual(host.status_reads(calls), 1)
            self.assertIn('dirty=clean idle=yes', result.stderr)
            self.assertNotIn('ALERT', result.stderr)

    def test_authorized_job_in_flight_is_untouched(self):
        host = HostCase(self)
        host.released()
        binding = (host.base / 'release-binding').read_text()
        host.set_status(0, 'running:' + binding)
        for scenario in ('busy-dirty', 'busy'):
            # Counter 1, and a fresh zero racing the first witness scan.
            with self.subTest(scenario=scenario):
                result, _, mutations = host.tick(scenario)
                self.assertEqual((result.returncode, mutations), (0, []), result.stderr)
                self.assertIn('authorized job in flight', result.stderr)

    def test_never_released_host_keeps_bootstrap_manual(self):
        # Before any release this host performed, a held guest awaits the
        # explicit operator bootstrap; no read, reset or release is automatic.
        host = HostCase(self)
        for mode in ('--live', '--dry-run'):
            result, calls, mutations = host.tick('clean', mode)
            self.assertEqual((result.returncode, mutations), (0, []), result.stderr)
            self.assertEqual(host.status_reads(calls), 0)


class ReleaseLockBusy(unittest.TestCase):
    """F2: a typed lock-busy release reply is a definite non-submission."""

    def test_r3_busy_release_does_not_latch_and_next_tick_resets(self):
        host = HostCase(self)
        result, calls, mutations = host.tick('release-busy')
        self.assertEqual(result.returncode, 1)
        self.assertIn('REFUSE: release not submitted: guest admission lock busy', result.stderr)
        self.assertIsNone(host.record('pending'))
        self.assertNotIn('start-runner', result.stderr)
        self.assertEqual(mutations, ['exec', 'shutdown', 'rollback', 'start', 'exec'])
        veto = host.record('admission-veto')
        self.assertTrue(veto.endswith('session=' + 'b' * 64 + '\nstop=CLOSED\n'), veto)
        self.assertFalse(list(host.state.glob('release-*')), 'undelivered authorization kept')
        self.assertEqual(len(list(host.state.glob('completed-*'))), 1)
        # The next tick proceeds: one ordinary full reset and a fresh release.
        result, calls, mutations = host.tick('release-busy')
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(mutations, FULL_RESET[1:])  # Already closed: no second hold.
        self.assertIsNone(host.record('pending'))
        self.assertIsNone(host.record('admission-veto'))
        result, _, mutations = host.tick('clean')
        self.assertEqual((result.returncode, mutations), (0, []), result.stderr)

    def test_untyped_release_failures_still_latch(self):
        for scenario in ('release-75', 'release-error'):
            with self.subTest(scenario=scenario):
                host = HostCase(self)
                result, _, _ = host.tick(scenario)
                self.assertEqual(result.returncode, 1)
                self.assertIn('REFUSE: release delivery UNKNOWN; do not resend', result.stderr)
                self.assertEqual(host.record('pending').splitlines()[-1], 'step=release')
                result, calls, _ = host.tick('clean')
                self.assertEqual((result.returncode, calls), (1, []))

    def test_guest_release_outwaits_ordinary_contention_but_stays_bounded(self):
        guest = admission.AdmissionGuest('test_recovery_and_marker_recreation_do_not_reopen')
        guest.set_up_fixture(self.addCleanup)
        gate = guest.gate
        self.assertEqual(gate.RELEASE_LOCK_WAIT_SECONDS, 5.0)
        sleeps = []

        def sleep(seconds):
            sleeps.append(seconds)
            guest.now += int(seconds * 1_000_000_000)

        args = ['--release', guest.session, guest.token, guest.generation]
        with mock.patch.object(gate.os, 'geteuid', lambda: 0), mock.patch.object(gate.time, 'sleep', sleep):
            with gate.locked():
                with self.assertRaises(gate.LockBusy):
                    gate.main(args)
            self.assertAlmostEqual(sum(sleeps), 5.0, places=2)
            self.assertEqual(gate.contention_status(args), 75)
            self.assertEqual(guest.record()['phase'], 'HELD')
            self.assertEqual(guest.record()['token'], '')
            gate.main(args)
        self.assertEqual(guest.record()['phase'], 'RELEASED')


class StatusLockFree(unittest.TestCase):
    """F4: read-only --status never holds the admission lock."""

    def setUp(self):
        self.guest = admission.AdmissionGuest('test_recovery_and_marker_recreation_do_not_reopen')
        self.guest.set_up_fixture(self.addCleanup)
        self.gate = self.guest.gate
        patch = mock.patch.object(self.gate.os, 'geteuid', lambda: 0)
        patch.start()
        self.addCleanup(patch.stop)

    def status(self):
        with contextlib.redirect_stdout(io.StringIO()) as output:
            self.gate.main(['--status'])
        return output.getvalue()

    def test_r4_slow_status_does_not_revoke_running_job(self):
        guest, gate = self.guest, self.gate
        guest.release()
        guest.active = True
        guest.count, guest.workers = 1, ['4242']
        gate.monitor()
        observation = gate.observation
        monitor_results = []

        nested = []

        def slow_observation(snapshot):
            if nested:
                return observation(snapshot)
            nested.append(True)
            # Monitor ticks every 500 ms while the status read is slow.
            for _ in range(3):
                guest.now += 500_000_000
                try:
                    gate.main(['--monitor'])
                    monitor_results.append('ran')
                except gate.LockBusy:
                    monitor_results.append(gate.contention_status(['--monitor']))
            return observation(snapshot)

        def sleep(seconds):
            guest.now += int(seconds * 1_000_000_000)

        # A lock wait (base behavior) advances the fixture clock, never hangs.
        with mock.patch.object(gate, 'observation', slow_observation), \
                mock.patch.object(gate.time, 'sleep', sleep):
            # Marker refreshes are not transitions; the read stays valid.
            reply = self.status()
        self.assertEqual(reply, 'running:%s:%s:%s\n' % (guest.session, guest.token, guest.generation))
        self.assertEqual(monitor_results, ['ran', 'ran', 'ran'])
        guest.now += 500_000_000
        gate.main(['--monitor'])
        record = guest.record()
        self.assertEqual((record['phase'], record['stop'], guest.active), ('RELEASED', 'NONE', True))

    def test_status_takes_no_lock_and_reports_running(self):
        guest, gate = self.guest, self.gate
        guest.release()
        guest.active = True
        guest.count, guest.workers = 1, ['4242']
        gate.monitor()
        guest.now += 100_000_000
        with gate.locked():  # Any lock holder (for example a long monitor stop).
            reply = self.status()
        self.assertEqual(reply, 'running:%s:%s:%s\n' % (guest.session, guest.token, guest.generation))
        self.assertFalse(any(c == ('stop',) for c in guest.commands))

    def test_status_during_transition_is_typed_busy(self):
        guest, gate = self.guest, self.gate
        guest.release()
        guest.active = True
        gate.monitor()
        observation = gate.observation

        nested = []

        def vetoed(snapshot):
            if nested:
                return observation(snapshot)
            nested.append(True)
            guest.clean = False
            gate.monitor()  # A concurrent veto writes the record mid-read.
            guest.clean = True
            return observation(snapshot)

        with mock.patch.object(gate, 'observation', vetoed):
            with self.assertRaises(gate.LockBusy):
                self.status()
        self.assertEqual(gate.contention_status(['--status']), 75)
        self.assertEqual(self.status(), 'held:' + guest.session + '\n')

    def test_status_failure_without_transition_is_not_busy(self):
        guest, gate = self.guest, self.gate
        guest.release()
        guest.now += 3_000_000_000  # Stale marker, nothing concurrent.
        with self.assertRaises(gate.StaleMarker):
            self.status()

    def test_status_cli_busy_reply(self):
        # The process entry point turns the torn read into the typed reply.
        source = hardening.source_text('admission.py')
        self.assertIn("    if args == ['--status']:\n        # Read-only: never take the admission lock", source)
        self.assertEqual(source.count('with locked('), 2)


class ClosedMonitorQuiet(unittest.TestCase):
    """F9: a durably closed, still-stopped guest is not rewritten each tick."""

    def setUp(self):
        self.guest = admission.AdmissionGuest('test_recovery_and_marker_recreation_do_not_reopen')
        self.guest.set_up_fixture(self.addCleanup)
        self.gate = self.guest.gate

    def writes(self, action):
        calls = []
        original = self.gate.write
        with mock.patch.object(self.gate, 'write', lambda p, v: (calls.append(p.name), original(p, v))[1]):
            action()
        return calls

    def test_held_and_veto_steady_ticks_do_not_write(self):
        guest, gate = self.guest, self.gate
        gate.monitor()  # First boot tick submits the one boot stop.
        self.assertEqual(guest.record()['stop'], 'CLOSED')
        before = guest.record()
        self.assertEqual(self.writes(gate.monitor), [])
        self.assertEqual(guest.record(), before)
        guest.release()
        guest.active = True
        guest.clean = False
        gate.monitor()  # Veto: writes and stops once.
        self.assertEqual(guest.record()['phase'], 'VETO')
        stops = guest.commands.count(('stop',))
        self.assertEqual(self.writes(gate.monitor), [])
        self.assertEqual(guest.commands.count(('stop',)), stops)

    def test_closed_but_running_again_still_alerts_without_resubmission(self):
        guest, gate = self.guest, self.gate
        gate.monitor()
        stops = guest.commands.count(('stop',))
        guest.active = True  # Something restarted the unit outside admission.
        with self.assertRaises(ValueError):
            gate.monitor()
        self.assertEqual(guest.record()['stop'], 'UNKNOWN')
        self.assertEqual(guest.commands.count(('stop',)), stops)


class NoBytecodeWrites(unittest.TestCase):
    """F7 (probe R5): read-only witness invocations write no __pycache__."""

    def test_witness_loader_disables_bytecode_before_import(self):
        text = hardening.source_text('job-witness.sh')
        disable = text.index('sys.dont_write_bytecode = True\n')
        self.assertLess(disable, text.index('identity_spec.loader.exec_module(identity_module)'))
        self.assertLess(text.index('exec python3 -I -S - "$STATE_DIR" "$@" <<\'PYTHON\''), disable)

    def test_r5_loader_writes_no_pycache(self):
        text = hardening.source_text('job-witness.sh')
        start = text.index('# Read-only observations must never write __pycache__')
        end = text.index('identity_spec.loader.exec_module(identity_module)\n')
        end += len('identity_spec.loader.exec_module(identity_module)\n')
        with tempfile.TemporaryDirectory() as directory:
            lib = Path(directory) / 'lib'
            lib.mkdir()
            shutil.copy2(hardening.DEPLOY / 'worker_identity.py', lib / 'worker_identity.py')
            loader = ('import importlib.util\nimport sys\n' + text[start:end]).replace(
                '/usr/local/lib/homelab-runner/worker_identity.py', str(lib / 'worker_identity.py'))
            env = {k: v for k, v in os.environ.items() if k != 'PYTHONDONTWRITEBYTECODE'}
            subprocess.run([sys.executable, '-I', '-S', '-c', loader], check=True, env=env)
            self.assertEqual(sorted(p.name for p in lib.iterdir()), ['worker_identity.py'])
            # Negative control: the 8a14cd6 loader shape did write bytecode.
            control = loader.replace('sys.dont_write_bytecode = True\n', '')
            subprocess.run([sys.executable, '-I', '-S', '-c', control], check=True, env=env)
            self.assertIn('__pycache__', [p.name for p in lib.iterdir()])


def base_sources():
    sources = {}
    for name in HOST_FILES:
        result = subprocess.run(['git', '-C', str(hardening.ROOT), 'show', f'{BASE_COMMIT}:deploy/runner/{name}'],
                                capture_output=True, text=True)
        if result.returncode != 0:
            return None
        sources[name] = result.stdout
    return sources


class HostDifferential(unittest.TestCase):
    """Every path outside F1/F2 behaves exactly as at 8a14cd6.

    Each scenario runs two ticks, then one clean tick, against both sources.
    Compared: exit status, PVE/guest mutations, the refusal/mode lines and the
    durable host state. Only a clean tick after a host closure may differ,
    and only by taking the ordinary full reset. Read-only reads may be added.
    """

    SCENARIOS = ['', 'busy', 'worker-remains', 'late-worker', 'probe-error', 'probe-garbage',
                 'witness-gap', 'witness-garbage', 'dirty-error', 'baseline-mismatch', 'restored-dirty',
                 'stop-error', 'stop-timeout', 'still-active', 'service-error', 'shutdown-error',
                 'shutdown-timeout', 'shutdown-still-running', 'rollback-error', 'start-error',
                 'start-stopped', 'not-ready', 'release-error', 'status-error', 'missing-snapshot',
                 'wrong-host', 'initial-stopped', 'stuck-busy', 'clean']

    def view(self, host, result, calls):
        state = {}
        for path in sorted(host.state.iterdir()):
            if path.name == 'reset.lock':
                continue
            text = path.read_text()
            name = re.sub(r'[0-9a-f]{64}', '<token>', path.name)
            state[name] = re.sub(r'release=[0-9a-f]{64}', 'release=<token>', text)
        refusals = [line.split(' runner-reset vmid=900001 ', 1)[-1] for line in result.stderr.splitlines()
                    if 'REFUSE' in line or 'ALERT' in line or 'mode=' in line]
        mutations = [re.sub(r'[0-9a-f]{64}', '<token>', json.dumps(c))
                     for c in hardening.ResetBehavior.mutations(calls)]
        return result.returncode, mutations, refusals, state

    def run_sequence(self, sources, scenario, mode):
        host = HostCase(self, sources)
        views = []
        for tick in (scenario, scenario, 'clean'):
            result, calls, _ = host.tick(tick, mode)
            views.append(self.view(host, result, calls))
        return views

    def test_other_paths_unchanged_from_base(self):
        base = base_sources()
        if base is None:
            self.skipTest(f'{BASE_COMMIT} is not in this clone; differential needs the base blobs')
        candidate = {name: hardening.source_text(name) for name in HOST_FILES}
        self.assertNotEqual(base, candidate)
        from concurrent.futures import ThreadPoolExecutor
        jobs = [(scenario, mode) for scenario in self.SCENARIOS for mode in ('--live', '--dry-run')]
        # Independent private fixtures; subprocess-bound, so threads suffice.
        # One worker inside a CI shard (its single slot), four standalone.
        with ThreadPoolExecutor(max_workers=hardening.contract_pool_size(1)) as pool:
            expected = list(pool.map(lambda job: self.run_sequence(base, *job), jobs))
            actual = list(pool.map(lambda job: self.run_sequence(candidate, *job), jobs))
        changed = 0
        for (scenario, mode), want, got in zip(jobs, expected, actual):
            with self.subTest(scenario=scenario, mode=mode):
                # The scenario ticks themselves are identical.
                self.assertEqual(got[:2], want[:2])
                veto = want[1][3].get('admission-veto', '')
                if veto.endswith('stop=CLOSED\n') and want[2][:2] == (0, []) and mode == '--live':
                    # F1 exactly: the host closed the guest and the following
                    # clean tick was silent at the base. It must now take the
                    # ordinary full reset (no second hold) and complete it.
                    changed += 1
                    self.assertEqual(got[2][0], 0)
                    self.assertEqual([json.loads(c)[0] for c in got[2][1]], FULL_RESET[1:])
                    self.assertNotIn('admission-veto', got[2][3])
                    self.assertNotIn('pending', got[2][3])
                else:
                    # Including every clean tick after a completed reset.
                    self.assertEqual(got[2], want[2])
        self.assertGreater(changed, 0, 'differential no longer exercises the F1 path')


if __name__ == '__main__':
    unittest.main()
