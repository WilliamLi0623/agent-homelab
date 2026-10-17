"""Hermetic process identity regressions; no live /proc or platform mutations."""
import errno
import importlib.util
import os
from pathlib import Path
import shutil
import subprocess
import sys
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

    def test_wrong_parent_does_not_veto_reset(self):
        self.worker_pair(wrong_parent=True)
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
        # Preserve the existing exited/zombie/kernel-thread behavior. Missing
        # entries are skipped; malformed or unreadable entries are UNKNOWN.
        vanished = self.process('301', self.binary)
        (vanished / 'stat').unlink()
        zombie = self.process('302', self.binary)
        (zombie / 'exe').unlink()
        self.assertEqual(self.helper().workers(proc=self.proc), {child.name})
        result, calls = self.case.run_case('identity-fixture')
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn('idle=no', result.stderr)
        self.assertEqual(self.case.mutations(calls), [])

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
