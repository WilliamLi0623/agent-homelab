"""Failure holds use the real CLI/flock; only platform boundaries are faked."""
import configparser
import fcntl
import json
import os
import shlex
import stat
import subprocess
import time
import unittest
from unittest import mock

import test_runner_admission as admission
import test_runner_drain as drain
import test_runner_hardening as hardening


class FailureHold(unittest.TestCase):
    def setUp(self):
        self.case = drain.DrainTimeline()
        self.case.setUp()
        self.addCleanup(self.case.doCleanups)
        self.guest = self.case.guest
        self.state = self.guest / 'state/admission.json'
        self.request = self.guest / 'state/revoke-request'
        self.active = self.guest / 'active'
        self.lock_attempt = self.guest / 'lock-attempt'
        self.lock_times = self.guest / 'lock-times'
        # Handshake at the real failed flock and record each deadline check.
        # The shared clock advances only after the child reaches the lock.
        body = self.case.gate.read_text()
        needle = '                fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)'
        self.assertEqual(body.count(needle), 1)
        self.case.gate.write_text(body.replace(needle,
            f'                Path({str(self.lock_attempt)!r}).touch()\n' + needle))
        body = self.case.gate.read_text()
        needle = '                remaining = deadline - time.monotonic()'
        self.assertEqual(body.count(needle), 1)
        body = body.replace(needle, '''
                fixture_now = time.monotonic_ns()
                remaining = deadline - fixture_now / 1_000_000_000''')
        # Acknowledgement must follow the positive-deadline decision. Logging
        # before it could let the parent confuse an about-to-exit child with
        # proof that the hold was still waiting at the requested timestamp.
        needle = '                time.sleep(min(.01, remaining))'
        self.assertEqual(body.count(needle), 1)
        self.case.gate.write_text(body.replace(needle, f'''
                with Path({str(self.lock_times)!r}).open('a') as log:
                    log.write(str(fixture_now) + '\\n')
{needle}'''))

    def record(self):
        return json.loads(self.state.read_text())

    def release(self):
        self.case.invoke('--release', self.record()['session'], 'd' * 64, '1')

    def hold_command(self):
        command = shlex.split(admission.unit_config(
            'homelab-runner-admission-failure.service')['Service']['ExecStart'])
        self.assertEqual(command, ['/usr/bin/python3', '-I', '-S',
            '/usr/local/lib/homelab-runner/admission.py', '--hold'])
        command[3] = str(self.case.gate)
        return command

    def start_hold(self, command=None):
        self.lock_attempt.unlink(missing_ok=True)
        self.lock_times.unlink(missing_ok=True)
        self.started_ns = int(self.case.clock.read_text())
        process = subprocess.Popen(command or self.hold_command(), text=True,
                                   stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        def cleanup():
            if process.poll() is None:
                process.kill()
            process.communicate(timeout=5)
        self.addCleanup(cleanup)
        deadline = time.monotonic() + 30
        while not self.lock_attempt.exists() and time.monotonic() < deadline:
            time.sleep(.005)
        self.assertTrue(self.lock_attempt.exists(), 'hold did not attempt the real flock')
        return process

    def advance_waiter(self, process, elapsed_ns):
        now = self.started_ns + elapsed_ns
        self.case.set_admission_time(now)
        deadline = time.monotonic() + 30
        while process.poll() is None:
            if self.lock_times.exists() and str(now) in self.lock_times.read_text().splitlines():
                return True
            self.assertLess(time.monotonic(), deadline, 'no deadline read after clock advance')
            time.sleep(.005)
        return False

    def exhaust_hold(self):
        before = self.state.read_bytes()
        with (self.guest / 'state/lock').open('r+') as lock:
            fcntl.flock(lock, fcntl.LOCK_EX)
            process = self.start_hold()
            self.assertTrue(self.advance_waiter(process, 1_999_999_999),
                            'safety hold expired before two seconds')
            self.assertFalse(self.advance_waiter(process, 2_000_000_001),
                             'safety hold waited beyond two seconds')
            stdout, stderr = process.communicate(timeout=30)
            self.assertEqual(process.returncode, 1, (stdout, stderr))
            self.assertNotIn('lock-busy:no-submission', stdout)
            self.assertEqual(self.state.read_bytes(), before, 'wrote admission without its lock')
            self.assertTrue(self.request.is_file(), 'exhausted hold lost its revocation')
            info = self.request.lstat()
            self.assertTrue(stat.S_ISREG(info.st_mode))
            self.assertEqual(stat.S_IMODE(info.st_mode), 0o600)
            self.assertEqual((info.st_uid, info.st_gid), (os.getuid(), os.getgid()))
        return self.request.read_bytes()

    def fresh_marker(self):
        marker = self.guest / 'runtime/admissible'
        value = json.loads(marker.read_text())
        value['issued'] = int(self.case.clock.read_text())
        marker.write_text(json.dumps(value))

    def assert_closed_once(self):
        self.assertEqual(self.record()['phase'], 'VETO')
        self.assertEqual(self.record()['stop'], 'CLOSED')
        self.assertFalse(self.active.exists())
        self.assertFalse((self.guest / 'runtime/admissible').exists())
        calls = [json.loads(line) for line in (self.guest / 'calls').read_text().splitlines()]
        self.assertEqual(sum(c[0] == 'stop' for c in calls), 1)

    def test_failure_hold_waits_past_ordinary_deadline(self):
        self.release()
        self.active.touch()
        with (self.guest / 'state/lock').open('r+') as lock:
            fcntl.flock(lock, fcntl.LOCK_EX)
            process = self.start_hold()
            waiting = self.advance_waiter(process, 400_000_000)
        stdout, stderr = process.communicate(timeout=30)
        self.case.invoke('--monitor')  # Healthy witness and still-fresh marker.
        self.assert_closed_once()
        self.assertTrue(waiting, 'failure hold abandoned the 400 ms collision')
        self.assertEqual(process.returncode, 0, (stdout, stderr))

    def test_exhausted_hold_survives_next_healthy_monitor(self):
        self.release()
        self.active.touch()
        request = self.exhaust_hold()
        self.assertTrue(self.active.exists(), 'timeout is not confirmed closure')
        self.fresh_marker()  # Do not let staleness hide a missing request guard.
        self.case.invoke('--monitor')
        self.assert_closed_once()
        self.case.invoke('--monitor')
        self.assert_closed_once()
        self.assertEqual(self.request.read_bytes(), request)

    def test_exhausted_hold_blocks_start_and_status_before_monitor(self):
        self.release()
        self.exhaust_hold()
        self.fresh_marker()
        self.case.invoke('--status', allowed=(1,))
        self.case.invoke('--check', allowed=(1,))
        self.assertEqual(self.record()['phase'], 'VETO')
        calls = [json.loads(line) for line in (self.guest / 'calls').read_text().splitlines()]
        self.assertFalse(any(c[0] == 'stop' for c in calls), 'precheck deadlocks on stop')
        self.case.invoke('--monitor')
        self.assert_closed_once()

    def test_request_survives_restart_and_only_new_validated_release_acknowledges(self):
        self.release()
        self.active.touch()
        old_session = self.record()['session']
        request = self.exhaust_hold()
        for path in (self.guest / 'runtime').iterdir(): path.unlink()
        self.case.invoke('--boot')
        self.assertNotEqual(self.record()['session'], old_session)
        self.assertEqual(self.request.read_bytes(), request)
        self.case.invoke('--monitor')
        self.assert_closed_once()
        self.case.invoke('--release', old_session, 'e' * 64, '1', allowed=(1,))
        self.case.invoke('--release', self.record()['session'], 'e' * 64, '1', allowed=(1,))
        # Only a new HELD session after original-stop settlement can acknowledge.
        self.case.invoke('--boot')
        self.case.sample(1, [])
        self.case.invoke('--release', self.record()['session'], 'e' * 64, '1', allowed=(1,))
        self.assertEqual(self.record()['phase'], 'HELD')
        self.case.sample(0, [])
        self.release()
        self.case.invoke('--check')
        self.case.invoke('--monitor')
        self.assertEqual(self.record()['phase'], 'RELEASED')
        self.assertEqual(self.request.read_bytes(), request)  # Retained audit nonce.
        self.active.touch()
        self.exhaust_hold()
        self.assertNotEqual(self.request.read_bytes(), request)
        self.fresh_marker()
        self.case.invoke('--monitor')
        self.assertEqual(self.record()['phase'], 'VETO')
        self.assertFalse(self.active.exists())

    def test_pending_request_prevents_same_session_release(self):
        self.exhaust_hold()  # Still HELD, with an unused release session.
        self.case.invoke('--release', self.record()['session'], 'd' * 64, '1', allowed=(1,))
        self.assert_closed_once()

    def test_pending_request_is_safety_failure_on_monitor_contention(self):
        self.release()
        self.exhaust_hold()
        self.fresh_marker()
        with (self.guest / 'state/lock').open('r+') as lock:
            fcntl.flock(lock, fcntl.LOCK_EX)
            command = self.hold_command()
            command[-1] = '--monitor'
            process = self.start_hold(command)
            self.assertFalse(self.advance_waiter(process, 250_000_001),
                             'monitor waited beyond the ordinary lock bound')
            stdout, stderr = process.communicate(timeout=30)
            self.assertEqual(process.returncode, 1, (stdout, stderr))


class RevocationOrdering(unittest.TestCase):
    def setUp(self):
        self.case = admission.AdmissionGuest()
        self.case.setUp()
        self.addCleanup(self.case.doCleanups)
        self.request = self.case.gate.STATE / 'revoke-request'

    def test_request_durable_before_lock_survives_handler_death(self):
        case = self.case
        case.release()
        case.active = True
        before = case.record()
        events = []
        real_fsync, real_replace = os.fsync, os.replace
        def fsync(fd):
            events.append('directory' if stat.S_ISDIR(os.fstat(fd).st_mode) else 'file')
            real_fsync(fd)
        def replace(src, dst):
            events.append('rename')
            real_replace(src, dst)
        def die_before_lock(**kwargs):
            events.append('lock')
            raise OSError('synthetic handler death before acquiring lock')
        with mock.patch.object(case.gate.os, 'fsync', fsync), \
                mock.patch.object(case.gate.os, 'replace', replace), \
                mock.patch.object(case.gate, 'locked', die_before_lock):
            with self.assertRaises(OSError): case.invoke('--hold')
        self.assertEqual(events, ['file', 'rename', 'directory', 'lock'])
        self.assertEqual(case.record(), before)
        self.assertTrue(self.request.is_file())
        case.gate.monitor()
        self.assertFalse(case.active)
        self.assertEqual(case.record()['phase'], 'VETO')
        self.assertEqual(sum(c[0] == 'stop' for c in case.commands), 1)

    def test_request_racing_release_cannot_be_overwritten_or_acknowledged(self):
        case = self.case
        original = case.gate.witness
        def witness(snapshot):
            # Publish after release's request check but before its state write.
            case.gate.write(self.request, 'e' * 64)
            return original(snapshot)
        with mock.patch.object(case.gate, 'witness', witness):
            case.release()
        self.assertEqual(json.loads(self.request.read_text()), 'e' * 64)
        with self.assertRaises(ValueError): case.invoke('--status')
        with self.assertRaises(ValueError): case.gate.check()
        case.active = True
        case.gate.monitor()
        self.assertFalse(case.active)
        self.assertEqual(case.record()['phase'], 'VETO')

    def test_pending_request_preserves_unknown_original_stop_on_restart(self):
        case = self.case
        case.release()
        case.active = case.fail_stop = True
        with self.assertRaises(ValueError): case.invoke('--hold')
        original = case.record()['stop_session']
        case.invoke('--boot')
        with self.assertRaises(ValueError): case.gate.monitor()
        self.assertEqual(case.record()['phase'], 'VETO')
        self.assertEqual(case.record()['stop'], 'UNKNOWN')
        self.assertEqual(case.record()['stop_session'], original)
        case.active = False
        case.pending_job = True
        with self.assertRaises(ValueError): case.gate.monitor()
        case.pending_job = False
        case.gate.monitor()
        self.assertEqual(case.record()['stop'], 'CLOSED')
        self.assertEqual(sum(c[0] == 'stop' for c in case.commands), 1)

    def test_unsafe_request_refuses_clean_start_and_forces_closure(self):
        case = self.case
        case.release()
        marker = case.marker.read_bytes()
        released = case.record()
        for damage in ('malformed', 'writable', 'symlink'):
            with self.subTest(damage=damage):
                self.request.unlink(missing_ok=True)
                case.gate.write(case.gate.STATE / 'admission.json', released)
                case.marker.write_bytes(marker)
                case.active = True
                if damage == 'malformed':
                    case.gate.write(self.request, {'unexpected': 'data'})
                elif damage == 'writable':
                    case.gate.write(self.request, 'e' * 64)
                    self.request.chmod(0o622)
                else:
                    self.request.symlink_to(case.marker)
                with self.assertRaises(ValueError): case.gate.check()
                case.gate.monitor()
                self.assertFalse(case.active)
                self.assertEqual(case.record()['phase'], 'VETO')


class RevocationMutations(unittest.TestCase):
    def test_failure_hold_exact_bound_mutations(self):
        original = hardening.source_text('admission.py')
        needle = 'HOLD_LOCK_WAIT_SECONDS = 2.0'
        self.assertEqual(original.count(needle), 1)
        for bound in ('1.0', '3.0'):
            with self.subTest(bound=bound):
                changed = original.replace(needle, 'HOLD_LOCK_WAIT_SECONDS = ' + bound)
                result = unittest.TestResult()
                result.failfast = True
                with mock.patch.dict(hardening.SOURCE_CACHE, {'admission.py': changed}):
                    FailureHold('test_exhausted_hold_survives_next_healthy_monitor').run(result)
                self.assertEqual(result.errors, [], 'harness errors do not kill mutants')
                self.assertTrue(result.failures, 'incorrect hold bound survived')

    def test_failure_hold_cannot_regress_to_short_deadline(self):
        original = hardening.source_text('admission.py')
        needle = 'HOLD_LOCK_WAIT_SECONDS = 2.0'
        self.assertEqual(original.count(needle), 1)
        changed = original.replace(needle, 'HOLD_LOCK_WAIT_SECONDS = 0.25')
        compile(changed, 'admission.py', 'exec')
        result = unittest.TestResult()
        result.failfast = True
        with mock.patch.dict(hardening.SOURCE_CACHE, {'admission.py': changed}):
            FailureHold('test_failure_hold_waits_past_ordinary_deadline').run(result)
        self.assertEqual(result.errors, [], 'harness errors do not kill mutants')
        self.assertTrue(result.failures, 'short-deadline hold mutant survived')

    def test_request_and_release_race_guards(self):
        original = hardening.source_text('admission.py')
        mutants = [
            ('lost-request', "        write(STATE / 'revoke-request', secrets.token_hex(32))", '        pass',
             'test_request_durable_before_lock_survives_handler_death'),
            ('ignored-request', "return revoke_request() != data['revoke']", 'return False',
             'test_request_racing_release_cannot_be_overwritten_or_acknowledged'),
            ('restart-erases-request', "revoke_request() if previous['stop'] == 'CLOSED' else previous['revoke']",
             'revoke_request()', 'test_pending_request_preserves_unknown_original_stop_on_restart'),
        ]
        for name, needle, replacement, method in mutants:
            with self.subTest(mutant=name):
                self.assertEqual(original.count(needle), 1)
                changed = original.replace(needle, replacement)
                compile(changed, 'admission.py', 'exec')
                result = unittest.TestResult()
                result.failfast = True
                with mock.patch.dict(hardening.SOURCE_CACHE, {'admission.py': changed}):
                    RevocationOrdering(method).run(result)
                self.assertEqual(result.errors, [], 'harness errors do not kill mutants')
                self.assertTrue(result.failures, 'revocation mutant survived')


class StartLock(unittest.TestCase):
    def setUp(self):
        # Reuse the real-flock/deadline handshakes used to prove --hold's bound.
        # Only scratch paths, platform commands and the safety clock are faked.
        self.fixture = FailureHold()
        self.fixture.setUp()
        self.addCleanup(self.fixture.doCleanups)
        self.case = self.fixture.case
        self.fixture.release()
        self.marker = self.case.guest / 'runtime/admissible'

    def start(self):
        # Fake systemd invokes the actual CLI precheck before starting its
        # Listener stand-in. A failed precheck must never create 'active'.
        return self.fixture.start_hold([str(self.case.ctl), 'start', '--', 'runner-test.service'])

    def calls(self):
        return [json.loads(line) for line in (self.case.guest / 'calls').read_text().splitlines()]

    def assert_denied(self, process, *, stale=False):
        stdout, stderr = process.communicate(timeout=30)
        self.assertEqual(process.returncode, 1, (stdout, stderr))
        self.assertEqual(stdout, '')
        if stale:
            self.assertEqual(stderr, 'REFUSE: admission marker stale; start denied\n')
        else:
            self.assertIn('ALERT: admission HELD/UNKNOWN', stderr)
        self.assertFalse(self.fixture.active.exists(), 'Listener started after veto')
        self.assertEqual(self.fixture.record()['phase'], 'VETO')
        self.assertEqual(self.fixture.record()['stop'], 'NONE')
        self.assertFalse(self.marker.exists())
        self.assertFalse(any(call[0] == 'stop' for call in self.calls()), 'precheck submitted stop')

    def test_once_only_start_outwaits_normal_monitor_collision(self):
        before = self.fixture.state.read_bytes()
        marker = self.marker.read_bytes()
        with (self.case.guest / 'state/lock').open('r+') as lock:
            fcntl.flock(lock, fcntl.LOCK_EX)
            process = self.start()
            waiting = self.fixture.advance_waiter(process, 1_250_000_000)
            self.assertFalse(self.fixture.active.exists())
        stdout, stderr = process.communicate(timeout=30)
        self.assertTrue(waiting, 'precheck abandoned an ordinary 1.25 s lock collision')
        self.assertEqual((process.returncode, stdout, stderr), (0, '', ''))
        self.assertTrue(self.fixture.active.exists())
        self.assertEqual(self.fixture.state.read_bytes(), before)
        self.assertEqual(self.marker.read_bytes(), marker, 'precheck renewed the marker')
        self.assertEqual(sum(call[0] == 'start' for call in self.calls()), 1)
        self.assertFalse(any(call[0] == 'stop' for call in self.calls()))

    def test_stuck_lock_exits_75_without_submission_at_five_seconds(self):
        before = self.fixture.state.read_bytes()
        marker = self.marker.read_bytes()
        command = self.fixture.hold_command()
        command[-1] = '--check'
        with (self.case.guest / 'state/lock').open('r+') as lock:
            fcntl.flock(lock, fcntl.LOCK_EX)
            process = self.fixture.start_hold(command)
            self.assertTrue(self.fixture.advance_waiter(process, 4_999_999_999),
                            'precheck expired before its five-second bound')
            self.assertFalse(self.fixture.advance_waiter(process, 5_000_000_001),
                             'precheck waited beyond its five-second bound')
            stdout, stderr = process.communicate(timeout=30)
        self.assertEqual((process.returncode, stdout, stderr), (75, 'lock-busy:no-submission\n', ''))
        self.assertEqual(self.fixture.state.read_bytes(), before)
        self.assertEqual(self.marker.read_bytes(), marker)
        self.assertFalse(self.fixture.request.exists())
        self.assertFalse(self.fixture.active.exists())
        self.assertFalse(any(call[0] in ('start', 'stop') for call in self.calls()))

    def test_marker_expiring_during_wait_is_a_distinct_closed_refusal(self):
        with (self.case.guest / 'state/lock').open('r+') as lock:
            fcntl.flock(lock, fcntl.LOCK_EX)
            process = self.start()
            self.assertTrue(self.fixture.advance_waiter(process, 3_000_000_000))
        self.assert_denied(process, stale=True)

    def test_marker_refreshed_by_lock_owner_is_validated_after_wait(self):
        with (self.case.guest / 'state/lock').open('r+') as lock:
            fcntl.flock(lock, fcntl.LOCK_EX)
            process = self.start()
            self.assertTrue(self.fixture.advance_waiter(process, 4_500_000_000))
            # Model a healthy monitor publishing its fresh marker under lock.
            self.fixture.fresh_marker()
            marker = self.marker.read_bytes()
        stdout, stderr = process.communicate(timeout=30)
        self.assertEqual((process.returncode, stdout, stderr), (0, '', ''))
        self.assertTrue(self.fixture.active.exists())
        self.assertEqual(self.marker.read_bytes(), marker)

    def test_revocation_published_during_wait_still_vetoes(self):
        with (self.case.guest / 'state/lock').open('r+') as lock:
            fcntl.flock(lock, fcntl.LOCK_EX)
            process = self.start()
            self.assertTrue(self.fixture.advance_waiter(process, 1_250_000_000))
            self.fixture.request.write_text(json.dumps('e' * 64))
            self.fixture.request.chmod(0o600)
        self.assert_denied(process)
        self.assertTrue(self.fixture.request.exists())

    def test_monitor_veto_during_wait_is_not_reopened(self):
        with (self.case.guest / 'state/lock').open('r+') as lock:
            fcntl.flock(lock, fcntl.LOCK_EX)
            process = self.start()
            self.assertTrue(self.fixture.advance_waiter(process, 1_250_000_000))
            data = self.fixture.record()
            data['phase'] = 'VETO'
            self.fixture.state.write_text(json.dumps(data))
            self.marker.unlink()
        self.assert_denied(process)

    def test_worker_consumption_during_wait_still_vetoes(self):
        with (self.case.guest / 'state/lock').open('r+') as lock:
            fcntl.flock(lock, fcntl.LOCK_EX)
            process = self.start()
            self.assertTrue(self.fixture.advance_waiter(process, 1_250_000_000))
            self.case.sample(1, ['301'])
        self.assert_denied(process)

    def test_status_staleness_keeps_existing_alert(self):
        self.case.set_admission_time(13_000_000_000)
        result = self.case.invoke('--status', allowed=(1,))
        self.assertIn('ALERT: admission HELD/UNKNOWN', result.stderr)
        self.assertEqual(self.fixture.record()['phase'], 'RELEASED')


class StartLockContract(unittest.TestCase):
    def test_precheck_has_start_timeout_headroom(self):
        # systemd permits ExecStart= reset followed by a replacement value.
        unit = configparser.ConfigParser(interpolation=None, strict=False)
        unit.read_string(hardening.source_text('30-admission.conf'))
        service = unit['Service']
        self.assertEqual(service.get('TimeoutStartSec'), '60')
        self.assertEqual(service['Restart'], 'no')
        # Three existing check subprocesses have ten-second timeouts. Five
        # seconds of lock wait leaves 25 seconds for remaining startup work.
        self.assertLess(5 + 3 * 10, admission.seconds(service['TimeoutStartSec']))
        self.assertIn('timeout 90 pct exec "$VMID" -- systemctl start -- "$GUEST_SERVICE"',
                      hardening.source_text('host-admission.sh'))


class StartLockMutations(unittest.TestCase):
    def test_precheck_wait_and_freshness_guards(self):
        original = hardening.source_text('admission.py')
        mutants = [
            ('ordinary-deadline', 'CHECK_LOCK_WAIT_SECONDS = 5.0', 'CHECK_LOCK_WAIT_SECONDS = 0.25',
             'test_once_only_start_outwaits_normal_monitor_collision'),
            ('short-bound', 'CHECK_LOCK_WAIT_SECONDS = 5.0', 'CHECK_LOCK_WAIT_SECONDS = 4.0',
             'test_stuck_lock_exits_75_without_submission_at_five_seconds'),
            ('long-bound', 'CHECK_LOCK_WAIT_SECONDS = 5.0', 'CHECK_LOCK_WAIT_SECONDS = 6.0',
             'test_stuck_lock_exits_75_without_submission_at_five_seconds'),
            ('unselected-bound', "check=args == ['--check']", 'check=False',
             'test_once_only_start_outwaits_normal_monitor_collision'),
            ('expired-authority', 'if age < 0 or age > MAX_AGE_NS:', 'if False:',
             'test_marker_expiring_during_wait_is_a_distinct_closed_refusal'),
            ('false-unknown-alert', "raise StaleMarker('admission marker stale')",
             "raise ValueError('admission marker stale')",
             'test_marker_expiring_during_wait_is_a_distinct_closed_refusal'),
            ('discard-veto', "                    data['phase'] = 'VETO'",
             "                    data['phase'] = 'RELEASED'",
             'test_marker_expiring_during_wait_is_a_distinct_closed_refusal'),
            ('skip-validation', '                check()', '                pass',
             'test_worker_consumption_during_wait_still_vetoes'),
        ]
        for name, needle, replacement, method in mutants:
            with self.subTest(mutant=name):
                self.assertEqual(original.count(needle), 1)
                changed = original.replace(needle, replacement)
                compile(changed, 'admission.py', 'exec')
                result = unittest.TestResult()
                result.failfast = True
                with mock.patch.dict(hardening.SOURCE_CACHE, {'admission.py': changed}):
                    StartLock(method).run(result)
                self.assertEqual(result.errors, [], 'harness errors do not kill mutants')
                self.assertTrue(result.failures, 'start-lock mutant survived')


if __name__ == '__main__':
    unittest.main()
