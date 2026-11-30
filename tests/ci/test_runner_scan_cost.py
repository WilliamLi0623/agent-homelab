"""Lazy proc reads retain the authenticated Worker and terminal-group boundaries."""
import json
from contextlib import ExitStack
import os
from pathlib import Path
import time
import unittest
from unittest import mock

import test_runner_hardening as hardening
import test_runner_identity as identity


class TerminalScanCost(unittest.TestCase):
    def test_five_thousand_terminal_entries_keep_worker_and_scan_budget(self):
        case = identity.WorkerIdentity()
        case.setUp()
        self.addCleanup(case.doCleanups)
        for number in range(10000, 15000):
            entry = case.process(str(number), case.binary, comm='job ) fixture')
            case.terminal_group(entry, state='Z' if number % 2 else 'X')
            # Linux stat field 20 (index 17 after comm) is num_threads.
            record = entry / 'stat'
            prefix, _, tail = record.read_text().rpartition(')')
            fields = tail.split()
            fields[17] = '1'
            text = prefix + ') ' + ' '.join(fields) + '\n'
            record.write_text(text)
            (entry / 'task' / entry.name / 'stat').write_text(text)
        _, worker = case.worker_pair()
        module = case.helper()
        samples = []
        for _ in range(3):
            started = time.monotonic()
            found = module.workers(proc=case.proc)
            samples.append(time.monotonic() - started)
            self.assertEqual(found, {worker.name})
        print('5,000 terminal entries, scan seconds: ' +
              ', '.join(f'{sample:.6f}' for sample in samples), flush=True)
        # 500 ms leaves over 2.6x headroom above the observed 190 ms CI median
        # under concurrent shard load. Reported pre-WSCAN medians of 1.4-3.1 s
        # remain 2.8-6.2x above this ceiling. Run this module's shard alone when
        # measuring (see the hardening guide).
        # A median tolerates one scheduling outlier; this synthetic regression
        # is not a real-procfs cadence or deployment acceptance result.
        self.assertLess(sorted(samples)[1], .5, samples)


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
        iterdir, listdir = Path.iterdir, os.listdir
        enumerations = 0
        task_reads = 0

        def enumeration(path):
            nonlocal enumerations
            if path == case.proc:
                enumerations += 1
            return listdir(path)

        def listing(path):
            nonlocal task_reads
            if path == child / 'task':
                task_reads += 1
                if task_reads == 1:
                    return iter(())
            return iterdir(path)

        with mock.patch.object(Path, 'iterdir', listing), \
                mock.patch.object(os, 'listdir', enumeration):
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


class SingletonExit(unittest.TestCase):
    setUp = LazyIncarnation.setUp

    def group(self, state='Z', threads='1', live=False):
        case = self.case
        if live:
            parent, child, thread = case.live_thread_group()
        else:
            parent, child = case.worker_pair()
            case.terminal_group(child)
        self.record(child, state=state, threads=threads)
        (child / 'task' / child.name / 'stat').write_text((child / 'stat').read_text())
        module = case.helper()
        return parent, child, module

    def record(self, entry, **changes):
        path = entry / 'stat'
        prefix, _, tail = path.read_text().rpartition(')')
        fields = tail.split()
        for name, index in (('state', 0), ('parent', 1), ('threads', 17), ('start', 19)):
            if name in changes:
                fields[index] = changes[name]
        path.write_text(prefix + ') ' + ' '.join(fields) + '\n')

    def listings(self, child, change):
        original = os.listdir
        calls = []

        def listing(path):
            if os.fspath(path) == str(child / 'task'):
                calls.append(path)
                result = change(len(calls))
                if result is not None:
                    return result
            return original(path)

        original_iterdir = Path.iterdir

        def iterdir(path):
            if path == child / 'task':
                return iter(path / name for name in listing(path))
            return original_iterdir(path)

        patch = ExitStack()
        patch.enter_context(mock.patch.object(os, 'listdir', listing))
        patch.enter_context(mock.patch.object(Path, 'iterdir', iterdir))
        self.addCleanup(patch.close)
        self.listing_patch = patch
        return calls

    def test_singleton_proof_uses_two_small_reads_and_no_task_listing(self):
        _, child, module = self.group()
        calls = self.listings(child, lambda n: self.fail('singleton listed tasks'))
        with mock.patch.object(module, 'terminal_group', wraps=module.terminal_group) as full, \
                mock.patch.object(module, 'singleton_record', wraps=module.singleton_record) as reads:
            self.case.assert_scan(module, set())
        self.assertEqual(reads.call_count, 2)
        self.assertEqual(calls, [])
        full.assert_not_called()

    def test_singleton_hot_path_avoids_path_objects_and_keeps_both_reads(self):
        _, child, module = self.group()
        # The validated runner identity is outside the per-PID hot path.
        # Any Path construction inside this singleton-only scan is overhead.
        with mock.patch.object(module, 'identity', return_value=('worker', 'listener')), \
                mock.patch.object(module, 'Path', side_effect=AssertionError('hot Path allocation')), \
                mock.patch.object(Path, 'iterdir', side_effect=AssertionError('hot Path enumeration')), \
                mock.patch.object(os, 'open', wraps=os.open) as opened, \
                mock.patch.object(os, 'pread', wraps=os.pread) as reads, \
                mock.patch.object(os, 'close', wraps=os.close) as closed:
            self.assertEqual(module.workers(proc=self.case.proc), set())
        self.assertEqual(opened.call_args_list,
                         [mock.call(str(child / 'stat'), os.O_RDONLY | os.O_CLOEXEC)])
        self.assertEqual(reads.call_count, 2)
        fd = reads.call_args_list[0].args[0]
        self.assertEqual(reads.call_args_list, [mock.call(fd, 4096, 0)] * 2)
        self.assertEqual(closed.call_args_list, [mock.call(fd)])

    def after_sample(self, module, child, change):
        original = module.singleton_record
        calls = []

        def sample(pid_prefix, fd):
            result = original(pid_prefix, fd)
            if pid_prefix == child.name.encode('ascii') + b' (':
                calls.append(result)
                if len(calls) == 1:
                    change()
            return result

        patch = mock.patch.object(module, 'singleton_record', sample)
        patch.start()
        self.addCleanup(patch.stop)
        return calls

    def test_nonterminal_single_thread_cannot_prove_exit(self):
        _, _, module = self.group(state='S')
        elapsed, _ = self.case.retry_clock(module)
        with self.assertRaises(ValueError):
            module.workers()
        self.assertAlmostEqual(elapsed[0], .5)

    def test_multiple_threads_require_full_proof_even_with_singleton_listings(self):
        _, child, module = self.group(threads='2', live=True)
        # The cheap listing could miss a thread during teardown. The earlier
        # kernel count of two forbids treating it as a complete single task.
        self.listings(child, lambda n: [child.name])
        original = Path.iterdir

        def listing(path):
            if path == child / 'task':
                return iter((path / child.name, path / '303'))
            return original(path)

        with mock.patch.object(Path, 'iterdir', listing):
            self.assertEqual(module.workers(), {child.name})

    def test_first_listing_must_contain_the_leader(self):
        _, child, module = self.group(threads='2')
        self.listings(child, lambda n: ['999'])
        self.case.retry_clock(module)
        with self.assertRaises(ValueError):
            module.workers()

    def test_malformed_first_listing_cannot_be_erased_by_a_fresh_snapshot(self):
        _, child, module = self.group(threads='2')
        self.listings(child, lambda n: ['malformed'] if n == 1 else None)
        _, clock = self.case.retry_clock(module)
        with self.assertRaises(ValueError):
            module.workers()
        clock.sleep.assert_not_called()

    def test_second_listing_cannot_add_or_replace_tasks(self):
        _, child, module = self.group(threads='2')
        extra = child / 'task/303'
        extra.mkdir()
        (extra / 'stat').write_text((child / 'stat').read_text().replace(child.name + ' (', '303 ('))
        for second in ([child.name, '303'], ['303'], ['malformed']):
            with self.subTest(second=second):
                _, clock = self.case.retry_clock(module)
                self.listings(child, lambda n: [child.name] if n == 1 else second)
                with self.assertRaises(ValueError):
                    module.workers()
                clock.sleep.assert_not_called()
                self.listing_patch.close()

    def test_empty_listing_retries_with_the_original_pin(self):
        _, child, module = self.group(threads='2')
        for empty_at in (1, 2):
            with self.subTest(empty_at=empty_at):
                _, clock = self.case.retry_clock(module)
                calls = self.listings(child, lambda n: [] if n == empty_at else None)
                self.case.assert_scan(module, set())
                self.assertEqual(clock.sleep.call_count, 1)
                self.assertGreaterEqual(len(calls), empty_at + 2)
                self.listing_patch.close()

    def test_persistent_empty_listing_exhausts_existing_budget(self):
        _, child, module = self.group(threads='2')
        self.listings(child, lambda n: [])
        elapsed, clock = self.case.retry_clock(module)
        with self.assertRaises(ValueError):
            module.workers()
        self.assertAlmostEqual(elapsed[0], .5)
        self.assertGreater(clock.sleep.call_count, 0)

    def test_retry_cannot_repin_a_reused_leader(self):
        _, child, module = self.group(threads='2')
        self.listings(child, lambda n: [] if n == 1 else None)

        def reuse():
            self.record(child, start='999')
            (child / 'task' / child.name / 'stat').write_text((child / 'stat').read_text())

        _, clock = self.case.retry_clock(module, reuse)
        with self.assertRaises(ValueError):
            module.workers()
        self.assertEqual(clock.sleep.call_count, 1)

    def test_final_leader_read_rejects_reuse_and_reparenting(self):
        _, child, _ = self.group()
        saved = (child / 'stat').read_bytes()
        for field in ('start', 'parent'):
            with self.subTest(field=field):
                module = self.case.helper()
                _, clock = self.case.retry_clock(module)
                self.after_sample(module, child, lambda: self.record(child, **{field: '999'}))
                with self.assertRaises(ValueError):
                    module.workers()
                clock.sleep.assert_not_called()
                (child / 'stat').write_bytes(saved)

    def test_final_leader_must_still_be_terminal_and_single_threaded(self):
        _, child, _ = self.group()
        saved = (child / 'stat').read_bytes()
        # de_thread can replace a zombie leader with a live thread under the
        # SAME PID, parent and inherited starttime. The second state/count,
        # not just incarnation(), must be sampled and validated anew.
        for field, value in (('state', 'S'), ('threads', '2')):
            with self.subTest(field=field):
                module = self.case.helper()
                _, clock = self.case.retry_clock(module)
                self.after_sample(module, child, lambda: self.record(child, **{field: value}))
                with self.assertRaises(ValueError):
                    module.workers()
                clock.sleep.assert_not_called()
                (child / 'stat').write_bytes(saved)

    def test_singleton_retries_share_the_exit_budget_across_entries(self):
        _, child, module = self.group(threads='2')
        entries = [child]
        for pid in ('402', '502'):
            entry = self.case.process(pid, self.case.binary, parent='201')
            self.case.terminal_group(entry)
            self.record(entry, threads='2')
            (entry / 'task' / pid / 'stat').write_text((entry / 'stat').read_text())
            entries.append(entry)
        elapsed, _ = self.case.retry_clock(module)
        deadlines = {str(entry / 'task'): .2 * (index + 1)
                     for index, entry in enumerate(entries)}
        original_listdir, original_iterdir = os.listdir, Path.iterdir

        def listing(path):
            if path == self.case.proc:
                return [entry.name for entry in entries]
            if str(path) in deadlines:
                return [] if elapsed[0] < deadlines[str(path)] else [Path(path).parent.name]
            return original_listdir(path)

        def iterdir(path):
            if str(path) in deadlines:
                return iter(path / name for name in listing(path))
            return original_iterdir(path)

        with mock.patch.object(os, 'listdir', listing), mock.patch.object(Path, 'iterdir', iterdir):
            with self.assertRaises(ValueError):
                module.workers()
        self.assertAlmostEqual(elapsed[0], .5)

    def test_terminal_state_transition_requires_a_fresh_pair(self):
        _, child, module = self.group()

        def transition():
            self.record(child, state='X')
            self.record(child / 'task' / child.name, state='X')

        self.after_sample(module, child, transition)
        _, clock = self.case.retry_clock(module)
        self.assertEqual(module.workers(), set())
        self.assertEqual(clock.sleep.call_count, 1)

    def test_singleton_read_failure_retries_without_repinning(self):
        _, child, module = self.group()
        original = module.singleton_record
        calls = []

        def missing(entry, fd):
            calls.append(entry)
            if len(calls) == 2:
                raise FileNotFoundError('synthetic incomplete stat')
            return original(entry, fd)

        def reuse():
            self.record(child, start='999')
            self.record(child / 'task' / child.name, start='999')

        _, clock = self.case.retry_clock(module, reuse)
        with mock.patch.object(module, 'singleton_record', missing):
            with self.assertRaises(ValueError):
                module.workers()
        self.assertEqual(clock.sleep.call_count, 1)

    def test_singleton_missing_final_stat_requires_vanished_entry(self):
        _, child, module = self.group()
        self.after_sample(module, child, lambda: (child / 'stat').unlink())
        elapsed, _ = self.case.retry_clock(module)
        pread = os.pread

        def read(fd, size, offset):
            # A real proc inode looks up its task anew even with an open fd;
            # an unlinked ordinary fixture file would retain old contents.
            if not (child / 'stat').exists():
                raise ProcessLookupError('synthetic detached proc inode')
            return pread(fd, size, offset)

        with mock.patch.object(os, 'pread', read):
            with self.assertRaises(ValueError):
                module.workers()
        self.assertAlmostEqual(elapsed[0], .5)

    def test_singleton_stat_retries_share_the_exit_budget(self):
        _, child, module = self.group()
        entries = [child]
        for pid in ('402', '502'):
            entry = self.case.process(pid, self.case.binary, parent='201')
            self.case.terminal_group(entry)
            self.record(entry, threads='1')
            (entry / 'task' / pid / 'stat').write_text((entry / 'stat').read_text())
            entries.append(entry)
        elapsed, _ = self.case.retry_clock(module)
        ready = {entry: .2 * (i + 1) for i, entry in enumerate(entries)}
        counts = dict.fromkeys(entries, 0)
        sample, group, listdir = module.singleton_record, module.terminal_group, os.listdir
        prefixes = {entry.name.encode('ascii') + b' (': entry for entry in entries}

        def record(pid_prefix, fd):
            entry = prefixes[pid_prefix]
            counts[entry] += 1
            if counts[entry] == 2:
                raise FileNotFoundError('synthetic incomplete stat')
            return sample(pid_prefix, fd)

        def full(entry, *args):
            if elapsed[0] < ready[entry]:
                raise FileNotFoundError('synthetic incomplete group')
            return group(entry, *args)

        with mock.patch.object(module, 'singleton_record', record), \
                mock.patch.object(module, 'terminal_group', full), \
                mock.patch.object(os, 'listdir', lambda path: [entry.name for entry in entries]
                                  if path == self.case.proc else listdir(path)):
            with self.assertRaises(ValueError):
                module.workers()
        self.assertAlmostEqual(elapsed[0], .5)

    def test_singleton_stat_permission_denial_is_not_exit(self):
        _, _, module = self.group()
        _, clock = self.case.retry_clock(module)
        with mock.patch.object(module, 'singleton_record', side_effect=PermissionError('synthetic denial')):
            with self.assertRaises(PermissionError):
                module.workers()
        clock.sleep.assert_not_called()

    def test_pid_reuse_after_missing_exe_does_not_hide_live_worker(self):
        _, child, module = self.group()
        readlink = os.readlink
        changed = False

        def replace(path, *args, **kwargs):
            nonlocal changed
            try:
                return readlink(path, *args, **kwargs)
            except FileNotFoundError:
                if Path(path) == child / 'exe' and not changed:
                    changed = True
                    self.record(child, state='S', start='999')
                    (child / 'exe').symlink_to(self.case.install / 'bin/Runner.Worker')
                raise

        with mock.patch.object(os, 'readlink', replace):
            self.case.assert_scan(module, {child.name})

    def test_non_listener_parent_never_short_circuits_live_threads(self):
        parent, child, module = self.group(threads='2', live=True)
        (parent / 'exe').unlink()
        (parent / 'exe').symlink_to(self.case.binary)
        with self.assertRaisesRegex(ValueError, 'Worker lineage unavailable'):
            module.workers()

    def test_terminal_comm_bytes_do_not_determine_identity(self):
        _, child, module = self.group()
        path = child / 'stat'
        path.write_bytes(path.read_bytes().replace(b'job ) name', b'job ) \xff\n)'))
        self.case.assert_scan(module, set())

    def test_stat_suffix_does_not_change_validated_fields(self):
        _, child, module = self.group()
        path = child / 'stat'
        saved = path.read_bytes().rstrip(b'\n')
        # Real stat records extend beyond starttime. Bounded splitting must
        # keep field 22 separate from that suffix and still validate it.
        for suffix in (b'', b' 23', b' 23 24 25' * 50, b' \xff ignored'):
            with self.subTest(suffix=suffix[:20]):
                path.write_bytes(saved + suffix + b'\n')
                self.case.assert_scan(module, set())
                path.write_bytes(saved.rsplit(b' ', 1)[0] + b' invalid' + suffix + b'\n')
                with self.assertRaisesRegex(ValueError, 'invalid terminal process record'):
                    module.workers()
        for separator in (b'', b'\t', b'\n'):
            with self.subTest(separator=separator):
                path.write_bytes(saved + separator + b'ignored\n')
                with self.assertRaisesRegex(ValueError, 'invalid terminal process record'):
                    module.workers()

    def test_bounded_stat_read_refuses_truncation_and_closes_fd(self):
        _, child, module = self.group()
        path = child / 'stat'
        saved = path.read_bytes().rstrip(b'\n')
        # An exactly full buffer with a newline must still refuse: a short
        # read must be complete, and no second chunk may splice two samples.
        for data in (saved + b' ' * (4095 - len(saved)) + b'\n', saved):
            with self.subTest(size=len(data)):
                path.write_bytes(data)
                with mock.patch.object(os, 'close', wraps=os.close) as closed:
                    with self.assertRaises(ValueError):
                        module.workers()
                self.assertGreater(closed.call_count, 0)

    def test_stat_pid_and_numeric_fields_are_validated(self):
        _, child, module = self.group()
        path = child / 'stat'
        saved = path.read_text()
        bad = [saved.replace(child.name + ' (', '999 ('),
               saved.replace(' 201 ', ' invalid '), saved.replace(' 100\n', ' invalid\n'),
               saved.replace(' 201 ', ' -1 '), saved.replace(' 100\n', ' -1\n'),
               saved.replace(' 201 ', ' ２０１ '), 'malformed', saved.rsplit(' ', 1)[0],
               saved.replace(' 1 0 100', ' invalid 0 100'),
               saved.replace(' 1 0 100', ' -1 0 100'),
               saved.replace(' 1 0 100', ' １ 0 100')]
        for text in bad:
            with self.subTest(text=text):
                path.write_text(text)
                with self.assertRaises(ValueError):
                    module.workers()
        path.write_text(saved)

    def test_permission_errors_are_not_exit_evidence(self):
        _, child, module = self.group(threads='2')
        _, clock = self.case.retry_clock(module)

        def denied(n):
            raise PermissionError('synthetic task listing denial')

        self.listings(child, denied)
        with self.assertRaises(PermissionError):
            module.workers()
        clock.sleep.assert_not_called()

    def test_mid_exit_worker_recovers_its_executable(self):
        _, child, module = self.group(state='S')
        _, clock = self.case.retry_clock(module, lambda:
            (child / 'exe').symlink_to(self.case.install / 'bin/Runner.Worker'))
        self.assertEqual(module.workers(), {child.name})
        self.assertEqual(clock.sleep.call_count, 1)

    def test_observed_worker_executable_never_uses_singleton_shortcut(self):
        _, child, module = self.group()
        link = child / 'exe'
        link.symlink_to(self.case.install / 'bin/Runner.Worker')
        self.case.assert_scan(module, {child.name})
        link.unlink()
        link.symlink_to(str(self.case.install / 'bin/Runner.Worker') + ' (deleted)')
        with self.assertRaises(ValueError):
            module.workers()

    def test_live_thread_reparented_or_deleted_worker_is_still_refused(self):
        _, child, module = self.group(threads='2', live=True)
        self.record(child, parent='1')
        self.record(child / 'task' / child.name, parent='1')
        self.record(child / 'task/303', parent='1')
        with self.assertRaises(ValueError):
            module.workers()
        self.record(child, parent='201')
        self.record(child / 'task' / child.name, parent='201')
        self.record(child / 'task/303', parent='201')
        link = child / 'task/303/exe'
        for target in (str(self.case.install / 'bin/Runner.Worker') + ' (deleted)',
                       str(self.case.base / 'old/Runner.Worker')):
            with self.subTest(target=target):
                link.unlink()
                link.symlink_to(target)
                with self.assertRaises(ValueError):
                    module.workers()


if __name__ == '__main__':
    unittest.main()
