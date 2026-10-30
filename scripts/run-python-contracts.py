#!/usr/bin/env python3
"""Bounded in-job contract runner. Keep the partition and policy pin in lockstep."""
import argparse
from collections import Counter
import json
import os
from pathlib import Path
import signal
import subprocess
import sys
import tempfile
import time
import unittest

ROOT = Path(__file__).resolve().parents[1]
MAX_PROCESSES = 6
# Measured module groups, never hash/random assignment or discovery-as-selection.
CI_SHARDS = (
    ('test_runner_bootstrap',),
    ('test_runner_drain',),
    ('test_runner_hardening',),
    ('test_runner_admission',),
    ('test_runner_identity',),
    ('test_runner_identity_mutations',),
    ('test_workflow_policy',),
    ('test_history_ranges',),
    ('test_runner_jit',),
    ('test_runner_revocation',),
    ('test_runner_update',),
    ('test_active_gates',),
    ('test_runner_identity_fix',),
    ('test_scope_decision',),
    ('test_inert_paths',),
    ('test_python_contracts',),
)
# Hardening reserves two executing workers; the other fixture pools use one
# worker in shard mode. Protocol fixture subprocesses are not additional suites.
CI_SLOTS = (1, 1, 2, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1)


def validate_partition(root):
    directory = root / 'tests/ci'
    discovered = {str(p.relative_to(directory)) for p in directory.rglob('test*.py')}
    modules = [name + '.py' for group in CI_SHARDS for name in group]
    if (not discovered or not CI_SHARDS or any(not group for group in CI_SHARDS)
            or any(count != 1 for count in Counter(modules).values())
            or set(modules) != discovered):
        raise ValueError('CI partition must cover every test module exactly once')
    if len(CI_SHARDS) != len(CI_SLOTS) or any(n not in (1, 2) for n in CI_SLOTS):
        raise ValueError('CI shard slot inventory is invalid')


def contract_tasks():
    python = sys.executable
    tasks = [(f'Test ci contracts (shard {i + 1})',
              [python, '-B', str(Path(__file__).resolve()), '--ci-shard', str(i + 1)], slots)
             for i, slots in enumerate(CI_SLOTS)]
    tasks += [(f'Test {label} contracts',
               [python, '-B', '-m', 'unittest', 'discover', '-v', '-s', 'tests/' + directory], 1)
              for label, directory in (('provisioning', 'provisioning'),
                                       ('profiles', 'profiles'), ('recovery', 'contracts'))]
    tasks += [(f'Offline synthetic site {site}',
               [python, '-B', 'tools/provisioning/preflight.py', '--offline', '--manifest',
                f'tests/provisioning/fixtures/site-{site}.json', '--artifact-dir',
                f'tests/provisioning/fixtures/artifacts-{site}'], 1) for site in ('a', 'b')]
    return tasks


def child_environment(directory):
    # Git fixtures must not inherit a different repository, hooks or identity.
    env = {key: value for key, value in os.environ.items() if not key.startswith('GIT_')}
    env.update(TMPDIR=str(directory), TMP=str(directory), TEMP=str(directory),
               PYTHONDONTWRITEBYTECODE='1', HOMELAB_CI_SHARD='1',
               GIT_CONFIG_NOSYSTEM='1', GIT_CONFIG_GLOBAL=os.devnull)
    return env


def stop_children(active):
    # Every child owns a process group, including its protocol fixture children.
    # Cancel/exception paths must not leave background suites using the workspace.
    for process, *_ in active:
        try:
            os.killpg(process.pid, signal.SIGKILL)
        except ProcessLookupError:
            pass
    for process, *_ in active:
        process.wait()


def run_tasks(tasks, root, output):
    if (not tasks or len({name for name, _, _ in tasks}) != len(tasks)
            or any(not command or not 1 <= slots <= MAX_PROCESSES for _, command, slots in tasks)):
        raise ValueError('invalid contract task inventory')
    output.mkdir(parents=True, exist_ok=True)
    pending = list(enumerate(tasks))
    active = []
    results = {}
    started = time.monotonic()
    old_umask = os.umask(0o022)
    try:
        while pending or active:
            available = MAX_PROCESSES - sum(item[3] for item in active)
            for index, (name, command, slots) in list(pending):
                if slots > available:
                    continue
                pending.remove((index, (name, command, slots)))
                task_dir = output / str(index + 1)
                temporary = task_dir / 'tmp'
                temporary.mkdir(parents=True)
                log_path = task_dir / 'output.log'
                start = time.monotonic()
                print(f'START {name}', flush=True)
                with log_path.open('wb') as log:
                    try:
                        process = subprocess.Popen(command, cwd=root, env=child_environment(temporary),
                                                   stdout=log, stderr=subprocess.STDOUT, start_new_session=True)
                    except OSError as error:
                        log.write(f'Could not start suite: {type(error).__name__}\n'.encode())
                        process = None
                if process is None:
                    results[index] = report_result(name, 127, start, started, log_path)
                else:
                    active.append((process, index, name, slots, start, log_path))
                    available -= slots
            for item in active[:]:
                process, index, name, slots, start, log_path = item
                status = process.poll()
                if status is None:
                    continue
                stop_children([item])
                results[index] = report_result(name, status, start, started, log_path)
                active.remove(item)
            if active:
                time.sleep(0.05)
    finally:
        stop_children(active)
        os.umask(old_umask)
    ordered = [results[index] for index in range(len(tasks))]
    report = {'seconds': time.monotonic() - started, 'tasks': ordered}
    (output / 'results.json').write_text(json.dumps(report, indent=2) + '\n')
    print(f'Contract results: {output / "results.json"}', flush=True)
    return int(any(result['exit_code'] != 0 for result in ordered))


def report_result(name, status, start, origin, log_path):
    seconds = time.monotonic() - start
    print(f'{"PASS" if status == 0 else "FAIL"} {name}: exit={status}, seconds={seconds:.2f}', flush=True)
    # Print each failed log, including signals, import errors and spawn errors.
    # Success logs remain available beside the machine-readable timing report.
    if status != 0:
        print(f'::group::{name} failed log', flush=True)
        with log_path.open(errors='replace') as log:
            for line in log:
                print(line, end='')
        print('::endgroup::', flush=True)
    return {'name': name, 'exit_code': status, 'seconds': seconds,
            'start_seconds': start - origin, 'log': str(log_path)}


def run_ci_shard(index):
    sys.path.insert(0, str(ROOT / 'tests/ci'))
    suite = unittest.TestSuite()
    for module in CI_SHARDS[index]:
        tests = unittest.defaultTestLoader.loadTestsFromName(module)
        if tests.countTestCases() == 0:
            print('FAIL: empty CI test module: ' + module, file=sys.stderr)
            return 1
        suite.addTests(tests)
    return int(not unittest.TextTestRunner(verbosity=2).run(suite).wasSuccessful())


def interrupted(signum, frame):
    raise InterruptedError('contract runner interrupted')


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--ci-shard', type=int, choices=range(1, len(CI_SHARDS) + 1))
    args = parser.parse_args()
    validate_partition(ROOT)
    if args.ci_shard is not None:
        return run_ci_shard(args.ci_shard - 1)
    signal.signal(signal.SIGTERM, interrupted)
    signal.signal(signal.SIGINT, interrupted)
    output = Path(tempfile.mkdtemp(prefix='python-contracts-'))
    print(f'Contract logs: {output}', flush=True)
    return run_tasks(contract_tasks(), ROOT, output)


if __name__ == '__main__':
    try:
        sys.exit(main())
    except (OSError, ValueError) as error:
        print(f'FAIL: contract runner: {error}', file=sys.stderr)
        sys.exit(1)
