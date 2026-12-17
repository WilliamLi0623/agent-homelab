"""Real subprocess oracles for bounded, fail-closed contract sharding."""
import contextlib
import ctypes
import importlib.util
import io
import json
import os
from pathlib import Path
import signal
import subprocess
import sys
import tempfile
import time
import unittest
from unittest import mock

ROOT = Path(__file__).resolve().parents[2]


def wait_for(predicate, timeout=10):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if predicate():
            return
        time.sleep(.01)
    raise AssertionError('native subprocess handshake timed out')


@unittest.skipUnless(sys.platform == 'linux', 'Linux subreaper and /proc contract')
class NativeContainment(unittest.TestCase):
    """The test is a backup subreaper so RED probes cannot leave orphan zombies."""
    cleanup_timeout = 10
    cleanup_passes = 256

    def setUp(self):
        self.libc = ctypes.CDLL(None, use_errno=True)
        self.previous = ctypes.c_int()
        self.assertEqual(self.libc.prctl(37, ctypes.byref(self.previous), 0, 0, 0), 0)
        self.assertEqual(self.libc.prctl(36, 1, 0, 0, 0), 0)
        self.addCleanup(self.libc.prctl, 36, self.previous.value, 0, 0, 0)
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.directory = Path(self.tmp.name)
        self.launcher = None
        self.addCleanup(self.contain_red_probe)

    def child_record(self, pid):
        fields = Path(f'/proc/{pid}/stat').read_text().rsplit(')', 1)[1].split()
        return int(fields[1]), int(fields[19])

    def kill_child(self, pid, started):
        try:
            fd = os.pidfd_open(pid)
        except ProcessLookupError:
            return
        try:
            # No reaping between sampling and signalling. Pin the target, then
            # recheck its generation AND current parent immediately before kill.
            if self.child_record(pid) == (os.getpid(), started):
                signal.pidfd_send_signal(fd, signal.SIGKILL)
        except (FileNotFoundError, ProcessLookupError):
            pass
        finally:
            os.close(fd)

    def contain_red_probe(self):
        # Independent of the launcher, which may be broken under mutation.
        # Never follow a numeric child into another process's child lists.
        # setUp must enable subreaping before any probe children are spawned.
        deadline = time.monotonic() + self.cleanup_timeout

        def check_deadline():
            if time.monotonic() >= deadline:
                raise TimeoutError('backup cleanup incomplete: deadline expired')

        for _ in range(self.cleanup_passes):
            check_deadline()
            children = {}
            parent = os.getpid()
            for task in Path(f'/proc/{parent}/task').iterdir():
                check_deadline()
                for value in (task / 'children').read_text().split():
                    check_deadline()
                    pid = int(value)
                    try:
                        ppid, started = self.child_record(pid)
                    except (FileNotFoundError, ProcessLookupError):
                        continue
                    if ppid == parent:
                        children[pid] = started
            for pid, started in children.items():
                check_deadline()
                self.kill_child(pid, started)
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
            if not children and no_children:
                if self.launcher is not None:
                    self.launcher.poll()  # Synchronize the already reaped handle.
                return
            time.sleep(.01)
        raise TimeoutError('backup cleanup incomplete: pass limit exceeded')

    def launch(self, body, *, mode='', tasks=1):
        child = self.directory / 'shard.py'
        child.write_text(body)
        wrapper = self.directory / 'launcher.py'
        wrapper.write_text('''import importlib.util, os, signal, subprocess, sys, time
from pathlib import Path
spec = importlib.util.spec_from_file_location('contracts_runner', sys.argv[1])
run = importlib.util.module_from_spec(spec)
spec.loader.exec_module(run)
directory = Path(sys.argv[2])
mode = sys.argv[3]
count = int(sys.argv[4])
real_record = run.process_record
real_signal = signal.pidfd_send_signal
def audited_signal(fd, signum, *args):
    fields = dict(line.split(':', 1) for line in Path(f'/proc/self/fdinfo/{fd}').read_text().splitlines())
    pid = int(fields['Pid'])
    parent, started = real_record(pid)
    with (directory / 'signals').open('a') as log:
        log.write(f'{pid} {parent} {int(signum)}\\n')
    return real_signal(fd, signum, *args)
run.signal.pidfd_send_signal = audited_signal
if mode == 'stale-ancestor':
    # Deterministic mixed-generation record: D has already been reaped by P
    # and its numeric PID reused by an unrelated parent of the bystander U.
    unrelated = int((directory / 'unrelated.pid').read_text())
    def stale_record(pid):
        record = real_record(pid)
        if (pid == unrelated and (directory / 'parent.pid').exists()
                and not (directory / 'injected').exists()):
            (directory / 'injected').touch()
            return int((directory / 'parent.pid').read_text()), record[1] - 1
        return record
    run.process_record = stale_record
if mode == 'deadline':
    run.CLEANUP_TIMEOUT_SECONDS = .2
    # Real child remains alive, modeling a kernel/signal path unable to drain.
    run.signal.pidfd_send_signal = lambda *args: None
if mode == 'pass-limit':
    run.MAX_CLEANUP_PASSES = 2
    run.signal.pidfd_send_signal = lambda *args: None
if mode == 'empty-first-list':
    real_children = getattr(run, 'direct_children', run.__dict__.get('descendants'))
    def empty_first_list():
        if (directory / 'ready').exists() and not (directory / 'empty-list').exists():
            (directory / 'empty-list').touch()
            return {}
        return real_children()
    if hasattr(run, 'direct_children'):
        run.direct_children = empty_first_list
    else:
        run.descendants = empty_first_list
run.contract_tasks = lambda: [(f'probe-{i}', [sys.executable, '-B', str(directory / 'shard.py'), str(directory), str(i)], 1) for i in range(count)]
real_popen = subprocess.Popen
def spawn(*args, **kwargs):
    process = real_popen(*args, **kwargs)
    (directory / 'spawned.pid').write_text(str(process.pid))
    if mode == 'spawn-signal':
        os.kill(os.getpid(), signal.SIGTERM)
    if mode == 'spawn-interrupted':
        raise InterruptedError('synthetic interrupted spawn')
    if mode == 'exception':
        raise RuntimeError('synthetic post-spawn exception')
    return process
if mode in ('spawn-signal', 'spawn-interrupted', 'exception'):
    run.subprocess.Popen = spawn
if mode == 'subreaper-failure':
    import ctypes
    from unittest.mock import Mock
    ctypes.CDLL = Mock(return_value=Mock(prctl=Mock(return_value=-1)))
if mode == 'timeout':
    run.TASK_TIMEOUT_SECONDS = .3
sys.argv = [str(directory / 'launcher.py')]
try:
    status = run.main()
except BaseException as error:
    print(type(error).__name__ + ': ' + str(error), flush=True)
    sys.exit(1)
sys.exit(status)
''')
        self.log = self.directory / 'launcher.log'
        with self.log.open('w') as log:
            self.launcher = subprocess.Popen(
                [sys.executable, '-B', str(wrapper), str(ROOT / 'scripts/run-python-contracts.py'),
                 str(self.directory), mode, str(tasks)], stdout=log, stderr=subprocess.STDOUT)
        return self.launcher

    def assert_reaped(self, *names):
        self.launcher.wait(timeout=15)
        output = self.log.read_text()
        self.assertNotEqual(self.launcher.returncode, 0, output)
        self.assert_direct_signals()
        for name in names:
            pid = int((self.directory / name).read_text())
            self.assertFalse(Path(f'/proc/{pid}').exists(),
                             f'{name} still exists (alive OR zombie) after launcher exit: {output}')
        return output

    def assert_direct_signals(self):
        path = self.directory / 'signals'
        if path.exists():
            for line in path.read_text().splitlines():
                pid, parent, signum = map(int, line.split())
                self.assertEqual(parent, self.launcher.pid,
                                 f'signal {signum} sent to non-direct child {pid}')

    def bystander(self):
        """An unrelated D -> U tree; U records TERM and stays alive."""
        leaf = '''import os, signal, sys, time
from pathlib import Path
root = Path(sys.argv[1])
signal.signal(signal.SIGTERM, lambda *_: (root / 'bystander-signalled').touch())
(root / 'bystander.pid').write_text(str(os.getpid()))
time.sleep(60)
'''
        parent = '''import os, subprocess, sys, time
from pathlib import Path
root = Path(sys.argv[1])
(root / 'unrelated.pid').write_text(str(os.getpid()))
subprocess.Popen([sys.executable, '-B', '-c', sys.argv[2], str(root)])
time.sleep(60)
'''
        process = subprocess.Popen([sys.executable, '-B', '-c', parent, str(self.directory), leaf])
        self.addCleanup(process.wait, timeout=10)
        self.addCleanup(process.kill)
        wait_for(lambda: (self.directory / 'bystander.pid').exists())
        return process

    def assert_bystander_untouched(self, parent):
        self.assertIsNone(parent.poll(), 'unrelated parent was killed')
        pid = int((self.directory / 'bystander.pid').read_text())
        stat = Path(f'/proc/{pid}/stat')
        self.assertTrue(stat.exists(), 'unrelated child disappeared')
        self.assertNotIn(stat.read_text().rsplit(')', 1)[1].split()[0], ('Z', 'X', 'x'))
        self.assertFalse((self.directory / 'bystander-signalled').exists(),
                         'unrelated child received SIGTERM')

    def backup_probe(self, mode):
        # The outer oracle must adopt leftovers even when the inner helper's
        # subreaper setup is under mutation. It owns the unrelated bystander.
        self.assertEqual(ctypes.CDLL(None).prctl(36, 1, 0, 0, 0), 0)
        unrelated = self.bystander()
        wrapper = r'''import ctypes, os, signal, sys, time
from pathlib import Path
from unittest import mock
import test_python_contracts as tests
root, mode, unrelated = Path(sys.argv[1]), sys.argv[2], int(sys.argv[3])
case = tests.NativeContainment()
if mode == 'subreaper-failure':
    refused = mock.Mock(prctl=mock.Mock(side_effect=lambda op, *args: 0 if op == 37 else -1))
    with mock.patch.object(tests.ctypes, 'CDLL', return_value=refused):
        case.setUp()
    (root / 'spawned').touch()
    raise AssertionError('backup accepted failed subreaper setup')
case.setUp()
if os.fork() == 0:
    for depth in range(3):
        (root / f'backup-{depth}.pid').write_text(str(os.getpid()))
        if depth == 2 or os.fork(): break
        os.setsid()
    time.sleep(60)
    os._exit(0)
tests.wait_for(lambda: (root / 'backup-2.pid').exists())
first = int((root / 'backup-0.pid').read_text())
real_read, real_open, real_send = Path.read_text, os.pidfd_open, signal.pidfd_send_signal
boundary = boundary_read = False
def opened(pid, *args):
    global boundary, boundary_read
    fd = real_open(pid, *args)
    boundary = (pid == first and mode in ('parent', 'start')
                and not (root / 'boundary').exists())
    boundary_read = boundary
    if boundary: (root / 'boundary').touch()
    return fd
def read(path, *args, **kwargs):
    global boundary_read
    value = real_read(path, *args, **kwargs)
    if path.name == 'children' and str(path).startswith('/proc/'):
        parent = int(path.parts[2])
        if parent != os.getpid(): (root / 'recursive-read').touch()
        target = os.getpid() if mode == 'stale-direct' else first
        if mode in ('stale-direct', 'stale-intermediate') and parent == target:
            (root / 'injected').touch()
            return value + f' {unrelated}'
        if mode == 'empty-first-list' and not (root / 'injected').exists():
            (root / 'injected').touch()
            return ''
    if boundary_read and path == Path(f'/proc/{first}/stat'):
        boundary_read = False
        prefix, fields = value.rsplit(')', 1)
        fields = fields.split()
        index = 1 if mode == 'parent' else 19
        fields[index] = str(int(fields[index]) + 1)
        return prefix + ') ' + ' '.join(fields)
    return value
def sent(fd, signum, *args):
    fields = dict(line.split(':', 1) for line in real_read(Path(f'/proc/self/fdinfo/{fd}')).splitlines())
    pid = int(fields['Pid'])
    with (root / 'backup-signals').open('a') as log:
        log.write(f'{pid} {int(signum)}\n')
    if boundary: (root / 'invalid-send').touch()
    if mode not in ('deadline', 'pass-limit'): return real_send(fd, signum, *args)
case.cleanup_timeout = .15 if mode == 'deadline' else 10
case.cleanup_passes = 2 if mode == 'pass-limit' else 256
try:
    with mock.patch.object(Path, 'read_text', read), \
            mock.patch.object(os, 'pidfd_open', opened), \
            mock.patch.object(signal, 'pidfd_send_signal', sent):
        try:
            case.contain_red_probe()
        except TimeoutError as error:
            (root / 'incomplete').write_text(str(error))
        else:
            # Check before the unpatched final cleanup can hide an early return.
            for depth in range(3):
                pid = int((root / f'backup-{depth}.pid').read_text())
                assert not Path(f'/proc/{pid}').exists(), 'backup returned with a live or unreaped child'
            try:
                os.waitpid(-1, os.WNOHANG)
            except ChildProcessError:
                pass
            else:
                raise AssertionError('backup returned before ECHILD')
            (root / 'complete').touch()
finally:
    # Remove all injected observations before the probe's own final cleanup.
    case.cleanup_timeout, case.cleanup_passes = 10, 256
    case.doCleanups()
'''
        log = self.directory / 'backup.log'
        with log.open('w') as output:
            self.launcher = subprocess.Popen(
                [sys.executable, '-B', '-c', wrapper, str(self.directory), mode, str(unrelated.pid)],
                cwd=ROOT / 'tests/ci', stdout=output, stderr=subprocess.STDOUT)
        self.launcher.wait(timeout=5)
        # These assertions precede the outer oracle's cleanup, including on RED.
        self.assert_bystander_untouched(unrelated)
        self.assertFalse((self.directory / 'invalid-send').exists(),
                         'backup signalled after a changed identity at pidfd_open')
        if mode == 'subreaper-failure':
            self.assertNotEqual(self.launcher.returncode, 0, log.read_text())
            self.assertFalse((self.directory / 'spawned').exists())
            return
        self.assertEqual(self.launcher.returncode, 0, log.read_text())
        if mode in ('deadline', 'pass-limit'):
            self.assertFalse((self.directory / 'complete').exists())
            error = (self.directory / 'incomplete').read_text()
            self.assertIn('cleanup incomplete', error)
            self.assertIn(mode.replace('-', ' '), error)
        else:
            self.assertTrue((self.directory / 'complete').exists())
        self.assertFalse((self.directory / 'recursive-read').exists(),
                         'backup read a descendant child list')
        if mode in ('parent', 'start'):
            self.assertTrue((self.directory / 'boundary').exists())
        if mode in ('stale-direct', 'empty-first-list'):
            self.assertTrue((self.directory / 'injected').exists())
        signals = (self.directory / 'backup-signals').read_text().splitlines()
        children = {int((self.directory / f'backup-{depth}.pid').read_text()) for depth in range(3)}
        self.assertTrue(signals)
        for line in signals:
            pid, signum = map(int, line.split())
            self.assertIn(pid, children, 'backup signalled a bystander')
            self.assertEqual(signum, signal.SIGKILL)
        for pid in children:
            self.assertFalse(Path(f'/proc/{pid}').exists(), 'backup child remains alive or unreaped')

    def test_backup_stale_direct_record_never_signals_bystander(self):
        self.backup_probe('stale-direct')

    def test_backup_stale_intermediate_record_never_signals_bystander(self):
        self.backup_probe('stale-intermediate')

    def test_backup_rechecks_parent_after_pidfd_open(self):
        self.backup_probe('parent')

    def test_backup_rechecks_start_time_after_pidfd_open(self):
        self.backup_probe('start')

    def test_backup_subreaper_failure_prevents_spawn(self):
        self.backup_probe('subreaper-failure')

    def test_backup_requires_echild_after_empty_list(self):
        self.backup_probe('empty-first-list')

    def test_backup_deadline_fails_closed(self):
        self.backup_probe('deadline')

    def test_backup_pass_limit_fails_closed(self):
        self.backup_probe('pass-limit')

    def test_stale_ancestor_record_never_signals_a_bystander(self):
        unrelated = self.bystander()
        self.launch('''import os, sys, time
from pathlib import Path
Path(sys.argv[1], 'parent.pid').write_text(str(os.getpid()))
time.sleep(60)
''', mode='stale-ancestor')
        wait_for(lambda: (self.directory / 'parent.pid').exists())
        self.launcher.terminate()
        self.launcher.wait(timeout=10)
        # Check the victim before the independent backup subreaper cleans up.
        self.assert_bystander_untouched(unrelated)
        self.assertFalse((self.directory / 'injected').exists(),
                         'cleanup read unrelated ancestor records')
        self.assert_reaped('parent.pid')

    def test_signalling_rechecks_start_time_and_direct_parent_with_real_pidfds(self):
        unrelated = self.bystander()
        run = runner()
        send = getattr(run, 'signal_child', run.__dict__.get('signal_descendant'))
        pid = int((self.directory / 'bystander.pid').read_text())
        parent, started = run.process_record(pid)
        self.assertNotEqual(parent, os.getpid())
        with mock.patch.object(run.signal, 'pidfd_send_signal', wraps=signal.pidfd_send_signal) as called:
            send(pid, started, signal.SIGTERM)
            called.assert_not_called()
        self.assert_bystander_untouched(unrelated)
        # D is our real direct child but the snapshot has the wrong generation.
        _, started = run.process_record(unrelated.pid)
        with mock.patch.object(run.signal, 'pidfd_send_signal', wraps=signal.pidfd_send_signal) as called:
            send(unrelated.pid, started - 1, signal.SIGTERM)
            called.assert_not_called()
        # Move the observed parent at the pidfd boundary. Verification must be
        # after pidfd_open, not only during candidate selection.
        real_open = os.pidfd_open
        def changed_parent(pid):
            fd = real_open(pid)
            run.process_record = lambda _: (os.getppid(), started)
            return fd
        with mock.patch.object(run.os, 'pidfd_open', side_effect=changed_parent), \
                mock.patch.object(run.signal, 'pidfd_send_signal', wraps=signal.pidfd_send_signal) as called:
            send(unrelated.pid, started, signal.SIGTERM)
            called.assert_not_called()
        self.assert_bystander_untouched(unrelated)

    def test_multilevel_chain_with_middle_exits_is_dead_and_reaped(self):
        self.launch('''import os, signal, sys, time
from pathlib import Path
root = Path(sys.argv[1])
for depth in range(7):
    (root / f'chain-{depth}.pid').write_text(str(os.getpid()))
    signal.signal(signal.SIGTERM, signal.SIG_IGN if depth in (0, 2, 4, 6) else signal.SIG_DFL)
    if depth == 6 or os.fork(): break
    os.setsid()
if depth == 6: (root / 'ready').touch()
while not (root / 'ready').exists(): time.sleep(.01)
if depth in (1, 3, 5): os._exit(0)
time.sleep(60)
''')
        wait_for(lambda: (self.directory / 'ready').exists())
        def middle_exited(depth):
            pid = int((self.directory / f'chain-{depth}.pid').read_text())
            path = Path(f'/proc/{pid}/stat')
            return not path.exists() or path.read_text().rsplit(')', 1)[1].split()[0] == 'Z'
        wait_for(lambda: all(middle_exited(depth) for depth in (1, 3, 5)))
        self.launcher.terminate()
        self.assert_reaped(*(f'chain-{i}.pid' for i in range(7)))

    def test_continuous_forker_is_bounded_and_reaped(self):
        self.launch('''import os, signal, sys, time
from pathlib import Path
root = Path(sys.argv[1])
signal.signal(signal.SIGTERM, signal.SIG_IGN)
(root / 'forker.pid').write_text(str(os.getpid()))
while True:
    if os.fork() == 0:
        os.setsid()
        (root / f'fork-{os.getpid()}.pid').write_text(str(os.getpid()))
        time.sleep(60)
        os._exit(0)
    (root / 'ready').touch()
    time.sleep(.02)  # Rate-limited fixture, not an exponential fork bomb.
''')
        wait_for(lambda: len(list(self.directory.glob('fork-*.pid'))) >= 2)
        started = time.monotonic()
        self.launcher.terminate()
        self.launcher.wait(timeout=8)
        self.assertLess(time.monotonic() - started, 8)
        self.assert_reaped('forker.pid', *(p.name for p in self.directory.glob('fork-*.pid')))

    def test_cleanup_requires_echild_even_if_child_listing_is_empty(self):
        self.launch("from pathlib import Path; import sys, time; Path(sys.argv[1], 'ready').touch(); time.sleep(60)",
                    mode='empty-first-list')
        wait_for(lambda: (self.directory / 'ready').exists())
        self.launcher.terminate()
        self.launcher.wait(timeout=10)
        self.assertTrue((self.directory / 'empty-list').exists())
        self.assert_direct_signals()
        self.assertTrue((self.directory / 'signals').exists(), 'empty listing bypassed live child')
        self.assertNotIn('cleanup incomplete', self.log.read_text().lower())

    def test_cleanup_deadline_fails_closed_instead_of_waiting_forever(self):
        self.launch("from pathlib import Path; import sys, time; Path(sys.argv[1], 'ready').touch(); time.sleep(60)",
                    mode='deadline')
        wait_for(lambda: (self.directory / 'ready').exists())
        self.launcher.terminate()
        self.launcher.wait(timeout=3)
        self.assertNotEqual(self.launcher.returncode, 0)
        output = self.log.read_text().lower()
        self.assertIn('cleanup incomplete', output)
        self.assertIn('deadline', output)
        self.assertNotIn('contract results:', output)

    def test_cleanup_pass_limit_fails_closed(self):
        self.launch("from pathlib import Path; import sys, time; Path(sys.argv[1], 'ready').touch(); time.sleep(60)",
                    mode='pass-limit')
        wait_for(lambda: (self.directory / 'ready').exists())
        self.launcher.terminate()
        self.launcher.wait(timeout=3)
        self.assertNotEqual(self.launcher.returncode, 0)
        self.assertIn('cleanup incomplete', self.log.read_text().lower())
        self.assertIn('pass limit', self.log.read_text().lower())

    def detached_body(self, ending='time.sleep(60)', *, double_fork=False):
        payload = '''import os, signal, sys, time
from pathlib import Path
signal.signal(signal.SIGTERM, signal.SIG_IGN)
if sys.argv[3] == 'double':
    if os.fork(): os._exit(0)
    os.setsid()
    if os.fork(): os._exit(0)
Path(sys.argv[1], sys.argv[2] + '.pid').write_text(str(os.getpid()))
time.sleep(60)
'''
        return f'''import subprocess, sys, time
from pathlib import Path
directory = Path(sys.argv[1])
index = sys.argv[2]
child = subprocess.Popen([sys.executable, '-B', '-c', {payload!r}, str(directory), index,
                          {'double' if double_fork else 'single'!r}], start_new_session=True)
deadline = time.monotonic() + 10
while not (directory / (index + '.pid')).exists():
    if time.monotonic() > deadline: raise RuntimeError('descendant not ready')
    time.sleep(.01)
{ending}
'''

    def test_sigterm_reaps_detached_descendant(self):
        self.launch(self.detached_body())
        wait_for(lambda: (self.directory / '0.pid').exists())
        self.launcher.send_signal(signal.SIGTERM)
        output = self.assert_reaped('0.pid')
        self.assertIn('cancel', output.lower())

    def test_sigint_reaps_double_forked_descendant(self):
        self.launch(self.detached_body(double_fork=True))
        wait_for(lambda: (self.directory / '0.pid').exists())
        self.launcher.send_signal(signal.SIGINT)
        output = self.assert_reaped('0.pid')
        self.assertIn('cancel', output.lower())

    def test_normal_exit_reports_and_reaps_leaked_descendant(self):
        self.launch(self.detached_body('raise SystemExit(0)'))
        wait_for(lambda: (self.directory / '0.pid').exists())
        output = self.assert_reaped('0.pid')
        self.assertIn('leak', output.lower())

    def test_two_failing_shards_reap_both_detached_descendants(self):
        self.launch(self.detached_body('raise SystemExit(7)'), tasks=2)
        wait_for(lambda: all((self.directory / f'{i}.pid').exists() for i in range(2)))
        output = self.assert_reaped('0.pid', '1.pid')
        for i in range(2):
            self.assertIn(f'FAIL probe-{i}: exit=7', output)

    def test_real_reset_acceptance_cancel_first_fixture_is_contained(self):
        self.launch(f'''import sys, time
from pathlib import Path
sys.path.insert(0, {str(ROOT / 'tests/ci')!r})
from test_workflow_policy import ResetAcceptanceTests
case = ResetAcceptanceTests()
case.setUp()
root = Path(sys.argv[1])
workspace, cache, summary = root / 'workspace', root / 'cache', root / 'summary'
workspace.mkdir()
cache.mkdir()
child = case.execute(workspace, cache, summary, 'cancel-first', background=True)
(root / 'bash.pid').write_text(str(child.pid))
while not summary.exists(): time.sleep(.01)
(root / 'ready').touch()
child.wait()
''')
        wait_for(lambda: (self.directory / 'ready').exists())
        self.launcher.terminate()
        self.assert_reaped('bash.pid')

    def test_real_signal_between_spawn_and_handle_return_is_cancellation(self):
        self.launch('import time; time.sleep(60)', mode='spawn-signal')
        output = self.assert_reaped('spawned.pid')
        self.assertIn('cancel', output.lower())
        self.assertNotIn('Could not start suite', output)

    def test_interrupted_spawn_is_not_an_executable_launch_error(self):
        self.launch('import time; time.sleep(60)', mode='spawn-interrupted')
        output = self.assert_reaped('spawned.pid')
        self.assertIn('interrupted', output.lower())
        self.assertNotIn('Could not start suite', output)

    def test_exception_after_spawn_still_reaps_child(self):
        self.launch('import time; time.sleep(60)', mode='exception')
        self.assert_reaped('spawned.pid')

    def test_subreaper_failure_aborts_before_spawning(self):
        self.launch("from pathlib import Path; import sys; Path(sys.argv[1], 'ran').touch()",
                    mode='subreaper-failure')
        output = self.assert_reaped()
        self.assertIn('subreaper', output.lower())
        self.assertFalse((self.directory / 'ran').exists())

    def test_watchdog_reaps_detached_descendant(self):
        self.launch(self.detached_body(), mode='timeout')
        wait_for(lambda: (self.directory / '0.pid').exists())
        output = self.assert_reaped('0.pid')
        self.assertIn('timeout', output.lower())

    def test_terminated_orphans_are_reaped_without_a_live_leak_failure(self):
        self.launch('''import os, subprocess, sys, time
from pathlib import Path
root = Path(sys.argv[1])
child = subprocess.Popen([sys.executable, '-c', 'pass'], start_new_session=True)
(root / 'exited.pid').write_text(str(child.pid))
while Path(f'/proc/{child.pid}/stat').read_text().rsplit(')', 1)[1].split()[0] != 'Z':
    time.sleep(.01)
os._exit(0)
''')
        self.launcher.wait(timeout=15)
        self.assertEqual(self.launcher.returncode, 0, self.log.read_text())
        pid = int((self.directory / 'exited.pid').read_text())
        self.assertFalse(Path(f'/proc/{pid}').exists(), 'adopted zombie was not reaped')

    def test_cleanup_rescans_a_child_forked_during_termination(self):
        child = '''import os, signal, sys, time
from pathlib import Path
root = Path(sys.argv[1])
def fork_on_term(signum, frame):
    signal.signal(signal.SIGTERM, signal.SIG_IGN)
    if os.fork() == 0:
        os.setsid()
        (root / 'late.pid').write_text(str(os.getpid()))
signal.signal(signal.SIGTERM, fork_on_term)
(root / 'early.pid').write_text(str(os.getpid()))
time.sleep(60)
'''
        self.launch(f'''import subprocess, sys, time
from pathlib import Path
root = Path(sys.argv[1])
subprocess.Popen([sys.executable, '-B', '-c', {child!r}, str(root)], start_new_session=True)
while not (root / 'early.pid').exists(): time.sleep(.01)
''')
        self.assert_reaped('early.pid', 'late.pid')


class RecursiveInventory(unittest.TestCase):
    def test_loaded_and_executed_test_inventory_cannot_omit_duplicate_or_substitute(self):
        for kind in ('duplicate', 'omit', 'foreign'):
            with self.subTest(kind=kind), tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                directory = root / 'tests/ci'
                directory.mkdir(parents=True)
                (directory / 'foreign.py').write_text('import unittest\nclass Foreign(unittest.TestCase):\n'
                                                     '    def test_foreign(self): pass\n')
                body = '''import unittest
class Probe(unittest.TestCase):
    def test_one(self): pass
    def test_two(self): pass
'''
                body += {
                    'duplicate': '''def load_tests(loader, tests, pattern):
    return unittest.TestSuite([Probe('test_one'), Probe('test_one')])
''',
                    'omit': '''class Dropped(unittest.TestSuite):
    def run(self, result, debug=False):
        list(self)[0].run(result)
        return result
def load_tests(loader, tests, pattern):
    return Dropped([Probe('test_one'), Probe('test_two')])
''',
                    'foreign': '''from foreign import Foreign
def load_tests(loader, tests, pattern):
    return unittest.TestSuite([Foreign('test_foreign')])
''',
                }[kind]
                (directory / 'test_probe.py').write_text(body)
                wrapper = '''import importlib.util, sys
from pathlib import Path
spec = importlib.util.spec_from_file_location('contracts_runner', sys.argv[1])
run = importlib.util.module_from_spec(spec)
spec.loader.exec_module(run)
run.ROOT = Path(sys.argv[2])
run.CI_SHARDS = (('test_probe',),)
sys.exit(run.run_ci_shard(0))
'''
                process = subprocess.run([sys.executable, '-B', '-c', wrapper,
                                          str(ROOT / 'scripts/run-python-contracts.py'), str(root)],
                                         capture_output=True, text=True, timeout=20)
                self.assertNotEqual(process.returncode, 0, process.stdout + process.stderr)

    def test_nested_unassigned_module_in_every_suite_fails_real_launcher(self):
        import shutil
        for directory in ('ci', 'profiles', 'provisioning', 'contracts'):
            with self.subTest(directory=directory), tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                (root / 'scripts').mkdir()
                script = root / 'scripts/run-python-contracts.py'
                shutil.copyfile(ROOT / 'scripts/run-python-contracts.py', script)
                for suite in ('ci', 'profiles', 'provisioning', 'contracts'):
                    for module in (ROOT / 'tests' / suite).rglob('test*.py'):
                        path = root / module.relative_to(ROOT)
                        path.parent.mkdir(parents=True, exist_ok=True)
                        path.write_text('import unittest\nclass Synthetic(unittest.TestCase):\n'
                                        '    def test_pass(self): pass\n')
                nested = root / 'tests' / directory / 'nested/test_unassigned.py'
                nested.parent.mkdir()
                nested.write_text('import unittest\nclass Unassigned(unittest.TestCase):\n'
                                  '    def test_fail(self): self.fail("nested test was executed")\n')
                label = {'ci': 'Test ci contracts (shard 1)', 'profiles': 'Test profiles contracts',
                         'provisioning': 'Test provisioning contracts (shard 1, part 1/3)', 'contracts': 'Test recovery contracts'}[directory]
                wrapper = '''import importlib.util, sys
spec = importlib.util.spec_from_file_location('contracts_runner', sys.argv[1])
run = importlib.util.module_from_spec(spec)
spec.loader.exec_module(run)
tasks = run.contract_tasks()
label = sys.argv[2]
run.contract_tasks = lambda: [task for task in tasks if task[0] == label]
sys.argv = [sys.argv[1]]
sys.exit(run.main())
'''
                process = subprocess.run([sys.executable, '-B', '-c', wrapper, str(script), label],
                                         capture_output=True, text=True, timeout=20)
                self.assertNotEqual(process.returncode, 0, process.stdout + process.stderr)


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
            prov_dir = root / 'tests/provisioning'
            prov_dir.mkdir(parents=True)
            for group in run.PROVISIONING_SHARDS:
                for name in group:
                    (prov_dir / (name + '.py')).touch()
            for suite, modules in run.SUITE_MODULES.items():
                other = root / 'tests' / suite
                other.mkdir()
                for name in modules:
                    (other / (name + '.py')).touch()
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
            self.assertEqual(hardening.contract_pool_size(), 4)
            self.assertEqual(hardening.contract_pool_size(1), 1)
        with mock.patch.dict(os.environ, {}, clear=True):
            self.assertEqual(hardening.contract_pool_size(), 4)
        pooled = set()
        for path in (ROOT / 'tests/ci').glob('test*.py'):
            for call in ast.walk(ast.parse(path.read_text())):
                if isinstance(call, ast.Call) and isinstance(call.func, ast.Attribute) and call.func.attr == 'Pool':
                    pooled.add(path.stem)
                    size = call.args[0] if call.args else next(k.value for k in call.keywords if k.arg == 'processes')
                    self.assertIn(ast.unparse(size), ('contract_pool_size()', 'hardening.contract_pool_size()', 'hardening.contract_pool_size(1)'))
        four_slot = {'test_runner_hardening', 'test_runner_admission'}
        self.assertEqual(pooled, four_slot | {'test_runner_identity_mutations'})
        for group, slots in zip(run.CI_SHARDS, run.CI_SLOTS):
            self.assertEqual(slots, 4 if any(name in four_slot for name in group) else 1)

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
        real_sleep = time.sleep

        def capture(*args, **kwargs):
            process = popen(*args, **kwargs)
            processes.append(process)
            return process

        tasks = [('sleep', [sys.executable, '-c', 'import time; time.sleep(30)'], 1)]
        sleeps = []

        def interrupt_once(seconds):
            if not sleeps:
                sleeps.append(seconds)
                raise InterruptedError('synthetic interruption')
            real_sleep(seconds)

        with tempfile.TemporaryDirectory() as tmp, contextlib.redirect_stdout(io.StringIO()), \
                mock.patch.object(run.subprocess, 'Popen', side_effect=capture), \
                mock.patch.object(run.time, 'sleep', side_effect=interrupt_once):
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
