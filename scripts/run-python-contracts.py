#!/usr/bin/env python3
"""Bounded in-job contract runner. Keep the partition and policy pin in lockstep."""
import argparse
from collections import Counter
import ctypes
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
    ('test_runner_witness_liveness',),
    ('test_runner_scan_cost',),
    ('test_runner_scan_benchmark',),
    ('test_inert_paths',),
    ('test_python_contracts',),
    ('test_runner_runnerfix',),
    ('test_runner_runnerfix_mixed',),
)
# Dedicated pool-bearing modules reserve four executing workers; single-worker
# modules reserve one. Protocol fixture subprocesses are not additional suites.
CI_SLOTS = (1, 1, 4, 4, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1)
# Measured sub-module splits (1-based shard index -> total disjoint parts).
# Large single-module suites split deterministically across parallel processes
# on the same 4-vCPU runner under the single parent subreaper.
CI_SHARD_PARTS = {3: 2, 4: 3, 7: 2}
PROVISIONING_SHARDS = (
    ('test_dual_site_cli',),
    ('test_worker_image',),
    ('test_preflight',),
    ('test_ansible_deploy',),
    ('test_s0l_firewall_window',),
    ('test_reproducible', 'test_k3s_addons', 'test_hermes_artifacts'),
)
PROVISIONING_SHARD_PARTS = {1: 3}
SUITE_MODULES = {
    'profiles': ('test_ops_config', 'test_templates'),
    'contracts': ('test_recovery_manifest', 'test_verify_tree'),
}
# Hosted 2-vCPU runners need about twice the 4-core time (longest task ~13.5 min).
TASK_TIMEOUT_SECONDS = 35 * 60
TERMINATE_GRACE_SECONDS = .5
CLEANUP_TIMEOUT_SECONDS = 10
MAX_CLEANUP_PASSES = 256
# Hosted CI runs the tasks in six parallel jobs (`--group N`). Measured
# groups: each long fixture pool leads its own group; every task is listed
# exactly once; with --group, validate_groups refuses a missing or duplicate name.
CI_GROUPS = (
    ('Test ci contracts (shard 4, part 1/3)', 'Test ci contracts (shard 4, part 2/3)',
     'Test ci contracts (shard 4, part 3/3)', 'Test ci contracts (shard 12)',
     'Test ci contracts (shard 13)', 'Test ci contracts (shard 18)'),
    ('Test ci contracts (shard 7, part 1/2)', 'Test ci contracts (shard 7, part 2/2)',
     'Test ci contracts (shard 9)', 'Test ci contracts (shard 14)',
     'Test ci contracts (shard 15)', 'Test ci contracts (shard 17)',
     'Test provisioning contracts (shard 5)'),
    ('Test ci contracts (shard 3, part 1/2)', 'Test ci contracts (shard 3, part 2/2)',
     'Test ci contracts (shard 10)', 'Test ci contracts (shard 11)',
     'Test ci contracts (shard 16)', 'Test provisioning contracts (shard 3)'),
    ('Test provisioning contracts (shard 1, part 1/3)', 'Test provisioning contracts (shard 1, part 2/3)',
     'Test provisioning contracts (shard 1, part 3/3)', 'Test ci contracts (shard 2)',
     'Test ci contracts (shard 19)', 'Offline synthetic site a'),
    ('Test provisioning contracts (shard 6)', 'Test ci contracts (shard 1)', 'Test ci contracts (shard 6)',
     'Test profiles contracts', 'Offline synthetic site b'),
    ('Test ci contracts (shard 5)', 'Test ci contracts (shard 20)', 'Test ci contracts (shard 8)',
     'Test ci contracts (shard 21)', 'Test provisioning contracts (shard 2)',
     'Test provisioning contracts (shard 4)', 'Test recovery contracts'),
)


def validate_partition(root):
    if not CI_SHARDS or any(not group for group in CI_SHARDS):
        raise ValueError('CI partition must contain nonempty shards')
    if not PROVISIONING_SHARDS or any(not group for group in PROVISIONING_SHARDS):
        raise ValueError('provisioning partition must contain nonempty shards')
    inventories = {'ci': tuple(name for group in CI_SHARDS for name in group),
                   'provisioning': tuple(name for group in PROVISIONING_SHARDS for name in group),
                   **SUITE_MODULES}
    if set(inventories) != {'ci', 'profiles', 'provisioning', 'contracts'}:
        raise ValueError('contract suite inventory is incomplete')
    for suite, names in inventories.items():
        directory = root / 'tests' / suite
        discovered = {str(p.relative_to(directory)) for p in directory.rglob('test*.py')}
        modules = [name.replace('.', '/') + '.py' for name in names]
        if (not discovered or any(count != 1 for count in Counter(modules).values())
                or set(modules) != discovered):
            raise ValueError(f'{suite} inventory must cover every test module exactly once')
    if len(CI_SHARDS) != len(CI_SLOTS) or any(n not in (1, 2, 4) for n in CI_SLOTS):
        raise ValueError('CI shard slot inventory is invalid')
    if any(not 1 <= idx <= len(CI_SHARDS) or total < 2 for idx, total in CI_SHARD_PARTS.items()):
        raise ValueError('CI shard part inventory is invalid')
    if any(not 1 <= idx <= len(PROVISIONING_SHARDS) or total < 2 for idx, total in PROVISIONING_SHARD_PARTS.items()):
        raise ValueError('provisioning shard part inventory is invalid')


def validate_groups(tasks):
    names = [name for name, _, _ in tasks]
    grouped = [name for group in CI_GROUPS for name in group]
    if (not CI_GROUPS or any(not group for group in CI_GROUPS)
            or len(grouped) != len(set(grouped)) or sorted(grouped) != sorted(names)):
        raise ValueError('CI task groups must list every contract task exactly once')


def contract_tasks():
    python = sys.executable
    script = str(Path(__file__).resolve())
    tasks = []
    for i, slots in enumerate(CI_SLOTS):
        parts = CI_SHARD_PARTS.get(i + 1, 1)
        if parts == 1:
            tasks.append((f'Test ci contracts (shard {i + 1})',
                          [python, '-B', script, '--ci-shard', str(i + 1)], slots))
        else:
            part_slots = 2 if slots == 4 else 1
            for p in range(1, parts + 1):
                tasks.append((f'Test ci contracts (shard {i + 1}, part {p}/{parts})',
                              [python, '-B', script, '--ci-shard', str(i + 1), '--part', f'{p}/{parts}'], part_slots))
    for i in range(len(PROVISIONING_SHARDS)):
        parts = PROVISIONING_SHARD_PARTS.get(i + 1, 1)
        if parts == 1:
            tasks.append((f'Test provisioning contracts (shard {i + 1})',
                          [python, '-B', script, '--provisioning-shard', str(i + 1)], 1))
        else:
            for p in range(1, parts + 1):
                tasks.append((f'Test provisioning contracts (shard {i + 1}, part {p}/{parts})',
                              [python, '-B', script, '--provisioning-shard', str(i + 1), '--part', f'{p}/{parts}'], 1))
    tasks += [(f'Test {label} contracts',
               [python, '-B', script, '--suite', directory], 1)
              for label, directory in (('profiles', 'profiles'), ('recovery', 'contracts'))]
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


def set_subreaper():
    # Linux orphan adoption is essential: setsid and double-fork are ordinary
    # fixture behavior, so process groups alone cannot establish containment.
    if (sys.platform != 'linux' or not hasattr(os, 'pidfd_open')
            or not hasattr(signal, 'pidfd_send_signal')):
        raise RuntimeError('contract subreaper requires Linux /proc and pidfd support')
    libc = ctypes.CDLL(None, use_errno=True)
    previous = ctypes.c_int()
    if (libc.prctl(37, ctypes.byref(previous), 0, 0, 0) != 0
            or libc.prctl(36, 1, 0, 0, 0) != 0):
        raise OSError(ctypes.get_errno(), 'cannot enable contract child subreaper')
    return libc, previous.value


def process_record(pid):
    # comm can contain spaces and parentheses. Fields after its final ')' begin
    # with state; retain starttime to reject reuse before opening/signalling.
    fields = Path(f'/proc/{pid}/stat').read_text().rsplit(')', 1)[1].split()
    return int(fields[1]), int(fields[19])


def direct_children():
    # Never join separately sampled parent PIDs into an ancestry graph: an
    # intermediate PID can be reused by an unrelated tree during that scan.
    # The single-threaded launcher alone reaps its children, so a direct child
    # cannot be reused between this read and signalling. Recheck nevertheless.
    found = {}
    parent = os.getpid()
    for task in Path(f'/proc/{parent}/task').iterdir():
        for value in (task / 'children').read_text().split():
            pid = int(value)
            try:
                ppid, started = process_record(pid)
            except (FileNotFoundError, ProcessLookupError):
                continue
            if ppid == parent:
                found[pid] = started
    return found


def signal_child(pid, started, signum):
    try:
        fd = os.pidfd_open(pid)
    except ProcessLookupError:
        return
    try:
        # Pin identity, then verify BOTH generation and current direct parent
        # immediately before signalling. No reaping occurs in this interval.
        if process_record(pid) == (os.getpid(), started):
            signal.pidfd_send_signal(fd, signum)
    except (FileNotFoundError, ProcessLookupError):
        pass
    finally:
        os.close(fd)


def has_live_threads(pid):
    # Already terminated orphans only need reaping. A zombie group leader can
    # still have live threads, so its own stat alone cannot establish exit.
    try:
        for task in Path(f'/proc/{pid}/task').iterdir():
            try:
                state = (task / 'stat').read_text().rsplit(')', 1)[1].split()[0]
            except (FileNotFoundError, ProcessLookupError):
                continue
            if state not in ('Z', 'X', 'x'):
                return True
    except (FileNotFoundError, ProcessLookupError):
        pass
    return False


def stop_children(active):
    """Drain successive direct-child generations, bounded even if forks continue."""
    leaked = False
    deadline = time.monotonic() + CLEANUP_TIMEOUT_SECONDS

    def check_deadline():
        if time.monotonic() >= deadline:
            raise TimeoutError('contract cleanup incomplete: deadline expired; children may remain')

    for _ in range(MAX_CLEANUP_PASSES):
        check_deadline()
        remaining = direct_children()
        leaked = leaked or any(has_live_threads(pid) for pid in remaining)
        for pid, started in remaining.items():
            check_deadline()
            signal_child(pid, started, signal.SIGTERM)
        grace = min(deadline, time.monotonic() + TERMINATE_GRACE_SECONDS)
        while time.monotonic() < grace and any(has_live_threads(pid) for pid in remaining):
            time.sleep(.02)
        for pid, started in remaining.items():
            check_deadline()
            signal_child(pid, started, signal.SIGKILL)
        for process, *_ in active:
            check_deadline()
            process.poll()
        # Grandchildren become our direct children on their parents' exit.
        # Only the kernel's ECHILD plus an empty listing establishes exhaustion.
        no_children = False
        while True:
            check_deadline()
            try:
                pid, _ = os.waitpid(-1, os.WNOHANG)
            except ChildProcessError:
                no_children = True
                break
            if pid == 0:
                break
        if not remaining and no_children:
            return leaked
        time.sleep(.02)
    raise TimeoutError('contract cleanup incomplete: pass limit exceeded; children may remain')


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
    cancelled = []

    def interrupted(signum, frame):
        # Defer raising until Popen's handle has been registered. In particular,
        # never raise an OSError subclass inside the ordinary launch-error arm.
        if not cancelled:
            cancelled.append(signum)

    def check_cancellation():
        if cancelled:
            raise InterruptedError('contract runner cancelled by ' + signal.Signals(cancelled[0]).name)

    handlers = {sig: signal.signal(sig, interrupted) for sig in (signal.SIGTERM, signal.SIGINT)}
    subreaper = None
    leaked = False
    try:
        subreaper = set_subreaper()
        direct_children()  # Refuse an inaccessible /proc before starting any work.
        fd = os.pidfd_open(os.getpid())
        os.close(fd)  # Refuse kernels/sandboxes without usable pidfds before spawn.
        while pending or active:
            check_cancellation()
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
                    except InterruptedError:
                        raise
                    except OSError as error:
                        log.write(f'Could not start suite: {type(error).__name__}\n'.encode())
                        process = None
                if process is None:
                    results[index] = report_result(name, 127, start, started, log_path)
                else:
                    active.append((process, index, name, slots, start, log_path))
                    available -= slots
                check_cancellation()
            for item in active[:]:
                process, index, name, slots, start, log_path = item
                status = process.poll()
                if status is None:
                    if time.monotonic() - start >= TASK_TIMEOUT_SECONDS:
                        raise TimeoutError(f'contract task timeout: {name}')
                    continue
                results[index] = report_result(name, status, start, started, log_path)
                active.remove(item)
            if active:
                time.sleep(0.05)
    finally:
        try:
            if subreaper is not None:
                leaked = stop_children(active)
                libc, previous = subreaper
                if libc.prctl(36, previous, 0, 0, 0) != 0:
                    raise OSError(ctypes.get_errno(), 'cannot restore child subreaper state')
        finally:
            os.umask(old_umask)
            for sig, handler in handlers.items():
                signal.signal(sig, handler)
    check_cancellation()
    if leaked:
        print('FAIL: leaked descendants at task exit; terminated and reaped', flush=True)
    ordered = [results[index] for index in range(len(tasks))]
    report = {'seconds': time.monotonic() - started, 'tasks': ordered, 'leaked_descendants': leaked}
    (output / 'results.json').write_text(json.dumps(report, indent=2) + '\n')
    print(f'Contract results: {output / "results.json"}', flush=True)
    return int(leaked or any(result['exit_code'] != 0 for result in ordered))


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


def parse_part(value):
    if value is None:
        return None
    pieces = value.split('/')
    if len(pieces) != 2 or not all(p.isdigit() for p in pieces):
        raise ValueError(f'invalid shard part: {value}')
    index, total = int(pieces[0]), int(pieces[1])
    if total < 2 or not 1 <= index <= total:
        raise ValueError(f'invalid shard part bounds: {value}')
    return index, total


def run_ci_shard(index, part=None):
    return run_suite('ci', CI_SHARDS[index], part=part)


def test_key(test):
    module = sys.modules[type(test).__module__]
    return str(Path(module.__file__).resolve()), test.id()


def test_cases(suite):
    for test in suite:
        if isinstance(test, unittest.TestSuite):
            yield from test_cases(test)
        else:
            yield test


class InventoryResult(unittest.TextTestResult):
    def __init__(self, *args, **kwargs):
        super().__init__(*args, **kwargs)
        self.executed = Counter()

    def startTest(self, test):
        self.executed[test_key(test)] += 1
        super().startTest(test)


def run_suite(directory, modules, part=None):
    path = ROOT / 'tests' / directory
    sys.path.insert(0, str(path))
    suite = unittest.TestSuite()
    expected_files = {str((path / (name.replace('.', '/') + '.py')).resolve()) for name in modules}
    for module in modules:
        tests = unittest.defaultTestLoader.loadTestsFromName(module)
        if tests.countTestCases() == 0:
            print('FAIL: empty contract test module: ' + module, file=sys.stderr)
            return 1
        suite.addTest(tests)
    selected = Counter(test_key(test) for test in test_cases(suite))
    if (len(modules) != len(set(modules)) or {key[0] for key in selected} != expected_files
            or any(count != 1 for count in selected.values())):
        print('FAIL: selected test inventory contains missing, foreign or duplicate tests', file=sys.stderr)
        return 1
    if part is not None:
        index, total = part
        ordered = sorted(test_cases(suite), key=test_key)
        chosen = [test for i, test in enumerate(ordered) if i % total == index - 1]
        if not chosen:
            print(f'FAIL: empty shard part {index}/{total}', file=sys.stderr)
            return 1
        suite = unittest.TestSuite(chosen)
        selected = Counter(test_key(test) for test in chosen)
    result = unittest.TextTestRunner(verbosity=2, resultclass=InventoryResult).run(suite)
    if result.executed != selected:
        print('FAIL: executed test inventory differs from selected tests', file=sys.stderr)
        return 1
    print(f'Inventory {directory}: {len(modules)} modules, {result.testsRun} tests', flush=True)
    return int(not result.wasSuccessful())


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    selection = parser.add_mutually_exclusive_group()
    selection.add_argument('--ci-shard', type=int, choices=range(1, len(CI_SHARDS) + 1))
    selection.add_argument('--provisioning-shard', type=int, choices=range(1, len(PROVISIONING_SHARDS) + 1))
    selection.add_argument('--suite', choices=tuple(SUITE_MODULES))
    selection.add_argument('--group', type=int, choices=range(1, len(CI_GROUPS) + 1))
    parser.add_argument('--part')
    args = parser.parse_args()
    validate_partition(ROOT)
    part = parse_part(args.part)
    if part is not None and args.ci_shard is None and args.provisioning_shard is None:
        raise ValueError('--part requires --ci-shard or --provisioning-shard')
    if args.ci_shard is not None:
        return run_ci_shard(args.ci_shard - 1, part=part)
    if args.provisioning_shard is not None:
        return run_suite('provisioning', PROVISIONING_SHARDS[args.provisioning_shard - 1], part=part)
    if args.suite is not None:
        return run_suite(args.suite, SUITE_MODULES[args.suite])
    tasks = contract_tasks()
    if args.group is not None:
        validate_groups(tasks)
        tasks = [task for task in tasks if task[0] in CI_GROUPS[args.group - 1]]
    output = Path(tempfile.mkdtemp(prefix='python-contracts-'))
    print(f'Contract logs: {output}', flush=True)
    return run_tasks(tasks, ROOT, output)


if __name__ == '__main__':
    try:
        sys.exit(main())
    except (OSError, ValueError) as error:
        print(f'FAIL: contract runner: {error}', file=sys.stderr)
        sys.exit(1)
