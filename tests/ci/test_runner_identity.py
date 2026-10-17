"""Hermetic process identity regressions; no live /proc or platform mutations."""
import errno
import importlib.util
import os
from pathlib import Path
import shutil
import stat
import subprocess
import sys
import types
import unittest
from unittest import mock

import test_runner_hardening as hardening


# Test metadata only; changing this simulates a different process owner.
FIXTURE_UID = os.getuid()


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
        self.assertEqual([a[0] for a in self.case.mutations(calls)], ['exec', 'shutdown', 'rollback', 'start'])

    def test_correct_executable_and_listener_parent_veto_without_shutdown(self):
        parent, child = self.worker_pair()
        result, calls = self.case.run_case('identity-fixture')
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn('idle=no', result.stderr)
        self.assertEqual(self.case.mutations(calls), [])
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
        self.assertEqual(self.case.mutations(calls), [])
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

    def test_busy_fixture_reaches_tick_bound_without_mutation(self):
        parent, child = self.worker_pair()
        config = self.base / 'reset.conf'
        config.write_text(config.read_text() + 'DIRTY_BUSY_TICKS=2\n')
        first, calls = self.case.run_case('identity-fixture')
        self.assertEqual(first.returncode, 0, first.stderr)
        self.assertFalse((self.case.state / 'stuck').exists())
        second, calls = self.case.run_case('identity-fixture')
        self.assertNotEqual(second.returncode, 0)
        self.assertIn('STUCK', second.stderr)
        self.assertEqual(self.case.mutations(calls), [])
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

    def test_identity_fixture_never_enumerates_host_proc(self):
        module = self.helper()
        original = Path.iterdir

        def fixture_only(path):
            self.assertNotEqual(path, Path('/proc'), 'test scanned host processes')
            return original(path)

        with mock.patch.object(Path, 'iterdir', fixture_only):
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

    def test_garbage_guest_identity_config_refuses_before_mutation(self):
        self.config.write_text('RUNNER_DIR=relative\n')
        result, calls = self.case.run_case('identity-fixture')
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(self.case.mutations(calls), [])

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
                    self.assertEqual(self.case.mutations(calls), [])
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
                self.assertEqual(self.case.mutations(calls), [])
            link.unlink()
            link.symlink_to(original)

    def test_exited_entries_do_not_hide_a_live_worker(self):
        _, child = self.worker_pair()
        # Enumerate a vanished entry, then recheck that its directory is gone.
        vanished = self.process('301', self.binary)
        entries = list(self.proc.iterdir())
        shutil.rmtree(vanished)
        with mock.patch.object(Path, 'iterdir', return_value=iter(entries)):
            self.assertEqual(self.helper().workers(proc=self.proc), {child.name})
        result, calls = self.case.run_case('identity-fixture')
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn('idle=no', result.stderr)
        self.assertEqual(self.case.mutations(calls), [])

    def test_missing_worker_record_without_proven_exit_is_unknown(self):
        _, child = self.worker_pair()
        (child / 'stat').unlink()
        self.assert_unknown_callers()

    def test_missing_exe_without_proven_exit_is_unknown(self):
        _, child = self.worker_pair()
        (child / 'exe').unlink()
        self.assert_unknown_callers()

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
                with mock.patch.object(Path, 'iterdir', autospec=True, return_value=iter(())) as scan:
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
        self.assertIn("workers(sys.argv[2])", source.read_text())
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
