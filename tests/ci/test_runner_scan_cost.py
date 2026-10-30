"""Lazy proc reads retain the authenticated Worker and terminal-group boundaries."""
import json
import os
from pathlib import Path
import unittest
from unittest import mock

import test_runner_hardening as hardening
import test_runner_identity as identity


class LazyIncarnation(unittest.TestCase):
    def setUp(self):
        self.case = identity.WorkerIdentity()
        self.case.setUp()
        self.addCleanup(self.case.doCleanups)

    def replace_exe(self, entry, target):
        (entry / 'exe').unlink()
        (entry / 'exe').symlink_to(target)

    def reuse(self, entry):
        record = entry / 'stat'
        record.write_text(record.read_text().rstrip().rsplit(' ', 1)[0] + ' 999\n')

    def test_unrelated_entries_need_one_exe_read_and_no_stat(self):
        case = self.case
        entries = [case.process(str(400 + i), case.binary) for i in range(20)]
        # A Listener alone is unrelated to Worker discovery; authenticate it
        # only when a matching Worker actually names it as its parent.
        entries.append(case.process('201', case.install / 'bin/Runner.Listener'))
        module = case.helper()
        with mock.patch.object(module, 'incarnation', wraps=module.incarnation) as reads, \
                mock.patch.object(os, 'readlink', wraps=os.readlink) as links:
            self.assertEqual(module.workers(), set())
        self.assertEqual(reads.call_count, 0, 'unrelated PIDs must not open stat')
        for entry in entries:
            self.assertEqual(sum(Path(call.args[0]) == entry / 'exe'
                                 for call in links.call_args_list), 1)

    def test_candidate_executable_is_bracketed_after_prefilter(self):
        case = self.case
        parent, child = case.worker_pair()
        module = case.helper()
        readlink, incarnation = os.readlink, module.incarnation
        events = []

        def link(path, *args, **kwargs):
            if Path(path) == child / 'exe':
                events.append('exe')
            return readlink(path, *args, **kwargs)

        def record(entry):
            if entry == child:
                events.append('stat')
            return incarnation(entry)

        with mock.patch.object(os, 'readlink', link), \
                mock.patch.object(module, 'incarnation', record):
            self.assertEqual(module.workers(), {child.name})
        self.assertEqual(events[:3], ['exe', 'stat', 'exe'])
        self.assertEqual(events[-1], 'stat')

    def test_candidate_replaced_between_prefilter_and_incarnation_is_unknown(self):
        case = self.case
        _, child = case.worker_pair()
        module = case.helper()
        readlink = os.readlink
        changed = False

        def link(path, *args, **kwargs):
            nonlocal changed
            result = readlink(path, *args, **kwargs)
            if Path(path) == child / 'exe' and not changed:
                changed = True
                self.reuse(child)
                self.replace_exe(child, case.binary)
            return result

        with mock.patch.object(os, 'readlink', link):
            with self.assertRaisesRegex(ValueError, 'changed'):
                module.workers()

    def test_candidate_pid_reuse_around_authoritative_read_is_unknown(self):
        case = self.case
        _, child = case.worker_pair()
        for moment in ('before-exe', 'after-exe'):
            module = case.helper()
            saved = (child / 'stat').read_text()
            readlink, incarnation = os.readlink, module.incarnation
            bracket_started = False
            changed = False

            def record(entry):
                nonlocal bracket_started
                value = incarnation(entry)
                if entry == child:
                    bracket_started = True
                return value

            def link(path, *args, **kwargs):
                nonlocal changed
                if Path(path) == child / 'exe' and bracket_started and not changed:
                    changed = True
                    if moment == 'before-exe':
                        self.reuse(child)
                    result = readlink(path, *args, **kwargs)
                    if moment == 'after-exe':
                        self.reuse(child)
                    return result
                return readlink(path, *args, **kwargs)

            with self.subTest(moment=moment), mock.patch.object(os, 'readlink', link), \
                    mock.patch.object(module, 'incarnation', record):
                with self.assertRaisesRegex(ValueError, 'process identity changed'):
                    module.workers()
            (child / 'stat').write_text(saved)

    def test_exec_after_unrelated_sample_is_found_on_next_scan(self):
        case = self.case
        _, child = case.worker_pair()
        worker = case.install / 'bin/Runner.Worker'
        self.replace_exe(child, case.binary)
        module = case.helper()
        readlink = os.readlink

        def exec_worker(path, *args, **kwargs):
            value = readlink(path, *args, **kwargs)
            if Path(path) == child / 'exe':
                self.replace_exe(child, worker)
            return value

        with mock.patch.object(os, 'readlink', exec_worker):
            # The old scanner also samples unrelated exe only once. This is
            # the existing polling limit, not an atomic process snapshot.
            self.assertEqual(module.workers(), set())
        self.assertEqual(module.workers(), {child.name})

    def test_same_image_reuse_before_authentication_cannot_report_idle(self):
        case = self.case
        _, child = case.worker_pair()
        module = case.helper()
        readlink = os.readlink
        changed = False

        def reused(path, *args, **kwargs):
            nonlocal changed
            value = readlink(path, *args, **kwargs)
            if Path(path) == child / 'exe' and not changed:
                changed = True
                self.reuse(child)
            return value

        with mock.patch.object(os, 'readlink', reused):
            # Replacement before the authoritative stat/exe/stat window is
            # authenticated as the new incumbent, never with stale lineage.
            # A same-image replacement must still veto idle; a different image
            # is refused by the preceding replacement regression.
            self.assertEqual(module.workers(), {child.name})

    def test_deleted_and_other_worker_paths_remain_unknown(self):
        case = self.case
        _, child = case.worker_pair()
        for target in (str(case.install / 'bin/Runner.Worker') + ' (deleted)',
                       case.base / 'old/Runner.Worker',
                       str(case.base / 'old/Runner.Worker') + ' (deleted)'):
            self.replace_exe(child, target)
            module = case.helper()
            with self.subTest(target=target), mock.patch.object(
                    module, 'incarnation', wraps=module.incarnation) as reads:
                with self.assertRaises(ValueError):
                    module.workers()
                self.assertIn(mock.call(child), reads.call_args_list)

    def test_listener_incarnation_and_exe_changes_remain_unknown(self):
        case = self.case
        parent, child = case.worker_pair()
        for fault in ('reuse', 'exec', 'deleted'):
            module = case.helper()
            incarnation = module.incarnation
            saved = (parent / 'stat').read_text()

            def record(entry):
                value = incarnation(entry)
                if entry == parent:
                    if fault == 'reuse':
                        self.reuse(parent)
                    else:
                        target = (case.binary if fault == 'exec' else
                                  str(case.install / 'bin/Runner.Listener') + ' (deleted)')
                        self.replace_exe(parent, target)
                return value

            with self.subTest(fault=fault), mock.patch.object(module, 'incarnation', record):
                with self.assertRaises(ValueError):
                    module.workers()
            (parent / 'stat').write_text(saved)
            self.replace_exe(parent, case.install / 'bin/Runner.Listener')

    def test_missing_exe_still_brackets_terminal_group_identity(self):
        case = self.case
        _, child = case.worker_pair()
        case.terminal_group(child)
        module = case.helper()
        incarnation = module.incarnation

        def record(entry):
            value = incarnation(entry)
            if entry == child:
                self.reuse(child)
            return value

        with mock.patch.object(module, 'incarnation', record):
            with self.assertRaisesRegex(ValueError, 'terminal process identity changed'):
                module.workers()

    def test_terminal_and_live_thread_paths_still_read_incarnation(self):
        case = self.case
        _, child, thread = case.live_thread_group()
        module = case.helper()
        with mock.patch.object(module, 'incarnation', wraps=module.incarnation) as reads:
            self.assertEqual(module.workers(), {child.name})
            self.assertIn(mock.call(child), reads.call_args_list)
        record = thread / 'stat'
        record.write_text(record.read_text().replace(' S ', ' Z '))
        with mock.patch.object(module, 'incarnation', wraps=module.incarnation) as reads:
            self.assertEqual(module.workers(), set())
            self.assertIn(mock.call(child), reads.call_args_list)

    def test_empty_task_listing_retries_same_entry_without_reenumeration(self):
        case = self.case
        _, child = case.worker_pair()
        case.terminal_group(child)
        module = case.helper()
        _, clock = case.retry_clock(module)
        iterdir = Path.iterdir
        enumerations = 0
        task_reads = 0

        def listing(path):
            nonlocal enumerations, task_reads
            if path == case.proc:
                enumerations += 1
            if path == child / 'task':
                task_reads += 1
                if task_reads == 1:
                    return iter(())
            return iterdir(path)

        with mock.patch.object(Path, 'iterdir', listing):
            case.assert_scan(module, set())
        self.assertEqual(enumerations, 1)
        self.assertEqual(clock.sleep.call_count, 1)
        self.assertGreaterEqual(task_reads, 3)  # Fresh matching pair after retry.

    def test_empty_task_retry_keeps_original_leader_incarnation(self):
        case = self.case
        _, child = case.worker_pair()
        case.terminal_group(child)
        module = case.helper()

        def replace_group():
            # Replace both records with a coherent terminal incarnation. A
            # retry that refreshes its leader pin would accept this new group
            # as ABSENT instead of preserving the original scan's uncertainty.
            self.reuse(child)
            (child / 'task' / child.name / 'stat').write_text((child / 'stat').read_text())

        _, clock = case.retry_clock(module, replace_group)
        iterdir = Path.iterdir
        task_reads = 0

        def listing(path):
            nonlocal task_reads
            if path == child / 'task':
                task_reads += 1
                if task_reads == 1:
                    return iter(())
            return iterdir(path)

        with mock.patch.object(Path, 'iterdir', listing):
            # Any ValueError is UNKNOWN; changed wording must not kill a mutant.
            with self.assertRaises(ValueError):
                module.workers()
        self.assertEqual(clock.sleep.call_count, 1)
        # Complete replacement records permit absence in a NEW scan only.
        self.assertEqual(module.workers(), set())

    def test_persistent_empty_task_listing_exhausts_shared_budget(self):
        case = self.case
        _, child = case.worker_pair()
        case.terminal_group(child)
        module = case.helper()
        elapsed, clock = case.retry_clock(module)
        iterdir = Path.iterdir
        with mock.patch.object(Path, 'iterdir', autospec=True,
                               side_effect=lambda path: iter(()) if path == child / 'task'
                               else iterdir(path)):
            with self.assertRaisesRegex(ValueError, 'process still present'):
                module.workers()
        self.assertAlmostEqual(elapsed[0], 0.5)
        self.assertGreater(clock.sleep.call_count, 0)

    def test_empty_task_retry_keeps_seen_thread_incarnations(self):
        case = self.case
        _, child, thread = case.live_thread_group()
        module = case.helper()
        _, clock = case.retry_clock(module, lambda: self.reuse(thread))
        iterdir = Path.iterdir
        task_reads = 0

        def listing(path):
            nonlocal task_reads
            if path == child / 'task':
                task_reads += 1
                if task_reads == 2:
                    return iter(())
            return iterdir(path)

        with mock.patch.object(Path, 'iterdir', listing):
            with self.assertRaisesRegex(ValueError, 'thread identity changed'):
                module.workers()
        self.assertEqual(clock.sleep.call_count, 1)


class ScanCadence(unittest.TestCase):
    def test_loop_sleeps_point_two_seconds_after_each_scan(self):
        case = hardening.WitnessBehavior()
        case.setUp()
        self.addCleanup(case.doCleanups)
        case.scan_fixture(sleeps=3)
        result = case.run_witness()
        self.assertEqual(result.returncode, 0, result.stderr)
        sample = json.loads((case.state / 'observation').read_text())
        self.assertEqual(sample['scanned'], 10_400_000_000)
        self.assertEqual(case.attempts(), ['1', '2', '3'])
        self.assertFalse((case.state / 'gap').exists())


if __name__ == '__main__':
    unittest.main()
