"""Native /proc identity regressions; all platform mutations remain fixtures."""
import importlib.util
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest

import test_runner_hardening as hardening


class WorkerIdentity(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.build = tempfile.TemporaryDirectory()
        cls.addClassCleanup(cls.build.cleanup)
        source = Path(cls.build.name) / 'fixture.c'
        source.write_text('''#include <unistd.h>
#include <stdio.h>
#include <sys/prctl.h>
#include <sys/wait.h>
int main(int argc, char **argv) {
  prctl(PR_SET_NAME, argc > 1 ? "Runner.Listener" : "Runner.Worker", 0, 0, 0);
  if (argc > 1) {
    int child = fork();
    if (child == 0) { execl(argv[1], argv[1], NULL); _exit(2); }
    printf("%d\\n", child); fflush(stdout);
    waitpid(child, NULL, 0); return 0;
  } else { puts("ready"); fflush(stdout); }
  for (;;) pause();
}
''')
        cls.binary = Path(cls.build.name) / 'fixture'
        subprocess.run(['cc', '-Wall', '-Werror', str(source), '-o', str(cls.binary)], check=True)

    def setUp(self):
        self.case = hardening.ResetBehavior()
        self.case.setUp()
        self.addCleanup(self.case.doCleanups)
        self.base = self.case.base
        self.install = self.base / 'runner'
        (self.install / 'bin').mkdir(parents=True)
        for name in ('Runner.Worker', 'Runner.Listener'):
            shutil.copy2(self.binary, self.install / 'bin' / name)
        self.config = self.base / 'identity.conf'
        self.config.write_text(f'RUNNER_DIR={self.install}\n')
        self.config.chmod(0o600)
        # Only ownership/ancestor trust and deployment paths are substituted.
        # Native proc identities, parentage and process incarnation stay real.
        helper = hardening.DEPLOY / 'worker_identity.py'
        if helper.exists():
            body = helper.read_text().replace("CONFIG = Path('/etc/homelab-runner/identity.conf')", f'CONFIG = Path({str(self.config)!r})')
            body = body.replace('info.st_uid != 0', 'info.st_uid != os.getuid()')
            body = body.replace('for item in (path, *path.parents):', 'for item in (path,):')
            (self.base / 'worker_identity.py').write_text(body)
        pct = self.case.bin / 'pct'
        body = pct.read_text().replace("    if sub[:3] == ['/bin/bash', '-p', '-c']:", """    if sub[:3] == ['/bin/bash', '-p', '-c'] and scenario == 'native':
        import subprocess
        sub = [s.replace('/usr/local/lib/homelab-runner/worker_identity.py', str(base / 'worker_identity.py')).replace('/opt/runner', str(base / 'runner')) for s in sub]
        sys.exit(subprocess.run(sub).returncode)
    if sub[:3] == ['/bin/bash', '-p', '-c']:""")
        pct.write_text(body)

    def lookalike(self):
        p = subprocess.Popen([sys.executable, '-c',
            'import ctypes,time; ctypes.CDLL(None).prctl(15,b"Runner.Worker",0,0,0); print("ready",flush=True); time.sleep(60)'],
            stdout=subprocess.PIPE, text=True)
        self.addCleanup(self.stop, p)
        self.assertEqual(p.stdout.readline().strip(), 'ready')
        return p

    @staticmethod
    def stop(p):
        if p.poll() is None:
            p.terminate()
        p.communicate(timeout=5)

    def real_worker(self, wrong_parent=False, copied_worker=False):
        worker = self.install / 'bin/Runner.Worker'
        parent = self.install / 'bin/Runner.Listener'
        if copied_worker:
            worker = self.base / 'copy-worker'
            shutil.copy2(self.binary, worker)
        if wrong_parent:
            parent = self.binary
        p = subprocess.Popen([str(parent), str(worker)], stdout=subprocess.PIPE, text=True)
        pid = int(p.stdout.readline())
        self.addCleanup(self.stop, p)
        self.addCleanup(os.kill, pid, 15)
        self.assertEqual(p.stdout.readline().strip(), 'ready')
        return p, pid

    def test_job_owned_same_comm_does_not_veto_reset(self):
        self.lookalike()
        result, calls = self.case.run_case('native')
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual([a[0] for a in self.case.mutations(calls)], ['exec', 'shutdown', 'rollback', 'start'])

    def test_correct_executable_and_listener_parent_veto_without_shutdown(self):
        parent, pid = self.real_worker()
        result, calls = self.case.run_case('native')
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn('idle=no', result.stderr)
        self.assertEqual(self.case.mutations(calls), [])
        self.assertIsNone(parent.poll())
        os.kill(pid, 0)

    def test_wrong_parent_does_not_veto_reset(self):
        self.real_worker(wrong_parent=True)
        result, calls = self.case.run_case('native')
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertTrue(self.case.mutations(calls))

    def test_copy_elsewhere_does_not_veto_reset(self):
        self.real_worker(copied_worker=True)
        result, calls = self.case.run_case('native')
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertTrue(self.case.mutations(calls))

    def test_real_busy_reaches_tick_bound_and_stays_alive(self):
        parent, pid = self.real_worker()
        config = self.base / 'reset.conf'
        config.write_text(config.read_text() + 'DIRTY_BUSY_TICKS=2\n')
        first, calls = self.case.run_case('native')
        self.assertEqual(first.returncode, 0, first.stderr)
        self.assertFalse((self.case.state / 'stuck').exists())
        second, calls = self.case.run_case('native')
        self.assertNotEqual(second.returncode, 0)
        self.assertIn('STUCK', second.stderr)
        self.assertEqual(self.case.mutations(calls), [])
        self.assertEqual((self.case.state / 'stuck').stat().st_mode & 0o777, 0o600)
        self.assertEqual((self.case.state / 'dirty-busy').stat().st_mode & 0o777, 0o600)
        before = len(calls)
        third, calls = self.case.run_case('native', mode='--status')
        self.assertNotEqual(third.returncode, 0)
        self.assertEqual(len(calls), before)
        self.assertIsNone(parent.poll())
        os.kill(pid, 0)

    def helper(self):
        spec = importlib.util.spec_from_file_location('fixture_identity', self.base / 'worker_identity.py')
        module = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(module)
        return module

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
        self.assertNotIn(str(fake.pid), module.workers())
        parent, pid = self.real_worker()
        self.assertIn(str(pid), module.workers())
        original = module.incarnation
        count = 0
        def changed(entry):
            nonlocal count
            value = original(entry)
            if entry.name == str(pid):
                count += 1
                if count > 1:
                    return value[0], str(int(value[1]) + 1)
            return value
        module.incarnation = changed
        with self.assertRaisesRegex(ValueError, 'identity changed'):
            module.workers()

    def test_garbage_guest_identity_config_refuses_before_mutation(self):
        self.config.write_text('RUNNER_DIR=relative\n')
        result, calls = self.case.run_case('native')
        self.assertNotEqual(result.returncode, 0)
        self.assertEqual(self.case.mutations(calls), [])
