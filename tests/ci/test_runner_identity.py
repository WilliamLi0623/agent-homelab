"""Hermetic process identity regressions; no live /proc or platform mutations."""
import errno
import importlib.util
import os
from pathlib import Path
import re
import shutil
import stat
import subprocess
import sys
import time
import types
import unittest
from unittest import mock

import test_runner_hardening as hardening


# Test metadata only; changing this simulates a different process owner.
FIXTURE_UID = os.getuid()


class TransientExe(unittest.TestCase):
    def fixture(self):
        case = WorkerIdentity()
        case.setUp()
        self.addCleanup(case.doCleanups)
        return case

    def denial(self, target, failures=3, skip=0, after_read=lambda: None):
        original = os.readlink
        reads = []

        def readlink(path, *args, **kwargs):
            if Path(path) == target:
                reads.append(path)
                if len(reads) > skip and (failures is None or len(reads) <= skip + failures):
                    raise PermissionError(errno.EACCES, 'synthetic exe denial', str(path))
                value = original(path, *args, **kwargs)
                if len(reads) > skip:
                    after_read()
                return value
            return original(path, *args, **kwargs)

        patch = mock.patch.object(os, 'readlink', readlink)
        patch.start()
        self.addCleanup(patch.stop)
        return reads

    def site(self, name):
        case = self.fixture()
        if name.startswith('thread'):
            parent, child, thread = case.live_thread_group()
            target, skip = thread, int(name.endswith('resolution'))
        else:
            parent, child = case.worker_pair()
            target = parent if name.startswith('parent') else child
            skip = {'prefilter': 0, 'authentication': 1, 'resolution': 2}[name.split('-')[-1]]
        # Parent prefilter precedes child authentication, regardless of readdir order.
        original = os.listdir
        patch = mock.patch.object(os, 'listdir', lambda path: (
            sorted(original(path)) if path == case.proc else original(path)))
        patch.start()
        self.addCleanup(patch.stop)
        return case, child, target, skip

    sites = ('worker-prefilter', 'worker-authentication', 'worker-resolution',
             'parent-authentication', 'parent-resolution', 'thread-authentication',
             'thread-resolution')

    def test_unrelated_transient_exe_preserves_absence_and_worker(self):
        for busy in (False, True):
            with self.subTest(busy=busy):
                case = self.fixture()
                unrelated = case.process('101', case.binary)
                found = {case.worker_pair()[1].name} if busy else set()
                module = case.helper()
                elapsed, clock = case.retry_clock(module)
                reads = self.denial(unrelated / 'exe')
                self.assertEqual(module.workers(), found)
                self.assertEqual(len(reads), 4)
                self.assertAlmostEqual(elapsed[0], .015)
                self.assertEqual(clock.sleep.call_count, 3)

    def test_transient_at_every_exe_read_including_resolution(self):
        for name in self.sites:
            with self.subTest(site=name):
                case, child, target, skip = self.site(name)
                module = case.helper()
                elapsed, _ = case.retry_clock(module)
                self.denial(target / 'exe', skip=skip)
                self.assertEqual(module.workers(), {child.name})
                self.assertAlmostEqual(elapsed[0], .015)

    def test_persistent_denial_at_every_site_exhausts_shared_bound(self):
        for name in self.sites:
            with self.subTest(site=name):
                case, _, target, skip = self.site(name)
                module = case.helper()
                elapsed, clock = case.retry_clock(module)
                self.denial(target / 'exe', failures=None, skip=skip)
                with self.assertRaises(PermissionError) as error:
                    module.workers()
                self.assertEqual(error.exception.errno, errno.EACCES)
                self.assertAlmostEqual(elapsed[0], .05)
                self.assertTrue(all(0 < call.args[0] <= .005 for call in clock.sleep.call_args_list))

    def test_persistent_denial_real_clock_is_bounded(self):
        case = self.fixture()
        entry = case.process('101', case.binary)
        module = case.helper()
        self.denial(entry / 'exe', failures=None)
        started = time.monotonic()
        with self.assertRaises(PermissionError):
            module.workers()
        elapsed = time.monotonic() - started
        self.assertGreaterEqual(elapsed, .045)
        self.assertLess(elapsed, .25)

    def test_disappearing_unreadable_entry_requires_existing_exit_proof(self):
        case = self.fixture()
        entry = case.process('101', case.binary)
        module = case.helper()
        elapsed, _ = case.retry_clock(module, lambda: shutil.rmtree(entry))
        self.denial(entry / 'exe', failures=1)
        with mock.patch.object(os, 'stat', wraps=os.stat) as stats:
            self.assertEqual(module.workers(), set())
        self.assertTrue(any(Path(call.args[0]) == entry for call in stats.call_args_list))
        self.assertAlmostEqual(elapsed[0], .005)

    def test_eacces_then_missing_exe_requires_complete_terminal_proof(self):
        case = self.fixture()
        entry = case.process('101', case.binary)
        module = case.helper()
        case.retry_clock(module, lambda: case.terminal_group(entry))
        self.denial(entry / 'exe', failures=1)
        with mock.patch.object(module, 'terminal_group', wraps=module.terminal_group) as proof:
            self.assertEqual(module.workers(), set())
        proof.assert_called_once()

    def test_eacces_then_missing_exe_of_live_entry_is_not_exit(self):
        case = self.fixture()
        entry = case.process('101', case.binary)
        module = case.helper()
        elapsed, _ = case.retry_clock(module, lambda: (entry / 'exe').unlink(missing_ok=True))
        self.denial(entry / 'exe', failures=1)
        with self.assertRaisesRegex(ValueError, 'process still present'):
            module.workers()
        self.assertAlmostEqual(elapsed[0], .505)  # Existing exit budget is separate.

    def test_listener_disappearing_during_retry_does_not_prove_worker_exit(self):
        case, child, parent, skip = self.site('parent-authentication')
        module = case.helper()
        case.retry_clock(module, lambda: shutil.rmtree(parent))
        self.denial(parent / 'exe', failures=1, skip=skip)
        with self.assertRaisesRegex(ValueError, 'process still present'):
            module.workers()
        self.assertTrue(child.is_dir())

    def test_worker_exec_during_prefilter_wait_is_authenticated(self):
        case = self.fixture()
        _, child = case.worker_pair()
        link = child / 'exe'
        link.unlink()
        link.symlink_to(case.binary)
        module = case.helper()

        def exec_worker():
            link.unlink()
            link.symlink_to(case.install / 'bin/Runner.Worker')

        case.retry_clock(module, exec_worker)
        self.denial(link, failures=1)
        self.assertEqual(module.workers(), {child.name})

    def test_reuse_during_wait_or_successful_retry_is_refused_at_every_site(self):
        for name in self.sites:
            for moment in ('sleep', 'read'):
                with self.subTest(site=name, moment=moment):
                    case, _, target, skip = self.site(name)
                    module = case.helper()
                    record = target / 'stat'
                    saved = record.read_text()

                    def reuse():
                        record.write_text(saved.rstrip().rsplit(' ', 1)[0] + ' 999\n')

                    case.retry_clock(module, reuse if moment == 'sleep' else lambda: None)
                    self.denial(target / 'exe', failures=1, skip=skip,
                                after_read=reuse if moment == 'read' else lambda: None)
                    with self.assertRaisesRegex(ValueError, 'identity changed'):
                        module.workers()

    def test_unrelated_identity_change_during_prefilter_can_be_reclassified(self):
        for busy in (False, True):
            with self.subTest(busy=busy):
                case = self.fixture()
                entry = case.process('101', case.binary)
                found = {case.worker_pair()[1].name} if busy else set()
                module = case.helper()
                original = (entry / 'stat').read_text()
                def reuse():
                    (entry / 'stat').write_text(original.rstrip().rsplit(' ', 1)[0] + ' 999\n')
                case.retry_clock(module, reuse)
                self.denial(entry / 'exe', failures=1)
                self.assertEqual(module.workers(), found)

    def test_prefilter_reclassification_cannot_hide_worker_or_listener(self):
        for name in ('Runner.Worker', 'Runner.Listener'):
            with self.subTest(name=name):
                case = self.fixture()
                entry = case.process('101', case.binary)
                module = case.helper()
                original = (entry / 'stat').read_text()
                def reuse():
                    (entry / 'stat').write_text(original.rstrip().rsplit(' ', 1)[0] + ' 999\n')
                    (entry / 'exe').unlink()
                    (entry / 'exe').symlink_to(case.install / 'bin' / name)
                case.retry_clock(module, reuse)
                self.denial(entry / 'exe', failures=1)
                with self.assertRaisesRegex(ValueError, 'identity changed'):
                    module.workers()

    def test_prefilter_fresh_read_rejects_second_identity_change(self):
        for busy in (False, True):
            with self.subTest(busy=busy):
                case = self.fixture()
                entry = case.process('101', case.binary)
                if busy:
                    case.worker_pair()
                module = case.helper()
                record = entry / 'stat'
                prefix = record.read_text().rstrip().rsplit(' ', 1)[0]

                # First change enters the unclassified prefilter's fresh-read
                # path. The unrelated executable is then read across ANOTHER
                # incarnation change; it cannot establish absence or busy.
                case.retry_clock(module, lambda: record.write_text(prefix + ' 999\n'))
                reads = self.denial(entry / 'exe', failures=1,
                                    after_read=lambda: record.write_text(prefix + ' 1000\n'))
                with self.assertRaisesRegex(module.ProcessChanged, 'identity changed'):
                    module.workers()
                self.assertEqual(len(reads), 2)

    def test_many_entries_share_one_deadline_and_new_scan_gets_its_own(self):
        case = self.fixture()
        entries = [case.process(str(400 + i), case.binary) for i in range(40)]
        module = case.helper()
        elapsed, _ = case.retry_clock(module)
        original = os.readlink
        denied = set()

        def once_per_entry(path, *args, **kwargs):
            if Path(path).parent in entries and str(path) not in denied:
                denied.add(str(path))
                raise PermissionError(errno.EACCES, 'synthetic exe denial', str(path))
            return original(path, *args, **kwargs)

        with mock.patch.object(os, 'readlink', once_per_entry):
            for _ in range(2):
                denied.clear()
                started = elapsed[0]
                with self.assertRaises(PermissionError):
                    module.workers()
                self.assertGreater(len(denied), 1)
                self.assertAlmostEqual(elapsed[0] - started, .05)

    def test_other_exe_errors_are_not_retried(self):
        case = self.fixture()
        entry = case.process('101', case.binary)
        module = case.helper()
        _, clock = case.retry_clock(module)
        original = os.readlink
        for code in (errno.EPERM, errno.EIO):
            def denied(path, *args, **kwargs):
                if Path(path) == entry / 'exe':
                    raise OSError(code, 'synthetic non-EACCES failure', str(path))
                return original(path, *args, **kwargs)
            with self.subTest(errno=code), mock.patch.object(os, 'readlink', denied):
                with self.assertRaises(OSError) as error:
                    module.workers()
                self.assertEqual(error.exception.errno, code)
        clock.sleep.assert_not_called()

    def inject_denial(self, case, entry, persistent=False):
        helper = case.base / 'worker_identity.py'
        body = f'''
_original_readlink = os.readlink
_exe_reads = 0
def _fixture_readlink(path, *args, **kwargs):
    global _exe_reads
    if Path(path) == Path({str(entry / 'exe')!r}):
        _exe_reads += 1
        if {persistent!r} or _exe_reads <= 3:
            raise PermissionError(13, 'synthetic exe denial', str(path))
    return _original_readlink(path, *args, **kwargs)
os.readlink = _fixture_readlink
'''
        helper.write_text(helper.read_text().replace("if __name__ == '__main__':",
                                                    body + "\nif __name__ == '__main__':"))

    def test_probe_recovers_transient_and_refuses_persistent_denial(self):
        for busy, persistent, expected in ((False, False, 10), (True, False, 0),
                                           (True, True, 2)):
            with self.subTest(busy=busy, persistent=persistent):
                case = self.fixture()
                entry = case.process('101', case.binary)
                if busy:
                    case.worker_pair()
                self.inject_denial(case, entry, persistent)
                result = subprocess.run([sys.executable, '-I', '-S',
                                         str(case.base / 'worker_identity.py'), '--probe',
                                         str(case.install), str(os.getuid() or 1001)],
                                        capture_output=True, text=True, timeout=3)
                self.assertEqual(result.returncode, expected, result.stderr)
                if persistent:
                    self.assertIn('PermissionError:', result.stderr)
                    self.assertIn('REFUSE: Worker identity unavailable', result.stderr)

    def test_witness_recovers_transient_without_observation_gap(self):
        case = self.fixture()
        entry = case.process('101', case.binary)
        self.inject_denial(case, entry)
        witness = case.shared_witness()
        daemon = witness.start_ready()
        self.assertIsNone(daemon.poll())
        self.assertFalse((witness.state / 'gap').exists())
        self.assertEqual((witness.state / 'jobs-seen').read_text(), '0\n')


# Reader bodies from 999b222 (worker_identity.py blob d3a80f2).


def _base_incarnation(entry):
    # comm may contain spaces and closing parentheses. Fields after the final
    # ')' start at state; PPID and starttime distinguish reparenting/PID reuse.
    fields = (entry / 'stat').read_text().rsplit(')', 1)[1].split()
    return fields[1], fields[19]


def _base_terminal_record(entry):
    # Validate the fields used as exit evidence, including the PID/TID. As with
    # incarnation(), comm can contain spaces and closing parentheses.
    prefix, separator, tail = (entry / 'stat').read_text().rpartition(')')
    fields = tail.split()
    if (not separator or not prefix.startswith(entry.name + ' (') or
            len(fields) < 20 or len(fields[0]) != 1 or
            not re.fullmatch(r'[0-9]+', fields[1]) or
            not re.fullmatch(r'[0-9]+', fields[19])):
        raise ValueError('invalid terminal process record')
    return fields[0], fields[1], fields[19]


def _base_singleton_record(pid_prefix, fd):
    """Sample a terminal, single-thread leader, or leave the full proof to run."""
    # One bounded binary read: no TextIO buffering/decoding, EOF read or task
    # directory lookup. comm is arbitrary bytes (including ')' and newlines).
    # Offset zero restarts the proc seq_file on each call; proc_single_show
    # looks up the task from the inode's struct pid again. Keeping this fd
    # also prevents a recycled numeric PID from changing the proc inode.
    data = os.pread(fd, 4096, 0)
    if len(data) == 4096 or not data.endswith(b'\n'):
        raise ValueError('incomplete terminal process record')
    end = data.rfind(b')')
    # Only fields through starttime are used. Limit splitting the ignored
    # suffix, and keep the validated pin as bytes across the two samples.
    fields = data[end + 1:].split(None, 20)
    if (end < 0 or not data.startswith(pid_prefix, 0, end) or
            len(fields) < 20 or len(fields[0]) != 1 or
            not fields[1].isdigit() or not fields[19].isdigit() or
            not fields[17].isdigit()):
        raise ValueError('invalid terminal process record')
    if fields[0] in (b'Z', b'X') and fields[17] == b'1':
        return fields[0], fields[1], fields[19]
    return None


class WorkerIdentity(unittest.TestCase):
    def setUp(self):
        self.case = hardening.ResetBehavior()
        self.case.setUp()
        self.addCleanup(self.case.doCleanups)
        self.base = self.case.base
        self.proc = self.base / 'proc'
        self.proc.mkdir()
        helper, self.install = hardening.identity_fixture(self.base)
        self.config = self.base / 'identity.conf'
        self.binary = Path('/usr/bin/true')
        # Only this disposable helper copy uses a fixture process tree. The
        # shipped CLI/config/environment have no test override. Config trust
        # substitutions are shared with the existing witness fixtures.
        body = helper.read_text()
        self.assertIn("PROC = Path('/proc')", body)
        helper.write_text(body.replace("PROC = Path('/proc')",
                                       f'PROC = Path({str(self.proc)!r})'))
        pct = self.case.bin / 'pct'
        body = pct.read_text().replace("    if sub[:3] == ['/bin/bash', '-p', '-c']:", """    if sub[:3] == ['/bin/bash', '-p', '-c'] and scenario == 'identity-fixture':
        import subprocess
        sub = [s.replace('/usr/local/lib/homelab-runner/worker_identity.py', str(base / 'worker_identity.py')).replace('/opt/runner', str(base / 'runner')) for s in sub]
        sys.exit(subprocess.run(sub).returncode)
    if sub[:3] == ['/bin/bash', '-p', '-c']:""")
        pct.write_text(body)

    def process(self, pid, executable, parent='1', comm='Runner.Worker', start='100'):
        entry = self.proc / str(pid)
        entry.mkdir()
        # stat fields 3..22: state, PPID, 17 unused fields, starttime. A comm
        # containing ')' also exercises the scanner's final-parenthesis split.
        fields = ['S', str(parent)] + ['0'] * 17 + [str(start)]
        (entry / 'stat').write_text(f'{pid} ({comm}) ' + ' '.join(fields) + '\n')
        (entry / 'comm').write_text(comm + '\n')
        (entry / 'status').write_text(f'Name:\t{comm}\nUid:\t{FIXTURE_UID}\t{FIXTURE_UID}\t{FIXTURE_UID}\t{FIXTURE_UID}\n')
        (entry / 'exe').symlink_to(executable)
        return entry

    def lookalike(self):
        return self.process('101', Path(sys.executable).resolve())

    def worker_pair(self, wrong_parent=False, copied_worker=False):
        worker = self.install / 'bin/Runner.Worker'
        parent = self.install / 'bin/Runner.Listener'
        if copied_worker:
            worker = self.base / 'copy-worker'
            shutil.copy2(self.binary, worker)
        if wrong_parent:
            parent = self.binary
        parent_entry = self.process('201', parent, comm='Runner.Listener', start='90')
        child = self.process('202', worker, parent='201', comm='job ) name')
        return parent_entry, child

    def test_job_owned_same_comm_does_not_veto_reset(self):
        self.lookalike()
        result, calls = self.case.run_case('identity-fixture')
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual([a[0] for a in self.case.mutations(calls)], ['exec', 'shutdown', 'rollback', 'start', 'exec', 'exec'])

    def test_correct_executable_and_listener_parent_veto_without_shutdown(self):
        parent, child = self.worker_pair()
        result, calls = self.case.run_case('identity-fixture')
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn('idle=no', result.stderr)
        self.assertEqual(len(self.case.mutations(calls)), 1)
        self.assertFalse(any(c[0] in ('shutdown', 'rollback', 'start') for c in calls))
        self.assertTrue((parent / 'exe').exists())
        self.assertTrue((child / 'exe').exists())

    def test_wrong_parent_is_unknown(self):
        self.worker_pair(wrong_parent=True)
        self.assert_unknown_callers()

    def assert_unknown_callers(self):
        # Both entry points execute the same helper against this private tree.
        with self.assertRaises((OSError, ValueError)):
            self.helper().workers()
        result, calls = self.case.run_case('identity-fixture')
        self.assertNotEqual(result.returncode, 0, result.stderr)
        self.assertIn('Worker probe unknown', result.stderr)
        self.assertEqual(len(self.case.mutations(calls)), 1)
        self.assertFalse(any(c[0] in ('shutdown', 'rollback', 'start') for c in calls))
        witness = hardening.WitnessBehavior()
        witness.setUp()
        self.addCleanup(witness.doCleanups)
        body = witness.script.read_text().replace(str(witness.proc), str(self.proc))
        body = body.replace(str(witness.base / 'worker_identity.py'), str(self.base / 'worker_identity.py'))
        witness.script.write_text(body)
        daemon = witness.start_daemon()
        try:
            _, stderr = daemon.communicate(timeout=3)
        except subprocess.TimeoutExpired:
            self.fail('uncertain scan kept advertising witness readiness')
        self.assertNotEqual(daemon.returncode, 0, stderr)
        self.assertIn('REFUSE: witness', stderr)
        self.assertEqual(witness.notifications(), [])
        self.assertTrue((witness.state / 'observer-active').exists())
        self.assertFalse((witness.state / 'scan-progress').exists())
        witness.assert_dirty()
        baseline = witness.run_witness('--set-clean-baseline', 'clean-synthetic',
                                      'runner-test.service', '--confirm-runner-stopped',
                                      WITNESS_SERVICE_STATE='inactive')
        self.assertNotEqual(baseline.returncode, 0)
        self.assertTrue((witness.state / 'observer-active').exists())

    def test_listener_exit_reparents_worker_to_init_is_unknown(self):
        parent, child = self.worker_pair()
        self.assertEqual(self.helper().workers(), {child.name})
        shutil.rmtree(parent)
        self.process('1', self.binary, parent='0', comm='init')
        record = child / 'stat'
        record.write_text(record.read_text().replace(' S 201 ', ' S 1 '))
        self.assert_unknown_callers()

    def test_parent_disappears_mid_scan_is_unknown(self):
        parent, child = self.worker_pair()
        helper = self.base / 'worker_identity.py'
        # Inject ENOENT only when looking up lineage, after reading the Worker.
        # Stable across subprocesses; no race timing or ambient /proc required.
        body = helper.read_text().replace('parent_before = incarnation(parent)',
            "raise FileNotFoundError('synthetic parent exit')\n            parent_before = incarnation(parent)")
        helper.write_text(body)
        self.assert_unknown_callers()

    def test_missing_parent_is_unknown(self):
        parent, child = self.worker_pair()
        shutil.rmtree(parent)
        self.assert_unknown_callers()

    def test_witness_retains_dirty_state_after_authenticated_worker_loses_parent(self):
        witness = hardening.WitnessBehavior()
        witness.setUp()
        self.addCleanup(witness.doCleanups)
        witness.worker(202)
        daemon = witness.start_ready()
        witness.wait_count(1)
        child = witness.proc / '202'
        record = child / 'stat'
        record.write_text(record.read_text().replace(' S 99 ', ' S 1 '))
        shutil.rmtree(witness.proc / '99')
        try:
            _, stderr = daemon.communicate(timeout=3)
        except subprocess.TimeoutExpired:
            self.fail('witness accepted lost lineage after an authenticated scan')
        self.assertNotEqual(daemon.returncode, 0, stderr)
        self.assertTrue((child / 'exe').exists())
        self.assertTrue((witness.state / 'observer-active').exists())
        witness.assert_dirty()
        restarted = witness.start_daemon()
        try:
            restarted.communicate(timeout=3)
        except subprocess.TimeoutExpired:
            self.fail('restart accepted orphaned Worker')
        self.assertNotEqual(restarted.returncode, 0)
        self.assertEqual(witness.assert_dirty().stdout, 'observation-gap\n')

    def test_wrong_parent_and_different_executable_does_not_veto_reset(self):
        self.worker_pair(wrong_parent=True, copied_worker=True)
        result, calls = self.case.run_case('identity-fixture')
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertTrue(self.case.mutations(calls))

    def test_copy_elsewhere_does_not_veto_reset(self):
        self.worker_pair(copied_worker=True)
        result, calls = self.case.run_case('identity-fixture')
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertTrue(self.case.mutations(calls))

    def test_busy_fixture_reaches_tick_bound_stops_once_and_retains_unknown(self):
        parent, child = self.worker_pair()
        config = self.base / 'reset.conf'
        config.write_text(config.read_text() + 'DIRTY_BUSY_TICKS=2\n')
        first, calls = self.case.run_case('identity-fixture')
        self.assertEqual(first.returncode, 0, first.stderr)
        self.assertFalse((self.case.state / 'stuck').exists())
        second, calls = self.case.run_case('identity-fixture')
        self.assertNotEqual(second.returncode, 0)
        self.assertIn('STUCK', second.stderr)
        self.case.assert_single_stuck_stop(calls)
        self.assertFalse((self.case.state / 'pending').exists())
        self.assertIn('stop=CLOSED', (self.case.state / 'admission-veto').read_text())
        self.assertNotIn('managed runner inactive and Worker absent', second.stderr)
        self.assertEqual((self.case.state / 'stuck').stat().st_mode & 0o777, 0o600)
        self.assertEqual((self.case.state / 'dirty-busy').stat().st_mode & 0o777, 0o600)
        before = len(calls)
        third, calls = self.case.run_case('identity-fixture', mode='--status')
        self.assertNotEqual(third.returncode, 0)
        self.assertEqual(len(calls), before)
        self.assertTrue((parent / 'exe').exists())
        self.assertTrue((child / 'exe').exists())

    def helper(self):
        spec = importlib.util.spec_from_file_location('fixture_identity', self.base / 'worker_identity.py')
        module = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(module)
        return module

    def terminal_group(self, entry, state='Z', thread_state=None):
        record = entry / 'stat'
        record.write_text(record.read_text().replace(' S ', f' {state} ', 1))
        (entry / 'exe').unlink()
        leader = entry / 'task' / entry.name
        leader.mkdir(parents=True)
        (leader / 'stat').write_text(record.read_text())
        if thread_state is not None:
            thread = leader.parent / '303'
            thread.mkdir()
            (thread / 'stat').write_text(
                '303 (thread) ' + thread_state + ' 201 ' + '0 ' * 17 + '101\n')

    def shared_witness(self):
        witness = hardening.WitnessBehavior()
        witness.setUp()
        self.addCleanup(witness.doCleanups)
        body = witness.script.read_text().replace(str(witness.proc), str(self.proc))
        body = body.replace(str(witness.base / 'worker_identity.py'),
                            str(self.base / 'worker_identity.py'))
        witness.script.write_text(body)
        return witness

    def assert_terminal_callers(self):
        with self.subTest(caller='scanner'):
            try:
                found = self.helper().workers()
            except (OSError, ValueError, IndexError) as error:
                self.fail(f'terminal group prevented absence: {error}')
            self.assertEqual(found, set())
        with self.subTest(caller='reset'):
            result, calls = self.case.run_case('identity-fixture')
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual([a[0] for a in self.case.mutations(calls)],
                             ['exec', 'shutdown', 'rollback', 'start', 'exec', 'exec'])
        witness = self.shared_witness()
        with self.subTest(caller='baseline'):
            baseline = witness.run_witness('--set-clean-baseline', 'clean-synthetic',
                                          'runner-test.service', '--confirm-runner-stopped',
                                          WITNESS_SERVICE_STATE='inactive')
            self.assertEqual(baseline.returncode, 0, baseline.stderr)
        with self.subTest(caller='observer'):
            daemon = witness.start_ready()
            self.assertIsNone(daemon.poll())
            self.assertEqual((witness.state / 'jobs-seen').read_text(), '0\n')
            self.assertIn('READY=1', witness.notifications())

    def test_terminal_unrelated_zombie_allows_idle_reset_and_ready(self):
        self.process('201', self.install / 'bin/Runner.Listener')
        child = self.process('302', self.binary, parent='201')
        self.terminal_group(child)
        self.assert_terminal_callers()

    def test_terminal_worker_zombie_retained_by_listener_allows_idle(self):
        _, child = self.worker_pair()
        self.terminal_group(child, thread_state='Z')
        self.assert_terminal_callers()

    def test_terminal_dead_group_allows_idle(self):
        _, child = self.worker_pair()
        self.terminal_group(child, state='X', thread_state='X')
        self.assert_terminal_callers()

    def test_terminal_zombie_arriving_does_not_interrupt_observer(self):
        self.process('201', self.install / 'bin/Runner.Listener')
        witness = self.shared_witness()
        witness.fixed_progress_clock()  # Identity oracle; scan-gap timing has separate tests.
        daemon = witness.start_ready()
        # Assemble off-tree so the fixture itself cannot expose partial writes.
        original_proc = self.proc
        self.proc = self.base / 'staging'
        self.proc.mkdir()
        child = self.process('302', self.binary, parent='201')
        self.terminal_group(child)
        self.proc = original_proc
        before = witness.notifications().count('WATCHDOG=1')
        child.rename(self.proc / child.name)
        witness.await_condition(
            lambda: witness.notifications().count('WATCHDOG=1') >= before + 3,
            'terminal child stopped observer progress')
        self.assertIsNone(daemon.poll())
        self.assertEqual((witness.state / 'generation').read_text(), '1\n')
        self.assertFalse((witness.state / 'gap').exists())
        self.assertEqual(witness.run_witness('--read-counter', 'clean-synthetic').stdout, '0\n')

    def test_terminal_zombie_leader_with_live_thread_is_unknown(self):
        _, child = self.worker_pair()
        self.terminal_group(child, thread_state='S')
        self.assert_unknown_callers()

    def live_thread_group(self, executable=None, state='Z'):
        parent, child = self.worker_pair()
        self.terminal_group(child, state=state, thread_state='S')
        thread = child / 'task' / '303'
        (thread / 'exe').symlink_to(executable or self.install / 'bin/Runner.Worker')
        return parent, child, thread

    def assert_scan(self, module, expected):
        try:
            found = module.workers()
        except (OSError, ValueError) as error:
            self.fail(f'live thread executable was not authenticated: {error}')
        self.assertEqual(found, expected)

    def test_live_thread_unrelated_executable_is_absent(self):
        self.live_thread_group(self.binary)
        self.assert_scan(self.helper(), set())

    def test_live_thread_worker_with_listener_is_found(self):
        _, child, _ = self.live_thread_group(state='X')
        with mock.patch.object(subprocess, 'Popen', side_effect=OSError('synthetic fork failure')), \
                mock.patch.object(os, 'fork', side_effect=OSError('synthetic fork failure')):
            self.assert_scan(self.helper(), {child.name})

    def test_live_thread_lineage_and_deleted_binaries_are_unknown(self):
        parent, _, thread = self.live_thread_group()
        for link, target in ((parent / 'exe', self.binary),
                             (parent / 'exe', str(self.install / 'bin/Runner.Listener') + ' (deleted)'),
                             (thread / 'exe', str(self.install / 'bin/Runner.Worker') + ' (deleted)')):
            original = link.readlink()
            link.unlink()
            link.symlink_to(target)
            with self.subTest(target=target), self.assertRaises(ValueError):
                self.helper().workers()
            link.unlink()
            link.symlink_to(original)

    def test_live_thread_missing_exe_uses_bounded_budget(self):
        _, _, thread = self.live_thread_group()
        (thread / 'exe').unlink()
        module = self.helper()
        elapsed, clock = self.retry_clock(module)
        with self.assertRaises(ValueError):
            module.workers()
        self.assertGreater(clock.sleep.call_count, 0)
        self.assertAlmostEqual(elapsed[0], 0.5)

    def test_live_thread_disappearing_before_read_resnapshots(self):
        _, child, thread = self.live_thread_group()
        module = self.helper()
        elapsed, clock = self.retry_clock(module)
        original = os.readlink
        replacement = thread.parent / '304'
        def disappearing(path, *args, **kwargs):
            if Path(path) == thread / 'exe':
                thread.rename(replacement)
                record = replacement / 'stat'
                record.write_text(record.read_text().replace('303 (', '304 ('))
                raise FileNotFoundError('synthetic thread exit')
            return original(path, *args, **kwargs)
        with mock.patch.object(os, 'readlink', disappearing):
            self.assert_scan(module, {child.name})
        self.assertGreater(clock.sleep.call_count, 0)
        self.assertLess(elapsed[0], 0.5)

    def test_live_thread_reuse_is_unknown(self):
        # An unrelated executable must also be bracketed before allowing absence.
        _, child, thread = self.live_thread_group(self.binary)
        original = os.readlink
        for target in (thread, child):
            record = target / 'stat'
            saved = record.read_text()
            def reused(path, *args, **kwargs):
                value = original(path, *args, **kwargs)
                if Path(path) == thread / 'exe':
                    record.write_text(saved.rstrip().rsplit(' ', 1)[0] + ' 999\n')
                return value
            with self.subTest(target=target.name), mock.patch.object(os, 'readlink', reused):
                with self.assertRaises(ValueError):
                    self.helper().workers()
            record.write_text(saved)

    def test_live_thread_listing_changes_after_exe_read_are_retried(self):
        _, child, thread = self.live_thread_group()
        module = self.helper()
        elapsed, clock = self.retry_clock(module)
        original = os.readlink
        added = thread.parent / '304'
        def changed(path, *args, **kwargs):
            value = original(path, *args, **kwargs)
            if Path(path) == thread / 'exe' and not added.exists():
                shutil.copytree(thread, added, symlinks=True)
                record = added / 'stat'
                record.write_text(record.read_text().replace('303 (', '304 ('))
            return value
        with mock.patch.object(os, 'readlink', changed):
            self.assert_scan(module, {child.name})
        self.assertEqual(clock.sleep.call_count, 1)
        self.assertLess(elapsed[0], 0.5)

    def test_live_thread_worker_resolution_and_late_reuse_are_unknown(self):
        _, _, thread = self.live_thread_group()
        original = Path.resolve
        for fault in ('resolution', 'reuse'):
            record = thread / 'stat'
            saved = record.read_text()
            def changed(path, *args, **kwargs):
                value = original(path, *args, **kwargs)
                if path == thread / 'exe':
                    if fault == 'resolution':
                        return self.binary
                    record.write_text(saved.rstrip().rsplit(' ', 1)[0] + ' 999\n')
                return value
            with self.subTest(fault=fault), mock.patch.object(Path, 'resolve', changed):
                with self.assertRaises(ValueError):
                    self.helper().workers()
            record.write_text(saved)

    def test_live_thread_retry_rejects_reused_tid(self):
        _, _, thread = self.live_thread_group(self.binary)
        (thread / 'exe').unlink()
        record = thread / 'stat'
        saved = record.read_text()
        module = self.helper()
        def reuse():
            record.write_text(saved.rstrip().rsplit(' ', 1)[0] + ' 999\n')
            (thread / 'exe').symlink_to(self.binary)
        _, clock = self.retry_clock(module, reuse)
        with self.assertRaises(ValueError):
            module.workers()
        self.assertEqual(clock.sleep.call_count, 1)

    def test_live_thread_reads_another_available_exe(self):
        _, child, thread = self.live_thread_group()
        other = thread.parent / '304'
        shutil.copytree(thread, other, symlinks=True)
        record = other / 'stat'
        record.write_text(record.read_text().replace('303 (', '304 ('))
        module = self.helper()
        _, clock = self.retry_clock(module)
        original = os.readlink
        reads = []
        def first_missing(path, *args, **kwargs):
            if Path(path) in (thread / 'exe', other / 'exe'):
                reads.append(path)
                if len(reads) == 1:
                    raise ProcessLookupError('synthetic thread exit')
            return original(path, *args, **kwargs)
        with mock.patch.object(os, 'readlink', first_missing):
            self.assert_scan(module, {child.name})
        self.assertGreaterEqual(len(reads), 2)
        clock.sleep.assert_not_called()

    def test_live_thread_retry_budget_is_shared_with_mid_exit(self):
        _, child, thread = self.live_thread_group()
        (thread / 'exe').unlink()
        first = self.process('301', self.binary)
        (first / 'exe').unlink()
        module = self.helper()
        def first_exits():
            if elapsed[0] >= 0.3 and first.is_dir():
                shutil.rmtree(first)
        elapsed, _ = self.retry_clock(module, first_exits)
        original = os.listdir
        def ordered(path):
            if path == self.proc:
                return [first.name, child.name]
            return original(path)
        with mock.patch.object(os, 'listdir', ordered):
            with self.assertRaises(ValueError):
                module.workers()
        self.assertFalse(first.is_dir())
        self.assertAlmostEqual(elapsed[0], 0.5)

    def test_live_thread_exe_errors_propagate(self):
        _, _, thread = self.live_thread_group()
        original = os.readlink
        for code in (errno.EACCES, errno.EPERM, errno.EIO):
            error = OSError(code, 'synthetic thread exe failure')
            def denied(path, *args, **kwargs):
                if Path(path) == thread / 'exe':
                    raise error
                return original(path, *args, **kwargs)
            with self.subTest(errno=code), mock.patch.object(os, 'readlink', denied):
                with self.assertRaises(type(error)) as raised:
                    self.helper().workers()
                self.assertEqual(raised.exception.errno, code)

    def test_live_thread_unrelated_keeps_witness_loop_running(self):
        self.live_thread_group(self.binary)
        witness = self.shared_witness()
        witness.scan_fixture(sleeps=3)
        result = witness.run_witness()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(witness.attempts(), ['1', '2', '3'])
        self.assertEqual(witness.notifications(), ['READY=1'] + ['WATCHDOG=1'] * 3)
        self.assertEqual((witness.state / 'jobs-seen').read_text(), '0\n')
        self.assertFalse((witness.state / 'gap').exists())

    def test_terminal_tasks_with_nonterminal_leader_are_unknown(self):
        _, child = self.worker_pair()
        self.terminal_group(child)
        record = child / 'stat'
        record.write_text(record.read_text().replace(' Z ', ' S '))
        self.assert_unknown_callers()

    def test_terminal_task_leader_must_match_process_leader(self):
        _, child = self.worker_pair()
        self.terminal_group(child, thread_state='Z')
        leader = child / 'task' / child.name
        record = leader / 'stat'
        record.write_text(record.read_text().replace('100', '101'))
        self.assert_unknown_callers()
        shutil.rmtree(leader)
        self.assert_unknown_callers()

    def test_vanished_sibling_and_terminal_group_do_not_hide_live_worker(self):
        _, child = self.worker_pair()
        terminal = self.process('302', self.binary, parent='201')
        self.terminal_group(terminal)
        helper = self.base / 'worker_identity.py'
        code = '''
_fixture_listdir = os.listdir
def _with_vanished_sibling(path):
    entries = _fixture_listdir(path)
    if path == PROC:
        entries.insert(0, '404')
    return entries
import types as _fixture_types
os = _fixture_types.SimpleNamespace(**{name: getattr(os, name) for name in dir(os)})
os.listdir = _with_vanished_sibling
'''
        body = helper.read_text().replace('def workers(', code + '\n\ndef workers(', 1)
        helper.write_text(body.replace('proc = PROC if proc is None else proc',
                                       'proc = PROC if proc is None else Path(proc)'))
        self.assertEqual(self.helper().workers(), {child.name})
        result, calls = self.case.run_case('identity-fixture')
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn('idle=no', result.stderr)
        self.assertEqual(len(self.case.mutations(calls)), 1)
        self.assertFalse(any(c[0] in ('shutdown', 'rollback', 'start') for c in calls))
        witness = self.shared_witness()
        daemon = witness.start_ready()
        witness.wait_count(1)
        self.assertIsNone(daemon.poll())
        witness.assert_dirty()

    def inject_terminal_fault(self, fault):
        # OS boundary faults apply in the helper AND both caller subprocesses.
        # They are deterministic across scans, with no host /proc or timing race.
        helper = self.base / 'worker_identity.py'
        code = '''
_fixture_iterdir = Path.iterdir
_fixture_read_bytes = Path.read_bytes
_fixture_reads = {}
def _fault_iterdir(path):
    entries = list(_fixture_iterdir(path))
    if path.name == 'task':
        if FAULT == 'task-denied':
            raise PermissionError('synthetic task denial')
        if FAULT == 'listing':
            count = _fixture_reads.get(path, 0) + 1
            _fixture_reads[path] = count
            if count % 2 == 0:
                entries = [item for item in entries if item.name != '303']
    return iter(entries)
def _fault_read_bytes(path, *args, **kwargs):
    value = _fixture_read_bytes(path, *args, **kwargs)
    if path.name == 'stat' and path.parent.name == '202':
        if FAULT == 'stat-denied' and path.parent.parent.name == 'task':
            raise PermissionError('synthetic stat denial')
        if FAULT in ('starttime', 'starttime-once', 'late-starttime') and path.parent.parent.name != 'task':
            count = _fixture_reads.get(path, 0) + 1
            _fixture_reads[path] = count
            if ((FAULT in ('starttime', 'starttime-once') and count == 1) or
                    (FAULT == 'late-starttime' and count >= 3)):
                value = value.rstrip().rsplit(b' ', 1)[0] + f' {100 + count}\\n'.encode('ascii')
    if path.name == 'stat' and path.parent.name == '303':
        count = _fixture_reads.get(path, 0) + 1
        _fixture_reads[path] = count
        if FAULT == 'thread-starttime':
            value = value.rstrip().rsplit(b' ', 1)[0] + f' {101 + count}\\n'.encode('ascii')
        if FAULT == 'thread-live-second' and count % 2 == 0:
            value = value.replace(b' Z ', b' S ')
    return value
Path = type('FixturePath', (type(Path()),),
            {'iterdir': _fault_iterdir, 'read_bytes': _fault_read_bytes})
PROC = Path(PROC)
'''.replace('FAULT', repr(fault))
        body = helper.read_text().replace('def workers(', code + '\n\ndef workers(', 1)
        if fault == 'starttime':
            # Isolate the initial identity check on EVERY fresh scan, without
            # also changing the final read (which has a separate mutant).
            needle = '    worker, listener = identity(expected, expected_uid)'
            self.assertIn(needle, body)
            body = body.replace(needle, '    _fixture_reads.clear()\n' + needle)
        helper.write_text(body.replace('proc = PROC if proc is None else proc',
                                       'proc = PROC if proc is None else Path(proc)'))

    def test_terminal_unstable_task_listing_is_unknown(self):
        _, child = self.worker_pair()
        self.terminal_group(child, thread_state='Z')
        self.inject_terminal_fault('listing')
        self.assert_unknown_callers()

    def test_terminal_changed_leader_starttime_is_unknown(self):
        _, child = self.worker_pair()
        self.terminal_group(child)
        self.inject_terminal_fault('starttime')
        self.assert_unknown_callers()

    def test_terminal_changed_leader_with_live_unrelated_thread_is_unknown(self):
        # The all-terminal path also checks the leader pin at completion.
        # An unrelated live executable must still honor the initial pin before
        # the scanner can skip it without Worker-lineage authentication.
        self.live_thread_group(self.binary)
        self.inject_terminal_fault('starttime')
        self.assert_unknown_callers()

    def test_terminal_transient_leader_change_allows_complete_rescan(self):
        _, child = self.worker_pair()
        self.terminal_group(child)
        self.inject_terminal_fault('starttime-once')
        witness = self.shared_witness()
        witness.scan_fixture()
        result = witness.run_witness()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn('ValueError: terminal process identity changed during scan', result.stderr)
        self.assertEqual(witness.attempts(), ['1', '2'])
        self.assertEqual((witness.state / 'jobs-seen').read_text(), '0\n')
        self.assertEqual(witness.notifications(), ['READY=1', 'WATCHDOG=1'])

    def test_terminal_changed_thread_starttime_is_unknown(self):
        _, child = self.worker_pair()
        self.terminal_group(child, thread_state='Z')
        self.inject_terminal_fault('thread-starttime')
        self.assert_unknown_callers()

    def test_terminal_leader_rechecked_after_task_reads(self):
        _, child = self.worker_pair()
        self.terminal_group(child)
        self.inject_terminal_fault('late-starttime')
        self.assert_unknown_callers()

    def test_terminal_second_thread_read_must_be_terminal(self):
        _, child = self.worker_pair()
        self.terminal_group(child, thread_state='Z')
        self.inject_terminal_fault('thread-live-second')
        self.assert_unknown_callers()

    def test_terminal_incomplete_or_denied_evidence_is_unknown(self):
        _, child = self.worker_pair()
        self.terminal_group(child, thread_state='Z')
        helper = self.base / 'worker_identity.py'
        original = helper.read_text()
        for fault in ('task-denied', 'stat-denied'):
            helper.write_text(original)
            with self.subTest(fault=fault):
                self.inject_terminal_fault(fault)
                self.assert_unknown_callers()
        helper.write_text(original)
        task = child / 'task'
        thread_stat = task / '303' / 'stat'
        original_stat = thread_stat.read_text()
        for bad in ('', 'garbage', '303 (thread) Z',
                    original_stat.replace('101', 'invalid'),
                    original_stat.replace('303 (', '999 (')):
            with self.subTest(stat=bad):
                thread_stat.write_text(bad)
                self.assert_unknown_callers()
        thread_stat.unlink()
        self.assert_unknown_callers()
        shutil.rmtree(task / child.name)
        shutil.rmtree(task / '303')
        self.assert_unknown_callers()  # Empty task list is not proof.
        task.rmdir()
        self.assert_unknown_callers()  # Missing task directory is not proof.

    def test_identity_fixture_never_enumerates_host_proc(self):
        module = self.helper()
        original = os.listdir

        def fixture_only(path):
            self.assertNotEqual(Path(path), Path('/proc'), 'test scanned host processes')
            return original(path)

        with mock.patch.object(os, 'listdir', fixture_only):
            self.assertEqual(module.workers(), set())

    def test_identity_config_and_binary_aliases_fail_closed(self):
        module = self.helper()
        good = self.config.read_text()
        for bad in ('', 'garbage\n', good + good, good + 'BOGUS=x\n',
                    'RUNNER_DIR=relative\n', good.replace('/runner', '/../runner'),
                    good.rstrip('\n'), good.replace('/runner', '//runner')):
            with self.subTest(config=bad), self.assertRaises(ValueError):
                self.config.write_text(bad)
                module.identity()
        self.config.write_text(good)
        with self.assertRaises(ValueError):
            module.identity('/opt/wrong-runner')
        self.config.chmod(0o644)
        with self.assertRaises(ValueError):
            module.identity()
        self.config.chmod(0o600)
        original = self.base / 'original-config'
        self.config.rename(original)
        self.config.symlink_to(original)
        with self.assertRaises(ValueError):
            module.identity()
        self.config.unlink()
        original.rename(self.config)
        worker = self.install / 'bin/Runner.Worker'
        worker.unlink()
        worker.symlink_to(self.binary)
        with self.assertRaises(ValueError):
            module.identity()
        worker.unlink()
        shutil.copy2(self.binary, worker)
        directory = self.install / 'bin'
        directory.rename(self.install / 'real-bin')
        directory.symlink_to(self.install / 'real-bin')
        with self.assertRaises(ValueError):
            module.identity()

    def proc_iteration_witness(self, error, persistent=False):
        witness = self.shared_witness()
        # Keep each error variant's helper and read log private. Only the proc
        # iterator fails: the real scanner must authenticate the yielded Worker
        # before requesting the next entry, outside its per-entry handlers.
        helper = witness.base / 'worker_identity.py'
        witness.script.write_text(witness.script.read_text().replace(
            str(self.base / 'worker_identity.py'), str(helper)))
        injection = """
_original_workers, _original_identity = workers, identity
_original_listdir = os.listdir
_scan_number = 0
def identity(expected=None, expected_uid=None):
    with (Path(__file__).parent / 'identity-reads').open('a') as log:
        log.write('read\\n')
    return _original_identity(expected, expected_uid)
def _scan_entries(path):
    if path != PROC:
        return _original_listdir(path)
    def entries():
        yield '201'
        yield '202' if _scan_number == 1 else '203'
        if PERSISTENT or _scan_number == 1:
            raise SCAN_ERROR
    return entries()
import types as _fixture_types
os = _fixture_types.SimpleNamespace(**{name: getattr(os, name) for name in dir(os)})
os.listdir = _scan_entries
def workers(expected=None, proc=None):
    global _scan_number
    _scan_number += 1
    return _original_workers(expected, proc=PROC)
""".replace('PERSISTENT', repr(persistent)).replace('SCAN_ERROR', repr(error))
        helper.write_text((self.base / 'worker_identity.py').read_text().replace(
            "if __name__ == '__main__':", injection + "\nif __name__ == '__main__':"))
        witness.scan_fixture("""    assert not (state.parent / 'notifications').exists()
    assert not (state / 'scan-progress').exists()
    assert (state / 'jobs-seen').read_text() == '0\\n'
    _fixture_ns += 200_000_000""")
        return witness

    def test_witness_retry_discards_partial_scan_and_revalidates_config(self):
        self.worker_pair()
        self.process('203', self.install / 'bin/Runner.Worker', parent='201')
        # The next scan sees a different Worker. Neither a false zero nor the
        # union of the partial and complete PID sets may be recorded.
        for code in (errno.ENOENT, errno.EIO):
            error = OSError(code, 'synthetic proc iteration failure')
            with self.subTest(error=type(error).__name__):
                witness = self.proc_iteration_witness(error)
                result = witness.run_witness()
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertIn(f'{type(error).__name__}: {error}', result.stderr)
                self.assertEqual(witness.attempts(), ['1', '2'])
                self.assertEqual((witness.base / 'identity-reads').read_text().splitlines(),
                                 ['read', 'read', 'read'])  # Retry plus successful scan-end revalidation.
                self.assertEqual((witness.state / 'jobs-seen').read_text(), '1\n')
                self.assertEqual(witness.notifications(), ['READY=1', 'WATCHDOG=1'])
                self.assertFalse((witness.state / 'gap').exists())
                self.assertEqual((witness.state / 'scan-progress').read_text(),
                                 '1\n10000000000\n')

    def test_witness_persistent_proc_iteration_failure_refuses_without_disclosure(self):
        self.worker_pair()
        self.process('203', self.install / 'bin/Runner.Worker', parent='201')
        environment_content = 'synthetic-private-environment-canary'
        file_content = 'synthetic-private-proc-file-canary'
        (self.proc / '202' / 'environ').write_text(file_content)
        for code in (errno.ENOENT, errno.EIO):
            error = OSError(code, 'synthetic proc iteration failure')
            with self.subTest(error=type(error).__name__):
                witness = self.proc_iteration_witness(error, persistent=True)
                witness.env['WITNESS_SYNTHETIC_SECRET'] = environment_content
                result = witness.run_witness()
                witness.assert_scan_refused(result)
                self.assertEqual(witness.attempts(), ['1', '2', '3'])
                self.assertEqual((witness.base / 'identity-reads').read_text().splitlines(),
                                 ['read'] * 3)
                self.assertEqual((witness.state / 'observer-active').read_text(), '1\n')
                # Three failed attempts add only numeric timing/attempt fields;
                # the final exception/refusal and nondisclosure stay exact.
                self.assertEqual(result.stderr.splitlines(),
                                 [f'{type(error).__name__}: {error} attempt={attempt} duration_ms=200.000'
                                  for attempt in (1, 2, 3)] + [f'{type(error).__name__}: {error}'] +
                                 ['REFUSE: witness unavailable; preserve state and inspect service journal'])
                self.assertEqual(result.stdout, '')
                for content in (environment_content, file_content):
                    self.assertNotIn(content, result.stdout + result.stderr)

    def test_scan_does_not_spawn_and_revalidates_identity(self):
        _, child = self.worker_pair()
        module = self.helper()
        with mock.patch.object(subprocess, 'Popen', side_effect=OSError('synthetic fork failure')), \
                mock.patch.object(os, 'fork', side_effect=OSError('synthetic fork failure')), \
                mock.patch.object(module, 'identity', wraps=module.identity) as identity, \
                mock.patch.object(module, 'terminal_group') as terminal, \
                mock.patch.object(module, 'time') as clock:
            try:
                found = module.workers()
            except OSError as error:
                self.fail(f'scan depended on process creation: {error}')
            self.assertEqual(found, {child.name})
            self.assertEqual(identity.call_args_list, [mock.call(None, None), mock.call(None, None)])
            terminal.assert_not_called()
            clock.monotonic.assert_not_called()
            clock.sleep.assert_not_called()

    def test_binary_must_exist_be_regular_and_executable(self):
        module = self.helper()
        worker = self.install / 'bin/Runner.Worker'
        worker.chmod(0o600)
        with self.assertRaises((OSError, ValueError)):
            module.identity()
        worker.unlink()
        with self.assertRaises((OSError, ValueError, subprocess.SubprocessError)):
            module.identity()
        worker.mkdir(mode=0o755)
        with self.assertRaises(ValueError):
            module.identity()
        worker.rmdir()
        os.mkfifo(worker, 0o700)
        with self.assertRaises(ValueError):
            module.identity()

    def test_cli_reports_exception_type_and_message(self):
        helper = self.base / 'worker_identity.py'
        helper.write_text(helper.read_text().replace(
            '    protected_config(CONFIG)',
            "    raise OSError('synthetic identity failure')"))
        result = subprocess.run([sys.executable, '-I', '-S', str(helper),
                                 '--probe', str(self.install), str(os.getuid() or 1001)],
                                capture_output=True, text=True, timeout=3)
        self.assertEqual(result.returncode, 2)
        self.assertIn('OSError: synthetic identity failure', result.stderr)
        self.assertIn('REFUSE: Worker identity unavailable', result.stderr)
        self.assertEqual(result.stdout, '')

    def assert_binary_comm_probe(self, entry, expected):
        record = entry / 'stat'
        prefix, tail = record.read_bytes().rsplit(b')', 1)
        record.write_bytes(prefix.split(b' (', 1)[0] + b' (\xff\xfe) \xc3(\x80 )' + tail)
        self.assert_probe_status(expected)

    def assert_probe_status(self, expected):
        result = subprocess.run([sys.executable, '-I', '-S',
                                 str(self.base / 'worker_identity.py'),
                                 '--probe', str(self.install), str(os.getuid() or 1001)],
                                capture_output=True, text=True, timeout=3)
        self.assertEqual(result.returncode, expected, result.stderr)

    def test_probe_ignores_non_utf8_comm_on_unrelated_process(self):
        unrelated = self.process('101', self.binary)
        self.terminal_group(unrelated)
        self.assert_binary_comm_probe(unrelated, 10)

    def test_probe_ignores_non_utf8_comm_on_listener_thread(self):
        executable = self.install / 'bin/Runner.Listener'
        listener = self.process('201', executable, comm='Runner.Listener')
        self.terminal_group(listener, thread_state='S')
        thread = listener / 'task/303'
        (thread / 'exe').symlink_to(executable)
        self.assert_binary_comm_probe(thread, 10)

    def test_probe_identifies_worker_with_non_utf8_comm(self):
        _, worker = self.worker_pair()
        self.assert_binary_comm_probe(worker, 0)

    def test_probe_identifies_listener_with_non_utf8_comm(self):
        listener, _ = self.worker_pair()
        self.assert_binary_comm_probe(listener, 0)

    def test_probe_refuses_stat_without_closing_parenthesis(self):
        _, worker = self.worker_pair()
        record = worker / 'stat'
        record.write_bytes(record.read_bytes().replace(b')', b''))
        self.assert_probe_status(2)

    def test_probe_refuses_non_utf8_starttime(self):
        _, worker = self.worker_pair()
        record = worker / 'stat'
        prefix, _ = record.read_bytes().rstrip().rsplit(b' ', 1)
        record.write_bytes(prefix + b' \xff\n')
        self.assert_probe_status(2)

    def test_stat_readers_match_base_except_for_non_utf8_comm(self):
        module = self.helper()
        entry = self.process('202', self.binary)
        record = entry / 'stat'
        fields = [b'Z', b'201', b'7', b'8'] + [b'0'] * 13 + [b'1', b'0', b'100']
        minimum = b' ' + b' '.join(fields)
        full = minimum + b' 4096' + b' -1' * 29
        cases = [
            ('minimum fields', minimum + b'\n'),
            ('52 fields', full + b'\n'),
            ('trailing space', full + b' \n'),
            ('trailing word', minimum + b' ignored\n'),
            ('second newline', minimum + b'\n\n'),
            ('newline before suffix', minimum + b'\nignored\n'),
            ('tab before suffix', minimum + b'\tignored\n'),
            ('tab after starttime', minimum + b'\t\n'),
            ('CRLF after starttime', minimum + b'\r\n'),
            ('non-UTF-8 suffix', minimum + b' \xff\n'),
            ('NUL after starttime', minimum + b'\x00\n'),
            ('NUL in suffix', minimum + b' \x00\n'),
            ('tab separator', full.replace(b' 7 8 ', b' 7\t8 ') + b'\n'),
            ('double-space separator', full.replace(b' 7 8 ', b' 7  8 ') + b'\n'),
            ('NBSP separator', full.replace(b' 7 8 ', b' 7\xc2\xa08 ') + b'\n'),
            ('word in field 5', minimum.replace(b' 7 ', b' ignored ') + b'\n'),
            ('signed unused field', minimum.replace(b' 7 ', b' +7 ') + b'\n'),
            ('non-UTF-8 field 5', minimum.replace(b' 7 ', b' \xff ') + b'\n'),
            ('no final newline', minimum),
            ('short record', minimum.rsplit(b' ', 1)[0] + b'\n'),
            ('just closing parenthesis', b''),
        ]
        for control in (b'\x1c', b'\x1d', b'\x1e', b'\x1f'):
            cases.append((f'{control!r} as field', minimum.replace(b' 7 ', b' ' + control + b' ') + b'\n'))
            for start in (b'100', b'101'):
                tail = full.replace(b' 7 8 ', b' 7' + control + b'8 ')
                cases.append((f'{control!r} as separator with starttime {start!r}',
                              tail.replace(b' 100 ', b' ' + start + b' ') + b'\n'))

        for index, tokens in (
            (0, (b'S', b'X', b'Q', b'RS', b'\xff', b'\xc3\xa9')),
            (1, (b'0', b'+201', b'-1', b'\xd9\xa1', b'2147483647', b'2147483648')),
            (17, (b'0', b'2', b'01', b'+1', b'2147483648')),
            (19, (b'+100', b'-1', b'100ignored', b'\xff', b'0' * 18 + b'100',
                  b'18446744073709551615', b'18446744073709551616',
                  b'00018446744073709551616', b'9' * 100)),
        ):
            for token in tokens:
                changed = fields.copy()
                changed[index] = token
                cases.append((f'field {index + 3} = {token!r}', b' ' + b' '.join(changed) + b'\n'))

        def outcome(reader, singleton):
            try:
                if singleton:
                    with record.open('rb') as handle:
                        return reader(b'202 (', handle.fileno())
                return reader(entry)
            except (ValueError, IndexError) as error:
                return type(error)

        readers = ((_base_incarnation, module.incarnation, False),
                   (_base_terminal_record, module.terminal_record, False),
                   (_base_singleton_record, module.singleton_record, True))

        def compare(label, actual, expected):
            for base, current, singleton in readers:
                with self.subTest(case=label, reader=current.__name__):
                    record.write_bytes(expected)
                    base_result = outcome(base, singleton)
                    record.write_bytes(actual)
                    self.assertEqual(outcome(current, singleton), base_result)

        names = (
            (b'job ) name', b'job ) name'),
            (b'job (\xc3\xa9)\r\n name', b'job (\xc3\xa9)\r\n name'),
            (b'job )\xff\xfe(\n\x1c', b'plain'),
        )
        for label, tail in cases:
            for name, base_name in names:
                actual = b'202 (' + name + b')' + tail
                expected = b'202 (' + base_name + b')' + tail
                compare((label, name), actual, expected)

        for label, data in (
            ('mismatched header PID', b'999 (job)' + minimum + b'\n'),
            ('invalid byte before opening parenthesis', b'202 \xff(job)' + minimum + b'\n'),
            ('invalid byte with no opening parenthesis', b'202 \xffjob)' + minimum + b'\n'),
            ('missing opening parenthesis', b'202 job)' + minimum + b'\n'),
            ('missing closing parenthesis', b'202 (job' + minimum + b'\n'),
            ('invalid byte with no closing parenthesis', b'202 (\xffjob' + minimum + b'\n'),
            ('empty record', b''),
        ):
            compare(label, data, data)
        for size in (4095, 4096, 4097):
            prefix = b'202 (job)' + minimum
            data = prefix.ljust(size - 1) + b'\n'
            compare(f'{size}-byte record', data, data)

    def test_shared_scanner_ignores_comm_and_rejects_changed_incarnation(self):
        module = self.helper()
        fake = self.lookalike()
        self.assertNotIn(fake.name, module.workers())
        parent, child = self.worker_pair()
        self.assertIn(child.name, module.workers())
        original = module.incarnation
        count = 0
        def changed(entry):
            nonlocal count
            value = original(entry)
            if entry.name == child.name:
                count += 1
                if count > 1:
                    return value[0], str(int(value[1]) + 1)
            return value
        module.incarnation = changed
        with self.assertRaisesRegex(ValueError, 'identity changed'):
            module.workers()

    def test_probe_rejects_starttime_change_with_later_numeric_fields(self):
        _, worker = self.worker_pair()
        record = worker / 'stat'
        original = record.read_bytes().removesuffix(b'\n')
        record.write_bytes(original + b' 4096' + b' 0' * 29 + b'\n')
        module = self.helper()
        read_bytes = Path.read_bytes
        reads = 0

        def changed(path):
            nonlocal reads
            data = read_bytes(path)
            if path == record:
                reads += 1
                if reads == 2:
                    return data.replace(b' 100 4096 ', b' 101 4096 ')
            return data

        with mock.patch.object(Path, 'read_bytes', changed):
            with self.assertRaisesRegex(ValueError, 'process identity changed'):
                module.workers()
        self.assertEqual(reads, 2)

    def test_garbage_guest_identity_config_refuses_before_mutation(self):
        self.config.write_text('RUNNER_DIR=relative\n')
        result, calls = self.case.run_case('identity-fixture')
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(len(self.case.mutations(calls)), 1)
        self.assertFalse(any(c[0] in ('shutdown', 'rollback', 'start') for c in calls))
        self.assert_unknown_callers()

    def test_unreadable_candidate_exe_is_unknown_not_absent(self):
        parent, child = self.worker_pair()
        module = self.helper()
        original = os.readlink
        # chmod cannot reliably manufacture EACCES when the test runs as root.
        # Inject exactly the kernel error at the fixture executable read.
        for entry in (child, parent):
            target = entry / 'exe'

            def denied(path, *args, **kwargs):
                if Path(path) == target:
                    raise PermissionError(errno.EACCES, 'synthetic denial', str(path))
                return original(path, *args, **kwargs)

            with self.subTest(pid=entry.name), mock.patch.object(os, 'readlink', denied):
                with self.assertRaises(PermissionError) as error:
                    module.workers(proc=self.proc)
                self.assertEqual(error.exception.errno, errno.EACCES)

    def test_garbage_process_stat_refuses_before_mutation(self):
        parent, child = self.worker_pair()
        for entry in (child, parent):
            original = (entry / 'stat').read_text()
            for garbage in ('', 'garbage\n', f'{entry.name} (job) S\n'):
                with self.subTest(pid=entry.name, stat=garbage):
                    (entry / 'stat').write_text(garbage)
                    result, calls = self.case.run_case('identity-fixture')
                    self.assertNotEqual(result.returncode, 0)
                    self.assertIn('Worker probe unknown', result.stderr)
                    self.assertEqual(len(self.case.mutations(calls)), 1)
                    self.assertFalse(any(c[0] in ('shutdown', 'rollback', 'start') for c in calls))
            (entry / 'stat').write_text(original)

    def test_deleted_candidate_executable_refuses_before_mutation(self):
        parent, child = self.worker_pair()
        for entry in (child, parent):
            link = entry / 'exe'
            original = os.readlink(link)
            link.unlink()
            link.symlink_to(original + ' (deleted)')
            with self.subTest(pid=entry.name):
                result, calls = self.case.run_case('identity-fixture')
                self.assertNotEqual(result.returncode, 0)
                self.assertIn('Worker probe unknown', result.stderr)
                self.assertEqual(len(self.case.mutations(calls)), 1)
                self.assertFalse(any(c[0] in ('shutdown', 'rollback', 'start') for c in calls))
                self.assert_unknown_callers()
            link.unlink()
            link.symlink_to(original)

    def test_exited_entries_do_not_hide_a_live_worker(self):
        _, child = self.worker_pair()
        # Enumerate a vanished entry, then recheck that its directory is gone.
        vanished = self.process('301', self.binary)
        entries = list(self.proc.iterdir())
        shutil.rmtree(vanished)
        with mock.patch.object(os, 'listdir', return_value=[entry.name for entry in entries]):
            self.assertEqual(self.helper().workers(proc=self.proc), {child.name})
        result, calls = self.case.run_case('identity-fixture')
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn('idle=no', result.stderr)
        self.assertEqual(len(self.case.mutations(calls)), 1)
        self.assertFalse(any(c[0] in ('shutdown', 'rollback', 'start') for c in calls))

    def test_missing_worker_record_without_proven_exit_is_unknown(self):
        _, child = self.worker_pair()
        (child / 'stat').unlink()
        self.assert_unknown_callers()

    def test_missing_exe_without_proven_exit_is_unknown(self):
        _, child = self.worker_pair()
        (child / 'exe').unlink()
        self.assert_unknown_callers()

    def retry_clock(self, module, on_sleep=lambda: None):
        # Deterministic exit transitions and a monotonic sleep budget, without
        # racing fixture writes against a real process or slowing the suite.
        elapsed = [0.0]
        def sleep(delay):
            self.assertGreater(delay, 0)
            self.assertLessEqual(delay, 0.05)
            elapsed[0] += delay
            on_sleep()
        clock = types.SimpleNamespace(monotonic=lambda: elapsed[0],
                                      sleep=mock.Mock(side_effect=sleep))
        patch = mock.patch.object(module, 'time', clock, create=True)
        patch.start()
        self.addCleanup(patch.stop)
        return elapsed, clock

    def teardown_fixture(self):
        _, child = self.worker_pair()
        self.terminal_group(child, thread_state='Z')
        module = self.helper()
        elapsed, clock = self.retry_clock(module)
        return child, module, elapsed, clock

    def teardown_listing(self, child, sequence):
        original = Path.iterdir
        reads = []
        def listing(path):
            if path == child / 'task':
                index = len(reads)
                names = sequence(index) if callable(sequence) else sequence[min(index, len(sequence) - 1)]
                reads.append(tuple(names))
                return iter(path / name for name in names)
            return original(path)
        patch = mock.patch.object(Path, 'iterdir', listing)
        patch.start()
        self.addCleanup(patch.stop)
        return reads

    def teardown_record(self, entry, state='Z', parent='201', start='100'):
        (entry / 'stat').write_text(
            f'{entry.name} (synthetic) {state} {parent} ' + '0 ' * 17 + start + '\n')

    def test_teardown_shrink_recovers_with_original_pins(self):
        child, module, elapsed, clock = self.teardown_fixture()
        reads = self.teardown_listing(child, [('202', '303'), ('202',), ('202',), ('202',)])
        original = module.terminal_group
        pins = []
        def group(entry, before, seen, exe_reads):
            pins.append((before, seen, dict(seen), exe_reads))
            return original(entry, before, seen, exe_reads)
        with mock.patch.object(module, 'terminal_group', group):
            self.assert_scan(module, set())
        self.assertEqual(len(reads), 4, 'shrinking evidence alone cannot prove exit')
        self.assertEqual(clock.sleep.call_count, 1)
        self.assertAlmostEqual(elapsed[0], 0.01)
        self.assertEqual([pin[0] for pin in pins], [('201', '100')] * 2)
        self.assertIs(pins[0][1], pins[1][1])
        self.assertIs(pins[0][3], pins[1][3])
        self.assertEqual(pins[1][2], {'202': ('201', '100'), '303': ('201', '101')})

    def test_teardown_reappearing_thread_keeps_original_pin(self):
        child, module, _, clock = self.teardown_fixture()
        def sequence(index):
            if index == 1:
                return ('202',)
            if index >= 2:
                self.teardown_record(child / 'task/303', start='999')
            return ('202', '303')
        self.teardown_listing(child, sequence)
        with self.assertRaisesRegex(ValueError, 'thread identity changed'):
            module.workers()
        self.assertEqual(clock.sleep.call_count, 1)

    def test_teardown_terminal_state_changes_require_fresh_equal_snapshots(self):
        child, module, _, clock = self.teardown_fixture()
        for target in (child / 'task/303', child / 'task/202', child):
            with self.subTest(target=target.relative_to(child)):
                self.teardown_record(child)
                self.teardown_record(child / 'task/202')
                self.teardown_record(child / 'task/303', start='101')
                def sequence(index):
                    if index >= 1:
                        self.teardown_record(target, state='X', start='101' if target.name == '303' else '100')
                        if target == child / 'task/202':
                            self.teardown_record(child, state='X')
                        if index >= 2 and target.name != '303':
                            self.teardown_record(child, state='X')
                            self.teardown_record(child / 'task/202', state='X')
                    return ('202', '303')
                reads = self.teardown_listing(child, sequence)
                clock.sleep.reset_mock()
                self.assert_scan(module, set())
                self.assertEqual(len(reads), 4)
                self.assertEqual(clock.sleep.call_count, 1)

    def test_teardown_missing_leader_retries_in_either_snapshot(self):
        child, module, _, clock = self.teardown_fixture()
        for missing_at in (0, 1):
            with self.subTest(missing_at=missing_at):
                sequence = [('202', '303')] * missing_at + [('303',), ('202', '303'), ('202', '303')]
                reads = self.teardown_listing(child, sequence)
                clock.sleep.reset_mock()
                self.assert_scan(module, set())
                self.assertEqual(len(reads), missing_at + 3)
                self.assertEqual(clock.sleep.call_count, 1)

    def test_teardown_missing_leader_keeps_seen_thread_pin(self):
        child, module, _, clock = self.teardown_fixture()
        def sequence(index):
            if index == 0:
                return ('303',)
            self.teardown_record(child / 'task/303', start='999')
            return ('202', '303')
        self.teardown_listing(child, sequence)
        with self.assertRaisesRegex(ValueError, 'thread identity changed'):
            module.workers()
        self.assertEqual(clock.sleep.call_count, 1)

    def test_teardown_leader_pin_or_live_state_changes_refuse_without_retry(self):
        child, module, _, clock = self.teardown_fixture()
        for listing in (('202',), ('303',)):
            for field, value in (('parent', '999'), ('start', '999'), ('state', 'S')):
                with self.subTest(listing=listing, field=field):
                    self.teardown_record(child)
                    def sequence(index):
                        if index == 1:
                            self.teardown_record(child, **{field: value})
                            return listing
                        return ('202', '303')
                    self.teardown_listing(child, sequence)
                    clock.sleep.reset_mock()
                    with self.assertRaisesRegex(ValueError, 'terminal (process group|task leader).*changed'):
                        module.workers()
                    clock.sleep.assert_not_called()

    def test_teardown_changed_task_leader_pin_refuses(self):
        child, module, _, clock = self.teardown_fixture()
        for field in ('parent', 'start'):
            with self.subTest(field=field):
                self.teardown_record(child / 'task/202', **{field: '999'})
                with self.assertRaisesRegex(ValueError, 'terminal task leader missing or changed'):
                    module.workers()
                clock.sleep.assert_not_called()

    def test_teardown_new_task_refuses_even_when_leader_is_missing(self):
        child, module, _, clock = self.teardown_fixture()
        added = child / 'task/304'
        added.mkdir()
        self.teardown_record(added, start='102')
        for second in (('202', '303', '304'), ('303', '304')):
            with self.subTest(second=second):
                self.teardown_listing(child, [('202', '303'), second])
                with self.assertRaisesRegex(ValueError, 'terminal (process group|task leader).*changed'):
                    module.workers()
                clock.sleep.assert_not_called()

    def test_teardown_live_task_refuses_even_when_leader_is_missing(self):
        child, module, _, clock = self.teardown_fixture()
        for second in (('202', '303'), ('303',)):
            with self.subTest(second=second):
                self.teardown_record(child / 'task/303', start='101')
                def sequence(index):
                    if index == 1:
                        self.teardown_record(child / 'task/303', state='S', start='101')
                        return second
                    return ('202', '303')
                self.teardown_listing(child, sequence)
                with self.assertRaisesRegex(ValueError, 'terminal (process group|task leader).*changed'):
                    module.workers()
                clock.sleep.assert_not_called()

    def test_teardown_missing_leader_after_live_snapshot_is_not_benign(self):
        child, module, _, clock = self.teardown_fixture()
        thread = child / 'task/303'
        self.teardown_record(thread, state='S', start='101')
        (thread / 'exe').symlink_to(self.install / 'bin/Runner.Worker')
        def sequence(index):
            if index == 1:
                self.teardown_record(thread, start='101')
                return ('303',)
            return ('202', '303')
        self.teardown_listing(child, sequence)
        with self.assertRaisesRegex(ValueError, 'terminal task leader missing or changed'):
            module.workers()
        clock.sleep.assert_not_called()

    def test_teardown_invalid_snapshot_is_not_masked_by_missing_leader_stat(self):
        child, module, _, clock = self.teardown_fixture()
        added = child / 'task/304'
        added.mkdir()
        self.teardown_record(added, start='102')
        original = Path.read_bytes
        for fault in ('new', 'live'):
            for missing in (False, True):
                with self.subTest(fault=fault, missing=missing):
                    self.teardown_record(child / 'task/303', start='101')
                    def sequence(index):
                        if index == 0:
                            return ('202', '303')
                        if fault == 'live':
                            self.teardown_record(child / 'task/303', state='S', start='101')
                        names = ('303', '304') if fault == 'new' else ('303',)
                        return names if missing else ('202', *names)
                    reads = self.teardown_listing(child, sequence)
                    def read(path, *args, **kwargs):
                        if path == child / 'stat' and len(reads) >= 2:
                            raise FileNotFoundError('synthetic vanished leader stat')
                        return original(path, *args, **kwargs)
                    clock.sleep.reset_mock()
                    with mock.patch.object(Path, 'read_bytes', read):
                        with self.assertRaisesRegex(ValueError, 'terminal (process group|task leader).*changed'):
                            module.workers()
                    clock.sleep.assert_not_called()

    def test_teardown_shrinking_groups_share_one_exit_budget(self):
        child, module, elapsed, clock = self.teardown_fixture()
        entries = [child]
        for pid in ('402', '502'):
            entry = self.process(pid, self.binary, parent='201')
            self.terminal_group(entry, thread_state='Z')
            entries.append(entry)
        original, listdir = Path.iterdir, os.listdir
        reads = {entry: 0 for entry in entries}
        visited = []
        def enumeration(path):
            return [entry.name for entry in entries] if path == self.proc else listdir(path)
        def listing(path):
            if path.name == 'task' and path.parent in reads:
                entry = path.parent
                reads[entry] += 1
                if not visited or visited[-1] != entry:
                    visited.append(entry)
                # The first two PIDs settle after spending 0.2 s each. The
                # last cannot settle within the budget. Its late settlement
                # also makes a renewed-budget mutant fail without hanging.
                settled = (entry != entries[-1] and reads[entry] > 40) or elapsed[0] >= 0.7
                names = (entry.name,) if settled or reads[entry] % 2 == 0 else (entry.name, '303')
                return iter(path / name for name in names)
            return original(path)
        with mock.patch.object(Path, 'iterdir', listing), \
                mock.patch.object(os, 'listdir', enumeration):
            with self.assertRaisesRegex(ValueError, 'process still present after incomplete scan; reconcile'):
                module.workers()
        self.assertEqual(visited, entries)
        self.assertAlmostEqual(elapsed[0], 0.5)
        self.assertGreater(clock.sleep.call_count, 40)

    def test_teardown_recovery_returns_every_live_worker(self):
        child, module, _, clock = self.teardown_fixture()
        live = self.process('402', self.install / 'bin/Runner.Worker', parent='201')
        zombie = self.process('502', self.install / 'bin/Runner.Worker', parent='201')
        self.terminal_group(zombie, thread_state='S')
        (zombie / 'task/303/exe').symlink_to(self.install / 'bin/Runner.Worker')
        for order in ((live, child, zombie), (zombie, child, live), (child, live, zombie)):
            with self.subTest(order=[entry.name for entry in order]):
                self.teardown_listing(child, [('202', '303'), ('202',), ('202',), ('202',)])
                original = os.listdir
                def listing(path):
                    return [entry.name for entry in order] if path == self.proc else original(path)
                clock.sleep.reset_mock()
                with mock.patch.object(os, 'listdir', listing):
                    self.assert_scan(module, {'402', '502'})
                self.assertEqual(clock.sleep.call_count, 1)

    def test_teardown_malformed_or_denied_evidence_never_retries(self):
        child, module, _, clock = self.teardown_fixture()
        original = Path.read_bytes
        for fault in ('name', 'stat', 'task-denied', 'stat-denied'):
            with self.subTest(fault=fault):
                def sequence(index):
                    if index == 1:
                        if fault == 'task-denied':
                            raise PermissionError(errno.EACCES, 'synthetic task denial')
                        return ('303', 'invalid') if fault == 'name' else ('303',)
                    return ('202', '303')
                reads = self.teardown_listing(child, sequence)
                def read(path, *args, **kwargs):
                    if path == child / 'task/303/stat' and len(reads) == 2:
                        if fault == 'stat':
                            return b'malformed synthetic record'
                        if fault == 'stat-denied':
                            raise PermissionError(errno.EACCES, 'synthetic stat denial')
                    return original(path, *args, **kwargs)
                error = PermissionError if fault.endswith('denied') else ValueError
                with mock.patch.object(Path, 'read_bytes', read), self.assertRaises(error):
                    module.workers()
                clock.sleep.assert_not_called()

    def test_mid_exit_process_rechecks_until_terminal_or_vanished(self):
        module = self.helper()
        for outcome in ('Z', 'X', 'vanished'):
            for missing in (FileNotFoundError, ProcessLookupError):
                with self.subTest(outcome=outcome, missing=missing):
                    child = self.process('302', self.binary)
                    (child / 'exe').unlink()
                    def finish_exit():
                        if outcome == 'vanished':
                            shutil.rmtree(child)
                        else:
                            (child / 'exe').symlink_to(self.binary)
                            self.terminal_group(child, state=outcome)
                    elapsed, clock = self.retry_clock(module, finish_exit)
                    try:
                        with mock.patch.object(module.os, 'readlink', side_effect=missing):
                            self.assertEqual(module.workers(), set())
                        self.assertEqual(clock.sleep.call_count, 1)
                        self.assertLess(elapsed[0], 0.5)
                    except (OSError, ValueError) as error:
                        self.fail(f'transient mid-exit process stopped scan: {error}')
                    finally:
                        if child.is_dir():
                            shutil.rmtree(child)

    def test_mid_exit_persistent_process_still_fails_closed_with_bounded_wait(self):
        child = self.process('302', self.binary)
        (child / 'exe').unlink()
        module = self.helper()
        elapsed, clock = self.retry_clock(module)
        with self.assertRaisesRegex(ValueError, 'process still present'):
            module.workers()
        self.assertGreater(clock.sleep.call_count, 0)
        self.assertGreaterEqual(elapsed[0], 0.45)
        self.assertLessEqual(elapsed[0], 0.5)

    def test_mid_exit_retry_budget_is_shared_across_scan(self):
        first = self.process('301', self.binary)
        second = self.process('302', self.binary)
        for child in (first, second):
            (child / 'exe').unlink()
        module = self.helper()
        def first_exits():
            if elapsed[0] >= 0.3 and first.is_dir():
                shutil.rmtree(first)
        elapsed, _ = self.retry_clock(module, first_exits)
        # Retain an enumerated path after disappearance, as /proc can do.
        with mock.patch.object(os, 'listdir', return_value=[first.name, second.name]):
            with self.assertRaisesRegex(ValueError, 'process still present'):
                module.workers()
        self.assertFalse(first.is_dir())
        self.assertGreaterEqual(elapsed[0], 0.45)
        self.assertLessEqual(elapsed[0], 0.5)

    def test_mid_exit_reappearing_exe_is_scanned_not_discarded(self):
        _, child = self.worker_pair()
        executable = (child / 'exe').readlink()
        (child / 'exe').unlink()
        module = self.helper()
        _, clock = self.retry_clock(module, lambda: (child / 'exe').symlink_to(executable))
        try:
            self.assertEqual(module.workers(), {child.name})
        except (OSError, ValueError) as error:
            self.fail(f'reappearing executable stopped scan: {error}')
        self.assertEqual(clock.sleep.call_count, 1)

    def test_mid_exit_changed_incarnation_is_unknown(self):
        child = self.process('302', self.binary)
        (child / 'exe').unlink()
        module = self.helper()
        def reuse_pid():
            record = child / 'stat'
            record.write_text(record.read_text().replace('100', '101'))
            (child / 'exe').symlink_to(self.binary)
        self.retry_clock(module, reuse_pid)
        with self.assertRaises(ValueError):
            module.workers()

    def test_normal_scan_never_waits_for_exit(self):
        _, child = self.worker_pair()
        module = self.helper()
        _, clock = self.retry_clock(module)
        self.assertEqual(module.workers(), {child.name})
        clock.sleep.assert_not_called()

    def test_production_defaults_ignore_environment_and_cli_overrides(self):
        source = hardening.DEPLOY / 'worker_identity.py'
        env = dict(os.environ, PROC=str(self.proc), PROC_ROOT=str(self.proc),
                   CONFIG=str(self.config), RUNNER_IDENTITY_CONFIG=str(self.config),
                   PYTHONPATH=str(self.base))
        spec = importlib.util.spec_from_file_location('production_identity', source)
        module = importlib.util.module_from_spec(spec)
        with mock.patch.dict(os.environ, env, clear=True):
            spec.loader.exec_module(module)
            self.assertEqual(module.CONFIG, Path('/etc/homelab-runner/identity.conf'))
            self.assertEqual(module.PROC, Path('/proc'))
            with mock.patch.object(module, 'protected_config', side_effect=ValueError) as config:
                with self.assertRaises(ValueError):
                    module.identity()
                config.assert_called_once_with(Path('/etc/homelab-runner/identity.conf'))
            # Observe the chosen path without actually reading host processes.
            with mock.patch.object(module, 'identity', return_value=('worker', 'listener')):
                with mock.patch.object(os, 'listdir', return_value=[]) as scan:
                    self.assertEqual(module.workers(), set())
                    scan.assert_called_once_with(Path('/proc'))
            result = subprocess.run([sys.executable, '-I', '-S', str(source),
                                     '--probe', str(self.install), '--proc', str(self.proc)],
                                    env=env, capture_output=True, text=True)
            self.assertEqual(result.returncode, 2, result.stderr)
        # Root entry points keep isolated Python and fixed production paths;
        # neither exposes the in-process proc argument to the job environment.
        reset = (hardening.DEPLOY / 'runner-reset.sh').read_text()
        witness = (hardening.DEPLOY / 'job-witness.sh').read_text()
        self.assertIn('python3 -I -S /usr/local/lib/homelab-runner/worker_identity.py --probe "$1"', reset)
        self.assertIn("workers(sys.argv[2], expected_uid=sys.argv[3])", source.read_text())
        self.assertIn("proc = Path('/proc')", witness)
        self.assertIn('exec python3 -I -S - "$STATE_DIR" "$@"', witness)


class ConfigTrust(unittest.TestCase):
    def test_original_config_trust_metadata(self):
        # Execute ORIGINAL code, with an OS metadata seam rather than replacing
        # the owner predicate or omitting ancestors as integration fixtures do.
        module = types.ModuleType('original_identity')
        exec(compile(hardening.source_text('worker_identity.py'),
                     'worker_identity.py', 'exec'), module.__dict__)
        path = Path('/synthetic/identity.conf')
        baseline = {item: os.stat_result((stat.S_IFREG | 0o600 if item == path
                                         else stat.S_IFDIR | 0o755,
                                         0, 0, 1, 0, 0, 0, 0, 0, 0))
                    for item in (path, *path.parents)}
        def check(records):
            with mock.patch.object(Path, 'lstat', lambda item: records[item]), \
                    mock.patch.object(Path, 'stat', lambda item: records[item]):
                module.protected_config(path)
        check(baseline)
        for item in baseline:
            for damage in ('foreign-owner', 'group-write', 'world-write', 'symlink'):
                records = baseline.copy()
                values = list(records[item])
                if damage == 'foreign-owner':
                    values[4] = 65534
                elif damage == 'symlink':
                    values[0] = stat.S_IFLNK | 0o700
                else:
                    values[0] |= 0o020 if damage == 'group-write' else 0o002
                records[item] = os.stat_result(values)
                with self.subTest(path=item, damage=damage), self.assertRaises(ValueError):
                    check(records)
