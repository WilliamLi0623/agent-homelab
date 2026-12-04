"""W11b offline one-job/drain model. Never calls real systemd, PVE or GitHub."""
import contextlib
import fcntl
import io
import json
import os
from pathlib import Path
import subprocess
import threading
import time
import unittest
from unittest import mock

import test_runner_admission as admission
import test_runner_hardening as hardening
from runner_test_clock import script_clock, set_time


class DrainGuest(unittest.TestCase):
    def setUp(self):
        self.case = admission.AdmissionGuest()
        self.case.setUp()
        self.addCleanup(self.case.doCleanups)

    def start_job(self):
        case = self.case
        case.release()
        case.active = True
        case.count, case.workers = 1, ['301']

    def test_first_worker_drains_and_exit_closes(self):
        self.start_job()
        case = self.case
        for _ in range(8):
            case.gate.monitor()
            case.now += 500_000_000
            self.assertTrue(case.active, 'the authorized job was cancelled')
            self.assertEqual(case.record()['phase'], 'RELEASED')
        self.assertEqual(case.record().get('job'), 1, 'first observation was not consumed')
        case.workers = []
        case.gate.monitor()
        self.assertFalse(case.active, 'Listener kept polling after the authorized job')
        self.assertEqual(case.record()['phase'], 'VETO')
        self.assertEqual(case.record()['stop'], 'CLOSED')
        case.gate.monitor()
        self.assertEqual(sum(c[0] == 'stop' for c in case.commands), 1)

    def test_second_worker_and_counter_regression_veto(self):
        self.start_job()
        case = self.case
        case.gate.monitor()
        case.count, case.workers = 2, ['302']
        case.gate.monitor()
        self.assertFalse(case.active, 'detectable second assignment was allowed')
        self.assertEqual(case.record()['phase'], 'VETO')

    def test_second_worker_before_monitor_observed_first(self):
        self.start_job()
        case = self.case
        case.count, case.workers = 2, ['302']
        case.gate.monitor()
        self.assertFalse(case.active, 'second assignment before first monitor observation was allowed')
        self.assertEqual(case.record()['phase'], 'VETO')

    def test_consumed_job_cannot_return_to_clean_or_restart(self):
        self.start_job()
        case = self.case
        case.gate.monitor()
        with self.assertRaises(ValueError):
            case.gate.check()
        case.count, case.workers = 0, []
        case.gate.monitor()
        self.assertFalse(case.active, 'counter regression renewed the job allowance')

    def test_uncertainty_during_first_job_still_vetoes(self):
        self.start_job()
        case = self.case
        case.gate.monitor()
        case.clean = False
        case.gate.monitor()
        self.assertFalse(case.active)
        self.assertEqual(case.record()['phase'], 'VETO')

    def test_missed_short_job_closes_without_renewing(self):
        case = self.case
        case.release()
        case.active = True
        case.count = 1
        case.gate.monitor()
        self.assertFalse(case.active)
        self.assertEqual(case.record()['phase'], 'VETO')

    def test_failed_empty_unit_is_stopped_but_not_releasable(self):
        case = self.case
        case.unit_overrides.update(ActiveState='failed', Result='exit-code')
        self.assertTrue(case.gate.stopped('runner-test.service'))
        with self.assertRaises(ValueError): case.release()
        with contextlib.redirect_stdout(io.StringIO()) as output:
            case.invoke('--status')
        self.assertEqual(output.getvalue(), 'held-unreconciled:' + case.session + '\n')
        case.gate.monitor()
        self.assertEqual(case.record()['stop'], 'CLOSED')
        self.assertFalse(any(c[0] == 'stop' for c in case.commands), 'stop hides unreconciled failure')
        # Model separately intent-logged operator reset-failed; no automatic repair.
        case.unit_overrides.update(ActiveState='inactive', Result='success')
        case.release()

    def test_stop_proof_rejects_main_child_job_and_ambiguous_state(self):
        case = self.case
        for values in (dict(MainPID='25'), dict(ControlPID='26'), dict(Job='7'),
                       dict(ActiveState='deactivating'), dict(ControlGroup='/missing-synthetic'),
                       dict(MainPID=''), dict(ActiveState='failed', MainPID='25')):
            with self.subTest(values=values):
                case.unit_overrides = values
                try:
                    stopped = case.gate.stopped('runner-test.service')
                except (OSError, ValueError):
                    stopped = False
                self.assertFalse(stopped, 'ambiguous/live unit counted as stopped')

    def test_cgroup_descendants_must_be_empty(self):
        case = self.case
        root = case.base / 'cgroup'
        group = root / 'runner-test.service'
        group.mkdir(parents=True)
        case.gate.CGROUP_ROOT = root
        case.unit_overrides['ControlGroup'] = '/runner-test.service'
        events = group / 'cgroup.events'
        events.write_text('populated 0\nfrozen 0\n')
        self.assertTrue(case.gate.stopped('runner-test.service'))
        for body in ('populated 1\nfrozen 0\n', 'frozen 0\n', 'populated 0\npopulated 1\n'):
            events.write_text(body)
            self.assertFalse(case.gate.stopped('runner-test.service'))

    def test_enabled_boot_and_failed_result_refuse_release(self):
        case = self.case
        for values in (dict(UnitFileState='enabled'), dict(UnitFileState='enabled-runtime'),
                       dict(UnitFileState='static'), dict(Result='exit-code')):
            with self.subTest(values=values):
                case.unit_overrides = values
                with self.assertRaises(ValueError): case.release()
                with contextlib.redirect_stdout(io.StringIO()) as output:
                    case.invoke('--status')
                self.assertEqual(output.getvalue(), 'held-unreconciled:' + case.session + '\n')

    def test_all_operations_wait_for_short_lock_collision(self):
        case = self.case
        # --status is lock-free (audit F4); StatusLockFree covers it.
        operations = [('--session', 'runner-test.service', 'clean-synthetic'),
                      ('--monitor',), ('--release', case.session, case.token, '1'),
                      ('--check',), ('--hold',)]
        for args in operations:
            with self.subTest(args=args):
                sleeping = threading.Event()
                resume = threading.Event()
                finished = threading.Event()
                errors = []
                sleeps = 0
                def sleep(seconds):
                    nonlocal sleeps
                    sleeps += 1
                    if sleeps == 1:
                        case.now += 60_000_000
                        return
                    # A second positive deadline check must occur while the
                    # owner still holds the lock, after the logical collision.
                    sleeping.set()
                    if not resume.wait(30):
                        raise AssertionError('lock owner did not release')
                def worker():
                    try:
                        with contextlib.redirect_stdout(io.StringIO()): case.invoke(*args)
                    except BaseException as error:
                        errors.append(error)
                    finally:
                        finished.set()
                with mock.patch.object(case.gate.time, 'sleep', sleep):
                    try:
                        with case.gate.locked():
                            thread = threading.Thread(target=worker)
                            thread.start()
                            deadline = time.monotonic() + 30
                            while not sleeping.is_set() and not finished.is_set():
                                self.assertLess(time.monotonic(), deadline, 'no contention handshake')
                                finished.wait(.01)
                    finally:
                        resume.set()
                        thread.join(30)
                self.assertFalse(thread.is_alive())
                self.assertTrue(sleeping.is_set(), 'operation did not retry the held lock')
                self.assertEqual(errors, [], 'routine lock collision failed an operation')


class DrainContract(unittest.TestCase):
    def test_listener_direct_once_and_no_restart(self):
        text = hardening.source_text('30-admission.conf')
        self.assertIn('ExecStart=\nExecStart=/<runner-install>/bin/Runner.Listener run --once\n', text)
        self.assertIn('Restart=no', text)
        self.assertNotIn('ExecStart=/runsvc.sh', text)

    def test_deployment_and_acceptance_contract(self):
        text = (hardening.ROOT / 'docs/runbooks/runner-reset-egress.md').read_text()
        for phrase in ('W11b', 'BOUNDED CLOSURE', 'DISABLED', 'NEWEST',
                       'systemctl reset-failed', 'run --once', 'known upstream race',
                       'authorized job completes', 'no job is cancelled',
                       'SNAPSHOT=', 'systemctl show -p ActiveState -p Job'):
            with self.subTest(phrase=phrase): self.assertTrue(phrase in ' '.join(text.split()), phrase)


class DrainWitness(unittest.TestCase):
    def setUp(self):
        self.case = hardening.WitnessBehavior()
        self.case.setUp()
        self.addCleanup(self.case.doCleanups)

    def test_reappearing_worker_pid_consumes_another_observation(self):
        case = self.case
        case.scan_fixture("    return set() if _fixture_attempts == 2 else {'301'}", sleeps=3)
        result = case.run_witness()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual((case.state / 'jobs-seen').read_text(), '2\n')

    def test_observation_publishes_counter_and_worker_together(self):
        case = self.case
        case.fixed_progress_clock()
        daemon = case.start_ready()
        result = case.run_witness('--read-observation', 'clean-synthetic')
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(json.loads(result.stdout), dict(generation='1', count=0, workers=[]))
        case.worker(301)
        case.await_condition(lambda: json.loads((case.state / 'observation').read_text())['workers'] == ['301'],
                             'Worker observation not committed')
        result = case.run_witness('--read-observation', 'clean-synthetic')
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(json.loads(result.stdout), dict(generation='1', count=1, workers=['301']))
        self.assertNotEqual(case.run_witness('--read-admission', 'clean-synthetic').returncode, 0)
        case.remove_worker(301)
        case.await_condition(lambda: json.loads((case.state / 'observation').read_text())['workers'] == [],
                             'Worker exit observation not committed')
        result = case.run_witness('--read-observation', 'clean-synthetic')
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(json.loads(result.stdout), dict(generation='1', count=1, workers=[]))
        daemon.terminate()
        daemon.communicate(timeout=5)

    def test_first_counter_publication_collision_waits_for_atomic_sample(self):
        case = self.case
        case.put('generation', '1\n')
        case.put('jobs-seen', '1\n')
        case.put('observer-active', '1\n')
        old = dict(generation='1', count=0, workers=[], scanned=case.now)
        case.put('observation', json.dumps(old) + '\n')
        # Deterministically pause the reader after opening the old atomic sample,
        # then publish its matching counter=1 successor. This is ordinary writer
        # progress, not a gap, and must not cancel the first job.
        original = case.script.read_text()
        injected = """
_real_read = read
_read_count = 0
def read(name):
    global _read_count
    value = _real_read(name)
    if name == 'observation':
        _read_count += 1
        if _read_count == 1:
            write('observation', json.dumps(dict(generation='1', count=1, workers=['301'],
                                                scanned=time.monotonic_ns())) + '\\n')
    return value
"""
        case.script.write_text(original.replace('try:\n    baseline_mode', injected + '\ntry:\n    baseline_mode'))
        result = case.run_witness('--read-observation', 'clean-synthetic')
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(json.loads(result.stdout)['count'], 1)

    def test_publication_order_is_independent_of_synced_write_latency(self):
        # Force the reviewed failure instead of hoping the filesystem is slow.
        # This is host latency, not simulated witness/publication time.
        case = self.case
        body = case.script.read_text()
        needle = 'def write(name, value):'
        self.assertEqual(body.count(needle), 1)
        case.script.write_text(body.replace(needle, needle + '''
    if name == 'observation':
        __import__('time').sleep(.15)'''))
        self.test_first_counter_publication_collision_waits_for_atomic_sample()

    def test_publication_timeout_refuses_before_late_successor(self):
        case = self.case
        for name, value in (('generation', '1\n'), ('jobs-seen', '1\n'),
                            ('observer-active', '1\n')):
            case.put(name, value)
        case.put('observation', json.dumps(dict(generation='1', count=0, workers=[],
                                                scanned=case.now)) + '\n')
        # Repair at 105 ms, just AFTER the production 100 ms cap. A mutant
        # without the cap returns success and fails an assertion, never hangs.
        injected = '''
_real_read = read
def read(name):
    if name == 'observation':
        with (state.parent / 'publication-times').open('a') as log:
            log.write(str(time.monotonic_ns()) + '\\n')
        if time.monotonic_ns() >= 10_105_000_000:
            write('observation', json.dumps(dict(generation='1', count=1,
                  workers=['301'], scanned=time.monotonic_ns())) + '\\n')
    return _real_read(name)
'''
        body = case.script.read_text()
        case.script.write_text(body.replace('try:\n    baseline_mode', injected + '\ntry:\n    baseline_mode'))
        result = case.run_witness('--read-observation', 'clean-synthetic')
        self.assertNotEqual(result.returncode, 0, result.stdout)
        self.assertIn('observation publication stalled', result.stderr)
        self.assertEqual(result.stdout, '')
        stamps = (case.base / 'publication-times').read_text().splitlines()
        self.assertEqual(int(stamps[0]), 10_000_000_000)
        self.assertEqual(int(stamps[-1]), 10_100_000_000)

    def test_observation_rejects_gap_stale_dead_and_torn_sample(self):
        case = self.case
        for damage in ('valid', 'gap', 'stale', 'dead', 'counter', 'generation', 'baseline', 'workers'):
            with self.subTest(damage=damage):
                case.put('generation', '1\n')
                case.put('jobs-seen', '1\n')
                case.put('observer-active', '1\n')
                case.put('clean-baseline', 'clean-synthetic\n0\n')
                (case.state / 'gap').unlink(missing_ok=True)
                stamp = case.now
                sample = dict(generation='1', count=1, workers=['301'], scanned=stamp)
                if damage == 'gap': case.put('gap', '1\n')
                if damage == 'stale': sample['scanned'] -= 3_000_000_000
                if damage == 'counter': case.put('jobs-seen', '2\n')
                if damage == 'generation': case.put('observer-active', '2\n')
                if damage == 'baseline': case.put('clean-baseline', 'other\n0\n')
                if damage == 'workers': sample['workers'] = ['301', '302']
                case.put('observation', json.dumps(sample) + '\n')
                result = case.run_witness('--read-observation', 'clean-synthetic',
                                          WITNESS_SERVICE_STATE='inactive' if damage == 'dead' else 'active')
                self.assertEqual(result.returncode == 0, damage == 'valid', result.stderr)


class DrainHost(unittest.TestCase):
    def setUp(self):
        self.case = hardening.ResetBehavior()
        self.case.setUp()
        self.addCleanup(self.case.doCleanups)

    def authorize(self):
        case = self.case
        token, session, generation = 'c' * 64, 'a' * 64, '1'
        # W11c binds drain authority to the runner account as well as its path.
        receipt = ('vmid=900001\nsnapshot=clean-synthetic\nhostname=example.invalid\n'
                   'service=runner-test.service\nrunner_dir=/opt/runner\n'
                   f'runner_uid={os.getuid() or 1001}\n'
                   f'session={session}\ngeneration={generation}\nrelease={token}\n')
        for prefix in ('release-', 'completed-'):
            path = case.state / (prefix + token)
            path.write_text(receipt)
            path.chmod(0o600)
        pct = case.bin / 'pct'
        text = pct.read_text().replace("print('released:' + release.read_text() if release.exists() else 'held:' + session)",
                                      f"print('running:{session}:{token}:{generation}')")
        pct.write_text(text)

    def test_host_waits_for_bound_authorized_job_without_stop_or_pending(self):
        self.authorize()
        result, calls = self.case.run_case('busy')
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(self.case.mutations(calls), [], 'host cancelled the authorized first job')
        self.assertFalse((self.case.state / 'pending').exists())
        self.assertFalse((self.case.state / 'dirty-busy').exists())

    def test_host_read_lock_timeout_does_not_invent_a_veto(self):
        self.authorize()
        pct = self.case.bin / 'pct'
        pct.write_text(pct.read_text().replace("elif action == '--status':", "elif action == '--status':\n            print('lock-busy:no-submission')\n            sys.exit(75)"))
        result, calls = self.case.run_case('busy')
        self.assertEqual(result.returncode, 75)
        self.assertEqual(self.case.mutations(calls), [])
        self.assertFalse((self.case.state / 'pending').exists())
        self.assertFalse((self.case.state / 'admission-veto').exists())

    def test_transport_exit_75_is_uncertainty_without_helper_receipt(self):
        self.authorize()
        pct = self.case.bin / 'pct'
        pct.write_text(pct.read_text().replace("elif action == '--status':", "elif action == '--status':\n            sys.exit(75)"))
        result, calls = self.case.run_case('busy')
        self.assertNotEqual(result.returncode, 0)
        self.assertTrue(self.case.mutations(calls), 'transport uncertainty was mistaken for lock contention')
        self.assertTrue((self.case.state / 'admission-veto').exists())

    def test_job_exit_closes_before_idle_sleep(self):
        self.authorize()
        (self.case.bin / 'sleep').write_text(
            '#!/bin/bash\nprintf "idle-sleep\\n" >> "$RUNNER_CASE/events"\n')
        _, calls = self.case.run_case()
        stops = self.case.mutations(calls)
        self.assertTrue(stops)
        events = (self.case.base / 'events').read_text().splitlines()
        stop = next(i for i, event in enumerate(events) if '--hold' in event)
        self.assertNotIn('idle-sleep', events[:stop], 'finished job left admission open during idle wait')

    def test_unbound_running_claim_does_not_bypass_closure(self):
        self.authorize()
        for path in self.case.state.glob('release-*'): path.unlink()
        result, calls = self.case.run_case('busy')
        self.assertTrue(self.case.mutations(calls), 'missing host authority was trusted')

    def test_host_requires_runner_uid_in_both_receipts(self):
        uid = os.getuid() or 1001
        for prefix in ('release-', 'completed-'):
            for replacement in ('', f'runner_uid={uid + 1}\n'):
                with self.subTest(receipt=prefix, runner_uid=replacement):
                    self.case.fresh()
                    self.authorize()
                    path, = self.case.state.glob(prefix + '*')
                    receipt = path.read_text()
                    self.assertIn(f'runner_uid={uid}\n', receipt)
                    path.write_text(receipt.replace(f'runner_uid={uid}\n', replacement))
                    result, calls = self.case.run_case('busy')
                    self.assertNotEqual(result.returncode, 0)
                    self.assertEqual(self.case.mutations(calls), [
                        ['exec', '900001', '--', '/usr/bin/python3', '-I', '-S',
                         '/usr/local/lib/homelab-runner/admission.py', '--hold']],
                        'an unbound runner UID authorized draining')
                    self.assertTrue((self.case.state / 'admission-veto').exists())

    def test_host_refuses_unreconciled_restored_unit(self):
        pct = self.case.bin / 'pct'
        pct.write_text(pct.read_text().replace("else 'held:' + session)",
                                             "else ('held-unreconciled:' if (base / 'restored').exists() else 'held:') + session)"))
        result, calls = self.case.run_case()
        self.assertNotEqual(result.returncode, 0)
        self.assertFalse(any('--release' in call for call in calls))


class DrainTimeline(unittest.TestCase):
    """Actual guest CLI and host scripts, with only platform boundaries faked."""
    def setUp(self):
        self.case = hardening.ResetBehavior()
        self.case.setUp()
        self.addCleanup(self.case.doCleanups)
        self.base = base = self.case.base
        self.guest = guest = base / 'guest'
        guest.mkdir(mode=0o700)
        for name in ('state', 'runtime'):
            (guest / name).mkdir(mode=0o700)
        config = guest / 'admission.conf'
        config.write_text('GUEST_SERVICE=runner-test.service\nSNAPSHOT=clean-synthetic\n')
        config.chmod(0o600)
        self.gate = gate = guest / 'admission.py'
        witness = guest / 'witness'
        witness.write_text("""#!/usr/bin/python3
import json, pathlib, sys
base = pathlib.Path(__file__).parent
sample = json.loads((base / 'sample').read_text())
if (base / 'witness-fault').exists(): sys.exit(2)
if sys.argv[2] != 'clean-synthetic': sys.exit(2)
if sys.argv[1] == '--read-counter': print(sample['count'])
elif sys.argv[1] == '--read-admission':
    if sample['count'] or sample['workers']: sys.exit(2)
    print(sample['generation'])
elif sys.argv[1] == '--read-observation': print(json.dumps(sample))
else: sys.exit(99)
""")
        witness.chmod(0o755)
        self.ctl = ctl = guest / 'systemctl'
        ctl.write_text("""#!/usr/bin/python3
import json, pathlib, subprocess, sys, time
base = pathlib.Path(__file__).parent
args = sys.argv[1:]
with (base / 'calls').open('a') as log: log.write(json.dumps(args) + '\\n')
active = base / 'active'
sample = json.loads((base / 'sample').read_text())
if args[0] == 'stop':
    record = json.loads((base / 'state/admission.json').read_text())
    assert record['phase'] in ('VETO', 'HELD') and record['stop'] == 'UNKNOWN'
    assert not (base / 'runtime/admissible').exists()
    if sample['workers']: (base / 'cancelled').touch()
    active.unlink(missing_ok=True)
elif args[0] == 'show':
    time.sleep(.015)  # Fake transport latency; the safety clock does not advance.
    state = 'active' if active.exists() else 'inactive'
    fields = dict(ActiveState=state, Job='', MainPID='0', ControlPID='0',
                  ControlGroup='', UnitFileState='disabled', Result='success')
    if (base / 'unit-overrides').exists():
        fields.update(json.loads((base / 'unit-overrides').read_text()))
    if '--value' in args: print(state)
    else:
        for key, value in fields.items():
            if key in args: print(key + '=' + value)
elif args[0] == 'start':
    result = subprocess.run(['/usr/bin/python3', '-I', '-S', str(base / 'admission.py'), '--check'])
    if result.returncode: sys.exit(result.returncode)
    active.touch()
elif args[0] == 'is-active':
    if '--quiet' not in args: print('active' if active.exists() else 'inactive')
    sys.exit(0 if active.exists() else 3)
else: sys.exit(99)
""")
        ctl.chmod(0o755)
        body = hardening.source_text('admission.py')
        replacements = [
            ("STATE = Path('/var/lib/homelab-runner-admission')", f'STATE = Path({str(guest / "state")!r})'),
            ("RUNTIME = Path('/run/homelab-runner-admission')", f'RUNTIME = Path({str(guest / "runtime")!r})'),
            ("CONFIG = Path('/etc/homelab-runner/admission.conf')", f'CONFIG = Path({str(config)!r})'),
            ("WITNESS = '/usr/local/lib/homelab-runner/job-witness.sh'", f'WITNESS = {str(witness)!r}'),
            ('ROOT_UID = ROOT_GID = 0', 'ROOT_UID, ROOT_GID = os.getuid(), os.getgid()'),
            ('*, boundary=None', f'*, boundary=Path({str(base)!r})'),
            ('if os.geteuid() != 0:', 'if False:'),
            ("['/usr/bin/systemctl', *args]", f'[{str(ctl)!r}, *args]')]
        for before, after in replacements:
            self.assertIn(before, body)
            body = body.replace(before, after)
        gate.write_text(body)
        self.admission_clock()
        self.sample(0, [])
        self.invoke('--boot')
        # Freeze exactly the initial HELD/disabled/zero disk state. The fake
        # platform restores these bytes on rollback, rather than manufacturing
        # a dirty first reset or preserving the previous live admission record.
        (guest / 'captured-admission').write_bytes((guest / 'state/admission.json').read_bytes())
        (guest / 'captured-sample').write_bytes((guest / 'sample').read_bytes())
        pct = self.case.bin / 'pct'
        body = pct.read_text()
        # A stopped fake guest cannot execute timer callbacks. Serialize fake
        # power transitions with in-flight monitor calls, as guest shutdown
        # does, while host admission calls still race the running monitor.
        body = body.replace('command = args[0]', """command = args[0]
if command in ('shutdown', 'rollback', 'start'):
    import fcntl
    power = (base / 'power.lock').open('a')
    fcntl.flock(power, fcntl.LOCK_EX)
""")
        insertion = f"""
    import subprocess
    guest = pathlib.Path({str(guest)!r})
    if sub[0] == '/usr/bin/python3':
        sys.exit(subprocess.run(['/usr/bin/python3', '-I', '-S', {str(gate)!r}, *sub[4:]]).returncode)
    if sub[0].endswith('/job-witness.sh'):
        sys.exit(subprocess.run([{str(witness)!r}, *sub[1:]]).returncode)
    if sub[:1] == ['systemctl'] and sub[-1] == 'runner-test.service':
        sys.exit(subprocess.run([{str(ctl)!r}, *sub[1:]]).returncode)
    if sub[:3] == ['/bin/bash', '-p', '-c']:
        print('busy' if (guest / 'external-worker').exists() or json.loads((guest / 'sample').read_text())['workers'] else 'absent')
        sys.exit(0)
"""
        body = body.replace('    sub = args[3:]', '    sub = args[3:]\n' + insertion)
        body = body.replace("    (base / 'restored').touch()", f"""
    (base / 'restored').touch()
    guest = pathlib.Path({str(guest)!r})
    (guest / 'state/admission.json').write_bytes((guest / 'captured-admission').read_bytes())
    (guest / 'sample').write_bytes((guest / 'captured-sample').read_bytes())
    for path in (guest / 'runtime').iterdir(): path.unlink()
    (guest / 'state/revoke-request').unlink(missing_ok=True)
""")
        body = body.replace("    (base / 'state').write_text('stopped' if scenario == 'start-stopped' else 'running')", f"""
    (base / 'state').write_text('running')
    import subprocess
    guest = pathlib.Path({str(guest)!r})
    (guest / 'sample').write_text(json.dumps(dict(generation='1', count=0, workers=[])))
    sys.exit(subprocess.run(['/usr/bin/python3', '-I', '-S', {str(gate)!r}, '--boot']).returncode)
""")
        pct.write_text(body)

    def sample(self, count, workers):
        temporary = self.guest / 'sample.next'
        temporary.write_text(json.dumps(dict(generation='1', count=count, workers=workers)))
        temporary.replace(self.guest / 'sample')

    def admission_clock(self):
        """Control admission deadlines, not subprocess/timer scheduling.

        The composed timeline tests ordering, not a machine's ability to run
        Python/fake systemctl within 250 ms or refresh a marker within 2 s.
        All CLI processes share this clock; real flock and durable writes stay
        in use. Dedicated deadline tests advance it while the lock is held.
        """
        if hasattr(self, 'clock'):
            return
        self.clock = self.guest / 'clock'
        self.set_admission_time(10_000_000_000)
        self.gate.write_text(script_clock(self.gate.read_text(), 'TOKEN = re.compile', self.clock))

    def set_admission_time(self, now):
        set_time(self.guest / 'clock', now)

    def await_record(self, predicate, errors=()):
        deadline = time.monotonic() + 30
        while True:
            record = json.loads((self.guest / 'state/admission.json').read_text())
            self.assertFalse(errors, errors)
            if predicate(record):
                return record
            self.assertLess(time.monotonic(), deadline, record)
            time.sleep(.01)

    def invoke(self, *args, allowed=(0,)):
        with contextlib.ExitStack() as stack:
            if args == ('--monitor',):
                lock = stack.enter_context((self.base / 'power.lock').open('a'))
                fcntl.flock(lock, fcntl.LOCK_EX)
                state = self.base / 'state'
                if state.exists() and state.read_text() != 'running':
                    return subprocess.CompletedProcess(args, 0, '', '')
            result = subprocess.run(['/usr/bin/python3', '-I', '-S', str(self.gate), *args],
                                    text=True, capture_output=True,
                                    timeout=30)
        self.assertIn(result.returncode, allowed, result.stderr)
        return result

    def host(self):
        # This watchdog bounds the composed fake transport, not admission.
        result, calls = self.case.run_case(timeout=60)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertFalse((self.case.state / 'pending').exists())
        return calls

    def baseline_command(self, mode, snapshot='clean-synthetic'):
        return subprocess.run(
            ['bash', str(self.base / 'runner-reset.sh'), mode, '--confirm-baseline', snapshot],
            env=dict(os.environ, RUNNER_CASE=str(self.base)),
            text=True, capture_output=True, timeout=60)

    def bootstrap(self):
        for mode in ('--record-baseline', '--bootstrap-release'):
            result = self.baseline_command(mode)
            self.assertEqual(result.returncode, 0, result.stderr)
        self.assertFalse((self.case.state / 'pending').exists())

    def test_clean_boot_requires_explicit_bootstrap(self):
        # Review R1 reproduction: normal timer ticks must keep this captured
        # zero/disabled/HELD baseline closed, with no injected dirty counter.
        for _ in range(3):
            self.invoke('--monitor')
            self.assertEqual(self.case.mutations(self.host()), [])
            record = json.loads((self.guest / 'state/admission.json').read_text())
            self.assertEqual((record['phase'], record['stop']), ('HELD', 'CLOSED'))
            self.assertFalse((self.guest / 'active').exists())
        session = record['session']
        self.bootstrap()
        record = json.loads((self.guest / 'state/admission.json').read_text())
        self.assertEqual(record['phase'], 'RELEASED')
        self.assertEqual(record['session'], session, 'bootstrap must use the current generation')
        self.assertTrue((self.guest / 'active').exists())

    def test_whole_timeline_with_monitor_and_host_concurrently(self):
        # Keep actual CLI/flock contention and the completion-relative timer,
        # but do not confuse test-host starvation with a healthy observation.
        # Real deadline exhaustion and stale-marker closure are tested below.
        self.admission_clock()
        period = admission.seconds(admission.unit_config(
            'homelab-runner-admission-monitor.timer')['Timer']['OnUnitInactiveSec'])
        done = threading.Event()
        errors = []
        def monitor():
            while not done.is_set():
                try: self.invoke('--monitor', allowed=(0, 75))
                except BaseException as error:
                    errors.append(error)
                    return
                done.wait(period)
        thread = threading.Thread(target=monitor)
        thread.start()
        try:
            # Start from the actual clean/disabled/HELD capture. Only the
            # explicit operator bootstrap may supply its first release.
            self.bootstrap()
            for iteration in range(12):
                self.host()
                record = json.loads((self.guest / 'state/admission.json').read_text())
                self.assertEqual(record['phase'], 'RELEASED', 'spurious VETO during host calls')
                self.invoke('--session', 'runner-test.service', 'clean-synthetic')
                self.invoke('--status')
                self.invoke('--check')
                self.sample(1, ['301'])
                self.await_record(lambda data: data['job'] == 1, errors)
                self.host()  # Busy authorized job must defer without a latch.
                self.assertTrue((self.guest / 'active').exists(),
                                (iteration, (self.guest / 'state/admission.json').read_text(), errors))
                self.assertFalse((self.guest / 'cancelled').exists())
                self.sample(1, [])
                if iteration % 2: (self.guest / 'active').unlink()  # --once natural exit
                self.await_record(lambda data: data['phase'] == 'VETO' and data['stop'] == 'CLOSED', errors)
                self.assertFalse((self.guest / 'active').exists())
                commands = [json.loads(line) for line in (self.guest / 'calls').read_text().splitlines()]
                stops = sum(c[0] == 'stop' for c in commands)
                self.invoke('--hold')
                self.invoke('--monitor', allowed=(0, 75))
                again = [json.loads(line) for line in (self.guest / 'calls').read_text().splitlines()]
                self.assertEqual(sum(c[0] == 'stop' for c in again), stops, 'resubmitted stop')
            self.host()
        finally:
            done.set()
            thread.join(30)
        self.assertFalse(thread.is_alive())
        self.assertEqual(errors, [])
        self.assertFalse((self.case.state / 'pending').exists())

    def test_lock_timeout_is_nonmutating_but_stale_monitor_alerts(self):
        self.admission_clock()
        attempt = self.guest / 'lock-attempt'
        body = self.gate.read_text()
        needle = '                fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)'
        self.assertEqual(body.count(needle), 1)
        self.gate.write_text(body.replace(needle,
            f'                Path({str(attempt)!r}).touch()\n' + needle))

        def exhaust(args, now):
            # Wait for the real flock attempt before advancing past its actual
            # operation-specific deadline. Interpreter startup/CPU pressure consume none
            # of the freshness budget in this oracle.
            self.set_admission_time(now)
            attempt.unlink(missing_ok=True)
            process = subprocess.Popen(['/usr/bin/python3', '-I', '-S', str(self.gate), *args],
                                       text=True, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
            try:
                deadline = time.monotonic() + 10
                while not attempt.exists():
                    self.assertIsNone(process.poll(), 'CLI exited before attempting its lock')
                    self.assertLess(time.monotonic(), deadline, 'no flock attempt')
                    time.sleep(.005)
                wait_ns = 5_000_000_001 if args[0] in ('--check', '--release') else 250_000_001
                self.set_admission_time(now + wait_ns)
                stdout, stderr = process.communicate(timeout=10)
                return process.returncode, stdout, stderr
            finally:
                if process.poll() is None:
                    process.kill()
                process.communicate(timeout=10)

        session = json.loads((self.guest / 'state/admission.json').read_text())['session']
        self.invoke('--release', session, 'd' * 64, '1')
        (self.guest / 'active').touch()
        before = (self.guest / 'state/admission.json').read_bytes()
        marker = self.guest / 'runtime/admissible'
        original_marker = marker.read_bytes()
        with (self.guest / 'state/lock').open('r+') as lock:
            fcntl.flock(lock, fcntl.LOCK_EX)
            for args in (('--monitor',), ('--check',),
                         ('--session', 'runner-test.service', 'clean-synthetic'),
                         ('--release', session, 'd' * 64, '1')):
                self.assertEqual(exhaust(args, 10_000_000_000), (75, 'lock-busy:no-submission\n', ''))
                self.assertEqual((self.guest / 'state/admission.json').read_bytes(), before)
                self.assertEqual(marker.read_bytes(), original_marker)
                self.assertFalse((self.guest / 'state/revoke-request').exists())
                self.assertTrue((self.guest / 'active').exists())
        # The next tick retries successfully after ordinary contention; it
        # neither consumes another release nor submits a stop. (The release
        # case waited 5 s on this shared clock; resume at the ordinary bound.)
        self.set_admission_time(10_250_000_001)
        self.invoke('--monitor')
        self.assertEqual((self.guest / 'state/admission.json').read_bytes(), before)
        self.assertTrue((self.guest / 'active').exists())
        calls = [json.loads(line) for line in (self.guest / 'calls').read_text().splitlines()]
        self.assertFalse(any(c[0] == 'stop' for c in calls))
        with (self.guest / 'state/lock').open('r+') as lock:
            fcntl.flock(lock, fcntl.LOCK_EX)
            # Beyond two seconds, this is no longer lock-only contention.
            # The failure handler must be requested, without mutating unlocked.
            self.assertEqual(exhaust(('--monitor',), 13_000_000_000)[0], 1)
            self.assertEqual((self.guest / 'state/admission.json').read_bytes(), before)
        self.invoke('--monitor')
        record = json.loads((self.guest / 'state/admission.json').read_text())
        self.assertEqual((record['phase'], record['stop'], record['job'], record['revoke']),
                         ('VETO', 'CLOSED', 0, ''))
        self.assertFalse((self.guest / 'active').exists())
        self.assertFalse(marker.exists())
        self.invoke('--monitor')
        calls = [json.loads(line) for line in (self.guest / 'calls').read_text().splitlines()]
        self.assertEqual(sum(c[0] == 'stop' for c in calls), 1, 'stale closure resubmitted stop')
        self.assertEqual(admission.unit_config('homelab-runner-admission-monitor.service')
                         ['Service']['SuccessExitStatus'], '75')

    def test_delayed_monitor_reproduces_stale_veto_without_revocation(self):
        # Reproduce the reported job=0/VETO/CLOSED/revoke='' state without a
        # scheduler race: a three-second delay legitimately expires the marker
        # even though this fixture's witness stub is always fresh.
        self.admission_clock()
        session = json.loads((self.guest / 'state/admission.json').read_text())['session']
        self.invoke('--release', session, 'd' * 64, '1')
        (self.guest / 'active').touch()
        self.sample(1, ['301'])
        self.set_admission_time(13_000_000_000)
        self.invoke('--monitor')
        record = json.loads((self.guest / 'state/admission.json').read_text())
        self.assertEqual((record['phase'], record['stop'], record['job'], record['revoke']),
                         ('VETO', 'CLOSED', 0, ''))
        self.assertTrue((self.guest / 'cancelled').exists())
        self.assertFalse((self.guest / 'active').exists())

    def test_detectable_second_assignment_is_cancelled_and_latched(self):
        self.bootstrap()
        self.sample(1, ['301'])
        self.invoke('--monitor')
        self.assertFalse((self.guest / 'cancelled').exists())
        self.sample(2, ['302'])
        self.invoke('--monitor')
        self.assertTrue((self.guest / 'cancelled').exists())
        self.assertEqual(json.loads((self.guest / 'state/admission.json').read_text())['phase'], 'VETO')


DRAIN_MUTANTS = [
    ('first-job-cancel', 'admission.py', "if sample['count'] >= 2 or", "if sample['count'] >= 1 or",
     'DrainGuest', 'test_first_worker_drains_and_exit_closes'),
    ('second-job-allowed', 'admission.py', "if sample['count'] >= 2 or", 'if False or',
     'DrainGuest', 'test_second_worker_before_monitor_observed_first'),
    ('forget-consumption', 'admission.py', "data['job'] = 1", "data['job'] = 0",
     'DrainGuest', 'test_first_worker_drains_and_exit_closes'),
    ('post-job-poll', 'admission.py', "if not sample['workers']:", 'if False:',
     'DrainGuest', 'test_first_worker_drains_and_exit_closes'),
    ('consumed-start', 'admission.py', "if (data['job'] or sample['count'] != 0 or witness(snapshot) != data['generation'] or",
     'if (False or', 'DrainGuest', 'test_consumed_job_cannot_return_to_clean_or_restart'),
    ('failed-never-stopped', 'admission.py', "not in ('inactive', 'failed')", "not in ('inactive',)",
     'DrainGuest', 'test_failed_empty_unit_is_stopped_but_not_releasable'),
    ('mainpid-ignored', 'admission.py', "fields['MainPID'] != '0' or", 'False or',
     'DrainGuest', 'test_stop_proof_rejects_main_child_job_and_ambiguous_state'),
    ('childpid-ignored', 'admission.py', "fields['ControlPID'] != '0'", 'False',
     'DrainGuest', 'test_stop_proof_rejects_main_child_job_and_ambiguous_state'),
    ('populated-ignored', 'admission.py', "and 'populated 0' in events", 'and True',
     'DrainGuest', 'test_cgroup_descendants_must_be_empty'),
    ('enabled-release', 'admission.py', "return (fields['UnitFileState'] == 'disabled' and", 'return (True and',
     'DrainGuest', 'test_enabled_boot_and_failed_result_refuse_release'),
    ('unreconciled-release', 'admission.py', "fields['Result'] == 'success' and stopped_state(fields)", 'stopped_state(fields)',
     'DrainGuest', 'test_enabled_boot_and_failed_result_refuse_release'),
    ('no-lock-wait', 'admission.py', 'LOCK_WAIT_SECONDS = 0.25', 'LOCK_WAIT_SECONDS = 0',
     'DrainGuest', 'test_all_operations_wait_for_short_lock_collision'),
    ('short-lock-wait', 'admission.py', 'LOCK_WAIT_SECONDS = 0.25', 'LOCK_WAIT_SECONDS = 0.05',
     'DrainGuest', 'test_all_operations_wait_for_short_lock_collision'),
    ('contention-veto', 'admission.py', '    return 75', '    return 1',
     'DrainTimeline', 'test_lock_timeout_is_nonmutating_but_stale_monitor_alerts'),
    ('stale-marker-renewal', 'admission.py', 'if age < 0 or age > MAX_AGE_NS:', 'if False:',
     'DrainTimeline', 'test_delayed_monitor_reproduces_stale_veto_without_revocation'),
    ('host-cancels-first', 'runner-reset.sh', 'if admission_authorized; then printf authorized;', 'if false; then printf authorized;',
     'DrainHost', 'test_host_waits_for_bound_authorized_job_without_stop_or_pending'),
    ('host-exit-idle', 'runner-reset.sh',
     '    if [[ $dirty == authorized ]]; then\n        dirty=dirty\n        admission_close\n    fi',
     '    if [[ $dirty == authorized && $sample == $IDLE_SECONDS ]]; then\n        dirty=dirty\n        admission_close\n    fi',
     'DrainHost', 'test_job_exit_closes_before_idle_sleep'),
    ('host-read-contention', 'host-admission.sh', '            exit 75', '            return 1',
     'DrainHost', 'test_host_read_lock_timeout_does_not_invent_a_veto'),
    ('transport-contention-confusion', 'host-admission.sh', ' && $result == lock-busy:no-submission', '',
     'DrainHost', 'test_transport_exit_75_is_uncertainty_without_helper_receipt'),
    ('host-unbound-drain', 'host-admission.sh', '[[ -f $file && ! -L $file ]] || return 1',
     '[[ -f $file && ! -L $file ]] || return 0',
     'DrainHost', 'test_unbound_running_claim_does_not_bypass_closure'),
    ('host-receipt-uid', 'host-admission.sh', ' && $(cat -- "$file") == "$receipt"', '',
     'DrainHost', 'test_host_requires_runner_uid_in_both_receipts'),
    ('pid-reuse', 'job-witness.sh', '                    seen.intersection_update(found)\n', '',
     'DrainWitness', 'test_reappearing_worker_pid_consumes_another_observation'),
    ('publication-race', 'job-witness.sh', 'if time.monotonic() >= deadline:', 'if True:',
     'DrainWitness', 'test_first_counter_publication_collision_waits_for_atomic_sample'),
    ('publication-unbounded', 'job-witness.sh', 'if time.monotonic() >= deadline:', 'if False:',
     'DrainWitness', 'test_publication_timeout_refuses_before_late_successor'),
    ('observation-stale', 'job-witness.sh', 'if age < 0 or age > MAX_SCAN_NS:', 'if False:',
     'DrainWitness', 'test_observation_rejects_gap_stale_dead_and_torn_sample'),
    ('observation-torn', 'job-witness.sh', "if counter() != sample['count'] or read('observation') != raw:", 'if False:',
     'DrainWitness', 'test_observation_rejects_gap_stale_dead_and_torn_sample'),
    ('once-removed', '30-admission.conf', ' run --once', ' run',
     'DrainContract', 'test_listener_direct_once_and_no_restart'),
]


class DrainMutations(unittest.TestCase):
    def test_drain_guards(self):
        for name, source, needle, replacement, suite, method in DRAIN_MUTANTS:
            with self.subTest(mutant=name):
                original = hardening.source_text(source)
                # Two age checks include the legacy counter reader.
                self.assertEqual(original.count(needle), 2 if name == 'observation-stale' else 1)
                changed = original.replace(needle, replacement)
                if source.endswith('.py'): compile(changed, source, 'exec')
                elif source.endswith('.sh'):
                    result = subprocess.run(['bash', '-n'], input=changed, text=True, capture_output=True)
                    self.assertEqual(result.returncode, 0, result.stderr)
                    if source == 'job-witness.sh':
                        compile(changed.split("<<'PYTHON'\n", 1)[1].rsplit('\nPYTHON', 1)[0], source, 'exec')
                outcome = unittest.TestResult()
                outcome.failfast = True
                with mock.patch.dict(hardening.SOURCE_CACHE, {source: changed}):
                    globals()[suite](method).run(outcome)
                self.assertEqual(outcome.errors, [], 'harness errors do not kill mutants')
                self.assertTrue(outcome.failures, 'surviving drain mutant')
        print(f'Drain mutants: {len(DRAIN_MUTANTS)} exercised', flush=True)


if __name__ == '__main__':
    unittest.main()
