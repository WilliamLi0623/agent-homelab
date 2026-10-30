"""Real subprocess oracles for bounded, fail-closed contract sharding."""
import contextlib
import importlib.util
import io
import json
import os
from pathlib import Path
import signal
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

ROOT = Path(__file__).resolve().parents[2]


def runner():
    spec = importlib.util.spec_from_file_location('contracts_runner', ROOT / 'scripts/run-python-contracts.py')
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


class ContractShards(unittest.TestCase):
    def test_partition_covers_every_discovered_module_once(self):
        run = runner()
        run.validate_partition(ROOT)
        modules = [name for group in run.CI_SHARDS for name in group]
        self.assertEqual(len(modules), len(set(modules)))
        self.assertEqual({name + '.py' for name in modules},
                         {str(p.relative_to(ROOT / 'tests/ci')) for p in (ROOT / 'tests/ci').rglob('test*.py')})

    def test_partition_rejects_missing_extra_duplicate_empty_and_nested_modules(self):
        run = runner()
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            directory = root / 'tests/ci'
            directory.mkdir(parents=True)
            for group in run.CI_SHARDS:
                for name in group:
                    (directory / (name + '.py')).touch()
            run.validate_partition(root)
            original = run.CI_SHARDS
            for groups in (original[:-1], original + (original[0],),
                           ((),) + original[1:], original + (('test_missing',),)):
                with self.subTest(groups=groups), mock.patch.object(run, 'CI_SHARDS', groups):
                    with self.assertRaises(ValueError): run.validate_partition(root)
            for name in ('test_new.py', 'testunlisted.py', 'nested/test_new.py'):
                path = directory / name
                path.parent.mkdir(exist_ok=True)
                path.touch()
                with self.subTest(name=name), self.assertRaises(ValueError): run.validate_partition(root)
                path.unlink()
            (directory / (original[0][0] + '.py')).unlink()
            with self.assertRaises(ValueError): run.validate_partition(root)

    def test_every_failure_and_signal_is_reported_without_hiding_later_results(self):
        run = runner()
        for index in range(3):
            for failure in ('raise SystemExit(7)', 'os.kill(os.getpid(), signal.SIGTERM)'):
                with self.subTest(index=index, failure=failure), tempfile.TemporaryDirectory() as tmp:
                    tasks = []
                    for number in range(3):
                        body = f'import os, signal; print("synthetic-log-{number}", flush=True); '
                        body += failure if number == index else 'raise SystemExit(0)'
                        tasks.append((f'synthetic-{number}', [sys.executable, '-c', body], 1))
                    output = io.StringIO()
                    with contextlib.redirect_stdout(output):
                        rc = run.run_tasks(tasks, ROOT, Path(tmp))
                    self.assertEqual(rc, 1)
                    report = json.loads((Path(tmp) / 'results.json').read_text())
                    self.assertEqual(len(report['tasks']), 3)
                    self.assertEqual(sum(t['exit_code'] != 0 for t in report['tasks']), 1)
                    self.assertIn(f'synthetic-log-{index}', output.getvalue())
                    self.assertIn(f'FAIL synthetic-{index}', output.getvalue())

    def test_spawn_failure_is_nonzero_and_remaining_tasks_still_run(self):
        run = runner()
        with tempfile.TemporaryDirectory() as tmp, contextlib.redirect_stdout(io.StringIO()):
            rc = run.run_tasks([('missing', [str(Path(tmp) / 'absent')], 1),
                                ('success', [sys.executable, '-c', 'print("completed")'], 1)], ROOT, Path(tmp))
            report = json.loads((Path(tmp) / 'results.json').read_text())
            self.assertEqual(rc, 1)
            self.assertEqual([r['exit_code'] for r in report['tasks']], [127, 0])

    def test_six_process_bound_and_private_temporary_environment(self):
        run = runner()
        # flock records actual overlap; each child writes the same filename in
        # its own temp dir. No sockets, timing-only assertions or shared repo writes.
        body = '''import fcntl, json, os, pathlib, tempfile, time
state = pathlib.Path(__import__('sys').argv[1])
lock = state.with_suffix('.lock')
def change(delta):
    with lock.open('a') as stream:
        fcntl.flock(stream, fcntl.LOCK_EX)
        record = json.loads(state.read_text()) if state.exists() else {'active': 0, 'peak': 0, 'temps': []}
        record['active'] += delta * int(__import__('sys').argv[3])
        record['peak'] = max(record['peak'], record['active'])
        if delta > 0:
            record['temps'].append(tempfile.gettempdir())
        state.write_text(json.dumps(record))
assert os.environ['HOMELAB_CI_SHARD'] == '1'
assert os.environ['TMPDIR'] == os.environ['TMP'] == os.environ['TEMP']
assert os.environ['GIT_CONFIG_GLOBAL'] == os.devnull
assert 'GIT_DIR' not in os.environ
assert os.getcwd() == __import__('sys').argv[2]
assert os.umask(0o022) == 0o022
path = pathlib.Path(tempfile.gettempdir()) / 'same-name'
with path.open('x') as stream: stream.write('synthetic')
change(1)
time.sleep(0.2)
change(-1)
'''
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            state = root / 'state.json'
            tasks = [(f'probe-{i}', [sys.executable, '-c', body, str(state), str(ROOT), str(2 if i % 3 == 0 else 1)],
                      2 if i % 3 == 0 else 1) for i in range(13)]
            with mock.patch.dict(os.environ, {'GIT_DIR': '/synthetic-wrong-repository'}), \
                    contextlib.redirect_stdout(io.StringIO()):
                self.assertEqual(run.run_tasks(tasks, ROOT, root / 'logs'), 0)
            record = json.loads(state.read_text())
            self.assertEqual(record['active'], 0)
            self.assertGreater(record['peak'], 1)
            self.assertLessEqual(record['peak'], 6)
            self.assertEqual(len(set(record['temps'])), len(tasks))
            self.assertTrue(all(Path(p).parent.parent == root / 'logs' for p in record['temps']))

    def test_nested_pools_share_the_six_worker_budget(self):
        import ast
        import test_runner_hardening as hardening
        run = runner()
        self.assertEqual(run.MAX_PROCESSES, 6)
        with mock.patch.dict(os.environ, {'HOMELAB_CI_SHARD': '1'}):
            self.assertEqual(hardening.contract_pool_size(), 2)
            self.assertEqual(hardening.contract_pool_size(1), 1)
        with mock.patch.dict(os.environ, {}, clear=True):
            self.assertEqual(hardening.contract_pool_size(), 4)
        pooled = set()
        for path in (ROOT / 'tests/ci').glob('test*.py'):
            for call in ast.walk(ast.parse(path.read_text())):
                if isinstance(call, ast.Call) and isinstance(call.func, ast.Attribute) and call.func.attr == 'Pool':
                    pooled.add(path.stem)
                    size = call.args[0] if call.args else next(k.value for k in call.keywords if k.arg == 'processes')
                    self.assertIn(ast.unparse(size), ('contract_pool_size()', 'hardening.contract_pool_size(1)'))
        self.assertEqual(pooled, {'test_runner_hardening', 'test_runner_admission', 'test_runner_identity_mutations'})
        for group, slots in zip(run.CI_SHARDS, run.CI_SLOTS):
            self.assertEqual(slots, 2 if 'test_runner_hardening' in group else 1)

    def test_child_refuses_empty_or_unimportable_modules(self):
        run = runner()
        for loaded in (unittest.TestSuite(), unittest.defaultTestLoader.loadTestsFromName('synthetic_missing_module')):
            with mock.patch.object(run.unittest.defaultTestLoader, 'loadTestsFromName', return_value=loaded), \
                    contextlib.redirect_stderr(io.StringIO()):
                self.assertNotEqual(run.run_ci_shard(0), 0)

    def test_interruption_reaps_started_processes(self):
        run = runner()
        processes = []
        popen = subprocess.Popen

        def capture(*args, **kwargs):
            process = popen(*args, **kwargs)
            processes.append(process)
            return process

        tasks = [('sleep', [sys.executable, '-c', 'import time; time.sleep(30)'], 1)]
        with tempfile.TemporaryDirectory() as tmp, contextlib.redirect_stdout(io.StringIO()), \
                mock.patch.object(run.subprocess, 'Popen', side_effect=capture), \
                mock.patch.object(run.time, 'sleep', side_effect=InterruptedError('synthetic interruption')):
            with self.assertRaises(InterruptedError):
                run.run_tasks(tasks, ROOT, Path(tmp))
        self.assertEqual(len(processes), 1)
        self.assertIsNotNone(processes[0].poll())

    def test_invalid_task_inventory_cannot_launch_any_process(self):
        run = runner()
        task = ('synthetic', [sys.executable, '-c', 'pass'], 1)
        with tempfile.TemporaryDirectory() as tmp, mock.patch.object(run.subprocess, 'Popen') as popen:
            for tasks in ([], [task, task], [('empty', [], 1)],
                          [('unbounded', task[1], 7)], [('zero', task[1], 0)]):
                with self.subTest(tasks=tasks), self.assertRaises(ValueError):
                    run.run_tasks(tasks, ROOT, Path(tmp))
            popen.assert_not_called()

    def test_private_fake_command_ignores_ambient_python_startup(self):
        import test_runner_hardening as hardening
        case = hardening.ResetBehavior()
        case.setUp()
        self.addCleanup(case.doCleanups)
        ambient = case.base / 'ambient'
        ambient.mkdir()
        marker = case.base / 'startup-ran'
        (ambient / 'sitecustomize.py').write_text(
            'from pathlib import Path\nPath(' + repr(str(marker)) + ').touch()\n')
        process = subprocess.run([str(case.bin / 'pct'), 'status', '900001'],
                                 env=dict(os.environ, PYTHONPATH=str(ambient), RUNNER_CASE=str(case.base)),
                                 capture_output=True, text=True, timeout=10)
        self.assertEqual((process.returncode, process.stdout), (0, 'status: running\n'), process.stderr)
        self.assertFalse(marker.exists(), 'private fake loaded ambient Python startup code')
