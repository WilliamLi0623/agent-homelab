"""Regressions for the 2026-12-04 runner-stack audit (F1, F2, F4, F7, F9).

Fake PVE/systemd fixtures only; never contacts PVE or a guest. Probe IDs
R1-R5 name the auditor's failing probes, reproduced here as regressions.
"""
import contextlib
import io
import os
from pathlib import Path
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
ROLLBACK_COUNTING = (ROLLBACK_HOOK + "    (base / 'runner-inactive').unlink(missing_ok=True)\n"
                     "    rollbacks = base / 'rollbacks'\n"
                     "    rollbacks.write_text(str(int(rollbacks.read_text()) + 1 if rollbacks.exists() else 1))\n")
# The guest status reply can be overridden by the test: '<exit>\n<stdout>'.
STATUS_HOOK = "        elif action == '--status':\n"
STATUS_OVERRIDE = (STATUS_HOOK +
                   "            override = base / 'status-override'\n"
                   "            if override.exists():\n"
                   "                code, _, text = override.read_text().partition('\\n')\n"
                   "                print(text); sys.exit(int(code))\n"
                   # A Listener that ran and exited (runner-inactive) with no job:
                   # baseline 18 proves it as stopped:; baseline 17 reports
                   # released: for inactive and fails --status for a failed unit.
                   "            inactive, binding = base / 'runner-inactive', base / 'release-binding'\n"
                   "            if inactive.exists() and binding.exists():\n"
                   "                if not (base / 'old-guest').exists():\n"
                   "                    print('stopped:' + binding.read_text()); sys.exit(0)\n"
                   "                if inactive.read_text() == 'failed': sys.exit(1)\n")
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
HOLD_CLOSES = (HOLD_HOOK + "            (base / 'release-binding').unlink(missing_ok=True)\n"
               # Evidence that the conversion counter was durable before any mutation.
               "            counter = base / 'state-dir' / 'clean-conversions'\n"
               "            (base / 'conversions-at-hold').write_text(counter.read_text() if counter.exists() else 'missing')\n")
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
        # Baseline 18 guest: proven stopped (no job, no unit process) -> reset,
        # for an inactive and a failed unit alike.
        for state in ('inactive', 'failed'):
            with self.subTest(guest='new', state=state):
                host = HostCase(self)
                host.released()
                (host.base / 'runner-inactive').write_text(state)
                result, _, mutations = host.tick('clean')
                self.assertFalse((host.base / 'runner-inactive').exists())  # Cleared by the rollback.
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertIn('admission released but runner stopped without a job; treating guest as DIRTY',
                              result.stderr)
                self.assertEqual(mutations, FULL_RESET)

    def test_old_guest_released_listener_stopped(self):
        # Baseline 17 guest: inactive reads released + is-active 3 -> reset;
        # a failed unit makes --status itself fail -> ALERT + refuse.
        host = HostCase(self)
        (host.base / 'old-guest').touch()
        host.released()
        (host.base / 'runner-inactive').write_text('inactive')
        result, _, mutations = host.tick('clean')
        self.assertEqual((result.returncode, mutations), (0, FULL_RESET), result.stderr)
        self.assertIn('admission released but runner inactive; treating guest as DIRTY', result.stderr)
        (host.base / 'runner-inactive').write_text('failed')
        for _ in range(2):
            result, _, mutations = host.tick('clean')
            self.assertEqual((result.returncode, mutations), (1, []), result.stderr)
            self.assertIn('ALERT: clean witness but admission state inconclusive', result.stderr)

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


COUNTER_IDENTITY = 'vmid=900001\nsnapshot=clean-synthetic\nhostname=example.invalid\n'


class ConversionBound(unittest.TestCase):
    """Review B1: clean-tick conversions are counted, alerted and bounded."""

    def counter(self, host):
        return host.record('clean-conversions')

    def veto(self, host):
        # The guest goes back to held after the release (any persistent cause).
        (host.base / 'release-binding').unlink()

    def assert_conversion(self, host, n, alert):
        result, calls, mutations = host.tick('clean')
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(mutations, FULL_RESET)
        self.assertEqual('ALERT' in result.stderr, alert, result.stderr)
        self.assertEqual((host.base / 'conversions-at-hold').read_text(),
                         COUNTER_IDENTITY + f'conversions={n}\nreleased=-\n')
        return result

    def test_persistent_veto_loop_alerts_then_latches_stuck(self):
        host = HostCase(self)
        host.released()
        self.assertEqual(self.counter(host), COUNTER_IDENTITY + 'conversions=0\nreleased=-\n')
        self.veto(host)
        self.assert_conversion(host, 1, alert=False)
        self.veto(host)
        result = self.assert_conversion(host, 2, alert=True)
        self.assertIn('ALERT: consecutive clean-tick conversion 2 of limit 3', result.stderr)
        self.veto(host)
        result, calls, mutations = host.tick('clean')
        self.assertEqual((result.returncode, mutations), (1, []), result.stderr)
        self.assertIn('ALERT: clean-tick conversion 3 reaches limit 3', result.stderr)
        self.assertIn('REFUSE: STUCK', result.stderr)
        self.assertFalse(any(c[0] in ('shutdown', 'rollback') for c in calls))
        self.assertEqual(host.record('stuck'), COUNTER_IDENTITY + '3\n')
        # The latch refuses before any PVE call on every later tick.
        for mode in ('--live', '--dry-run'):
            result, calls, _ = host.tick('clean', mode)
            self.assertEqual((result.returncode, calls), (1, []), result.stderr)
            self.assertIn('REFUSE: STUCK', result.stderr)

    def test_guest_released_for_one_tick_then_vetoed_is_still_bounded(self):
        host = HostCase(self)
        host.released()
        for n in (1, 2):
            self.veto(host)
            self.assert_conversion(host, n, alert=n >= 2)
            # One released tick alone is not evidence that the release holds.
            result, _, mutations = host.tick('clean')
            self.assertEqual((result.returncode, mutations), (0, []), result.stderr)
            self.assertTrue(self.counter(host).startswith(COUNTER_IDENTITY + f'conversions={n}\nreleased='))
        self.veto(host)
        result, _, mutations = host.tick('clean')
        self.assertEqual((result.returncode, mutations), (1, []))
        self.assertIn('REFUSE: STUCK', result.stderr)

    def test_released_across_a_tick_clears_the_counter(self):
        host = HostCase(self)
        host.released()
        self.veto(host)
        self.assert_conversion(host, 1, alert=False)
        token = (host.base / 'release-binding').read_text().split(':')[1]
        host.tick('clean')
        self.assertEqual(self.counter(host), COUNTER_IDENTITY + f'conversions=1\nreleased={token}\n')
        result, _, mutations = host.tick('clean')
        self.assertEqual((result.returncode, mutations), (0, []), result.stderr)
        self.assertEqual(self.counter(host), COUNTER_IDENTITY + 'conversions=0\nreleased=-\n')
        for mode in ('--dry-run', '--status'):
            host.tick('clean', mode)
        self.assertEqual(self.counter(host), COUNTER_IDENTITY + 'conversions=0\nreleased=-\n')

    def test_admitted_job_clears_the_counter(self):
        host = HostCase(self)
        host.released()
        self.veto(host)
        self.assert_conversion(host, 1, alert=False)
        host.set_status(0, 'running:' + (host.base / 'release-binding').read_text())
        result, _, mutations = host.tick('busy-dirty')
        self.assertEqual((result.returncode, mutations), (0, []), result.stderr)
        self.assertIn('authorized job in flight', result.stderr)
        self.assertEqual(self.counter(host), COUNTER_IDENTITY + 'conversions=0\nreleased=-\n')

    def test_ordinary_dirty_idle_reset_does_not_touch_the_counter(self):
        host = HostCase(self)
        host.released()
        self.veto(host)
        self.assert_conversion(host, 1, alert=False)
        before = self.counter(host)
        # Dirty counter, guest not released (no job evidence), idle: the
        # ordinary dirty path.
        (host.base / 'restored').unlink()
        (host.base / 'release-binding').unlink()
        result, _, mutations = host.tick('')
        self.assertEqual((result.returncode, mutations), (0, FULL_RESET), result.stderr)
        self.assertEqual(self.counter(host), before)
        self.assertNotIn('conversion', result.stderr)
        self.assertNotIn('treating guest as DIRTY', result.stderr)

    def test_dry_run_reports_but_never_counts(self):
        host = HostCase(self)
        host.released()
        self.veto(host)
        before = self.counter(host)
        for mode in ('--dry-run', '--status'):
            result, _, mutations = host.tick('clean', mode)
            self.assertEqual((result.returncode, mutations), (0, []), result.stderr)
            self.assertIn('treating guest as DIRTY', result.stderr)
        self.assertEqual(self.counter(host), before)

    def test_missing_or_malformed_counter_fails_closed(self):
        bad = {'missing': None, 'garbage': 'x\n', 'identity': 'vmid=1\nsnapshot=s\nhostname=h\nconversions=0\nreleased=-\n',
               'over-limit': COUNTER_IDENTITY + 'conversions=7\nreleased=-\n',
               'token': COUNTER_IDENTITY + 'conversions=0\nreleased=xyz\n', 'mode': 'mode'}
        for label, content in bad.items():
            with self.subTest(case=label):
                host = HostCase(self)
                host.released()
                self.veto(host)
                path = host.state / 'clean-conversions'
                if content is None:
                    path.unlink()
                elif content == 'mode':
                    path.chmod(0o644)
                else:
                    path.write_text(content)
                for mode in ('--live', '--live', '--dry-run'):
                    result, calls, mutations = host.tick('clean', mode)
                    self.assertEqual((result.returncode, mutations), (1, []), result.stderr)
                    self.assertIn('ALERT: clean-tick conversion record missing or invalid', result.stderr)
                self.assertEqual(path.exists(), content is not None)
                self.assertFalse((host.state / 'stuck').exists())

    def test_owner_reset_conversions_after_reconciliation(self):
        host = HostCase(self)
        host.released()
        (host.state / 'clean-conversions').unlink()
        self.veto(host)
        (host.base / 'calls').unlink(missing_ok=True)
        result, calls = host.harness.run_case(scenario='clean', mode='--reset-conversions')
        self.assertEqual((result.returncode, calls), (1, []), result.stderr)  # Needs the confirmation.
        self.assertIn('REFUSE: usage', result.stderr)
        self.assertFalse((host.state / 'clean-conversions').exists())
        (host.base / 'calls').unlink(missing_ok=True)
        result, calls = host.harness.run_case(scenario='clean', mode='--reset-conversions',
                                              confirmation='--confirm-reconciled')
        self.assertEqual((result.returncode, calls), (0, []), result.stderr)  # Host state only.
        self.assertEqual(self.counter(host), COUNTER_IDENTITY + 'conversions=0\nreleased=-\n')
        self.assert_conversion(host, 1, alert=False)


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


class GuestStoppedRunner(unittest.TestCase):
    """Review N1: a released runner that ran and stopped without a job."""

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

    def binding(self):
        guest = self.guest
        return '%s:%s:%s\n' % (guest.session, guest.token, guest.generation)

    def test_stopped_after_start_is_reported_conclusively(self):
        guest = self.guest
        guest.release()
        # Released but never started: still released (the host reads this back).
        self.assertEqual(self.status(), 'released:' + self.binding())
        self.gate.main(['--check'])  # The unit's privileged precheck.
        guest.active = True
        guest.gate.monitor()
        self.assertEqual(self.status(), 'released:' + self.binding())
        for overrides in ({}, dict(ActiveState='failed', Result='exit-code')):
            with self.subTest(unit=overrides.get('ActiveState', 'inactive')):
                guest.active = False  # Listener exited without a job.
                guest.unit_overrides = overrides
                self.assertEqual(self.status(), 'stopped:' + self.binding())

    def test_not_stopped_or_job_seen_is_never_stopped(self):
        guest = self.guest
        guest.release()
        self.gate.main(['--check'])
        guest.gate.monitor()
        cases = [dict(count=1, workers=['4242'], unit=dict(ActiveState='failed', Result='exit-code')),
                 dict(count=0, workers=[], unit=dict(MainPID='25')),
                 dict(count=0, workers=[], unit=dict(ActiveState='failed', Result='exit-code',
                                                    UnitFileState='enabled'))]
        for index, case in enumerate(cases):
            with self.subTest(case=index):
                guest.count, guest.workers, guest.unit_overrides = case['count'], case['workers'], case['unit']
                try:
                    reply = self.status()
                except (ValueError, OSError):
                    reply = 'error'
                self.assertFalse(reply.startswith('stopped:'), reply)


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


if __name__ == '__main__':
    unittest.main()
