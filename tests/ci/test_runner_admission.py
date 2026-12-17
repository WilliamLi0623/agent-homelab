"""W11 bounded closure; fake host transport/systemd only, never live services."""
import ast
import importlib.util
import configparser
import contextlib
import ctypes
import fcntl
from dataclasses import dataclass
from enum import Enum
from functools import wraps
import hashlib
import io
import json
import multiprocessing
import subprocess
import os
from pathlib import Path
import select
import stat
import shlex
import signal
import tempfile
import threading
import time
import unittest
from unittest import mock

import test_runner_hardening as hardening
from runner_test_clock import Clock, script_clock, set_time


class FixtureError(Exception):
    @classmethod
    def for_test(cls, error_type, case):
        return cls(f'fixture error: {error_type.__name__} in {case.id()}')


class FixtureThread(threading.Thread):
    """Relay thread failures without retaining exception data or tracebacks."""

    def __init__(self, *, target):
        super().__init__(target=target)
        self.finished = threading.Event()
        self._error_type = None

    def run(self):
        try:
            super().run()
        except BaseException as error:
            self._error_type = type(error)
        finally:
            self.finished.set()

    def join_or_fixture_error(self, case, *, timeout):
        self.join(timeout)
        error_type = TimeoutError if self.is_alive() else self._error_type
        if error_type is not None:
            raise FixtureError.for_test(error_type, case) from None


class AdmissionTestCase(unittest.TestCase):
    """Redact test bodies and subtests. Unittest runs lifecycle hooks and cleanups outside this guard."""

    def __init_subclass__(cls, **kwargs):
        super().__init_subclass__(**kwargs)
        for name, method in vars(cls).items():
            if name.startswith('test') and callable(method):
                setattr(cls, name, cls._wrap_test_method(method))

    @staticmethod
    def _wrap_test_method(method):
        @wraps(method)
        def run_test(self):
            with self._fixture_errors():
                return method(self)
        return run_test

    @contextlib.contextmanager
    def _fixture_errors(self):
        try:
            yield
        except (AssertionError, FixtureError, unittest.SkipTest, KeyboardInterrupt, unittest.case._ShouldStop):
            # unittest uses _ShouldStop for fail-fast and expected failures in subtests.
            raise
        except BaseException as error:
            raise FixtureError.for_test(type(error), self) from None

    @contextlib.contextmanager
    def subTest(self, *args, **kwargs):
        with super().subTest(*args, **kwargs):
            with self._fixture_errors():
                yield


class FixtureMeasurementError(RuntimeError):
    pass


def fixture_measurement(collect):
    """Report collector errors without the original exception or its frames."""
    @wraps(collect)
    def measure(*args, **kwargs):
        try:
            return collect(*args, **kwargs)
        except Exception:
            pass
        del args, kwargs
        raise FixtureMeasurementError('fixture process or file operation failed')
    return measure


@fixture_measurement
def rewrite_fixture(path, *edits, source=None):
    """Apply source edits only when every seam is present."""
    text = path.read_text() if source is None else source
    for edit in edits:
        if edit[0] not in text:
            return False
        text = text.replace(*edit)
    path.write_text(text)
    return True


@fixture_measurement
def measure_command(command, *, expected=b'', **options):
    result = subprocess.run(command, capture_output=True, **options)
    return result.returncode, result.stdout == expected, len(result.stdout)


@fixture_measurement
def read_fixture_value(path, convert):
    return convert(path.read_text())


@fixture_measurement
def read_pid_list(path):
    return [int(field) for field in path.read_text().split()]


@fixture_measurement
def read_query_elapsed(shell_start, queried):
    started = float(shell_start.read_text())
    queries = queried.read_text().splitlines() if queried.exists() else []
    return [float(value) - started for value in queries]


def wait_status(process, deadline):
    try:
        return process.wait(timeout=max(0, deadline - time.monotonic()))
    except subprocess.TimeoutExpired:
        return None


def count_lines(path):
    return len(path.read_bytes().splitlines()) if path.exists() else 0


class HostDiagnostic(Enum):
    ADMISSION_NOT_HELD = 'admission is not held for the stopped generation'
    ADMISSION_READBACK_UNKNOWN = 'admission read-back unknown'
    SESSION_UNAVAILABLE = 'admission session unavailable'
    BOOTSTRAP_PROOF_UNAVAILABLE = 'bootstrap guest proof unavailable'
    BOOTSTRAP_REVALIDATION_UNAVAILABLE = 'bootstrap guest revalidation unavailable'
    OBSERVATION_DEFERRED = 'observation deferred'
    RELEASE_BINDING_MISMATCH = 'release binding mismatch'
    RELEASE_DELIVERY_UNKNOWN = 'release delivery UNKNOWN; do not resend'
    RELEASE_NOT_SUBMITTED = 'release not submitted: guest admission lock busy'
    RELEASE_READBACK_UNKNOWN = 'release read-back UNKNOWN'
    RESTORED_NOT_HELD = 'restored runner is not held'
    RESTORED_STATE_UNKNOWN = 'restored admission state unknown'
    RUNNER_START_UNKNOWN = 'runner start UNKNOWN; do not resend'
    RUNNER_STOP_UNKNOWN = 'runner stop outcome unknown'


@dataclass(frozen=True)
class HostRun:
    status: int
    diagnostics: frozenset[HostDiagnostic]
    calls: tuple[int, ...]
    mutations: tuple[int, ...]
    holds: int
    releases: int
    starts: int
    release_before_start: bool
    status_between_release_and_start: bool
    stop_before_probe: bool
    runner_activity_check: bool

    def reported(self, message):
        return message in self.diagnostics


def summarize_host_run(result, calls):
    # Preserve ordered call and mutation comparisons without returning argv.
    def call_digest(call):
        return int.from_bytes(hashlib.sha256(json.dumps(call).encode()).digest(), 'big')

    mutations = hardening.ResetBehavior.mutations(calls)
    releases = [i for i, call in enumerate(calls) if '--release' in call]
    starts = [i for i, call in enumerate(calls) if call[3:5] == ['systemctl', 'start']]
    ordered = bool(releases and starts and releases[0] < starts[0])
    probes = [i for i, call in enumerate(calls) if call[0] == 'exec' and call[3:6] == ['/bin/bash', '-p', '-c']]
    return HostRun(
        result.returncode, frozenset(marker for marker in HostDiagnostic if marker.value.encode() in result.stderr),
        tuple(map(call_digest, calls)), tuple(map(call_digest, mutations)),
        sum('--hold' in call for call in calls), len(releases), len(starts), ordered,
        ordered and any('--status' in call for call in calls[releases[0] + 1:starts[0]]),
        bool(mutations and probes and calls.index(mutations[0]) < probes[0]),
        any(call[3:5] == ['systemctl', 'is-active'] and call[-1] == 'runner-test.service' for call in calls),
    )


def new_reset_fixture(add_cleanup):
    case = hardening.ResetBehavior()
    add_cleanup(case.doCleanups)
    case.setUp()
    del case.initial_script
    return case


def read_call_log(path):
    calls = []
    for line in path.read_text().splitlines():
        call = json.loads(line)
        if not isinstance(call, list) or not call or not all(isinstance(arg, str) for arg in call):
            raise ValueError('invalid fixture call record')
        calls.append(call)
    return calls


def collect_reset_run(base, arguments, scenario, timeout):
    result = subprocess.run(['bash', str(base / 'runner-reset.sh'), *arguments],
                            env=dict(os.environ, RUNNER_CASE=str(base), RUNNER_SCENARIO=scenario),
                            capture_output=True, timeout=timeout)
    path = base / 'calls'
    calls = read_call_log(path) if path.exists() else []
    return summarize_host_run(result, calls)


@fixture_measurement
def measure_reset(case, scenario='', mode='--live', confirmation=None, timeout=hardening.COMMAND_TIMEOUT):
    arguments = [value for value in (mode, confirmation) if value is not None]
    return collect_reset_run(case.base, arguments, scenario, timeout)


class AdmissionGuest(AdmissionTestCase):
    def setUp(self):
        self.set_up_fixture(self.addCleanup)

    def set_up_fixture(self, add_cleanup):
        path = hardening.DEPLOY / 'admission.py'
        self.assertTrue(path.is_file(), 'root admission gate is missing')
        spec = importlib.util.spec_from_file_location('admission_fixture', path)
        self.gate = importlib.util.module_from_spec(spec)
        exec(compile(hardening.source_text('admission.py'), str(path), 'exec'), self.gate.__dict__)
        self.tmp = tempfile.TemporaryDirectory()
        add_cleanup(self.tmp.cleanup)
        self.base = Path(self.tmp.name)
        self.gate.STATE = self.base / 'state'
        self.gate.RUNTIME = self.base / 'runtime'
        self.gate.CONFIG = self.base / 'admission.conf'
        self.gate.CONFIG.write_text('GUEST_SERVICE=runner-test.service\nSNAPSHOT=clean-synthetic\n')
        self.gate.CONFIG.chmod(0o600)
        # Only scratch ownership/ancestry changes; original metadata checks have
        # a separate adversarial oracle below. Production has no env overrides.
        original = self.gate.protected
        self.gate.protected = lambda p, mode=None: original(p, mode, boundary=self.base)
        self.gate.ROOT_UID = os.getuid()
        self.gate.ROOT_GID = os.getgid()
        self.now = 10_000_000_000
        self.generation = '1'
        self.clean = True
        self.active = False
        self.commands = []
        self.stop_preconditions = []
        add_cleanup(self.assert_systemctl_calls)
        self.fail_stop = False
        self.pending_job = False
        self.count = 0
        self.workers = []
        self.unit_overrides = {}
        clock_patch = mock.patch.object(self.gate, 'time', Clock(lambda: self.now))
        clock_patch.start()
        add_cleanup(clock_patch.stop)
        def witness(snapshot):
            if not self.clean:
                raise ValueError('synthetic dirty/stale/gap')
            return self.generation
        self.gate.witness = witness
        def observation(snapshot):
            witness(snapshot)
            return dict(generation=self.generation, count=self.count, workers=self.workers)
        self.gate.observation = observation
        def systemctl(*args):
            action = args[0]
            # Other runner fixtures read the action at index zero.
            self.commands.append((action if action in ('stop', 'show', 'start') else 'unexpected',))
            if action == 'stop':
                self.stop_preconditions.append(self.record()['stop'] == 'UNKNOWN' and not self.marker.exists())
                if self.fail_stop:
                    raise TimeoutError('synthetic lost response')
                self.active = False
                return ''
            fields = dict(ActiveState='active' if self.active else 'inactive',
                          Job='1' if self.pending_job else '', MainPID='0', ControlPID='0',
                          ControlGroup='', UnitFileState='disabled', Result='success')
            fields.update(self.unit_overrides)
            return ''.join(key + '=' + fields[key] + '\n' for key in fields if key in args)
        self.gate.systemctl = systemctl
        self.gate.boot()
        self.session = self.record()['session']
        self.token = 'a' * 64

    def assert_systemctl_calls(self):
        self.assertTrue(all(action in ('stop', 'show') for action, in self.commands),
                        'unexpected fixture systemctl action')
        self.assertTrue(all(self.stop_preconditions), 'stop preceded durable UNKNOWN or marker removal')

    @property
    def marker(self):
        return self.gate.RUNTIME / 'admissible'

    def record(self):
        return read_fixture_value(self.gate.STATE / 'admission.json', json.loads)

    def release(self):
        self.gate.release(self.session, self.token, self.generation)

    def test_absent_stale_wrong_generation_and_unsafe_markers_refuse(self):
        with self.assertRaises((ValueError, OSError)):
            self.gate.check()
        self.release()
        self.gate.check()
        original = self.marker.read_text()
        for damage in ('missing', 'stale', 'generation', 'session', 'token', 'symlink', 'writable', 'directory'):
            with self.subTest(damage=damage):
                self.marker.unlink(missing_ok=True)
                self.marker.write_text(original)
                self.marker.chmod(0o600)
                self.now = 10_000_000_000
                self.generation = '1'
                if damage == 'missing': self.marker.unlink()
                elif damage == 'stale': self.now += 3_000_000_000
                elif damage == 'generation': self.generation = '2'
                elif damage in ('session', 'token'):
                    marker = json.loads(original)
                    marker[damage] = 'c' * 64
                    self.marker.write_text(json.dumps(marker))
                elif damage == 'symlink':
                    self.marker.rename(self.base / 'saved')
                    self.marker.symlink_to(self.base / 'saved')
                elif damage == 'directory':
                    self.marker.unlink()
                    self.marker.mkdir()
                else: self.marker.chmod(0o622)
                with self.assertRaises((ValueError, OSError)):
                    self.gate.checked_observation()
                if self.marker.is_dir(): self.marker.rmdir()

    def test_recovery_and_marker_recreation_do_not_reopen(self):
        self.release()
        marker = self.marker.read_bytes()
        self.active = True
        self.clean = False
        self.gate.monitor()
        self.assertFalse(self.active)
        self.assertEqual(self.record()['phase'], 'VETO')
        self.assertFalse(self.marker.exists())
        self.clean = True
        self.marker.write_bytes(marker)
        self.marker.chmod(0o600)
        with self.assertRaises(ValueError): self.gate.check()
        with self.assertRaises(ValueError): self.release()
        self.gate.monitor()
        self.assertEqual(self.commands.count(('stop',)), 1)

    def test_independent_monitor_detects_stale_witness(self):
        self.release()
        self.active = True
        self.clean = False
        self.gate.monitor()
        self.assertEqual(self.record()['stop'], 'CLOSED')
        self.assertFalse(self.active)

    def test_stop_timeout_is_durable_unknown_and_readback_only(self):
        self.release()
        self.active = self.fail_stop = True
        self.clean = False
        with self.assertRaises(ValueError): self.gate.monitor()
        self.assertEqual(self.record()['stop'], 'UNKNOWN')
        with self.assertRaises(ValueError): self.gate.monitor()
        self.assertEqual(self.commands.count(('stop',)), 1)
        self.active = False
        self.pending_job = True
        with self.assertRaises(ValueError): self.gate.monitor()
        self.pending_job = False
        self.gate.monitor()
        self.assertEqual(self.record()['stop'], 'CLOSED')
        self.assertEqual(self.commands.count(('stop',)), 1)

    def test_restored_marker_and_duplicate_release_cannot_open_new_boot(self):
        self.release()
        old = self.marker.read_bytes()
        with self.assertRaises(ValueError): self.release()
        self.gate.boot()
        self.marker.write_bytes(old)
        self.marker.chmod(0o600)
        with self.assertRaises(ValueError): self.gate.check()
        with self.assertRaises(ValueError): self.release()
        self.assertNotEqual(self.record()['session'], self.session)
        self.assertNotIn(('start',), self.commands)

    def invoke(self, *args):
        with mock.patch.object(self.gate.os, 'geteuid', return_value=0):
            self.gate.main(list(args))

    def test_unknown_stop_survives_boot_entrypoint_restart(self):
        # Combined reviewer repro: monitor -> boot-unit restart -> monitor.
        self.release()
        self.active = self.fail_stop = True
        self.clean = False
        with self.assertRaises(ValueError): self.invoke('--monitor')
        original = self.record()
        self.assertEqual(original['stop'], 'UNKNOWN')
        self.assertEqual(self.commands.count(('stop',)), 1)
        self.invoke('--boot')
        self.assertNotEqual(self.record()['session'], original['session'])
        self.assertEqual(self.record()['stop'], 'UNKNOWN')
        self.assertEqual(self.record()['stop_session'], original['session'])
        self.assertEqual(self.record()['token'], '')
        self.assertFalse(self.marker.exists())
        with self.assertRaises(ValueError): self.invoke('--monitor')
        self.assertEqual(self.commands.count(('stop',)), 1)
        self.active = False
        self.pending_job = True
        with self.assertRaises(ValueError): self.invoke('--monitor')
        self.assertEqual(self.record()['stop'], 'UNKNOWN')
        self.pending_job = False
        self.invoke('--monitor')
        self.assertEqual(self.record()['stop'], 'CLOSED')
        self.assertEqual(self.record()['stop_session'], original['session'])
        self.assertEqual(self.commands.count(('stop',)), 1)
        self.clean = True
        with self.assertRaises(ValueError): self.invoke('--check')

    def test_boot_crash_and_lost_runtime_preserve_legacy_stop_intent(self):
        self.release()
        self.active = self.fail_stop = True
        self.clean = False
        with self.assertRaises(ValueError): self.invoke('--monitor')
        # Pre-fix records did not store stop_session separately. Retain their
        # original session as the stop identity, even with /run recreated.
        legacy = self.record()
        legacy.pop('stop_session', None)
        self.gate.write(self.gate.STATE / 'admission.json', legacy)
        (self.gate.RUNTIME / 'session').unlink()
        original_write = self.gate.write
        def crash(path, data):
            if path == self.gate.STATE / 'admission.json':
                raise OSError('synthetic initialization crash')
            original_write(path, data)
        with mock.patch.object(self.gate, 'write', crash):
            with self.assertRaises(OSError): self.invoke('--boot')
        self.assertEqual(self.record(), legacy)
        self.invoke('--boot')
        self.assertEqual(self.record()['stop'], 'UNKNOWN')
        self.assertEqual(self.record()['stop_session'], legacy['session'])
        with self.assertRaises(ValueError): self.invoke('--monitor')
        self.assertEqual(self.commands.count(('stop',)), 1)

    def test_restarted_release_requires_authoritative_stop_readback(self):
        self.release()
        self.active = self.fail_stop = True
        self.clean = False
        with self.assertRaises(ValueError): self.invoke('--monitor')
        self.invoke('--boot')
        self.assertEqual(self.record()['stop'], 'UNKNOWN')
        self.clean = True
        new_session = self.record()['session']
        for active, job in ((True, False), (False, True)):
            self.active, self.pending_job = active, job
            with self.assertRaises(ValueError):
                self.invoke('--release', new_session, 'b' * 64, self.generation)
            self.assertEqual(self.record()['stop'], 'UNKNOWN')
        self.pending_job = False
        self.invoke('--release', new_session, 'b' * 64, self.generation)
        self.assertEqual(self.record()['stop'], 'NONE')
        self.invoke('--check')
        self.assertEqual(self.commands.count(('stop',)), 1)

    def test_boot_rejects_corrupt_retained_stop_without_replacing_it(self):
        path = self.gate.STATE / 'admission.json'
        path.write_text('{"stop":"UNKNOWN"}\n')
        before = path.read_bytes()
        with self.assertRaises(ValueError): self.invoke('--boot')
        self.assertEqual(path.read_bytes(), before)
        self.assertEqual(self.commands, [])

    def test_release_is_consumed_before_marker_and_does_not_start(self):
        original = self.gate.write
        def crash(path, value):
            if path == self.marker:
                self.assertEqual(self.record()['phase'], 'RELEASING')
                raise OSError('synthetic delivery crash')
            original(path, value)
        with mock.patch.object(self.gate, 'write', crash):
            with self.assertRaises(OSError): self.release()
        with self.assertRaises(ValueError): self.release()
        with self.assertRaises((ValueError, OSError)): self.gate.check()
        self.assertFalse(self.active)

    def test_guest_lock_overlap_and_malformed_release_never_mutate(self):
        before = self.record()
        def advance(seconds):
            self.now += round(seconds * 1_000_000_000)
        with mock.patch.object(self.gate.time, 'sleep', advance), self.gate.locked():
            with self.assertRaises(BlockingIOError):
                with self.gate.locked(): pass
        self.assertEqual(self.now, 10_250_000_000)
        with mock.patch.object(self.gate.os, 'geteuid', return_value=0):
            for case in ('dirty', 'release', 'notify', 'release-target', 'wrong-service'):
                with self.subTest(case=case):
                    self.assertTrue(self.rejects_guest_arguments(case), 'malformed guest invocation accepted')
        self.assertEqual(self.record(), before)
        self.assertEqual(self.commands, [])
        with mock.patch.object(self.gate.os, 'geteuid', return_value=1234):
            with self.assertRaises(ValueError): self.gate.main(['--monitor'])
        self.assertEqual(self.commands, [])

    def rejects_guest_arguments(self, case):
        args = {
            'dirty': ['--dirty'], 'release': ['--release'], 'notify': ['--notify', '900002'],
            'release-target': ['--release', self.session, '../target', '1'],
            'wrong-service': ['--session', 'other.service', 'clean-synthetic'],
        }[case]
        try:
            self.gate.main(args)
        except ValueError:
            return True
        return False

    def test_guest_veto_and_stop_receipt_fsync_before_external_command(self):
        self.release()
        self.active = True
        self.clean = False
        events = []
        real_fsync, real_replace, real_systemctl = os.fsync, os.replace, self.gate.systemctl
        def fsync(fd):
            events.append('directory' if stat.S_ISDIR(os.fstat(fd).st_mode) else 'file')
            real_fsync(fd)
        def replace(src, dst):
            events.append('rename')
            real_replace(src, dst)
        def systemctl(*args):
            events.append(args[0] if args[0] in ('stop', 'show') else 'unexpected')
            return real_systemctl(*args)
        with mock.patch.object(self.gate.os, 'fsync', fsync), \
                mock.patch.object(self.gate.os, 'replace', replace), \
                mock.patch.object(self.gate, 'systemctl', systemctl):
            self.gate.monitor()
        stop = events.index('stop')
        self.assertEqual(events[:stop], ['file', 'rename', 'directory', 'directory', 'show'])
        self.assertEqual(events[-3:], ['file', 'rename', 'directory'])



def unit_config(name):
    unit = configparser.ConfigParser(interpolation=None)
    unit.optionxform = str
    unit.read_string(hardening.source_text(name))
    return unit


def timer_settings(name, monitor):
    timer = unit_config(name)['Timer']
    return timer['Unit'] == monitor, seconds(timer['OnUnitInactiveSec'])


@dataclass(frozen=True)
class MonitorUnit:
    interval: float
    burst: int
    executable_matches: bool
    root_user: bool
    action: str
    failure_units: tuple[str, ...]


def monitor_settings(name, *, default_limit=False):
    unit = unit_config(name)
    command = shlex.split(unit['Service']['ExecStart'])
    action = command[4] if len(command) == 5 and command[4] in ('--monitor', '--hold', '--status') else ''
    return MonitorUnit(
        10 if default_limit else seconds(unit.get('Unit', 'StartLimitIntervalSec', fallback='10s')),
        5 if default_limit else unit.getint('Unit', 'StartLimitBurst', fallback=5),
        command[:4] == ['/usr/bin/python3', '-I', '-S', '/usr/local/lib/homelab-runner/admission.py'],
        unit['Service']['User'] == 'root', action, tuple(unit.get('Unit', 'OnFailure', fallback='').split()),
    )


def seconds(value):
    if value.endswith('ms'):
        return float(value[:-2]) / 1000
    return float(value.removesuffix('s'))


class MonitorScheduler:
    """Offline model of timer starts, manager start budgets and OnFailure.

    This models only the reviewed interaction, not installed systemd. All
    allowed commands run the real admission entrypoint against its fakes.
    """
    def __init__(self, case, *, default_limit=False):
        self.case = case
        self.monitor = 'homelab-runner-admission-monitor.service'
        self.units = {self.monitor: monitor_settings(self.monitor, default_limit=default_limit)}
        correct_unit, self.period = timer_settings('homelab-runner-admission-monitor.timer', self.monitor)
        case.assertTrue(correct_unit, 'monitor timer selects the wrong unit')
        self.elapsed = 0
        self.budgets = {}
        self.executed = self.refused = 0

    def start(self, name, *, fail_launch=False):
        if name not in self.units:
            self.case.assertTrue((hardening.DEPLOY / name).is_file(), 'missing failure unit')
            self.units[name] = monitor_settings(name)
        unit = self.units[name]
        beginning, count = self.budgets.get(name, (self.elapsed, 0))
        if self.elapsed - beginning > unit.interval:
            beginning, count = self.elapsed, 0
        refused = bool(unit.interval and count >= unit.burst)
        failed = refused or fail_launch
        if refused:
            self.refused += 1
        else:
            self.budgets[name] = (beginning, count + 1)
            if not fail_launch:
                self.case.assertTrue(unit.executable_matches, 'unexpected admission unit executable')
                self.case.assertTrue(unit.root_user, 'admission unit must run as root')
                self.case.assertTrue(unit.action, 'unexpected admission unit arguments')
                if name == self.monitor:
                    self.executed += 1
                try:
                    with contextlib.redirect_stdout(io.StringIO()):
                        self.case.invoke(unit.action)
                except (ValueError, OSError, subprocess.SubprocessError):
                    failed = True
        if failed:
            for handler in unit.failure_units:
                self.start(handler)

    def tick(self, *, fail_launch=False):
        self.elapsed += self.period
        self.case.now += int(self.period * 1_000_000_000)
        self.start(self.monitor, fail_launch=fail_launch)


class AdmissionMonitor(AdmissionTestCase):
    def setUp(self):
        self.case = AdmissionGuest()
        self.case.set_up_fixture(self.addCleanup)

    def test_sustained_clean_and_held_monitor_starts(self):
        scheduler = MonitorScheduler(self.case)
        self.case.release()
        self.case.active = True
        for _ in range(120): scheduler.tick()
        self.assertEqual(scheduler.executed, 120)
        self.assertEqual(scheduler.refused, 0)
        self.assertTrue(self.case.active)
        self.assertEqual(self.case.record()['phase'], 'RELEASED')
        self.case.invoke('--boot')
        for _ in range(120): scheduler.tick()
        self.assertEqual(scheduler.executed, 240)
        self.assertEqual(scheduler.refused, 0)
        self.assertFalse(self.case.active)
        self.assertEqual(self.case.record()['phase'], 'HELD')
        self.assertEqual(self.case.commands.count(('stop',)), 1)

    def test_refused_monitor_start_latches_veto_before_dirty(self):
        # Fault injection restores the manager's default budget. OnFailure
        # must close admission even when --monitor never executes again.
        scheduler = MonitorScheduler(self.case, default_limit=True)
        self.case.release()
        self.case.active = True
        for _ in range(5): scheduler.tick()
        self.assertEqual(scheduler.executed, 5)
        self.assertTrue(self.case.active)
        scheduler.tick()
        self.case.clean = False
        scheduler.tick()
        self.assertEqual(scheduler.executed, 5)
        self.assertEqual(scheduler.refused, 2)
        self.assertFalse(self.case.active, 'refused monitor left runner admitting')
        self.assertEqual(self.case.record()['phase'], 'VETO')
        self.assertEqual(self.case.record()['stop'], 'CLOSED')
        self.assertFalse(self.case.marker.exists())
        self.assertEqual(self.case.commands.count(('stop',)), 1)

    def test_failed_monitor_launch_latches_and_never_replays_unknown(self):
        scheduler = MonitorScheduler(self.case)
        self.case.release()
        self.case.active = self.case.fail_stop = True
        # Fail before ExecStart, with a fresh clean marker and healthy witness.
        for _ in range(8): scheduler.tick(fail_launch=True)
        self.assertEqual(self.case.record()['phase'], 'VETO')
        self.assertEqual(self.case.record()['stop'], 'UNKNOWN')
        self.assertFalse(self.case.marker.exists())
        self.assertEqual(self.case.commands.count(('stop',)), 1)
        self.assertEqual(scheduler.refused, 0, 'failure handler exhausted its start budget')
        self.case.active = False
        self.case.pending_job = True
        scheduler.tick(fail_launch=True)
        self.assertEqual(self.case.record()['stop'], 'UNKNOWN')
        self.case.pending_job = False
        scheduler.tick(fail_launch=True)
        self.assertEqual(self.case.record()['stop'], 'CLOSED')
        scheduler.tick()
        with self.assertRaises(ValueError): self.case.invoke('--check')
        with self.assertRaises(ValueError): self.case.release()
        self.assertEqual(self.case.commands.count(('stop',)), 1)

    def test_failed_monitor_waits_for_concurrent_release_before_veto(self):
        scheduler = MonitorScheduler(self.case)
        attempting = threading.Event()
        resume = threading.Event()
        sleeps = 0
        def sleep(seconds):
            # The lock really failed. Hold it for 400 ms of logical time,
            # then require another successful deadline check while still held.
            nonlocal sleeps
            sleeps += 1
            if sleeps == 1:
                self.case.now += 400_000_000
                return
            attempting.set()
            if not resume.wait(30):
                raise AssertionError('release owner did not resume failure hold')
        def failed_start():
            scheduler.tick(fail_launch=True)
        worker = FixtureThread(target=failed_start)
        started = False
        with mock.patch.object(self.case.gate.time, 'sleep', sleep):
            try:
                with self.case.gate.locked():
                    # An already-authorized release owns the lock first.
                    self.case.release()
                    self.case.active = True
                    worker.start()
                    started = True
                    # A shortened-deadline mutant finishes here; do not mistake
                    # a harness barrier for proof that the handler kept waiting.
                    deadline = time.monotonic() + 30
                    while (not attempting.is_set() and not worker.finished.is_set()
                           and time.monotonic() < deadline):
                        worker.finished.wait(.01)
                    attempted = attempting.is_set()
                    finished_while_locked = worker.finished.is_set()
            finally:
                # Release the lock before joining and surface any worker error
                # before checking its behavior.
                if started:
                    resume.set()
                    worker.join_or_fixture_error(self, timeout=30)
        self.assertTrue(attempted, 'handler did not retry past 400 ms')
        self.assertFalse(finished_while_locked, 'handler abandoned its veto on lock overlap')
        self.assertEqual(self.case.record()['phase'], 'VETO')
        self.assertFalse(self.case.active)
        self.assertFalse(self.case.marker.exists())
        self.assertEqual(self.case.commands.count(('stop',)), 1)


class AdmissionHost(AdmissionTestCase):
    def setUp(self):
        self.case = new_reset_fixture(self.addCleanup)

    def test_dirty_closes_before_idle_sampling(self):
        measured = measure_reset(self.case, 'busy')
        self.assertTrue(measured.mutations, 'DIRTY/busy left managed admission open')
        self.assertTrue(measured.stop_before_probe, 'missing idle probe or probe preceded admission closure')
        self.assertTrue((self.case.state / 'admission-veto').exists())

    def test_after_start_failure_no_release_is_delivered(self):
        measured = measure_reset(self.case, 'restored-dirty')
        self.assertNotEqual(measured.status, 0)
        self.assertTrue((self.case.state / 'pending').exists())
        self.assertEqual(measured.releases, 0)
        self.assertFalse(measured.runner_activity_check,
                         'reset waited for an admitting runner before validating restored state')


class AdmissionProtocol(AdmissionTestCase):
    def setUp(self):
        self.case = new_reset_fixture(self.addCleanup)

    def test_hold_intent_is_durable_before_stop_and_idle(self):
        result = measure_reset(self.case, 'busy')
        self.assertEqual(result.status, 0)
        def check_stop_records(text):
            records = json.loads(text)
            return tuple(isinstance(records[name], str) and records[name].endswith(suffix)
                         for name, suffix in (('pending', 'step=stop-runner\n'),
                                              ('admission-veto', 'stop=UNKNOWN\n')))

        self.assertEqual(read_fixture_value(self.case.base / 'stop-records', check_stop_records),
                         (True, True), 'missing stop intent or unknown stop receipt')
        for name in ('pending', 'admission-veto'):
            with self.subTest(record=name):
                self.assertTrue(self.synced_before_hold(name), 'record or directory sync missing before hold')
        self.assertIn('stop=CLOSED', (self.case.state / 'admission-veto').read_text())
        self.assertNotIn('pending', [p.name for p in self.case.state.iterdir()])
        before = result.mutations
        result = measure_reset(self.case, 'busy')
        self.assertEqual(result.status, 0)
        self.assertEqual(result.mutations, before)

    def synced_before_hold(self, name):
        events = (self.case.base / 'events').read_text().splitlines()
        hold = next((i for i, event in enumerate(events) if '--hold' in event), 0)
        try:
            record_sync = events.index(f'sync -f {self.case.state}/{name}', 0, hold)
            events.index(f'sync -f {self.case.state}', record_sync + 1, hold)
        except ValueError:
            return False
        return True

    def test_unknown_stop_is_never_retried_and_explicit_readback_settles(self):
        for scenario in ('stop-error', 'stop-timeout', 'still-active', 'service-error'):
            with self.subTest(scenario=scenario):
                self.case.fresh()
                result = measure_reset(self.case, scenario)
                self.assertNotEqual(result.status, 0)
                self.assertIn('stop=UNKNOWN', (self.case.state / 'admission-veto').read_text())
                self.assertEqual(len(result.mutations), 1)
                for mode in ('--live', '--status', '--dry-run'):
                    retry = measure_reset(self.case, 'clean', mode)
                    self.assertNotEqual(retry.status, 0)
                    self.assertEqual(retry.calls, result.calls)
                settled = measure_reset(self.case, '', '--reconcile-admission')
                self.assertEqual(settled.status, 0)
                self.assertEqual(settled.mutations, result.mutations)
                self.assertIn('stop=CLOSED', (self.case.state / 'admission-veto').read_text())
                self.assertFalse((self.case.state / 'pending').exists())
                self.assertFalse(list(self.case.state.glob('release-*')))

    def test_crash_before_stop_submission_does_not_authorize_resubmission(self):
        path = self.case.base / 'host-admission.sh'
        backup = path.with_suffix('.original')
        backup.write_bytes(path.read_bytes())
        self.assertTrue(rewrite_fixture(path, ('    intent stop-runner',
                                             '    exit 71 # synthetic host crash\n    intent stop-runner')),
                        'stop intent seam missing')
        result = measure_reset(self.case)
        self.assertEqual(result.status, 71)
        self.assertEqual(result.mutations, ())
        self.assertIn('stop=UNKNOWN', (self.case.state / 'admission-veto').read_text())
        path.write_bytes(backup.read_bytes())
        retry = measure_reset(self.case)
        self.assertNotEqual(retry.status, 0)
        self.assertEqual(retry.mutations, ())

    def test_unknown_worker_durability_failure_cannot_submit_stop(self):
        # Bash ignores errexit inside a function tested by `if ! function`.
        # Exercise that path with clean witness + unknown Worker evidence.
        pct = self.case.bin / 'pct'
        pct.write_text(pct.read_text().replace("scenario != 'clean'", 'False'))
        sync = self.case.bin / 'sync'
        backup = sync.with_suffix('.original')
        backup.write_bytes(sync.read_bytes())
        for target in ('admission-veto', 'pending'):
            with self.subTest(target=target):
                self.case.fresh()
                sync.write_text(backup.read_text() + '\n[[ $2 != "$RUNNER_CASE/state-dir/' + target + '" ]]\n')
                result = measure_reset(self.case, 'probe-error')
                self.assertNotEqual(result.status, 0)
                self.assertEqual(result.mutations, (), 'stop submitted without durable veto/intent')

    def test_release_crash_boundaries_keep_runner_stopped(self):
        path = self.case.base / 'host-admission.sh'
        backup = path.with_suffix('.original')
        backup.write_bytes(path.read_bytes())
        for point in ('completion', 'settlement', 'authorization', 'delivery', 'readback'):
            with self.subTest(point=point):
                self.case.fresh()
                anchors = {
                    'completion': '    admission_record "$STATE_DIR/completed-$token" "$release_identity"',
                    'settlement': '    admission_record "$STATE_DIR/release-$token" "$release_identity"',
                    'authorization': '    intent release',
                    'delivery': '    result=$(admission_guest --status) || refuse \'release read-back UNKNOWN\'',
                    'readback': '    intent start-runner',
                }
                self.assertTrue(rewrite_fixture(path, (anchors[point],
                                                       '    exit 72 # synthetic crash\n' + anchors[point])),
                                'release crash seam missing')
                result = measure_reset(self.case)
                self.assertEqual(result.status, 72)
                self.assertEqual(result.starts, 0)
                self.assertTrue((self.case.base / 'runner-stopped').exists())
                path.write_bytes(backup.read_bytes())
                before = result.mutations
                retry = measure_reset(self.case, 'clean')
                self.assertEqual(retry.mutations, before)

    def test_release_bound_to_completion_and_readback_before_start(self):
        result = measure_reset(self.case)
        self.assertEqual(result.status, 0)
        completed = list(self.case.state.glob('completed-*'))
        release = list(self.case.state.glob('release-*'))
        self.assertEqual(len(completed), 1)
        self.assertEqual(len(release), 1)
        self.assertEqual(completed[0].read_bytes(), release[0].read_bytes())
        self.assertTrue(result.release_before_start, 'release did not precede start')
        self.assertTrue(result.status_between_release_and_start, 'missing read-back before start')
        self.assertFalse((self.case.state / 'pending').exists())

    def test_read_only_modes_do_not_consume_release_or_close(self):
        for mode in (None, '--status', '--dry-run'):
            self.case.fresh()
            result = measure_reset(self.case, 'busy', mode)
            self.assertEqual(result.status, 0)
            self.assertEqual(result.mutations, ())
            self.assertEqual([p.name for p in self.case.state.iterdir()], ['reset.lock'])

    def test_bad_notifications_and_protected_targets_reach_nothing(self):
        for mode in ('--dirty', '--notify', '--release', '--hold', '--dirty=900002'):
            result = measure_reset(self.case, mode=mode)
            self.assertNotEqual(result.status, 0)
            self.assertEqual(result.calls, ())
        for vmid in (101, 210, 3990, 4000, 4999):
            self.case.fresh()
            self.case.configure_vmid(vmid, forbid_calls=True)
            result = measure_reset(self.case)
            self.assertNotEqual(result.status, 0)
            self.assertEqual(result.calls, ())

    def test_storage_drift_refuses_before_hold(self):
        good = 'rootfs: synthetic:volume\nunprivileged: 1\nhostname: example.invalid\n'
        for side in ('current', 'snapshot'):
            with self.subTest(side=side):
                self.case.fresh()
                (self.case.base / (side + '-config')).write_text(good.replace('synthetic:volume', 'synthetic:other'))
                result = measure_reset(self.case)
                self.assertNotEqual(result.status, 0)
                self.assertEqual(result.mutations, ())
                (self.case.base / (side + '-config')).unlink()
        pct = self.case.bin / 'pct'
        pct.write_text(pct.read_text().replace("if command == 'config':", """if command == 'config':
    countfile = base / 'config-count'
    count = int(countfile.read_text()) + 1 if countfile.exists() else 1
    countfile.write_text(str(count))
    if count > 2:
        print('rootfs: synthetic:changed\\nunprivileged: 1\\nhostname: example.invalid')
        sys.exit(0)"""))
        result = measure_reset(self.case)
        self.assertNotEqual(result.status, 0)
        self.assertEqual(result.mutations, ())

    def test_generation_or_release_readback_mismatch_never_starts(self):
        pct = self.case.bin / 'pct'
        backup = pct.with_suffix('.original')
        backup.write_bytes(pct.read_bytes())
        for mismatch, before, after in (('session', "session = 'b' * 64", "session = 'a' * 64"),
                                        ('release', "'released:' + release.read_text()", "'released:' + 'c' * 64")):
            with self.subTest(mismatch=mismatch):
                self.case.fresh()
                pct.write_text(backup.read_text().replace(before, after))
                result = measure_reset(self.case)
                self.assertNotEqual(result.status, 0)
                self.assertEqual(result.starts, 0)
                self.assertTrue((self.case.state / 'pending').exists())


class AdmissionTrust(AdmissionTestCase):
    def test_original_protected_metadata_rejects_job_writes_and_aliases(self):
        spec = importlib.util.spec_from_file_location('admission_trust', hardening.DEPLOY / 'admission.py')
        module = importlib.util.module_from_spec(spec)
        exec(compile(hardening.source_text('admission.py'), 'admission.py', 'exec'), module.__dict__)
        path = Path('/synthetic/admissible')
        baseline = {p: os.stat_result((stat.S_IFREG | 0o600 if p == path else stat.S_IFDIR | 0o700,
                                      0, 0, 1, 0, 0, 0, 0, 0, 0)) for p in (path, *path.parents)}
        for p in baseline:
            for damage in ('owner', 'group', 'write', 'symlink', 'type'):
                data = baseline.copy()
                values = list(data[p])
                if damage == 'owner': values[4] = 1234
                elif damage == 'group': values[5] = 1234
                elif damage == 'write': values[0] |= 0o020
                elif damage in ('session', 'token'):
                    marker = json.loads(original)
                    marker[damage] = 'c' * 64
                    self.marker.write_text(json.dumps(marker))
                elif damage == 'symlink': values[0] = stat.S_IFLNK | 0o700
                else: values[0] = stat.S_IFIFO | 0o600
                data[p] = os.stat_result(values)
                with self.subTest(path=p, damage=damage), mock.patch.object(Path, 'lstat', lambda q: data[q]):
                    with self.assertRaises(ValueError): module.protected(path, 0o600)

    def test_units_require_root_precheck_and_independent_timer(self):
        for unit, name, markers in (
                ('precheck', '30-admission.conf', (
                    'ExecStartPre=+/usr/bin/python3 -I -S /usr/local/lib/homelab-runner/admission.py --check',
                    'homelab-runner-admission.service', 'homelab-runner-witness.service',
                    'homelab-runner-egress.service', 'SendSIGKILL=no', 'Restart=no')),
                ('service', 'homelab-runner-admission-monitor.service', ('User=root', 'admission.py --monitor')),
                ('timer', 'homelab-runner-admission-monitor.timer', ('OnUnitInactiveSec=500ms', 'OnBootSec=1s'))):
            with self.subTest(unit=unit):
                self.assertTrue(unit_has_markers(name, markers), 'required admission unit setting missing')


def unit_has_markers(name, markers):
    text = (hardening.DEPLOY / name).read_text()
    return all(marker in text for marker in markers)


# New behavior plus the stop/intent guards relocated from the STUCK path.
ADMISSION_MUTANTS = [
    ('boot-stop-replay', 'admission.py', "stop=previous['stop'],", "stop='NONE',",
     'AdmissionGuest', 'test_unknown_stop_survives_boot_entrypoint_restart'),
    ('boot-stop-identity', 'admission.py', "stop_session=previous['stop_session']", "stop_session=(session if previous['stop_session'] else '')",
     'AdmissionGuest', 'test_unknown_stop_survives_boot_entrypoint_restart'),
    ('release-stop-proof', 'admission.py', 'if not releasable(unit_state(service)) or witness(snapshot) != generation:',
     'if witness(snapshot) != generation:',
     'AdmissionGuest', 'test_restarted_release_requires_authoritative_stop_readback'),
    ('monitor-start-budget', 'homelab-runner-admission-monitor.service', 'StartLimitIntervalSec=0\n', '',
     'AdmissionMonitor', 'test_sustained_clean_and_held_monitor_starts'),
    ('monitor-failure-veto', 'homelab-runner-admission-monitor.service',
     'OnFailure=homelab-runner-admission-failure.service\n', '',
     'AdmissionMonitor', 'test_refused_monitor_start_latches_veto_before_dirty'),
    ('monitor-failure-hold', 'homelab-runner-admission-failure.service', 'admission.py --hold', 'admission.py --status',
     'AdmissionMonitor', 'test_failed_monitor_launch_latches_and_never_replays_unknown'),
    ('failure-start-budget', 'homelab-runner-admission-failure.service', 'StartLimitIntervalSec=0\n', '',
     'AdmissionMonitor', 'test_failed_monitor_launch_latches_and_never_replays_unknown'),
    ('failure-lock-overlap', 'admission.py', 'HOLD_LOCK_WAIT_SECONDS = 2.0', 'HOLD_LOCK_WAIT_SECONDS = 0.25',
     'AdmissionMonitor', 'test_failed_monitor_waits_for_concurrent_release_before_veto'),
    ('veto-sync-in-conditional', 'host-admission.sh', '    sync -f "$file" || exit 1', '    sync -f "$file"',
     'AdmissionProtocol', 'test_unknown_worker_durability_failure_cannot_submit_stop'),
    ('intent-sync-in-conditional', 'runner-reset.sh', '    sync -f "$PENDING" || exit 1', '    sync -f "$PENDING"',
     'AdmissionProtocol', 'test_unknown_worker_durability_failure_cannot_submit_stop'),
    ('marker-freshness', 'admission.py', 'if age < 0 or age > MAX_AGE_NS:', 'if False:',
     'AdmissionGuest', 'test_absent_stale_wrong_generation_and_unsafe_markers_refuse'),
    ('marker-binding', 'admission.py', "any(marker[key] != data[key] for key in ('session', 'token', 'generation'))", 'False',
     'AdmissionGuest', 'test_absent_stale_wrong_generation_and_unsafe_markers_refuse'),
    ('witness-generation', 'admission.py', "if sample['generation'] != data['generation']:", 'if False:',
     'AdmissionGuest', 'test_absent_stale_wrong_generation_and_unsafe_markers_refuse'),
    ('latched-veto', 'admission.py', "if data['phase'] != 'RELEASED':", 'if False:',
     'AdmissionGuest', 'test_recovery_and_marker_recreation_do_not_reopen'),
    ('duplicate-release', 'admission.py', "if data['phase'] != 'HELD' or data['session'] != session or data['token']:", 'if False:',
     'AdmissionGuest', 'test_restored_marker_and_duplicate_release_cannot_open_new_boot'),
    ('stop-replay', 'admission.py', "submit = data['stop'] == 'NONE'", 'submit = True',
     'AdmissionGuest', 'test_stop_timeout_is_durable_unknown_and_readback_only'),
    ('stop-proof', 'admission.py', '    if not stopped(service):', '    if False:',
     'AdmissionGuest', 'test_stop_timeout_is_durable_unknown_and_readback_only'),
    ('job-readback', 'admission.py', "or fields['Job'] != ''", 'or False', 'AdmissionGuest', 'test_stop_timeout_is_durable_unknown_and_readback_only'),
    ('root-owner', 'admission.py', 'info.st_uid != ROOT_UID or', '',
     'AdmissionTrust', 'test_original_protected_metadata_rejects_job_writes_and_aliases'),
    ('root-ancestry', 'admission.py', 'for item in (path, *path.parents):', 'for item in (path,):',
     'AdmissionTrust', 'test_original_protected_metadata_rejects_job_writes_and_aliases'),
    ('root-mode', 'admission.py', 'info.st_mode & 0o022', 'False',
     'AdmissionTrust', 'test_original_protected_metadata_rejects_job_writes_and_aliases'),
    ('root-caller', 'admission.py', 'if os.geteuid() != 0:', 'if False:',
     'AdmissionGuest', 'test_guest_lock_overlap_and_malformed_release_never_mutate'),
    ('guest-lock', 'admission.py', 'fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)', 'pass',
     'AdmissionGuest', 'test_guest_lock_overlap_and_malformed_release_never_mutate'),
    ('intent-durability', 'admission.py', '            os.fsync(stream.fileno())', '            pass',
     'AdmissionGuest', 'test_guest_veto_and_stop_receipt_fsync_before_external_command'),
    ('early-close', 'runner-reset.sh', 'if [[ $dirty != clean && $dirty != authorized ]]; then admission_close; fi', ':',
     'AdmissionHost', 'test_dirty_closes_before_idle_sampling'),
    ('hold-submission', 'runner-reset.sh', '    admission_hold', '    :',
     'AdmissionHost', 'test_dirty_closes_before_idle_sampling'),
    ('host-stop-intent', 'host-admission.sh', '    intent stop-runner', '    :',
     'AdmissionProtocol', 'test_hold_intent_is_durable_before_stop_and_idle'),
    ('read-only', 'host-admission.sh', '    [[ $mode == --live ]] || return 0', '    :',
     'AdmissionProtocol', 'test_read_only_modes_do_not_consume_release_or_close'),
    ('unknown-replay', 'host-admission.sh', '    if [[ $admission_stop == UNKNOWN ]]; then', '    if false; then',
     'AdmissionProtocol', 'test_crash_before_stop_submission_does_not_authorize_resubmission'),
    ('storage-snapshot', 'host-admission.sh', '    [[ $current_rootfs == "$snapshot_rootfs" ]] || refuse \'current/snapshot storage drift\'', '    :',
     'AdmissionProtocol', 'test_storage_drift_refuses_before_hold'),
    ('storage-observation', 'host-admission.sh', '    [[ -z $validated_rootfs || $validated_rootfs == "$current_rootfs" ]] || refuse \'storage changed during observation\'', '    :',
     'AdmissionProtocol', 'test_storage_drift_refuses_before_hold'),
    ('release-generation', 'host-admission.sh', '    [[ $session != "$admission_session" ]] || refuse \'restored guest did not establish a fresh held session\'', '    :',
     'AdmissionProtocol', 'test_generation_or_release_readback_mismatch_never_starts'),
    ('release-readback', 'host-admission.sh', '    [[ $result == "released:$session:$token:$generation" ]] || refuse \'release binding mismatch\'', '    :',
     'AdmissionProtocol', 'test_generation_or_release_readback_mismatch_never_starts'),
]


@fixture_measurement
def install_admission_mutant(source, needle, replacement):
    original = hardening.source_text(source)
    if original.count(needle) != 1:
        return 'ineffective/ambiguous anchor'
    changed = original.replace(needle, replacement)
    if source.endswith('.py'):
        try:
            compile(changed, source, 'exec')
        except SyntaxError:
            return 'invalid Python syntax'
    elif source.endswith('.sh'):
        syntax = subprocess.run(['bash', '-n'], input=changed.encode(), capture_output=True)
        if syntax.returncode:
            return 'invalid shell syntax'
    else:
        # Units are data, not shell. Parse them before running the scheduler
        # oracle; a malformed unit is not a behavioral mutation kill.
        parser = configparser.ConfigParser(interpolation=None)
        try:
            parser.read_string(changed)
        except configparser.Error:
            return 'invalid unit syntax'
    hardening.SOURCE_CACHE[source] = changed
    return ''


def admission_mutant(target):
    name, source, suite, method = target[0], target[1], target[4], target[5]
    syntax = install_admission_mutant(*target[1:4])
    del target
    if syntax:
        return name, syntax, 0, 0
    outcome = unittest.TestResult()
    outcome.failfast = True
    try:
        globals()[suite](method).run(outcome)
        return name, '', len(outcome.failures), len(outcome.errors)
    finally:
        hardening.SOURCE_CACHE.pop(source)


class AdmissionMutations(AdmissionTestCase):
    def test_admission_safety_mutants(self):
        with multiprocessing.get_context('spawn').Pool(hardening.contract_pool_size()) as pool:
            results = pool.map_async(admission_mutant, ADMISSION_MUTANTS).get(timeout=hardening.POOL_TIMEOUT)
            pool.close()
            pool.join()
        self.assertEqual(len(results), len(ADMISSION_MUTANTS))
        for name, syntax, failures, errors in results:
            with self.subTest(mutant=name):
                self.assertEqual(syntax, '')
                self.assertEqual(errors, 0, 'harness error is not a mutation kill')
                self.assertGreater(failures, 0, 'surviving admission mutant')
        print(f'Admission mutants: {len(results)} killed, 0 survivors', flush=True)


@fixture_measurement
def measure_witness_admission(damage):
    case = hardening.WitnessBehavior()
    try:
        case.setUp()
        (case.state / 'gap').unlink(missing_ok=True)
        case.put('jobs-seen', '1\n' if damage == 'dirty' else '0\n')
        case.put('generation', '1\n')
        case.put('observer-active', '2\n' if damage == 'generation' else '1\n')
        case.put('clean-baseline', 'other\n0\n' if damage == 'baseline' else 'clean-synthetic\n0\n')
        case.put('scan-progress', f'1\n{case.now - (3_000_000_000 if damage == "stale" else 0)}\n')
        if damage == 'gap': case.put('gap', '1\n')
        result = subprocess.run(
            ['python3', '-I', '-S', str(case.script), str(case.state), '--read-admission', 'clean-synthetic'],
            env=case.env, capture_output=True, timeout=10)
        return result.returncode == 0, result.stdout == (b'1\n' if damage == 'clean' else b'')
    finally:
        case.doCleanups()


class AdmissionWitness(AdmissionTestCase):
    def test_coherent_clean_generation_only(self):
        for damage in ('clean', 'dirty', 'gap', 'stale', 'generation', 'baseline'):
            with self.subTest(damage=damage):
                self.assertEqual(measure_witness_admission(damage), (damage == 'clean', True),
                                 'unexpected witness admission reply')


class AdmissionComposition(AdmissionTestCase):
    def test_actual_host_guest_protocol_across_reset(self):
        case = new_reset_fixture(self.addCleanup)
        base = case.base
        guest = base / 'guest'
        guest.mkdir(mode=0o700)
        (guest / 'state').mkdir(mode=0o700)
        (guest / 'runtime').mkdir(mode=0o700)
        config = guest / 'admission.conf'
        config.write_text('GUEST_SERVICE=runner-test.service\nSNAPSHOT=clean-synthetic\n')
        config.chmod(0o600)
        gate = guest / 'admission.py'
        witness = guest / 'witness'
        witness.write_text('#!/bin/sh\n[ -f "' + str(base / 'restored') + '" ] || exit 2\n'
                           'if [ "$1" = --read-observation ]; then\n'
                           '  printf \'{"generation":"1","count":0,"workers":[]}\\n\'\n'
                           'else printf "1\\n"; fi\n')
        witness.chmod(0o755)
        ctl = guest / 'systemctl'
        ctl.write_text('''#!/usr/bin/python3
import json, pathlib, subprocess, sys
base = pathlib.Path(__file__).parent
args = sys.argv[1:]
with (base / 'calls').open('a') as log: log.write(json.dumps(args) + '\\n')
active = base / 'active'
if args[0] == 'stop': active.unlink(missing_ok=True)
elif args[0] == 'show':
    state = 'active' if active.exists() else 'inactive'
    fields = dict(ActiveState=state, Job='', MainPID='0', ControlPID='0',
                  ControlGroup='', UnitFileState='disabled', Result='success')
    if '--value' in args: print(state)
    else:
        for key, value in fields.items():
            if key in args: print(key + '=' + value)
elif args[0] == 'start':
    result = subprocess.run(['/usr/bin/python3', '-I', '-S', str(base / 'admission.py'), '--check'])
    if result.returncode: sys.exit(result.returncode)
    active.touch()
elif args[0] == 'is-active':
    if '--quiet' not in args: print('active' if active.exists() else 'inactive')
    sys.exit(0 if active.exists() else 3)
else: sys.exit(99)
''')
        ctl.chmod(0o755)
        self.assertTrue(self.prepare_composed_gate(gate, config, witness, ctl, base),
                        'composed guest source seam missing')
        self.assertEqual(self.invoke_guest(gate, '--boot'), 0, 'composed guest boot failed')
        # A local monitor and the host share the same stop intent: only one
        # underlying stop is submitted, even when both observe this generation.
        self.assertEqual(self.invoke_guest(gate, '--monitor'), 0, 'composed guest monitor failed')
        self.wire_guest_transport(case.bin / 'pct', gate, ctl)
        self.assertEqual(measure_reset(case).status, 0, 'composed host reset failed')
        self.assertEqual(self.guest_service_counts(guest), (1, 1), 'unexpected guest stops or starts')
        self.assertTrue((guest / 'active').exists())
        self.assertFalse((case.state / 'pending').exists())
        record = read_fixture_value(guest / 'state/admission.json', json.loads)
        self.assertEqual(record['phase'], 'RELEASED')
        self.assertTrue(list(case.state.glob('release-*')))

    @staticmethod
    def prepare_composed_gate(gate, config, witness, ctl, base):
        guest = gate.parent
        edits = (
            ("STATE = Path('/var/lib/homelab-runner-admission')", f'STATE = Path({str(guest / "state")!r})'),
            ("RUNTIME = Path('/run/homelab-runner-admission')", f'RUNTIME = Path({str(guest / "runtime")!r})'),
            ("CONFIG = Path('/etc/homelab-runner/admission.conf')", f'CONFIG = Path({str(config)!r})'),
            ("WITNESS = '/usr/local/lib/homelab-runner/job-witness.sh'", f'WITNESS = {str(witness)!r}'),
            ('ROOT_UID = ROOT_GID = 0', 'ROOT_UID, ROOT_GID = os.getuid(), os.getgid()'),
            ('*, boundary=None', f'*, boundary=Path({str(base)!r})'),
            ('if os.geteuid() != 0:', 'if False:'),
            ("['/usr/bin/systemctl', *args]", f'[{str(ctl)!r}, *args]'),
        )
        if not rewrite_fixture(gate, *edits, source=hardening.source_text('admission.py')):
            return False
        clock = guest / 'clock'
        set_time(clock, 10_000_000_000)
        body = gate.read_text()
        if body.count('TOKEN = re.compile') != 1:
            return False
        gate.write_text(script_clock(body, 'TOKEN = re.compile', clock))
        return True

    @staticmethod
    def invoke_guest(gate, mode):
        return measure_command(['/usr/bin/python3', '-I', '-S', str(gate), mode])[0]

    @staticmethod
    def wire_guest_transport(pct, gate, ctl):
        code = pct.read_text().replace("    if sub[0] == '/usr/bin/python3'", f'''    if sub[0] == '/usr/bin/python3':
        import subprocess
        sys.exit(subprocess.run(['/usr/bin/python3', '-I', '-S', {str(gate)!r}, *sub[4:]]).returncode)
    if sub[:1] == ['systemctl'] and sub[-1] == 'runner-test.service':
        import subprocess
        sys.exit(subprocess.run([{str(ctl)!r}, *sub[1:]]).returncode)
    if sub[0] == '/usr/bin/python3' ''', 1)
        code = code.replace("    (base / 'state').write_text('stopped' if scenario == 'start-stopped' else 'running')", f'''    (base / 'state').write_text('running')
    import subprocess
    sys.exit(subprocess.run(['/usr/bin/python3', '-I', '-S', {str(gate)!r}, '--boot']).returncode)''')
        pct.write_text(code)

    @staticmethod
    @fixture_measurement
    def guest_service_counts(guest):
        commands = read_call_log(guest / 'calls')
        return sum(c[0] == 'stop' for c in commands), sum(c[0] == 'start' for c in commands)


# HOSTLOCK: real host scripts with synthetic transport responses.
HOSTLOCK_BUSY = 'lock-busy:no-submission\n'
HOSTLOCK_NUL_RECEIPTS = (
    ('embedded', 'lock-busy:\x00no-submission\n'),
    ('trailing', 'lock-busy:no-submission\x00\n'),
    ('leading', '\x00' + HOSTLOCK_BUSY),
    ('after-newline', HOSTLOCK_BUSY + '\x00'),
)

# Insert at the fake transport boundary, after its ordinary call logging. Each
# stage has a finite response sequence, then resumes the existing fake protocol.
# No production script is replaced with a reimplementation of its control flow.
HOSTLOCK_FAULTS = '''
        stage = action.removeprefix('--')
        if action == '--status':
            stage = ('release-status' if (base / 'release-binding').exists() else
                     'restore-status' if (base / 'restored').exists() else
                     'confirm-status' if (base / 'runner-stopped').exists() else 'drain-status')
        elif action == '--session' and (base / 'restored').exists():
            stage = 'restore-session'
        scripted_response(stage)
        if action == '--bootstrap-status':
            print('held:' + 'a' * 64 + ':1')
            sys.exit(0)
'''

HOSTLOCK_RESPONSES = '''
def scripted_response(stage):
    trace = base / 'hostlock-trace'
    previous = trace.read_text().splitlines() if trace.exists() else []
    with trace.open('a') as stream: stream.write(stage + '\\n')
    replies = json.loads((base / 'hostlock-responses').read_text()).get(stage, [])
    index = previous.count(stage)
    if index < len(replies) and replies[index] is not None:
        status, output = replies[index]
        sys.stdout.write(output)
        sys.exit(status)
'''


def with_observation_budget(source, seconds):
    return (source.replace('budget = 100', f'budget = {seconds}')
            .replace('budget_us=100000000', f'budget_us={round(seconds * 1_000_000)}'))


def with_backward_wall_step(source, condition='True'):
    # Delay supervisor startup, then move only its realtime sample backwards.
    # Keep the elapsed-time clock and the watchdog on their real clocks.
    return source.replace('import time\n', f'''import time

if {condition}:
    time.sleep(1.05)
    wall_time = time.time
    time.time = lambda: wall_time() - 0.7
    with open(os.path.join(os.environ["RUNNER_CASE"], "wall-step"), "w"):
        pass
''', 1)


def install_uptime_rounding_clock(path, elapsed, condition='true'):
    # Bash reads at uptime 200.001, Python samples BOOTTIME at 1200.0488,
    # and then reads uptime at 200.0490. Each uptime read drops its fraction
    # below 10 ms. Advance BOOTTIME only once the reply is ready for acceptance.
    start = "    IFS=' ' read -r start _ </proc/uptime || return 1\n"
    watchdog = "IFS=' ' read -r now _ </proc/uptime"
    boot = '    return time.clock_gettime(time.CLOCK_BOOTTIME)'
    sample = '            line = uptime.readline()'
    accept = '        remaining = deadline - boottime()'
    source = path.read_text()
    if any(source.count(anchor) != 1 for anchor in (start, watchdog, boot, sample, accept)):
        return False
    path.write_text(source.replace(start, f'''\
    local -x RUNNER_TEST_ROUNDING_CLOCK=
    if {condition}; then
        RUNNER_TEST_ROUNDING_CLOCK=1
        start=200.00
    else
    {start.rstrip()}
    fi
''')
            .replace(watchdog, "{ if [[ $RUNNER_TEST_ROUNDING_CLOCK ]]; then now=200.04; "
                     f"else {watchdog}; fi; }}")
            .replace(boot, '    if os.environ.get("RUNNER_TEST_ROUNDING_CLOCK"):\n'
                     '        return 1200.0488\n' + boot)
            .replace(sample, '            line = (b"200.04 0.00\\n" if '
                     'os.environ.get("RUNNER_TEST_ROUNDING_CLOCK") else uptime.readline())')
            .replace(accept, f'''\
        if os.environ.pop("RUNNER_TEST_ROUNDING_CLOCK", ""):
            time.clock_gettime = lambda _clock: 1200.001 + {elapsed!r}
{accept}'''))
    return True


MISSING_UPTIME_EDIT = ('</proc/uptime', '<"$RUNNER_CASE/missing-uptime"')

TIMEOUT_TRANSPORT = '''
import os, pathlib, signal, time
base = pathlib.Path(os.environ['RUNNER_CASE'])
def cleanup(*args):
    time.sleep(1.5)
    raise SystemExit
signal.signal(signal.SIGTERM, cleanup)
(base / 'transport-pid').write_text(str(os.getpid()))
(base / 'transport-has-lock').write_text(str(pathlib.Path('/proc/self/fd/9').exists()))
time.sleep(4)
'''


class HostObservationLimits(AdmissionTestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.base = Path(self.tmp.name)
        self.helper = self.base / 'host-admission.sh'
        self.template = self.base / 'host-admission.original'
        self.template.write_text(hardening.source_text('host-admission.sh'))

    def prepare_observation(self, transport, budget):
        # Scale only the read-only budget. On the old implementation map its
        # whole-second duration onto the same real timeout proportionally.
        self.helper.write_text(with_observation_budget(self.template.read_text(), budget)
                               .replace('SECONDS + 100', 'SECONDS + 1')
                               .replace('SECONDS', '$(legacy_seconds)'))
        pct = self.base / 'pct'
        pct.write_text('#!/usr/bin/python3\n' + transport)
        pct.chmod(0o755)
        timeout = self.base / 'timeout'
        timeout.write_text(f'''#!/bin/bash
if [[ $1 == 1 ]]; then shift; set -- {budget} "$@"; fi
exec /usr/bin/timeout "$@"
''')
        timeout.chmod(0o755)

    def observation_command(self, legacy_offset=None, *, mode='--status'):
        return ['bash', '-o', 'pipefail', '-c', '''
exec 9>>"$1/lock"
flock -n 9 || exit 99
source "$1/host-admission.sh"
legacy_origin=${EPOCHREALTIME/./}
legacy_offset=$2
legacy_seconds() {
    local now=${EPOCHREALTIME/./}
    if [[ -n $legacy_offset ]]; then
        printf '%s' "$(((10#$now - 10#$legacy_origin + legacy_offset) / 1000000))"
    else
        printf 0
    fi
}
admission_guest "${@:3}"
''', 'bash', str(self.base), '' if legacy_offset is None else str(legacy_offset), mode]

    def observation_env(self, **overrides):
        return dict(os.environ, PATH=f'{self.base}:/usr/bin:/bin', RUNNER_CASE=str(self.base)) | overrides

    @fixture_measurement
    def measure_observation(self, expected=b'', *, legacy_offset=None, isolated_path=False):
        options = {'executable': '/bin/bash'} if isolated_path else {}
        env = self.observation_env(PATH=str(self.base)) if isolated_path else self.observation_env()
        return measure_command(self.observation_command(legacy_offset), expected=expected, timeout=5,
                               env=env, **options)

    def observe(self, transport, budget, expected=b'', *, legacy_offset=None):
        self.prepare_observation(transport, budget)
        start = time.monotonic()
        status, matched, size = self.measure_observation(expected, legacy_offset=legacy_offset)
        return status, matched, size, time.monotonic() - start

    def prepare_setup_probe(self, *, stall_mktemp=False):
        self.prepare_observation("print('ready')", 0.4 if stall_mktemp else 2)
        start = "    IFS=' ' read -r start _ </proc/uptime || return 1\n"
        self.helper.write_text(self.helper.read_text().replace(
            start, start + '    local sampled_uptime=1\n', 1) + '''
trace_setup_utility() {
    if [[ ${sampled_uptime:-} == 1 ]]; then
        printf '%s\\n' "$1" >> "$RUNNER_CASE/setup-utilities"
        if [[ $1 == mktemp && ${STALL_MKTEMP:-} == 1 ]]; then
            read -r -t 3 -u 8 _ || :
        fi
    fi
}
command() {
    # Catch the standard-utility path as well as ordinary PATH lookups.
    if [[ $1 == -p ]]; then trace_setup_utility "$2"; fi
    builtin command "$@"
}
mktemp() { trace_setup_utility mktemp; builtin command mktemp "$@"; }
rm() { trace_setup_utility rm; builtin command rm "$@"; }
cat() { trace_setup_utility cat; builtin command cat "$@"; }
''')
        if stall_mktemp:
            python = self.base / 'python3'
            python.write_text('#!/bin/bash\nexec /usr/bin/sleep 10\n')
            python.chmod(0o755)

    @fixture_measurement
    def measure_setup_probe(self, *, stall_mktemp=False):
        command = self.observation_command()
        command[4] = 'exec 8<&0\n' + command[4]
        env = self.observation_env(STALL_MKTEMP='1') if stall_mktemp else self.observation_env()
        if not stall_mktemp:
            status, matched, _ = measure_command(command, expected=b'ready\n', env=env, timeout=5)
            return status, matched, count_lines(self.base / 'setup-utilities')

        start = time.monotonic()
        with subprocess.Popen(command, env=env, stdin=subprocess.PIPE,
                              stdout=subprocess.PIPE, stderr=subprocess.PIPE) as process:
            try:
                limit = start + 0.4 + 0.5 + 0.35  # Budget, teardown and harness tolerance.
                status = wait_status(process, limit)
                reacquire = self.lock_status()
            finally:
                process.stdin.close()
            return status, reacquire, len(process.stdout.read())

    def test_observation_setup_runs_no_external_utilities(self):
        self.prepare_setup_probe()
        self.assertEqual(self.measure_setup_probe(), (0, True, 0),
                         'setup did not return the expected reply without utilities')

    def test_stalled_setup_utility_cannot_extend_reset_lock(self):
        self.prepare_setup_probe(stall_mktemp=True)
        self.assertEqual(self.measure_setup_probe(stall_mktemp=True), (137, 0, 0),
                         'stalled setup did not exit cleanly and release the lock')

    def lock_status(self):
        return measure_command(['flock', '-n', str(self.base / 'lock'), 'true'])[0]

    @contextlib.contextmanager
    def lifecycle_probe(self, *, wait_for_lease=False):
        # Adopt orphans independently of the supervisor, including on SIGKILL.
        libc = ctypes.CDLL(None)
        previous = ctypes.c_int()
        if libc.prctl(37, ctypes.byref(previous), 0, 0, 0) or libc.prctl(36, 1, 0, 0, 0):
            raise FixtureMeasurementError("cannot become a fixture subreaper")
        try:
            command = self.observation_command()
            if wait_for_lease:
                command[4] = 'read -r || exit 98\n' + command[4]
            with (
                (self.base / 'observation-stderr').open('wb') as errors,
                subprocess.Popen(command, env=self.observation_env(), stdin=subprocess.PIPE,
                                 stdout=subprocess.PIPE, stderr=errors) as process,
            ):
                try:
                    yield process
                finally:
                    process.wait(timeout=5)
                    for path in self.base.glob('*-pid'):
                        if path.stat().st_size:
                            pid = read_fixture_value(path, int)
                            # Only signal a live, unreaped child adopted by
                            # this fixture. Its PID stays reserved until waitpid.
                            with contextlib.suppress(ChildProcessError):
                                if os.waitid(os.P_PID, pid, os.WEXITED | os.WNOHANG | os.WNOWAIT) is None:
                                    with contextlib.suppress(ProcessLookupError):
                                        os.kill(pid, signal.SIGKILL)
                                os.waitpid(pid, 0)
                        path.unlink()
        finally:
            if libc.prctl(36, previous.value, 0, 0, 0):
                raise FixtureMeasurementError("cannot restore fixture subreaper state")

    def recorded_pids(self, *names):
        paths = [self.base / f'{name}-pid' for name in names]
        deadline = time.monotonic() + 2
        while not all(path.exists() and path.stat().st_size for path in paths):
            if time.monotonic() >= deadline:
                return ()
            time.sleep(0.005)
        return [read_fixture_value(path, int) for path in paths]

    def fixture_identity_matches(self, pid, coordinator):
        proc = Path('/proc', str(pid))
        try:
            args = (proc / 'cmdline').read_bytes().split(b'\0')
            env = (proc / 'environ').read_bytes().split(b'\0')
            if os.fsencode(f'RUNNER_CASE={self.base}') not in env:
                return False
            if coordinator is None:
                return (len(args) > 4 and args[1:4] == [b'-I', b'-S', b'-c']
                        and b'PR_SET_CHILD_SUBREAPER' in args[4])
            expected_args = list(map(os.fsencode, self.observation_command()[1:])) + [b'']
            stat_fields = (proc / 'stat').read_bytes().rpartition(b') ')[2].split()
            return (args[1:] == expected_args and
                    stat_fields[1:3] == [os.fsencode(str(coordinator)), os.fsencode(str(pid))])
        except OSError:
            return False

    def open_verified_fixture_pidfd(self, pid, *, coordinator=None):
        try:
            handle = os.pidfd_open(pid)
        except OSError:
            return None, 'could not open pidfd'
        verified = False
        try:
            if not self.fixture_identity_matches(pid, coordinator):
                return None, 'identity mismatch'
            poller = select.poll()
            poller.register(handle, select.POLLIN)
            if poller.poll(0):
                return None, 'already exited'
            verified = True
            return handle, 'verified'
        finally:
            if not verified:
                os.close(handle)

    def try_signal_supervisor(self, pid, sig):
        handle, identity = self.open_verified_fixture_pidfd(pid)
        if handle is not None:
            try:
                signal.pidfd_send_signal(handle, sig)
            finally:
                os.close(handle)
        return identity

    def signal_supervisor(self, pid, sig):
        self.assertEqual(self.try_signal_supervisor(pid, sig), 'verified',
                         'fixture supervisor identity check failed')

    @fixture_measurement
    def spawn_identity_control(self, probe):
        flags, program, run_case = {
            'arguments': (['-c'], '# synthetic-argument', str(self.base)),
            'inline code': (['-I', '-S', '-c'], '# synthetic-inline-code', str(self.base)),
            'environment': (['-I', '-S', '-c'], '# PR_SET_CHILD_SUBREAPER', '/unrelated'),
        }[probe]
        python = '/usr/bin/python3'
        with open(os.devnull, 'wb') as sink:
            return os.posix_spawn(
                python, [python, *flags, program + '\nimport time; time.sleep(30)'],
                {'SYNTHETIC_SENTINEL': 'synthetic-unrelated-value', 'RUNNER_CASE': run_case},
                file_actions=[(os.POSIX_SPAWN_DUP2, sink.fileno(), fd) for fd in (1, 2)],
            )

    def measure_identity_rejection(self, pid, tb_locals):
        output = io.StringIO()
        with mock.patch.object(signal, 'pidfd_send_signal') as send:
            # The callback uses the PID as its only process data.
            def reject(target_pid=pid, case=self):
                case.signal_supervisor(target_pid, signal.SIGSTOP)

            test = unittest.FunctionTestCase(reject)
            options = {'tb_locals': True} if tb_locals else {}
            result = unittest.TextTestRunner(stream=output, **options).run(test)
        rendered = output.getvalue()
        return (len(result.failures), len(result.errors), send.call_count,
                'identity mismatch' in rendered, diagnostic_leaks(rendered))

    def test_supervisor_identity_failure_omits_process_data(self):
        for probe in ('arguments', 'inline code', 'environment'):
            with self.subTest(probe=probe):
                pid = self.spawn_identity_control(probe)
                try:
                    for tb_locals in (False, True):
                        with self.subTest(tb_locals=tb_locals):
                            self.assertEqual(self.measure_identity_rejection(pid, tb_locals),
                                             (1, 0, 0, True, ()), 'unsafe identity rejection diagnostic')
                finally:
                    with contextlib.suppress(ProcessLookupError):
                        os.kill(pid, signal.SIGKILL)
                    os.waitpid(pid, 0)

    def delayed_exec(self, stage, *, terminate=False):
        budget = 4 if terminate else 0.40
        self.prepare_observation("print('ready')", budget)
        # Start the supervisor normally, but resolve the validator via a
        # separate executable so its exec can be delayed independently.
        validator_dir = self.base / 'validator-bin'
        validator_dir.mkdir()
        validator = validator_dir / 'python3'
        validator.write_text('#!/bin/bash\nexec /usr/bin/python3 "$@"\n')
        validator.chmod(0o755)
        supervisor = self.base / 'python3'
        supervisor.write_text('''#!/bin/bash
printf '%s\n' "$$" > "$RUNNER_CASE/supervisor-pid"
export PATH="$RUNNER_CASE/validator-bin:$PATH"
exec /usr/bin/python3 "$@"
''')
        supervisor.chmod(0o755)
        executable = self.base / 'pct' if stage == 'transport' else validator
        limit = 0.50 if terminate else budget + 0.35
        attempted, recorded, identity, status, reacquire, survived, elapsed, size = (
            self.measure_delayed_exec(stage, executable, terminate, limit))
        self.assertTrue(attempted, 'fixture never tried to exec the leased file')
        self.assertTrue(recorded, 'leased child PID missing')
        self.assertEqual(identity, 'verified', 'fixture supervisor identity check failed')
        print(f'launch stage={stage} signal={terminate} elapsed={elapsed:.3f}s '
              f'status={status} reacquire={reacquire} survived={survived}', flush=True)
        self.assertEqual((status, reacquire, survived), (143 if terminate else 124, 0, False))
        self.assertLess(elapsed, limit)
        self.assertEqual(size, 0)

    @fixture_measurement
    def measure_delayed_exec(self, stage, executable, terminate, limit):
        mask = signal.pthread_sigmask(signal.SIG_BLOCK, {signal.SIGIO})
        try:
            with self.lifecycle_probe(wait_for_lease=True) as process, executable.open('r+b') as lease:
                fcntl.fcntl(lease, fcntl.F_SETLEASE, fcntl.F_WRLCK)
                # Launch only after the lease is held (see the observation command).
                start = time.monotonic()
                process.stdin.write(b'\n')
                process.stdin.flush()
                if signal.sigtimedwait({signal.SIGIO}, 2) is None:
                    return False, False, None, None, None, None, 0, 0
                pids = self.recorded_pids('supervisor')
                if not pids:
                    return True, False, None, None, None, None, 0, 0
                supervisor_pid, = pids
                child_list = Path(f'/proc/{supervisor_pid}/task/{supervisor_pid}/children')
                children = [int(pid) for pid in child_list.read_text().split()]
                children = [pid for pid in children if (os.getpgid(pid) == pid) == (stage == 'transport')]
                if len(children) != 1:
                    return True, False, None, None, None, None, 0, 0
                child, = children
                identity = 'verified'
                if terminate:
                    start = time.monotonic()
                    identity = self.try_signal_supervisor(supervisor_pid, signal.SIGTERM)
                status = wait_status(process, start + limit)
                elapsed = time.monotonic() - start
                reacquire = self.lock_status()
                survived = Path(f'/proc/{child}').exists()
                return True, True, identity, status, reacquire, survived, elapsed, len(process.stdout.read())
        finally:
            while signal.sigtimedwait({signal.SIGIO}, 0) is not None:
                pass
            signal.pthread_sigmask(signal.SIG_SETMASK, mask)

    def test_transport_exec_delay_obeys_deadline(self):
        self.delayed_exec('transport')

    def test_validator_exec_delay_obeys_deadline(self):
        self.delayed_exec('validator')

    def test_supervisor_sigterm_interrupts_transport_exec(self):
        self.delayed_exec('transport', terminate=True)

    def test_supervisor_start_after_deadline_discards_success(self):
        python = self.base / 'python3'
        python.write_text('''#!/bin/bash
if (( $# > 4 )); then /usr/bin/sleep 1.05; fi
exec /usr/bin/python3 "$@"
''')
        python.chmod(0o755)
        queries = self.base / 'queries'
        transport = f'open({str(queries)!r}, "w").close()\nprint("ready")'
        status, _, size, elapsed = self.observe(transport, 0.8)
        print(f'delayed supervisor elapsed={elapsed:.3f}s status={status} '
              f'bytes={size}', flush=True)
        self.assertEqual((status, size), (124, 0))
        self.assertFalse(queries.exists())
        self.assertGreaterEqual(elapsed, 1.05)

    def test_backward_wall_step_cannot_extend_supervisor_startup_budget(self):
        queries = self.base / 'queries'
        self.prepare_observation(f'open({str(queries)!r}, "a").write("query\\n")\nprint("ready")', 0.9)
        self.helper.write_text(with_backward_wall_step(self.helper.read_text()))
        start = time.monotonic()
        status, _, size = self.measure_observation()
        count = count_lines(queries)
        print(f'backward wall step elapsed={time.monotonic() - start:.3f}s '
              f'status={status} bytes={size} queries={count}', flush=True)
        self.assertTrue((self.base / 'wall-step').exists())
        self.assertEqual((status, size, count), (124, 0, 0))

    def comma_decimal_locale(self, variable, name):
        return measure_command(['bash', '-c', 'printf "%.1f" 1'], expected=b'1,0',
                               env=self.localized_env(variable, name), timeout=5)[:2] == (0, True)

    def localized_env(self, variable, name):
        env = self.observation_env(LANG='C')
        env.pop('LC_ALL', None)
        env[variable] = name
        return env

    @fixture_measurement
    def measure_localized_observation(self, variable, name, mode, reply):
        queries = self.base / 'queries'
        queries.unlink(missing_ok=True)
        self.prepare_observation(f'''
import sys
with open({str(queries)!r}, 'a') as log:
    print(' '.join(sys.argv[8:]), file=log)
print({reply!r})
''', 1)
        command = self.observation_command(mode=mode)
        if mode != '--status':
            command += ['runner-test.service', 'clean-synthetic']
        status, matched, size = measure_command(command, expected=(reply + '\n').encode(),
                                               env=self.localized_env(variable, name), timeout=5)
        calls = queries.read_text().splitlines() if queries.exists() else []
        print(f'{variable}={name} {mode} status={status} bytes={size} queries={len(calls)}', flush=True)
        return status, matched, calls == [' '.join(command[8:])]

    def test_comma_decimal_locale_accepts_each_read_only_mode(self):
        for name in ('de_DE.UTF-8', 'fr_FR.UTF-8'):
            if self.comma_decimal_locale('LC_ALL', name):
                break
        else:
            self.skipTest('no de_DE.UTF-8 or fr_FR.UTF-8 comma-decimal locale installed')

        for variable in ('LC_ALL', 'LC_NUMERIC'):
            self.assertTrue(self.comma_decimal_locale(variable, name),
                            'fixture locale did not select comma decimals')
            session = 'a' * 64
            for mode, reply in (('--status', 'held:' + session),
                                ('--session', session),
                                ('--bootstrap-status', 'held:' + session + ':1')):
                with self.subTest(locale_variable=variable, mode=mode):
                    self.assertEqual(self.measure_localized_observation(variable, name, mode, reply),
                                     (0, True, True), 'localized query failed')

    def test_read_only_query_ignores_non_gnu_timeout(self):
        queried = self.base / 'queried'
        timeout_calls = self.base / 'timeout-calls'
        self.prepare_observation(f'open({str(queried)!r}, "a").write("query\\n")\nprint("ready")', 1)
        for command in ('flock', 'python3'):
            (self.base / command).symlink_to('/usr/bin/' + command)
        # Put the non-GNU binary first and record any capability probe or run.
        for name in ('gnutimeout', 'timeout'):
            with self.subTest(binary=name):
                timeout_calls.write_text('')
                queried.unlink(missing_ok=True)
                selected = self.base / name
                selected.write_text('''#!/bin/bash
if [[ $1 == --version ]]; then
    printf 'version\\n' >> "$RUNNER_CASE/timeout-calls"
    printf 'timeout (synthetic non-GNU) 1.0\\n'
    exit 0
fi
printf 'run\\n' >> "$RUNNER_CASE/timeout-calls"
shift 4
exec "$@"
''')
                selected.chmod(0o755)
                status, matched, size = self.measure_observation(b'ready\n', isolated_path=True)
                calls = count_lines(timeout_calls)
                count = count_lines(queried)
                print(f'non-GNU {name} status={status} bytes={size} queries={count} calls={calls}', flush=True)
                selected.unlink()
                self.assertEqual((status, matched, count, calls), (0, True, 1, 0))

    def test_unreadable_uptime_fails_without_querying(self):
        queried = self.base / 'queried'
        self.prepare_observation(f'open({str(queried)!r}, "w").close()\nprint("ready")', 1)
        self.assertTrue(rewrite_fixture(self.helper, MISSING_UPTIME_EDIT), 'uptime input seam missing')
        self.assertEqual(self.measure_observation()[:2], (1, True))
        self.assertFalse(queried.exists())

    def test_clock_handoff_accepts_offset_but_rejects_late_start(self):
        queried = self.base / 'queried'
        for elapsed, status, output, count in ((0, 0, b'ready\n', 1), (1, 124, b'', 0)):
            with self.subTest(elapsed=elapsed):
                queried.unlink(missing_ok=True)
                self.prepare_observation(f'open({str(queried)!r}, "a").write("query\\n")\nprint("ready")', 1)
                clock = 'return time.clock_gettime(time.CLOCK_BOOTTIME)'
                start = 'read -r start _ </proc/uptime || return 1\n'
                self.assertTrue(rewrite_fixture(
                    self.helper, (clock, clock + ' + 10000000'),
                    (start, start + f'    start="$((${{start%.*}} - {elapsed})).${{start#*.}}"\n', 1)),
                    'clock offset seam missing')
                actual, matched, size = self.measure_observation(output)
                queries = queried.read_bytes().count(b'\n') if queried.exists() else 0
                print(f'clock offset elapsed={elapsed}s status={actual} '
                      f'bytes={size} queries={queries}', flush=True)
                self.assertEqual((actual, matched, queries), (status, True, count))

    def test_clock_handoff_pause_cannot_extend_shell_budget(self):
        queried = self.base / 'queried'
        shell_start = self.base / 'shell-start'
        budget = 0.4
        sample = '            line = uptime.readline()\n'
        start = 'read -r start _ </proc/uptime || return 1\n'
        for label in ('before-uptime', 'after-uptime'):
            with self.subTest(pause=label):
                queried.unlink(missing_ok=True)
                self.prepare_observation(f'''
from pathlib import Path
with Path({str(queried)!r}).open('a') as queries:
    print(Path('/proc/uptime').read_text().split()[0], file=queries)
print('ready')
''', budget)
                self.assertTrue(self.instrument_clock_pause(label, sample, start), 'clock pause seam missing')
                status, _, size = self.measure_observation()
                elapsed_queries = read_query_elapsed(shell_start, queried)
                print(f'clock pause={label} status={status} bytes={size} '
                      f'query times since shell start={elapsed_queries}', flush=True)
                self.assertTrue(all(elapsed < budget for elapsed in elapsed_queries), elapsed_queries)
                self.assertEqual((status, size, len(elapsed_queries)), (124, 0, 0))

    def instrument_clock_pause(self, label, sample, start):
        pause = '            time.sleep(0.55)\n'
        sampling = pause + sample if label == 'before-uptime' else sample + pause
        return rewrite_fixture(self.helper, (sample, sampling, 1),
                               (start, start + '    printf "%s\\n" "$start" > "$RUNNER_CASE/shell-start"\n', 1))

    def test_clock_handoff_accounts_for_uptime_rounding(self):
        for elapsed, status, output in ((100.004, 124, b''), (100.008, 124, b''),
                                        (99.98, 0, b'ready\n')):
            with self.subTest(elapsed=elapsed):
                self.prepare_observation("print('ready')", 100)
                self.assertTrue(install_uptime_rounding_clock(self.helper, elapsed), 'uptime rounding seam missing')
                self.assertEqual(self.measure_observation(output)[:2], (status, True))

    def test_validator_exit_after_eof_needs_no_periodic_poll(self):
        self.prepare_observation("print('ready')", 1)
        self.assertTrue(self.instrument_validator_eof(), 'validator EOF seam missing')
        self.assertEqual(self.measure_observation(b'ready\n')[:2], (0, True))

    def instrument_validator_eof(self):
        imports = 'import time\n'
        validator_reply = 'sys.stdout.buffer.write(reply)\n"""'
        return rewrite_fixture(self.helper, (imports, imports + '''
def forbid_periodic_sleep(_delay):
    raise AssertionError("supervisor slept instead of waiting for child exit")

time.sleep = forbid_periodic_sleep
''', 1), (validator_reply, '''sys.stdout.buffer.write(reply)
sys.stdout.flush()
os.close(1)
import time
time.sleep(0.2)
"""''', 1))

    def test_late_watchdog_preserves_completed_success(self):
        reply = b'ready:\xff\n\n'
        self.prepare_observation(f'import sys\nsys.stdout.buffer.write({reply!r})', 0.8)
        self.assertTrue(self.instrument_late_watchdog(), 'watchdog completion seam missing')
        status, matched, size = self.measure_observation(reply)
        signalled = (self.base / 'watchdog-signals').exists()
        print(f'late watchdog status={status} bytes={size} group signalled={signalled}', flush=True)
        self.assertEqual((status, matched, signalled), (0, True, False))

    def instrument_late_watchdog(self):
        marker = '            # EOF on the completion pipe ends the watchdog.'
        if not rewrite_fixture(self.helper, (marker, '            sleep 1.5\n' + marker, 1)):
            return False
        with self.helper.open('a') as source:
            source.write('''
kill() {
    printf '%s\\n' "$*" >> "$RUNNER_CASE/watchdog-signals"
    builtin kill "$@"
}
''')
        return True

    def instrument_watchdog_lock_probe(self):
        source = self.helper.read_text()
        capture_marker = '    exec {reply_fd}>&1 || return 1\n'
        coordinator_marker = '    coproc {\n'
        marker = 'remaining=$((deadline_us'
        if not all(anchor in source for anchor in (capture_marker, coordinator_marker, marker)):
            return False
        source = source.replace(capture_marker, capture_marker +
                                '    printf "%s\\n" "$BASHPID" > "$RUNNER_CASE/capture-pid"\n', 1)
        source = source.replace(coordinator_marker, coordinator_marker +
                                '        printf "%s\\n" "$BASHPID" > "$RUNNER_CASE/coordinator-pid"\n', 1)
        self.helper.write_text(source.replace(marker, '''
                if [[ ! -s $RUNNER_CASE/watchdog-pid ]]; then
                    printf '%s\\n' "$BASHPID" > "$RUNNER_CASE/watchdog-pid"
                fi
                ''' + marker))
        return True

    def prepare_live_watchdog_lock_probe(self):
        self.prepare_observation('''
import os, pathlib, time
base = pathlib.Path(os.environ['RUNNER_CASE'])
(base / 'transport-pid').write_text(str(os.getpid()))
while not (base / 'finish-transport').exists():
    time.sleep(0.01)
''', 3)
        python = self.base / 'python3'
        python.write_text('''#!/bin/bash
if (( $# > 4 )); then printf '%s\\n' "$$" > "$RUNNER_CASE/supervisor-pid"; fi
exec /usr/bin/python3 "$@"
''')
        python.chmod(0o755)

    def test_live_watchdog_and_supervisor_do_not_own_reset_lock(self):
        self.prepare_live_watchdog_lock_probe()
        self.assertTrue(self.instrument_watchdog_lock_probe(), 'watchdog lock fixture seam missing')
        identity, held, owners, reacquire, capture_exited = self.measure_live_watchdog_lock()
        self.assertEqual(identity, 'verified', 'fixture watchdog identity check failed')
        self.assertEqual(held, 1, 'caller did not hold the reset lock')
        self.assertEqual((owners, reacquire), ((0, 0, 0), 0))
        self.assertTrue(capture_exited, 'capture shell did not exit')

    @fixture_measurement
    def measure_live_watchdog_lock(self, *, unrelated=False):
        with self.lifecycle_probe() as process:
            pids = self.recorded_pids('supervisor', 'watchdog', 'coordinator', 'capture', 'transport')
            if not pids:
                return 'missing PID records', None, (), None, False
            supervisor, watchdog, coordinator, capture, transport = pids
            if unrelated:
                watchdog = transport
            lock = (self.base / 'lock').stat()

            handle, identity = self.open_verified_fixture_pidfd(watchdog, coordinator=coordinator)
            if handle is None:
                (self.base / 'finish-transport').touch()
                return identity, None, (), None, False
            try:
                signal.pidfd_send_signal(handle, signal.SIGSTOP)
                try:
                    owners = tuple(self.lock_descriptor_count(pid, lock) for pid in
                                   (watchdog, supervisor, capture))
                    held = self.lock_status()
                    process.kill()
                    process.wait(timeout=2)
                    reacquire = self.lock_status()
                finally:
                    (self.base / 'finish-transport').touch()
                    signal.pidfd_send_signal(handle, signal.SIGCONT)
                    capture_exited = False
                    if process.returncode == -signal.SIGKILL:
                        # The fixture adopts the capture shell, which waits
                        # for the coordinator.
                        deadline = time.monotonic() + 5
                        while time.monotonic() < deadline:
                            if os.waitpid(capture, os.WNOHANG)[0]:
                                capture_exited = True
                                break
                            time.sleep(0.005)
            finally:
                os.close(handle)
            print(f'live lock descriptors={owners} paused-watchdog reacquire={reacquire}', flush=True)
            return identity, held, owners, reacquire, capture_exited

    @staticmethod
    def lock_descriptor_count(pid, lock):
        count = 0
        for fd in Path(f'/proc/{pid}/fd').iterdir():
            with contextlib.suppress(FileNotFoundError):
                info = fd.stat()
                count += (info.st_dev, info.st_ino) == (lock.st_dev, lock.st_ino)
        return count

    def test_lock_fixture_rejects_unrelated_watchdog_pid(self):
        self.prepare_live_watchdog_lock_probe()
        self.assertTrue(self.instrument_watchdog_lock_probe(), 'watchdog lock fixture seam missing')
        with mock.patch.object(signal, 'pidfd_send_signal') as send:
            identity, *_ = self.measure_live_watchdog_lock(unrelated=True)
        self.assertEqual(identity, 'identity mismatch', 'unrelated watchdog PID was not rejected')
        self.assertEqual(send.call_count, 0)

    def measure_lock_seam_failure(self, marker, tb_locals):
        original = self.template.with_suffix('.backup')
        original.write_bytes(self.template.read_bytes())
        self.template.write_text(original.read_text().replace(marker, ''))
        try:
            output = io.StringIO()
            test = unittest.FunctionTestCase(self.test_live_watchdog_and_supervisor_do_not_own_reset_lock)
            options = {'tb_locals': True} if tb_locals else {}
            result = unittest.TextTestRunner(stream=output, **options).run(test)
            return len(result.failures), len(result.errors), diagnostic_leaks(output.getvalue())
        finally:
            self.template.write_bytes(original.read_bytes())

    def test_lock_fixture_seam_failure_omits_inline_source(self):
        for seam, marker in enumerate(('    coproc {\n', 'remaining=$((deadline_us')):
            for tb_locals in (False, True):
                with self.subTest(seam=seam, tb_locals=tb_locals):
                    self.assertEqual(self.measure_lock_seam_failure(marker, tb_locals), (1, 0, ()),
                                     'unsafe missing lock seam diagnostic')

    def blocked_supervisor_exec(self, used_seconds, *, trace_signals=False):
        budget = 0.8 if used_seconds else 0.4
        self.prepare_observation("print('ready')", budget)
        if used_seconds:
            # Simulate time already spent since the sampled boot-clock start.
            # Leave enough grace for the supervisor to reach the exec seam.
            self.helper.write_text(self.helper.read_text().replace(
                "read -r start _ </proc/uptime || return 1\n", f"""\
read -r start _ </proc/uptime || return 1
    start="$((${{start%.*}} - {used_seconds})).${{start#*.}}"
""", 1))
        python = self.base / 'python3'
        python.write_text('#!/bin/bash\nexec /usr/bin/python3 "$@"\n')
        python.chmod(0o755)
        if trace_signals:
            self.helper.write_text(self.helper.read_text() + '''
fixture_caller=$BASHPID
kill() {
    if [[ $BASHPID == "$fixture_caller" && ${!#} =~ ^[1-9][0-9]*$ ]]; then
        # Force reaping before the old parent's watchdog cancellation.
        wait "${!#}" 2>/dev/null || :
        if [[ ! -e /proc/${!#} ]]; then
            printf '%s\\n' "${!#}" >> "$RUNNER_CASE/reaped-signal-targets"
            return 1
        fi
    fi
    builtin kill "$@"
}
''')
        limit = budget + 0.5 + 0.35 - used_seconds
        attempted, held, status, reacquire, elapsed, size = self.measure_blocked_supervisor(python, limit)
        self.assertTrue(attempted, 'supervisor never tried to exec the leased file')
        self.assertEqual(held, 1, 'caller did not hold the reset lock')
        print(f'blocked supervisor prior={used_seconds}s elapsed={elapsed:.3f}s '
              f'status={status} reacquire={reacquire}', flush=True)
        self.assertEqual((status, reacquire), (137, 0))
        self.assertLess(elapsed, limit)
        self.assertEqual(size, 0)
        self.assertEqual((self.base / 'observation-stderr').stat().st_size, 0)

    @fixture_measurement
    def measure_blocked_supervisor(self, python, limit):
        mask = signal.pthread_sigmask(signal.SIG_BLOCK, {signal.SIGIO})
        try:
            with self.lifecycle_probe(wait_for_lease=True) as process, python.open('r+b') as lease:
                fcntl.fcntl(lease, fcntl.F_SETLEASE, fcntl.F_WRLCK)
                start = time.monotonic()
                process.stdin.write(b'\n')
                process.stdin.flush()
                if signal.sigtimedwait({signal.SIGIO}, 2) is None:
                    return False, None, None, None, 0, 0
                held = self.lock_status()
                status = wait_status(process, start + limit)
                elapsed = time.monotonic() - start
                return True, held, status, self.lock_status(), elapsed, len(process.stdout.read())
        finally:
            while signal.sigtimedwait({signal.SIGIO}, 0) is not None:
                pass
            signal.pthread_sigmask(signal.SIG_SETMASK, mask)

    def test_watchdog_kills_blocked_supervisor_exec_and_releases_lock(self):
        self.blocked_supervisor_exec(0)

    def test_watchdog_uses_original_start_for_blocked_supervisor(self):
        self.blocked_supervisor_exec(1)

    def test_expired_watchdog_is_never_signalled_after_reaping(self):
        self.blocked_supervisor_exec(0, trace_signals=True)
        targets = self.base / 'reaped-signal-targets'
        self.assertEqual(count_lines(targets), 0, 'watchdog was signalled after reaping')

    def test_invalid_supervisor_deadline_fails_without_querying(self):
        python = self.base / 'python3'
        queried = self.base / 'queried'
        for deadline in ('', 'invalid', '1,23', '+1.23', 'NaN', 'inf',
                         '9999999999.000000', '9' * 400 + '.000000'):
            with self.subTest(deadline=deadline):
                queried.unlink(missing_ok=True)
                python.write_text(f'''#!/bin/bash
args=("$@")
if (( $# > 4 )); then args[4]={deadline!r}; fi
exec /usr/bin/python3 "${{args[@]}}"
''')
                python.chmod(0o755)
                transport = '''
import os, pathlib
(pathlib.Path(os.environ['RUNNER_CASE']) / 'queried').touch()
print('ready')
'''
                status, _, size, _ = self.observe(transport, 1)
                self.assertEqual((status, size), (1, 0))
                self.assertFalse(queried.exists())

    def test_invalid_supervisor_uptime_sample_fails_without_querying(self):
        sample = self.base / 'supervisor-uptime'
        queried = self.base / 'queried'
        for value in (None, b'1,00 0.00\n', b'1.00 0.00', b'0.00 0.00\n'):
            with self.subTest(value=value):
                self.prepare_observation(f'open({str(queried)!r}, "w").close()\nprint("ready")', 1)
                sample.unlink(missing_ok=True)
                if value is not None:
                    sample.write_bytes(value)
                self.assertTrue(rewrite_fixture(
                    self.helper, ('open("/proc/uptime", "rb")', f'open("{sample}", "rb")')),
                    'supervisor uptime seam missing')
                self.assertEqual(self.measure_observation()[:2], (1, True))
                self.assertFalse(queried.exists())

    @fixture_measurement
    def measure_lifecycle(self, names, *, sig=None):
        start = time.monotonic()
        with self.lifecycle_probe() as process:
            pids = self.recorded_pids(*names)
            if not pids:
                return 'missing PID records', None, None, None, None, 0
            identity = 'verified'
            if sig is not None:
                supervisor, *pids = pids
                start = time.monotonic()
                identity = self.try_signal_supervisor(supervisor, sig)
            return (identity, *self.collect_lifecycle(process, start, pids, supervisor_signalled=sig is not None))

    @staticmethod
    def collect_lifecycle(process, start, pids, *, supervisor_signalled):
        status = process.wait(timeout=2)
        size = len(process.stdout.read())
        deadline = start + 0.50
        while True:
            if supervisor_signalled:
                for pid in pids:
                    with contextlib.suppress(ChildProcessError):
                        os.waitpid(pid, os.WNOHANG)
            survivors = [pid for pid in pids if Path(f'/proc/{pid}').exists()]
            if not survivors or not supervisor_signalled or time.monotonic() >= deadline:
                break
            time.sleep(0.005)
        try:
            os.write(process.stdin.fileno(), b'x')
        except BrokenPipeError:
            stdin_reader = False
        else:
            stdin_reader = True
        elapsed = time.monotonic() - start
        return status, size, len(survivors), stdin_reader, elapsed

    def assert_lifecycle(self, measured, expected, deadline):
        identity, status, size, survivors, stdin_reader, elapsed = measured
        self.assertEqual(identity, 'verified', 'fixture PID record or identity check failed')
        print(f'lifecycle status={status} elapsed={elapsed:.3f}s survivors={survivors} '
              f'stdin_reader={stdin_reader}', flush=True)
        self.assertEqual((status, size, survivors, stdin_reader), (expected, 0, 0, False))
        self.assertLess(elapsed, deadline)

    def prepare_lingering_transport(self, *, busy):
        self.prepare_observation('''
import os, pathlib, signal, sys, time
base = pathlib.Path(os.environ['RUNNER_CASE'])
earlier = base / 'earlier-pid'
if earlier.exists():
    (base / 'earlier-at-retry').write_text(str(pathlib.Path('/proc', earlier.read_text()).exists()))
    (base / 'retry-pid').write_text(str(os.getpid()))
    time.sleep(4)
else:
    if os.fork() == 0:
        with open(os.devnull, 'wb') as sink:
            os.dup2(sink.fileno(), 1)
        signal.signal(signal.SIGTERM, signal.SIG_IGN)
        earlier.write_text(str(os.getpid()))
        time.sleep(4)
        os._exit(0)
    while not earlier.exists() or not earlier.stat().st_size:
        time.sleep(0.005)
    if BUSY:
        print('lock-busy:no-submission')
        sys.exit(75)
    print('held:synthetic')
'''.replace('BUSY', repr(busy)), 0.65)

    def test_worker_reprobe_bounds_escaped_stdout_holder(self):
        self.prepare_observation("""
import os, pathlib, signal, time
base = pathlib.Path(os.environ['RUNNER_CASE'])
if os.fork() == 0:
    os.setsid()
    signal.signal(signal.SIGTERM, signal.SIG_IGN)
    (base / 'escaped-pid').write_text(str(os.getpid()))
    time.sleep(1.5)
    os._exit(0)
print('absent', flush=True)
""", .65)
        self.helper.write_text(self.helper.read_text().replace('budget_us=5000000', 'budget_us=650000'))
        start = time.monotonic()
        result = subprocess.run(self.observation_command(mode='--worker-probe'),
            env=self.observation_env(RUNNER_DIR='/opt/runner', RUNNER_UID='1001'),
            capture_output=True, timeout=3)
        elapsed = time.monotonic() - start
        self.assertEqual(result.returncode, 124)
        self.assertEqual(result.stdout, b'')
        self.assertLess(elapsed, 1.2)
        pid = (self.base / 'escaped-pid').read_text()
        self.assertFalse(Path('/proc', pid).exists(), 'escaped transport descendant survived')

    def test_busy_attempt_reaped_before_retry_and_stalled_retry_reaped_on_return(self):
        self.prepare_lingering_transport(busy=True)
        self.assert_lifecycle(self.measure_lifecycle(('earlier', 'retry')), 124, 2)
        self.assertTrue(read_fixture_value(self.base / 'earlier-at-retry', lambda value: value == 'False'),
                        'earlier transport was not reaped before retry')

    def test_post_validation_expiry_reaps_lingering_descendant(self):
        self.prepare_lingering_transport(busy=False)
        before = '        remaining = deadline - boottime()\n        if remaining <= 0:\n            return 124'
        self.assertTrue(rewrite_fixture(self.helper, (before, before.replace('boottime()', '(boottime() + budget)'))),
                        'post-validation deadline seam missing')
        self.assert_lifecycle(self.measure_lifecycle(('earlier',)), 124, 2)

    def test_supervisor_signals_stop_direct_transport_and_validator(self):
        python = self.base / 'python3'
        python.write_text(r'''#!/bin/bash
if [[ $# != 4 ]]; then
    printf '%s\n' "$$" > "$RUNNER_CASE/supervisor-pid"
else
    printf '%s\n' "$$" > "$RUNNER_CASE/validator-pid"
fi
exec /usr/bin/python3 "$@"
''')
        python.chmod(0o755)
        self.prepare_observation('''
import os, pathlib, time
base = pathlib.Path(os.environ['RUNNER_CASE'])
(base / 'transport-stdin').write_text(os.readlink('/proc/self/fd/0'))
(base / 'transport-pid').write_text(str(os.getpid()))
time.sleep(4)
''', 3)
        for sig in (signal.SIGTERM, signal.SIGKILL):
            with self.subTest(signal=sig):
                measured = self.measure_lifecycle(('supervisor', 'transport', 'validator'), sig=sig)
                self.assert_lifecycle(measured, 128 + sig, 0.50)
                self.assertTrue(read_fixture_value(self.base / 'transport-stdin', lambda value: value == '/dev/null'),
                                'transport stdin did not point to the null device')

    def test_timeout_reaps_transport_and_validator_and_releases_lock(self):
        # Record the validator PID without replacing the validator or timeout.
        python = self.base / 'python3'
        python.write_text('''#!/bin/bash
if [[ $# == 4 && $4 == *sys.stdout.buffer.write* ]]; then
    printf '%s\n' "$$" > "$RUNNER_CASE/validator-pid"
fi
exec /usr/bin/python3 "$@"
''')
        python.chmod(0o755)
        status, _, size, elapsed = self.observe(TIMEOUT_TRANSPORT, 0.4)
        pids = [read_fixture_value(self.base / f'{name}-pid', int) for name in ('transport', 'validator')]
        surviving = [pid for pid in pids if Path(f'/proc/{pid}').exists()]

        reacquire = self.independent_lock_status()
        closed = read_fixture_value(self.base / 'transport-has-lock', lambda value: value == 'False')
        print(f'timeout elapsed={elapsed:.3f}s reacquire={reacquire} surviving={surviving} lock closed={closed}',
              flush=True)
        self.assertEqual((status, size), (124, 0))
        self.assertEqual((reacquire, surviving, closed), (0, [], True))
        self.assertLess(elapsed, 0.65)

    def independent_lock_status(self):
        # Duplicating an independently opened file description is sufficient.
        with (self.base / 'lock').open() as lock:
            return measure_command(['flock', '-n', str(lock.fileno())], pass_fds=(lock.fileno(),))[0]

    def test_validator_reads_at_most_cap_plus_one_and_handles_short_reads(self):
        # The wrapper gives the real validator a preloaded pipe and reports
        # how much is left. A second run feeds small writes with gaps.
        python = self.base / 'python3'
        python.write_text('''#!/usr/bin/python3
import array, fcntl, os, pathlib, subprocess, sys, termios, time
args = sys.argv[1:]
if len(args) != 4 or 'sys.stdout.buffer.write' not in args[3]:
    os.execv('/usr/bin/python3', ['python3', *args])
remaining = array.array('i', [0])
while remaining[0] < 8192:
    time.sleep(0.005)
    fcntl.ioctl(0, termios.FIONREAD, remaining, True)
process = subprocess.run(['/usr/bin/python3', *args], check=False)
fcntl.ioctl(0, termios.FIONREAD, remaining, True)
(pathlib.Path(os.environ['RUNNER_CASE']) / 'bytes-left').write_text(str(remaining[0]))
sys.exit(process.returncode)
''')
        python.chmod(0o755)
        transport = 'import os\nos.write(1, b"x" * 8192)\n'
        status, _, size, _ = self.observe(transport, 0.8)
        remaining = read_fixture_value(self.base / 'bytes-left', int)
        print(f'validator queued=8192 left={remaining}', flush=True)
        self.assertEqual((status, size), (1, 0))
        python.unlink()
        transport = '''
import os, time
for part in (b'held:', b'a' * 32, b'a' * 32, b'\\n'):
    os.write(1, part)
    time.sleep(0.025)
'''
        status, matched, _, _ = self.observe(transport, 0.8, b'held:' + b'a' * 64 + b'\n')
        self.assertEqual((status, matched), (0, True))
        self.assertGreaterEqual(remaining, 8192 - 4097)

    def test_fractional_deadline_bounds_retries_and_accepts_timely_reply(self):
        with self.subTest('busy_then_stalled'):
            transport = '''
import os, pathlib, time
attempt = pathlib.Path(os.environ['RUNNER_CASE']) / 'attempt'
if not attempt.exists():
    attempt.touch()
    time.sleep(0.19)
    print('lock-busy:no-submission')
    raise SystemExit(75)
attempt.write_text('second')
time.sleep(4)
'''
            status, _, size, elapsed = self.observe(transport, 1, legacy_offset=0)
            print(f'busy then stalled elapsed={elapsed:.3f}s', flush=True)
            self.assertTrue(read_fixture_value(self.base / 'attempt', lambda value: value == 'second'),
                            'transport retry was not recorded')
            self.assertEqual((status, size), (124, 0))
            self.assertLess(elapsed, 1.20)
        with self.subTest('timely_reply'):
            transport = "import time; time.sleep(0.70); print('held:synthetic')"
            status, matched, _, elapsed = self.observe(transport, 1, b'held:synthetic\n', legacy_offset=600_000)
            print(f'timely reply elapsed={elapsed:.3f}s status={status}', flush=True)
            self.assertEqual((status, matched), (0, True))


class HostReadbackContention(AdmissionTestCase):
    def setUp(self):
        self.new_case()

    def new_case(self, responses=None):
        self.case = new_reset_fixture(self.addCleanup)
        self.base, self.state = self.case.base, self.case.state
        pct = self.case.bin / 'pct'
        body = pct.read_text()
        body = body.replace("command = args[0]", HOSTLOCK_RESPONSES + "\ncommand = args[0]")
        body = body.replace('        action = sub[4]', '        action = sub[4]' + HOSTLOCK_FAULTS)
        body = body.replace("    elif sub[1] == 'start': pass",
                            "    elif sub[1] == 'start': scripted_response('runner-start')")
        pct.write_text(body)
        helper = self.base / 'host-admission.sh'
        helper.write_text(helper.read_text().replace(
            '            time.sleep(min(0.1, remaining))', '''\
            case = os.environ["RUNNER_CASE"]
            with open(os.path.join(case, "events"), "a") as events:
                events.write(f"sleep {min(0.1, remaining)}\\n")
                if os.path.exists(os.path.join(case, "expire-during-backoff")):
                    events.write("retry-budget-expired\\n")'''))
        self.responses(responses or {})

    def responses(self, values):
        (self.base / 'hostlock-responses').write_text(json.dumps(values))

    @fixture_measurement
    def run_host(self, mode='--live', scenario='dirty-error'):
        arguments = [mode]
        if mode in ('--record-baseline', '--bootstrap-release'):
            arguments += ['--confirm-baseline', 'clean-synthetic']
        return collect_reset_run(self.base, arguments, scenario, hardening.COMMAND_TIMEOUT)

    def trace(self):
        path = self.base / 'hostlock-trace'
        return path.read_text().splitlines() if path.exists() else []

    def count_backoffs(self):
        return (self.base / 'events').read_text().splitlines().count('sleep 0.1')

    def count_intents(self, action):
        return sum(f'intent={action}' in event and event.startswith('journal ')
                   for event in (self.base / 'events').read_text().splitlines())

    def event_reported(self, message):
        return message in (self.base / 'events').read_text()

    def assert_reported(self, result, diagnostic):
        self.assertTrue(result.reported(diagnostic), diagnostic.value)

    def assert_mutations(self, result, hold=1, release=1, start=1):
        self.assertEqual((result.holds, result.releases, result.starts), (hold, release, start))

    def assert_success(self, result, hold=1):
        self.assertEqual(result.status, 0, ', '.join(sorted(label.value for label in result.diagnostics)))
        self.assert_mutations(result, hold=hold)
        completed, = self.state.glob('completed-*')
        released, = self.state.glob('release-*')
        self.assertEqual(completed.read_bytes(), released.read_bytes())
        self.assertFalse((self.state / 'pending').exists())
        self.assertFalse((self.state / 'admission-veto').exists())
        self.assertTrue(result.release_before_start, 'release did not precede start')
        self.assertTrue(result.status_between_release_and_start, 'missing read-back before start')

    def assert_latched(self, result, message, step, hold=1, release=0):
        self.assertEqual(result.status, 1)
        self.assert_reported(result, message)
        self.assertIn('step=' + step + '\n', (self.state / 'pending').read_text())
        self.assert_mutations(result, hold=hold, release=release, start=0)
        veto = (self.state / 'admission-veto').read_bytes()
        for mode in ('--live', '--status', '--dry-run'):
            again = self.run_host(mode)
            self.assertEqual(again.status, 1)
            self.assertEqual(again.calls, result.calls, 'automatic invocation passed the pending fence')
            self.assertEqual((self.state / 'admission-veto').read_bytes(), veto)

    def test_release_readback_retries_then_verifies_binding_before_start(self):
        self.responses({'release-status': [(75, HOSTLOCK_BUSY)] * 3})
        result = self.run_host()
        self.assert_success(result)
        self.assertEqual(self.trace().count('release-status'), 4)
        self.assertEqual(self.count_backoffs(), 3)
        self.assertEqual(self.count_intents('release'), 1)
        self.assertEqual(self.count_intents('start-runner'), 1)

    def test_release_readback_reaps_descendants_in_another_session(self):
        self.check_release_descendants(('busy', 'success', 'timeout'))

    def test_release_readback_drains_children_after_failed_scan(self):
        self.check_release_descendants(('list-error', 'read-error'))

    def check_release_descendants(self, outcomes):
        libc = ctypes.CDLL(None)
        previous = ctypes.c_int()
        self.assertEqual(libc.prctl(37, ctypes.byref(previous), 0, 0, 0), 0)
        self.assertEqual(libc.prctl(36, 1, 0, 0, 0), 0)
        try:
            for outcome in outcomes:
                with self.subTest(outcome=outcome):
                    self.check_release_descendant_cleanup(outcome)
        finally:
            self.assertEqual(libc.prctl(36, previous.value, 0, 0, 0), 0)

    def check_release_descendant_cleanup(self, outcome):
        self.new_case({'release-status': [(75, HOSTLOCK_BUSY)]} if outcome == 'busy' else {})
        self.record_observation_results()
        scan_error = outcome in ('list-error', 'read-error')
        if scan_error:
            self.assertTrue(self.instrument_scan_failure(outcome), 'child scan injection point missing')
        if outcome == 'timeout':
            helper = self.base / 'host-admission.sh'
            helper.write_text(with_observation_budget(helper.read_text(), 2))
        pct = self.case.bin / 'pct'
        pct.write_text(pct.read_text().replace('    index = previous.count(stage)', f'''\
    index = previous.count(stage)
    if stage == 'release-status':
        import time
        escaped = base / 'escaped-pids'
        if index == 0:
            if os.fork() == 0:
                os.setsid()
                with open(os.devnull, 'wb') as sink:
                    os.dup2(sink.fileno(), 1)
                parent = os.getpid()
                if os.fork() == 0:
                    escaped.write_text(f'{{parent}} {{os.getpid()}}\\n')
                time.sleep(30)
                os._exit(0)
            while not escaped.exists() or not escaped.stat().st_size:
                time.sleep(0.005)
            if {outcome!r} == 'timeout':
                time.sleep(30)
        else:
            (base / 'escaped-at-retry').write_text(str(
                any(pathlib.Path('/proc', pid).exists() for pid in escaped.read_text().split())))
'''))
        escaped = self.base / 'escaped-pids'
        try:
            result = self.run_host()
        finally:
            pids = read_pid_list(escaped) if escaped.exists() else []
            survivors = sum(Path('/proc', str(pid)).exists() for pid in pids)
            # The fixture adopts survivors on a regression. Check child
            # ownership before signalling, and wait in parent-first order.
            for pid in pids:
                with contextlib.suppress(ChildProcessError):
                    if os.waitid(os.P_PID, pid, os.WEXITED | os.WNOHANG | os.WNOWAIT) is None:
                        with contextlib.suppress(ProcessLookupError):
                            os.kill(pid, signal.SIGKILL)
                    os.waitpid(pid, 0)
        self.assertEqual(self.trace().count('release-status'), 2 if outcome == 'busy' else 1)
        if outcome == 'timeout' or scan_error:
            self.assertEqual(self.read_observation_result(), (1 if scan_error else 124, 0))
            self.assert_latched(result, HostDiagnostic.RELEASE_READBACK_UNKNOWN, 'release', release=1)
            if scan_error:
                self.assertTrue((self.base / 'scan-failed').exists())
        else:
            self.assert_success(result)
        if outcome == 'busy':
            self.assertTrue(read_fixture_value(self.base / 'escaped-at-retry', lambda value: value == 'False'),
                            'escaped transport was not reaped before retry')
        self.assertEqual((len(pids), survivors), (2, 0))

    def instrument_scan_failure(self, outcome):
        helper = self.base / 'host-admission.sh'
        target = ('os.listdir("/proc/self/task")' if outcome == 'list-error' else
                  'open(f"/proc/self/task/{tid}/children", "rb")')
        return rewrite_fixture(helper, (target, f'fail_scan_once(lambda: {target})'),
                               ('def reap_children(wake_fd):', '''\
def fail_scan_once(scan):
    import errno
    from pathlib import Path

    case = Path(os.environ["RUNNER_CASE"])
    injected = case / "scan-failed"
    if (case / "escaped-pids").exists() and not injected.exists():
        injected.touch()
        raise OSError(errno.ENOMEM, "synthetic child scan failure")
    return scan()


def reap_children(wake_fd):'''))

    def test_confirm_restore_and_session_reads_survive_transient_contention(self):
        stages = ('session', 'confirm-status', 'restore-session', 'restore-status')
        self.responses({stage: [(75, HOSTLOCK_BUSY)] for stage in stages})
        result = self.run_host()
        self.assert_success(result)
        for stage in stages:
            self.assertEqual(self.trace().count(stage), 2, stage)

    def test_readback_after_contention_still_checks_every_release_field(self):
        for field, value in (('session', 'c' * 64), ('token', 'd' * 64), ('generation', '2')):
            with self.subTest(field=field):
                self.new_case({'release-status': [(75, HOSTLOCK_BUSY)]})
                pct = self.case.bin / 'pct'
                # Alter only the returned binding, leaving the host receipts intact.
                index = ('session', 'token', 'generation').index(field)
                pct.write_text(pct.read_text().replace(
                    "'released:' + release.read_text()",
                    f"'released:' + ':'.join({value!r} if i == {index} else part "
                    "for i, part in enumerate(release.read_text().split(':')))"))
                result = self.run_host()
                self.assert_latched(result, HostDiagnostic.RELEASE_BINDING_MISMATCH, 'release', release=1)
                self.assertEqual(self.trace().count('release-status'), 2)

    def test_confirm_and_restore_binding_mismatch_after_contention_refuses(self):
        for stage, message, step in (
                ('confirm-status', HostDiagnostic.ADMISSION_NOT_HELD, 'stop-runner'),
                ('restore-status', HostDiagnostic.RESTORED_NOT_HELD, 'start')):
            with self.subTest(stage=stage):
                self.new_case({stage: [(75, HOSTLOCK_BUSY), (0, 'held:' + 'c' * 64 + '\n')]})
                result = self.run_host()
                self.assert_latched(result, message, step)
                self.assertEqual(self.trace().count(stage), 2)

    def test_persistent_contention_keeps_existing_unknown_latches(self):
        for stage, message, step, release in (
                ('confirm-status', HostDiagnostic.ADMISSION_READBACK_UNKNOWN, 'stop-runner', 0),
                ('restore-status', HostDiagnostic.RESTORED_STATE_UNKNOWN, 'start', 0),
                ('restore-session', HostDiagnostic.SESSION_UNAVAILABLE, 'start', 0),
                ('release-status', HostDiagnostic.RELEASE_READBACK_UNKNOWN, 'release', 1)):
            with self.subTest(stage=stage):
                self.new_case({stage: [(75, HOSTLOCK_BUSY)] * 4})
                result = self.run_host()
                self.assert_latched(result, message, step, release=release)
                self.assertEqual(self.trace().count(stage), 4)
                self.assertEqual(self.count_backoffs(), 3)

    def test_session_exhaustion_refuses_before_any_mutation(self):
        self.responses({'session': [(75, HOSTLOCK_BUSY)] * 4})
        result = self.run_host()
        self.assertEqual(result.status, 1)
        self.assert_reported(result, HostDiagnostic.SESSION_UNAVAILABLE)
        self.assertEqual(self.trace().count('session'), 4)
        self.assertEqual(result.mutations, ())
        self.assertFalse((self.state / 'pending').exists())
        self.assertFalse((self.state / 'admission-veto').exists())

    def test_other_failures_are_not_retried_even_after_proven_contention(self):
        for response in ((1, HOSTLOCK_BUSY), (124, HOSTLOCK_BUSY), (255, ''), (75, ''),
                         (75, HOSTLOCK_BUSY + 'extra\n'), (75, ' ' + HOSTLOCK_BUSY), (75, HOSTLOCK_BUSY + '\n')):
            for first_busy in (False, True):
                with self.subTest(response=response, first_busy=first_busy):
                    replies = ([(75, HOSTLOCK_BUSY)] if first_busy else []) + [response]
                    self.new_case({'release-status': replies})
                    result = self.run_host()
                    self.assert_latched(result, HostDiagnostic.RELEASE_READBACK_UNKNOWN, 'release', release=1)
                    self.assertEqual(self.trace().count('release-status'), len(replies))

    def test_nul_receipts_are_not_retried_or_allowed_to_clear_pending(self):
        for stage, message, step, release in (
                ('release-status', HostDiagnostic.RELEASE_READBACK_UNKNOWN, 'release', 1),
                ('confirm-status', HostDiagnostic.ADMISSION_READBACK_UNKNOWN, 'stop-runner', 0),
                ('restore-status', HostDiagnostic.RESTORED_STATE_UNKNOWN, 'start', 0)):
            for position, reply in HOSTLOCK_NUL_RECEIPTS:
                for first_busy in (False, True):
                    with self.subTest(stage=stage, position=position, first_busy=first_busy):
                        replies = ([(75, HOSTLOCK_BUSY)] if first_busy else []) + [(75, reply)]
                        self.new_case({stage: replies})
                        result = self.run_host()
                        self.assert_latched(result, message, step, release=release)
                        self.assertEqual(self.trace().count(stage), len(replies))
                        self.assertEqual(self.count_backoffs(), int(first_busy))

    def record_observation_results(self):
        # Observe the helper's raw return, before its caller trims newlines or
        # maps errors to a refusal. Keep the production control flow intact.
        helper = self.base / 'host-admission.sh'
        helper.write_text(helper.read_text().replace('admission_guest() {', 'bytecap_guest() {') + '''
admission_guest() {
    local output status=0 bytes
    output=$(mktemp "$RUNNER_CASE/observation.XXXXXX") || return 1
    (bytecap_guest "$@") > "$output" || status=$?
    bytes=$(wc -c < "$output")
    printf '%s:%s:%s\\n' "$1" "$status" "$bytes" >> "$RUNNER_CASE/observation-results"
    cat -- "$output"
    rm -- "$output"
    return "$status"
}
''')

    @fixture_measurement
    def read_observation_result(self, index=-1, *, status_only=False, single=False):
        """Read the indexed record, optionally filtering for status before selection."""
        data = (self.base / 'observation-results').read_bytes()
        records = data.splitlines()
        if status_only:
            records = [record for record in records if record.startswith(b'--status:')]
        record = records[index]
        mode, status_field, size_field = record.split(b':')
        status, size = int(status_field), int(size_field)
        if (mode != b'--status' or min(status, size) < 0 or record != b'--status:%d:%d' % (status, size)
                or (single and data != record + b'\n')):
            raise ValueError('invalid observation record')
        return status, size

    def assert_failed_observation(self, index=-1):
        status, size = self.read_observation_result(index, status_only=True)
        self.assertNotIn(status, (0, 75))
        self.assertEqual(size, 0, 'failed observation forwarded untrusted output')

    def test_observation_oracle_counts_and_replays_raw_bytes(self):
        self.record_observation_results()
        self.assertEqual(self.measure_observation_oracle(), (1, True, 4),
                         'observation oracle changed the raw reply')
        self.assertEqual(self.read_observation_result(single=True), (1, 4))

    @fixture_measurement
    def measure_observation_oracle(self):
        command = '''
source "$RUNNER_CASE/host-admission.sh"
bytecap_guest() { printf '\\0\\303\\251\\n'; return 1; }
admission_guest --status
'''
        return measure_command(['bash', '-c', command], expected=b'\x00\xc3\xa9\n',
                               env=dict(os.environ, RUNNER_CASE=str(self.base)), timeout=5)

    def test_late_supervisor_cannot_authorize_start_or_timer_deferral(self):
        self.check_delayed_supervisor(stalled=False)

    def test_killed_supervisor_cannot_authorize_start_or_timer_deferral(self):
        self.check_delayed_supervisor(stalled=True)

    def test_watchdog_kill_during_finalization_discards_validated_reply(self):
        for stage in ('release-status', 'drain-status'):
            with self.subTest(stage=stage):
                timer = stage == 'drain-status'
                self.new_case({'drain-status': [(75, HOSTLOCK_BUSY)] * 4,
                               'hold': [(124, '')]} if timer else {})
                self.record_observation_results()
                self.assertTrue(self.pause_supervisor_finalization(stage), 'supervisor finalization seam missing')
                result = self.run_host(scenario='' if timer else 'dirty-error')
                self.assertTrue((self.base / 'paused-finalization').exists())
                self.assertEqual(self.trace().count(stage), 4 if timer else 1)
                self.assertFalse(result.reported(HostDiagnostic.OBSERVATION_DEFERRED), 'unexpected observation deferral')
                if timer:
                    self.assert_latched(result, HostDiagnostic.RUNNER_STOP_UNKNOWN, 'stop-runner')
                else:
                    self.assert_latched(result, HostDiagnostic.RELEASE_READBACK_UNKNOWN, 'release', release=1)
                self.assertEqual(self.read_observation_result(0 if timer else -1, status_only=True), (137, 0))

    def pause_supervisor_finalization(self, stage):
        helper = self.base / 'host-admission.sh'
        return rewrite_fixture(helper, ('\nsys.exit(status)', '''\

if reply and sys.argv[-1] == "--status":
    from pathlib import Path

    case = Path(os.environ["RUNNER_CASE"])
    if (case / "hostlock-trace").read_text().splitlines()[-1] == ''' + json.dumps(stage) + ''':
        (case / "paused-finalization").touch()
        time.sleep(10)
sys.exit(status)'''), source=with_observation_budget(helper.read_text(), 2))

    def check_delayed_supervisor(self, *, stalled):
        for stage in ('release-status', 'drain-status'):
            with self.subTest(stage=stage):
                timer = stage == 'drain-status'
                self.new_case({'drain-status': [(75, HOSTLOCK_BUSY)] * 4,
                               'hold': [(124, '')]} if timer else {})
                self.record_observation_results()
                helper = self.base / 'host-admission.sh'
                helper.write_text(with_observation_budget(helper.read_text(), 0.8))
                condition = '! -e "$RUNNER_CASE/hostlock-trace"' if timer else '-e "$RUNNER_CASE/release-binding"'
                delay = ('exec /usr/bin/sleep 5' if stalled else '/usr/bin/sleep 1.05')
                python = self.case.bin / 'python3'
                python.write_text(f'''#!/bin/bash
if (( $# > 4 )) && [[ ${{!#}} == --status && {condition} ]]; then
    : > "$RUNNER_CASE/delayed-supervisor"
    {delay}
fi
exec /usr/bin/python3 "$@"
''')
                python.chmod(0o755)
                result = self.run_host(scenario='' if timer else 'dirty-error')
                status, size = self.read_observation_result(0 if timer else -1, status_only=True)
                self.assertEqual((status, size), (137 if stalled else 124, 0))
                self.assertTrue((self.base / 'delayed-supervisor').exists())
                self.assertEqual(self.trace().count(stage), 0, 'unexpected query')
                self.assertFalse(result.reported(HostDiagnostic.OBSERVATION_DEFERRED), 'unexpected observation deferral')
                if timer:
                    self.assert_latched(result, HostDiagnostic.RUNNER_STOP_UNKNOWN, 'stop-runner')
                else:
                    self.assert_latched(result, HostDiagnostic.RELEASE_READBACK_UNKNOWN, 'release', release=1)

    def test_backward_wall_step_cannot_authorize_late_release(self):
        self.record_observation_results()
        helper = self.base / 'host-admission.sh'
        helper.write_text(with_backward_wall_step(
            with_observation_budget(helper.read_text(), 0.9),
            'sys.argv[-1] == "--status" and '
            'os.path.exists(os.path.join(os.environ["RUNNER_CASE"], "release-binding"))'))
        result = self.run_host()
        status, size = self.read_observation_result(status_only=True)
        queries = self.trace().count('release-status')
        starts = self.trace().count('runner-start')
        pending = self.state / 'pending'
        release_pending = pending.exists() and read_fixture_value(
            pending, lambda value: next((line for line in value.splitlines() if line.startswith('step=')),
                                        '') == 'step=release')
        print(f'backward wall step release status={status} bytes={size} queries={queries} '
              f'starts={starts} release pending={release_pending}', flush=True)
        self.assertTrue((self.base / 'wall-step').exists())
        self.assertEqual((status, size, queries, starts, release_pending), (124, 0, 0, 0, True))
        self.assert_latched(result, HostDiagnostic.RELEASE_READBACK_UNKNOWN, 'release', release=1)

    def test_uptime_rounding_cannot_authorize_late_release(self):
        self.record_observation_results()
        helper = self.base / 'host-admission.sh'
        self.assertTrue(install_uptime_rounding_clock(
            helper, 100.004, '[[ $1 == --status && -e "$RUNNER_CASE/release-binding" ]]'),
            'uptime rounding seam missing')
        result = self.run_host()
        self.assertEqual(self.read_observation_result(), (124, 0))
        self.assertEqual(self.trace().count('release-status'), 1)
        self.assert_latched(result, HostDiagnostic.RELEASE_READBACK_UNKNOWN, 'release', release=1)

    def stall_validator(self, stage):
        # Use the real production deadline and stall only the selected validator
        # after its transport replies. Record that the intended stage was reached.
        helper = self.base / 'host-admission.sh'
        helper.write_text(with_observation_budget(helper.read_text(), 2))
        python = self.case.bin / 'python3'
        python.write_text('''#!/usr/bin/python3
import os, sys
args = sys.argv[1:]
if len(args) == 4 and 'sys.stdout.buffer.write' in args[3]:
    args[3] = args[3].replace('sys.stdout.buffer.write(reply)', ''' + repr(f'''
import os, pathlib, time
base = pathlib.Path(os.environ['RUNNER_CASE'])
if (base / 'hostlock-trace').read_text().splitlines()[-1] == {stage!r}:
    (base / 'validator-ready').touch()
    time.sleep(5)
sys.stdout.buffer.write(reply)
''') + ''')
os.execv('/usr/bin/python3', ['python3', *args])
''')
        python.chmod(0o755)

    def advance_clock_on(self, condition):
        # Advance only the status deadline checks. Later session read-backs
        # must not inherit the clock advance from a recorded status query.
        helper = self.base / 'host-admission.sh'
        source = helper.read_text().replace(' - boottime()', ' - fixture_now()')
        source = source.replace('if boottime() >= deadline:', 'if fixture_now() >= deadline:')
        helper.write_text(source.replace(
            'interrupted = 0', f'''interrupted = 0


def fixture_now():
    from pathlib import Path

    case = Path(os.environ["RUNNER_CASE"])
    advance = sys.argv[-1] == "--status" and ({condition})
    return boottime() + (budget if advance else 0)
'''))

    def expire_during_backoff(self):
        (self.base / 'expire-during-backoff').touch()
        self.advance_clock_on('(case / "events").exists() and '
                              '"retry-budget-expired" in (case / "events").read_text()')

    def test_stalled_validator_on_release_readback_retains_pending(self):
        self.record_observation_results()
        self.stall_validator('release-status')
        result = self.run_host()
        self.assert_latched(result, HostDiagnostic.RELEASE_READBACK_UNKNOWN, 'release', release=1)
        self.assertEqual(self.trace().count('release-status'), 1)
        self.assert_failed_observation()
        self.assertTrue((self.base / 'validator-ready').exists())

    def test_stalled_validator_on_timer_never_defers(self):
        self.responses({'drain-status': [(75, HOSTLOCK_BUSY)] * 4, 'hold': [(124, '')]})
        self.record_observation_results()
        self.stall_validator('drain-status')
        result = self.run_host(scenario='')
        self.assert_latched(result, HostDiagnostic.RUNNER_STOP_UNKNOWN, 'stop-runner')
        self.assertFalse(result.reported(HostDiagnostic.OBSERVATION_DEFERRED), 'unexpected observation deferral')
        self.assertEqual(self.trace().count('drain-status'), 1)
        self.assert_failed_observation(0)
        self.assertTrue((self.base / 'validator-ready').exists())
        self.assertEqual(self.count_backoffs(), 0)

    def pad_release_reply(self, size):
        pct = self.case.bin / 'pct'
        output = "'released:' + release.read_text() if release.exists() else 'held:' + session"
        pct.write_text(pct.read_text().replace(
            f'print({output})',
            f'reply = {output}\n'
            f'            if stage == "release-status": reply += "\\n" * ({size} - len(reply) - 1)\n'
            '            print(reply)'))

    def test_oversized_successful_reply_retains_pending(self):
        self.pad_release_reply(4097)
        self.record_observation_results()
        result = self.run_host()
        self.assert_latched(result, HostDiagnostic.RELEASE_READBACK_UNKNOWN, 'release', release=1)
        self.assertEqual(self.trace().count('release-status'), 1)
        self.assert_failed_observation()

    def test_oversized_exit75_reply_is_failed_observation(self):
        for stage in ('release-status', 'drain-status'):
            with self.subTest(stage=stage):
                reply = HOSTLOCK_BUSY + '\n' * (4097 - len(HOSTLOCK_BUSY))
                self.new_case({stage: [(75, reply)] * 4, **({'hold': [(124, '')]} if stage == 'drain-status' else {})})
                self.record_observation_results()
                result = self.run_host(scenario='' if stage == 'drain-status' else 'dirty-error')
                if stage == 'release-status':
                    self.assert_latched(result, HostDiagnostic.RELEASE_READBACK_UNKNOWN, 'release', release=1)
                else:
                    self.assert_latched(result, HostDiagnostic.RUNNER_STOP_UNKNOWN, 'stop-runner')
                self.assertEqual(self.trace().count(stage), 1)
                self.assert_failed_observation(0 if stage == 'drain-status' else -1)
                self.assertFalse(result.reported(HostDiagnostic.OBSERVATION_DEFERRED), 'unexpected observation deferral')
                self.assertEqual(self.count_backoffs(), 0)

    def test_reply_exactly_at_byte_cap_is_accepted(self):
        self.pad_release_reply(4096)
        self.record_observation_results()
        result = self.run_host()
        self.assert_success(result)
        self.assertEqual(self.trace().count('release-status'), 1)
        self.assertEqual(self.read_observation_result(), (0, 4096))

    def test_budget_expiring_before_acceptance_discards_reply(self):
        for stage, status in (('release-status', 0), ('drain-status', 75)):
            with self.subTest(stage=stage):
                self.new_case({stage: [(75, HOSTLOCK_BUSY)] * 4, 'hold': [(124, '')]} if status else {})
                # Advance the clock after the selected transport has replied,
                # even if the pipeline returned normally.
                self.advance_clock_on(
                    f'(case / "hostlock-trace").exists() and '
                    f'"{stage}" in (case / "hostlock-trace").read_text().splitlines()')
                self.record_observation_results()
                result = self.run_host(scenario='' if status else 'dirty-error')
                if status:
                    self.assert_latched(result, HostDiagnostic.RUNNER_STOP_UNKNOWN, 'stop-runner')
                else:
                    self.assert_latched(result, HostDiagnostic.RELEASE_READBACK_UNKNOWN, 'release', release=1)
                self.assertEqual(self.trace().count(stage), 1)
                self.assert_failed_observation(0 if status else -1)
                self.assertFalse(result.reported(HostDiagnostic.OBSERVATION_DEFERRED), 'unexpected observation deferral')

    def test_nul_successful_status_cannot_authorize_progress(self):
        for stage, message, step, release in (
                ('release-status', HostDiagnostic.RELEASE_READBACK_UNKNOWN, 'release', 1),
                ('confirm-status', HostDiagnostic.ADMISSION_READBACK_UNKNOWN, 'stop-runner', 0),
                ('restore-status', HostDiagnostic.RESTORED_STATE_UNKNOWN, 'start', 0)):
            for position, index in (('leading', '0'), ('embedded', '5'), ('trailing', 'len(reply)')):
                with self.subTest(stage=stage, position=position):
                    self.new_case()
                    pct = self.case.bin / 'pct'
                    self.inject_nul_status(pct, stage, index)
                    result = self.run_host()
                    self.assert_latched(result, message, step, release=release)
                    self.assertEqual(self.trace().count(stage), 1)

    @staticmethod
    def inject_nul_status(pct, stage, index):
        # Corrupt the real fake binding, including its generated
        # release token, without changing the host receipts.
        output = "'released:' + release.read_text() if release.exists() else 'held:' + session"
        pct.write_text(pct.read_text().replace(
            f'print({output})',
            f'reply = {output}\n'
            f'            if stage == {stage!r}: reply = reply[:{index}] + "\\x00" + reply[{index}:]\n'
            '            print(reply)'))

    def test_nul_successful_session_and_bootstrap_proofs_refuse(self):
        for stage, mode, reply, message in (
                ('session', '--live', 'a' * 64, HostDiagnostic.SESSION_UNAVAILABLE),
                ('bootstrap-status', '--record-baseline', 'held:' + 'a' * 64 + ':1',
                 HostDiagnostic.BOOTSTRAP_PROOF_UNAVAILABLE)):
            for position, index in (('leading', 0), ('embedded', 5), ('trailing', len(reply))):
                with self.subTest(stage=stage, position=position):
                    self.new_case({stage: [(0, reply[:index] + '\x00' + reply[index:] + '\n')]})
                    result = self.run_host(mode)
                    self.assertEqual(result.status, 1)
                    self.assert_reported(result, message)
                    self.assertEqual(self.trace().count(stage), 1)
                    self.assertEqual(result.mutations, ())
                    for name in ('pending', 'admission-veto', 'baseline', 'bootstrap-used'):
                        self.assertFalse((self.state / name).exists())

    def test_mutations_and_runner_start_are_never_retried(self):
        for stage, message, step, hold, release, start in (
                ('hold', HostDiagnostic.RUNNER_STOP_UNKNOWN, 'stop-runner', 1, 0, 0),
                ('runner-start', HostDiagnostic.RUNNER_START_UNKNOWN, 'start-runner', 1, 1, 1)):
            with self.subTest(stage=stage):
                self.new_case({stage: [(75, HOSTLOCK_BUSY)]})
                result = self.run_host()
                self.assertEqual(result.status, 1)
                self.assert_reported(result, message)
                self.assertIn('step=' + step + '\n', (self.state / 'pending').read_text())
                self.assert_mutations(result, hold=hold, release=release, start=start)
                self.assertEqual(self.trace().count(stage), 1)
                again = self.run_host()
                self.assertEqual(again.status, 1)
                self.assertEqual(again.calls, result.calls)

    def test_release_lock_busy_is_not_submitted_and_never_retried_in_tick(self):
        # Audit F2: exactly exit 75 with the typed reply proves non-submission.
        # Anything else from --release stays UNKNOWN and latched.
        for label, reply, typed in (('typed', HOSTLOCK_BUSY, True),
                                    ('typed-no-newline', HOSTLOCK_BUSY.rstrip('\n'), True),
                                    ('extra-line', HOSTLOCK_BUSY + '\n', False),
                                    ('other', 'lock-busy\n', False), ('empty', '', False)):
            with self.subTest(case=label):
                self.new_case({'release': [(75, reply)]})
                result = self.run_host()
                self.assertEqual(result.status, 1)
                self.assert_mutations(result, hold=1, release=1, start=0)
                self.assertEqual(self.trace().count('release'), 1)
                if typed:
                    self.assert_reported(result, HostDiagnostic.RELEASE_NOT_SUBMITTED)
                    self.assertFalse((self.state / 'pending').exists())
                    self.assertFalse(list(self.state.glob('release-*')))
                    self.assertTrue((self.state / 'admission-veto').read_text().endswith('stop=CLOSED\n'))
                else:
                    self.assert_reported(result, HostDiagnostic.RELEASE_DELIVERY_UNKNOWN)
                    self.assertIn('step=release\n', (self.state / 'pending').read_text())
                    again = self.run_host()
                    self.assertEqual(again.status, 1)
                    self.assertEqual(again.calls, result.calls)

    def test_timer_still_defers_on_exhaustion_without_closure(self):
        for reply in (HOSTLOCK_BUSY, HOSTLOCK_BUSY.rstrip('\n')):
            with self.subTest(reply=reply):
                self.new_case({'drain-status': [(75, reply)] * 4})
                result = self.run_host(scenario='')
                self.assertEqual(result.status, 75)
                self.assert_reported(result, HostDiagnostic.OBSERVATION_DEFERRED)
                self.assertEqual(self.trace().count('drain-status'), 4)
                self.assertEqual(result.mutations, ())
                for name in ('pending', 'admission-veto', 'dirty-busy'):
                    self.assertFalse((self.state / name).exists())

    def test_timer_does_not_defer_on_an_extra_receipt_line(self):
        self.responses({'drain-status': [(75, HOSTLOCK_BUSY + '\n')]})
        result = self.run_host(scenario='')
        self.assert_success(result)
        self.assertFalse(result.reported(HostDiagnostic.OBSERVATION_DEFERRED), 'unexpected observation deferral')
        self.assertEqual(self.trace().count('drain-status'), 1)

    def test_timer_nul_receipts_close_instead_of_deferring(self):
        for position, reply in HOSTLOCK_NUL_RECEIPTS:
            with self.subTest(position=position):
                # If the close has an uncertain outcome, the timer must keep
                # its pending stop, never turn the malformed reply into 75.
                self.new_case({'drain-status': [(75, reply)] * 4, 'hold': [(124, '')]})
                result = self.run_host(scenario='')
                self.assert_latched(result, HostDiagnostic.RUNNER_STOP_UNKNOWN, 'stop-runner')
                self.assertFalse(result.reported(HostDiagnostic.OBSERVATION_DEFERRED), 'unexpected observation deferral')
                self.assertEqual(self.trace().count('drain-status'), 1)
                self.assertEqual(self.count_backoffs(), 0)

    def test_transport_budget_is_shared_across_observation_attempts(self):
        self.responses({'release-status': [(75, HOSTLOCK_BUSY)]})
        self.expire_during_backoff()
        result = self.run_host()
        self.assert_latched(result, HostDiagnostic.RELEASE_READBACK_UNKNOWN, 'release', release=1)
        self.assertEqual(self.trace().count('release-status'), 1)
        self.assertTrue(self.event_reported('retry-budget-expired'), 'retry budget expiry was not recorded')

    def test_timer_budget_exhaustion_preserves_proven_non_submission(self):
        self.responses({'drain-status': [(75, HOSTLOCK_BUSY)]})
        self.expire_during_backoff()
        result = self.run_host(scenario='')
        self.assertEqual(result.status, 75)
        self.assert_reported(result, HostDiagnostic.OBSERVATION_DEFERRED)
        self.assertEqual(self.trace().count('drain-status'), 1)
        self.assertEqual(result.mutations, ())
        self.assertFalse((self.state / 'pending').exists())
        self.assertFalse((self.state / 'admission-veto').exists())

    def test_explicit_stop_reconciliation_retries_only_the_observation(self):
        self.responses({'confirm-status': [(75, HOSTLOCK_BUSY)] * 4})
        result = self.run_host()
        self.assert_latched(result, HostDiagnostic.ADMISSION_READBACK_UNKNOWN, 'stop-runner')
        self.responses({'confirm-status': [None] * 4 + [(75, HOSTLOCK_BUSY)]})
        settled = self.run_host('--reconcile-admission')
        self.assertEqual(settled.status, 0)
        self.assertEqual(settled.mutations, result.mutations)
        self.assertEqual(self.trace().count('confirm-status'), 6)
        self.assertFalse((self.state / 'pending').exists())
        self.assertIn('stop=CLOSED', (self.state / 'admission-veto').read_text())

    def test_bootstrap_retries_both_proofs_and_release_readback(self):
        self.responses({'bootstrap-status': [(75, HOSTLOCK_BUSY), None, (75, HOSTLOCK_BUSY), None, (75, HOSTLOCK_BUSY)],
                        'release-status': [(75, HOSTLOCK_BUSY)]})
        recorded = self.run_host('--record-baseline')
        self.assertEqual(recorded.status, 0)
        self.assertEqual(recorded.mutations, ())
        receipt = (self.state / 'baseline').read_bytes()
        result = self.run_host('--bootstrap-release')
        self.assert_success(result, hold=0)
        self.assertEqual(self.trace().count('bootstrap-status'), 6)
        self.assertEqual((self.state / 'bootstrap-used').read_bytes(), receipt)
        self.assertEqual((self.state / 'baseline').read_bytes(), receipt)
        again = self.run_host('--bootstrap-release')
        self.assertEqual(again.status, 1)
        self.assertEqual(again.calls, result.calls)

    def test_bootstrap_exhaustion_never_consumes_authority(self):
        for phase in ('record', 'proof', 'revalidation'):
            with self.subTest(phase=phase):
                self.new_case()
                if phase != 'record':
                    recorded = self.run_host('--record-baseline')
                    self.assertEqual(recorded.status, 0)
                before = self.trace().count('bootstrap-status')
                prefix = [] if phase == 'record' else [None] * (1 if phase == 'proof' else 2)
                self.responses({'bootstrap-status': prefix + [(75, HOSTLOCK_BUSY)] * 4})
                mode = '--record-baseline' if phase == 'record' else '--bootstrap-release'
                result = self.run_host(mode)
                self.assertEqual(result.status, 1)
                message = (HostDiagnostic.BOOTSTRAP_REVALIDATION_UNAVAILABLE if phase == 'revalidation'
                           else HostDiagnostic.BOOTSTRAP_PROOF_UNAVAILABLE)
                self.assert_reported(result, message)
                self.assertEqual(self.trace().count('bootstrap-status') - before,
                                 5 if phase == 'revalidation' else 4)
                self.assertEqual(result.mutations, ())
                for name in ('bootstrap-used', 'pending', 'admission-veto'):
                    self.assertFalse((self.state / name).exists())


DIAGNOSTIC_SENTINEL = 'synthetic-admission-diagnostic-value'
DIAGNOSTIC_MARKERS = (
    ('environment', DIAGNOSTIC_SENTINEL),
    ('child environment', 'synthetic-unrelated-value'),
    ('Bash program', 'exec 9>>'),
    ('missing uptime redirection', '$RUNNER_CASE/missing-uptime'),
    ('helper source prefix', '# Sourced only by runner-reset.sh'),
    ('supervisor program', 'PR_SET_CHILD_SUBREAPER'),
    ('child program prefix', '# synth'),
    ('Bash argv', "['bash', '-o', 'pipefail', '-c'"),
    ('Python argv', "['/usr/bin/python3', '-"),
    ('process representation', '<Popen:'),
)


def diagnostic_leaks(rendered):
    return tuple(label for label, marker in DIAGNOSTIC_MARKERS if marker in rendered)


def admission_mutant_with_failure_unit_read_error(target):
    """Inject the synthetic read error inside the spawned mutation worker."""
    source_text = hardening.source_text

    def read_unit(name):
        if name == 'homelab-runner-admission-failure.service':
            raise OSError(DIAGNOSTIC_SENTINEL)
        return source_text(name)

    with mock.patch.object(hardening, 'source_text', read_unit):
        return admission_mutant(target)


def run_diagnostic_control(suite, method, tb_locals, seam):
    runner = unittest.TextTestRunner
    nested = []

    class CaptureNestedRunner(runner):
        def run(self, test):
            result = super().run(test)
            nested.append((len(result.failures), len(result.errors),
                           diagnostic_leaks(self.stream.getvalue())))
            return result

    def break_setup(case, **options):
        prepared = prepare_setup(case, **options)
        (case.base / 'python3').write_text('#!/bin/bash\nexit 42\n')
        (case.base / 'python3').chmod(0o755)
        return prepared

    def remove_uptime_marker(case, *args, **kwargs):
        prepare_observation(case, *args, **kwargs)
        case.helper.write_text(case.helper.read_text().replace('</proc/uptime', '</dev/null'))

    def remove_finalization_marker(case):
        record_results(case)
        path = case.base / 'host-admission.sh'
        path.write_text(path.read_text().replace('\nsys.exit(status)', '\nraise SystemExit(status)'))

    prepare_setup = HostObservationLimits.prepare_setup_probe
    prepare_observation = HostObservationLimits.prepare_observation
    record_results = HostReadbackContention.record_observation_results
    patches = {
        'setup': mock.patch.object(HostObservationLimits, 'prepare_setup_probe', break_setup),
        'uptime': mock.patch.object(HostObservationLimits, 'prepare_observation', remove_uptime_marker),
        'finalization': mock.patch.object(HostReadbackContention, 'record_observation_results',
                                          remove_finalization_marker),
        'identity': mock.patch.object(unittest, 'TextTestRunner', CaptureNestedRunner),
    }
    output = io.StringIO()
    with (mock.patch.dict(os.environ, PATH='/usr/bin:/bin', LC_ALL='C',
                          TMPDIR=tempfile.gettempdir(), SYNTHETIC_SENTINEL=DIAGNOSTIC_SENTINEL,
                          clear=True),
          patches[seam], contextlib.redirect_stdout(output), contextlib.redirect_stderr(output)):
        options = {'tb_locals': True} if tb_locals else {}
        result = runner(stream=output, **options).run(suite(method))
    return len(result.failures), len(result.errors), diagnostic_leaks(output.getvalue()), tuple(nested)


class AdmissionExceptionDiagnostics(AdmissionTestCase):
    def test_thread_errors_use_fixed_default_diagnostics(self):
        class SyntheticCase(AdmissionTestCase):
            def test_body(case):
                def fail():
                    raise OSError(DIAGNOSTIC_SENTINEL)  # synthetic thread source marker

                worker = FixtureThread(target=fail)
                worker.start()
                worker.join_or_fixture_error(case, timeout=5)
                case.fail('thread error was lost')

        case = SyntheticCase('test_body')
        output = io.StringIO()
        stderr = io.StringIO()
        with contextlib.redirect_stderr(stderr):
            result = unittest.TextTestRunner(stream=output).run(case)
        rendered = output.getvalue() + stderr.getvalue()
        self.assertEqual(
            (len(result.failures), len(result.errors),
             f'FixtureError: fixture error: OSError in {case.id()}' in rendered,
             DIAGNOSTIC_SENTINEL in rendered, 'synthetic thread source marker' in rendered),
            (0, 1, True, False, False), 'unexpected thread exception diagnostic or outcome')

    def test_monitor_thread_error_cannot_kill_admission_mutant(self):
        overlap = next(item for item in ADMISSION_MUTANTS if item[0] == 'failure-lock-overlap')
        _, source, anchor, _, suite, method = overlap
        target = ('comment-only', source, anchor, anchor + '  # diagnostic control', suite, method)
        with multiprocessing.get_context('spawn').Pool(hardening.contract_pool_size()) as pool:
            healthy = pool.apply_async(admission_mutant, (target,)).get(timeout=hardening.POOL_TIMEOUT)
            broken = pool.apply_async(admission_mutant_with_failure_unit_read_error, (target,)).get(
                timeout=hardening.POOL_TIMEOUT)
            pool.close()
            pool.join()

        for probe, worker_result, expected, diagnostic in (
                ('healthy', healthy, ('comment-only', '', 0, 0), 'surviving admission mutant'),
                ('read-error', broken, ('comment-only', '', 0, 1), 'harness error is not a mutation kill')):
            with self.subTest(probe=probe):
                pool = mock.MagicMock()
                pool.__enter__.return_value.map_async.return_value.get.return_value = [worker_result]
                output = io.StringIO()
                with (mock.patch.dict(globals(), ADMISSION_MUTANTS=[target]),
                      mock.patch.object(multiprocessing, 'get_context') as context,
                      contextlib.redirect_stdout(io.StringIO())):
                    context.return_value.Pool.return_value = pool
                    result = unittest.TextTestRunner(stream=output).run(
                        AdmissionMutations('test_admission_safety_mutants'))
                self.assertEqual(
                    (worker_result, len(result.failures), len(result.errors), diagnostic in output.getvalue()),
                    (expected, 1, 0, True), 'unexpected worker counts or enclosing mutation verdict')

    def test_fixture_exceptions_use_fixed_default_diagnostics(self):
        class SyntheticCase(AdmissionTestCase):
            def raise_fixture_error(self):
                raise self.error from RuntimeError(DIAGNOSTIC_SENTINEL)  # synthetic inline-program marker

            def test_body(self):
                self.raise_fixture_error()

            def test_subtest(self):
                with self.subTest('fixture'):
                    self.raise_fixture_error()
                self.resumed = True

        errors = (
            ValueError(DIAGNOSTIC_SENTINEL),
            OSError(DIAGNOSTIC_SENTINEL),
            json.JSONDecodeError(DIAGNOSTIC_SENTINEL, '', 0),
            UnicodeDecodeError('ascii', DIAGNOSTIC_SENTINEL.encode() + b'\xff', 0, 1,
                               DIAGNOSTIC_SENTINEL),
        )
        for error in errors:
            kind = type(error).__name__
            for method in ('test_body', 'test_subtest'):
                with self.subTest(kind=kind, method=method):
                    case = SyntheticCase(method)
                    case.error = error
                    output = io.StringIO()
                    result = unittest.TextTestRunner(stream=output).run(case)
                    rendered = output.getvalue()
                    forbidden = (DIAGNOSTIC_SENTINEL, 'synthetic inline-program marker',
                                 'raise self.error from RuntimeError(')
                    self.assertEqual(
                        (len(result.failures), len(result.errors),
                         f'fixture error: {kind} in {case.id()}' in rendered,
                         sum(marker in rendered for marker in forbidden),
                         getattr(case, 'resumed', False)),
                        (0, 1, True, 0, method == 'test_subtest'),
                        'unexpected fixture exception diagnostic or outcome')

    def test_fixture_error_cannot_kill_admission_mutant(self):
        anchor = "submit = data['stop'] == 'NONE'"
        target = ('comment-only', 'admission.py', anchor, anchor + '  # diagnostic control',
                  'AdmissionGuest', 'test_stop_timeout_is_durable_unknown_and_readback_only')
        self.assertEqual(admission_mutant(target), ('comment-only', '', 0, 0))

        worker_results = []

        def run_worker(worker, targets):
            worker_results.extend(worker(item) for item in targets)
            return mock.Mock(get=mock.Mock(return_value=worker_results))

        pool = mock.MagicMock()
        pool.__enter__.return_value.map_async.side_effect = run_worker
        output = io.StringIO()
        case = AdmissionMutations('test_admission_safety_mutants')
        with (mock.patch.object(AdmissionGuest, 'release', side_effect=OSError(DIAGNOSTIC_SENTINEL)),
              mock.patch.dict(globals(), ADMISSION_MUTANTS=[target]),
              mock.patch.object(multiprocessing, 'get_context') as context,
              contextlib.redirect_stdout(io.StringIO())):
            context.return_value.Pool.return_value = pool
            result = unittest.TextTestRunner(stream=output).run(case)
        self.assertEqual(worker_results, [('comment-only', '', 0, 1)])
        self.assertEqual((len(result.failures), len(result.errors)), (1, 0))
        self.assertTrue('harness error is not a mutation kill' in output.getvalue())

    def test_assertions_skips_and_interrupts_keep_unittest_behavior(self):
        class SyntheticCase(AdmissionTestCase):
            def test_body(self):
                raise self.error

            def test_subtest(self):
                with self.subTest('fixture'):
                    raise self.error

        for method in ('test_body', 'test_subtest'):
            with self.subTest(method=method):
                for error, counts in ((AssertionError('fixed assertion message'), (1, 0, 0)),
                                      (unittest.SkipTest('fixed skip reason'), (0, 0, 1))):
                    case = SyntheticCase(method)
                    case.error = error
                    output = io.StringIO()
                    result = unittest.TextTestRunner(stream=output).run(case)
                    self.assertEqual((len(result.failures), len(result.errors), len(result.skipped)), counts)
                    if isinstance(error, unittest.SkipTest):
                        self.assertEqual([reason for _, reason in result.skipped], [str(error)])
                    else:
                        self.assertTrue(str(error) in output.getvalue(), 'missing original assertion message')

                case = SyntheticCase(method)
                case.error = KeyboardInterrupt()
                with self.assertRaises(KeyboardInterrupt):
                    unittest.TextTestRunner(stream=io.StringIO()).run(case)

        case = SyntheticCase('test_subtest')
        case.error = AssertionError('fixed assertion message')
        result = unittest.TextTestRunner(stream=io.StringIO(), failfast=True).run(case)
        self.assertEqual((len(result.failures), len(result.errors)), (1, 0))

    def test_launch_failures_omit_transport_programs(self):
        for method, marker, errors in (
                ('test_supervisor_start_after_deadline_discards_success', 'open({str(queries)!r}', 1),
                ('test_validator_reads_at_most_cap_plus_one_and_handles_short_reads', 'os.write(1, b"x" * 8192)', 1),
                ('test_fractional_deadline_bounds_retries_and_accepts_timely_reply', 'time.sleep(0.70)', 2)):
            with self.subTest(method=method):
                case = HostObservationLimits(method)
                output = io.StringIO()
                with mock.patch.object(subprocess, 'run', side_effect=OSError(DIAGNOSTIC_SENTINEL)):
                    result = unittest.TextTestRunner(stream=output).run(case)
                rendered = output.getvalue()
                diagnostic = f'fixture error: FixtureMeasurementError in {case.id()}'
                self.assertEqual(
                    (len(result.failures), len(result.errors), rendered.count(diagnostic),
                     marker in rendered, DIAGNOSTIC_SENTINEL in rendered),
                    (0, errors, errors, False, False), 'unexpected launch diagnostic or outcome')

    def test_malformed_byte_counts_use_fixed_default_diagnostics(self):
        def record(case, status):
            (case.base / 'observation-results').write_text(f'--status:{status}:{DIAGNOSTIC_SENTINEL}\n')

        def run_oracle(case):
            record(case, 1)
            return 1, True, 4

        def run_host(case, **options):
            record(case, 124 if 'scenario' in options else 0)

        for method, errors in (
                ('test_observation_oracle_counts_and_replays_raw_bytes', 1),
                ('test_reply_exactly_at_byte_cap_is_accepted', 1),
                ('test_late_supervisor_cannot_authorize_start_or_timer_deferral', 2)):
            with self.subTest(method=method):
                case = HostReadbackContention(method)
                output = io.StringIO()
                stdout = io.StringIO()
                with (mock.patch.object(HostReadbackContention, 'measure_observation_oracle', run_oracle),
                      mock.patch.object(HostReadbackContention, 'run_host', run_host),
                      mock.patch.object(case, 'assert_success'),
                      mock.patch.object(case, 'trace', return_value=['release-status']),
                      contextlib.redirect_stdout(stdout)):
                    result = unittest.TextTestRunner(stream=output).run(case)
                rendered = output.getvalue()
                diagnostic = f'fixture error: FixtureMeasurementError in {case.id()}'
                self.assertEqual(
                    (len(result.failures), len(result.errors), rendered.count(diagnostic),
                     DIAGNOSTIC_SENTINEL in rendered, DIAGNOSTIC_SENTINEL in stdout.getvalue()),
                    (0, errors, errors, False, False), 'unexpected byte-count diagnostic or outcome')

    def test_malformed_measurements_use_fixed_collector_error(self):
        case = HostReadbackContention()
        with tempfile.TemporaryDirectory() as temp:
            case.base = Path(temp)
            shell_start = case.base / 'shell-start'
            queried = case.base / 'queried'
            shell_start.write_text('1.0\n')
            queried.write_text(DIAGNOSTIC_SENTINEL + '\n')
            (case.base / 'observation-results').write_text(f'--status:1:{DIAGNOSTIC_SENTINEL}\n')
            for collect in (lambda: read_query_elapsed(shell_start, queried), case.assert_failed_observation):
                output = io.StringIO()
                result = unittest.TextTestRunner(stream=output).run(unittest.FunctionTestCase(collect))
                rendered = output.getvalue()
                self.assertEqual(
                    (len(result.failures), len(result.errors),
                     'FixtureMeasurementError: fixture process or file operation failed' in rendered,
                     DIAGNOSTIC_SENTINEL in rendered),
                    (0, 1, True, False), 'unexpected measurement diagnostic or outcome')

    def test_observation_record_selection_and_framing(self):
        case = HostReadbackContention()
        with tempfile.TemporaryDirectory() as temp:
            case.base = Path(temp)
            path = case.base / 'observation-results'
            status = b'--status:1:4\n'
            session = b'--session:0:64\n'
            path.write_bytes(status + session)
            self.assertEqual(case.read_observation_result(status_only=True), (1, 4))
            with self.assertRaises(FixtureMeasurementError):
                case.read_observation_result()
            path.write_bytes(status)
            self.assertEqual(case.read_observation_result(single=True), (1, 4))
            for record in (status[:-1], status + b'\n', session + status, b'--status:1:04\n'):
                path.write_bytes(record)
                with self.assertRaises(FixtureMeasurementError):
                    case.read_observation_result(single=True)


class AdmissionDiagnosticHygiene(AdmissionTestCase):
    # Diagnostic hygiene is required for CI's default unittest formatting.
    # Traceback locals are best effort. Keep the existing coverage below.
    def test_diagnostic_sites_use_collectors_and_safe_source_lines(self):
        # Keep direct conversions and PID list parsing in collectors, and long
        # literal strings and shell redirections out of traceback-visible calls. Subtest labels
        # must be constants or simple names, with identifier-like literal text
        # (including labels taken from unpacked literal loop rows).
        violations = set()

        class Guard(ast.NodeVisitor):
            def __init__(self):
                self.function = ''
                self.loops = []

            def visit_FunctionDef(self, node):
                previous, self.function = self.function, node.name
                self.generic_visit(node)
                self.function = previous

            visit_AsyncFunctionDef = visit_FunctionDef

            def visit_For(self, node):
                self.loops.append(node)
                self.generic_visit(node)
                self.loops.pop()

            def safe_label(self, label):
                if isinstance(label, ast.Constant):
                    if isinstance(label.value, str):
                        return label.value.replace('-', '_').isidentifier()
                    return True
                if not isinstance(label, ast.Name):
                    return False
                for loop in reversed(self.loops):
                    if isinstance(loop.target, ast.Tuple) and isinstance(loop.iter, (ast.Tuple, ast.List)):
                        for index, target in enumerate(loop.target.elts):
                            if isinstance(target, ast.Name) and target.id == label.id:
                                return all(self.safe_label(row.elts[index])
                                           for row in loop.iter.elts
                                           if isinstance(row, (ast.Tuple, ast.List))
                                           and index < len(row.elts)
                                           and isinstance(row.elts[index], ast.Constant))
                return True

            def visit_Call(self, node):
                name = ast.unparse(node.func)
                method = name.rsplit('.', 1)[-1]
                args = [*node.args, *(keyword.value for keyword in node.keywords)]
                if not self.function.startswith(('measure_', 'read_', 'parse_', 'collect_')):
                    if name in ('int', 'float', 'json.loads') and args and self.file_read(args[0]):
                        violations.add((node.lineno, 'direct conversion outside collector'))
                    if name == 'map' and len(args) == 2 and ast.unparse(args[0]) == 'int':
                        if any(self.file_read(part) for part in ast.walk(args[1])):
                            violations.add((node.lineno, 'direct PID list conversion outside collector'))
                if (method in ('observe', 'run', 'subTest') or method.startswith('assert')
                        or name.startswith('subprocess.')):
                    for arg in args:
                        for part in ast.walk(arg):
                            if isinstance(part, ast.Constant) and isinstance(part.value, (str, bytes)):
                                if len(part.value) > 80:
                                    violations.add((part.lineno, 'long inline call argument'))
                                if (method.startswith('assert') and isinstance(part.value, str)
                                        and part.value.startswith(('</', '<"'))):
                                    violations.add((part.lineno, 'inline shell redirection in assertion'))
                # The base override forwards labels checked at each call site.
                if method == 'subTest' and name != 'super().subTest' and not all(self.safe_label(arg) for arg in args):
                    violations.add((node.lineno, 'unsafe subtest label'))
                self.generic_visit(node)

            @staticmethod
            def file_read(node):
                return (isinstance(node, ast.Call) and isinstance(node.func, ast.Attribute)
                        and node.func.attr in ('read_text', 'read', 'decode'))

        Guard().visit(ast.parse(Path(__file__).read_text(encoding='utf-8')))
        self.assertFalse(violations, f'unsafe diagnostic sites (line and rule): {sorted(violations)}')

    def test_embedded_guest_cleanup_reports_failed_stop_precondition(self):
        check_calls = AdmissionGuest.assert_systemctl_calls

        def reject_stop(case):
            case.stop_preconditions.append(False)
            check_calls(case)

        case = AdmissionMonitor('test_sustained_clean_and_held_monitor_starts')
        output = io.StringIO()
        with mock.patch.object(AdmissionGuest, 'assert_systemctl_calls', reject_stop):
            result = unittest.TextTestRunner(stream=output).run(case)
        self.assertEqual((len(result.failures), len(result.errors)), (1, 0))
        self.assertTrue('stop preceded durable UNKNOWN or marker removal' in output.getvalue())

    def test_call_log_rejects_malformed_records(self):
        case = new_reset_fixture(self.addCleanup)
        (case.base / 'runner-reset.sh').write_text('exit 42\n')
        path = case.base / 'calls'
        for shape, record in (
                ('invalid_json', DIAGNOSTIC_SENTINEL), ('string', json.dumps(DIAGNOSTIC_SENTINEL)),
                ('empty_list', '[]'), ('mixed_list', '["stop", 1]')):
            with self.subTest(shape=shape):
                path.write_text(record + '\n')
                for collect in (lambda: measure_reset(case),
                                lambda: AdmissionComposition.guest_service_counts(case.base)):
                    with self.assertRaises(FixtureMeasurementError):
                        collect()

    def test_forced_setup_failures_omit_sensitive_locals(self):
        for suite, method, seam, failures in (
                (HostObservationLimits, 'test_observation_setup_runs_no_external_utilities', 'setup', 1),
                (HostObservationLimits, 'test_stalled_setup_utility_cannot_extend_reset_lock', 'setup', 1),
                (HostObservationLimits, 'test_supervisor_identity_failure_omits_process_data', 'identity', 0),
                (HostObservationLimits, 'test_unreadable_uptime_fails_without_querying', 'uptime', 1),
                (HostReadbackContention,
                 'test_watchdog_kill_during_finalization_discards_validated_reply', 'finalization', 2)):
            for tb_locals in (False, True):
                with self.subTest(method=method, tb_locals=tb_locals):
                    measured = run_diagnostic_control(suite, method, tb_locals, seam)
                    nested = ((1, 0, ()),) * 6 if seam == 'identity' else ()
                    self.assertEqual(measured, (failures, 0, (), nested),
                                     'unexpected diagnostic content or outcome')

    def test_collector_failures_omit_process_data(self):
        argv_marker = 'synthetic-collector-argument'
        source_marker = 'synthetic-collector-source'
        shell_output = r"""printf '\377%s %s\n' "$SYNTHETIC_SENTINEL" "$*" >&2"""

        def reset():
            case = new_reset_fixture(self.addCleanup)
            (case.base / 'runner-reset.sh').write_text(shell_output)
            (case.base / 'calls').write_text(f'{argv_marker}\n')
            measure_reset(case, mode=argv_marker)

        def witness():
            setup = hardening.WitnessBehavior.setUp

            def replace_witness(case):
                setup(case)
                case.script = case.base / argv_marker
                case.script.write_text(
                    'import os, sys\n'
                    'sys.stdout.buffer.write(b"\\xff" + os.environb[b"SYNTHETIC_SENTINEL"]\n'
                    '                        + os.fsencode(sys.argv[0]))\n')

            with mock.patch.object(hardening.WitnessBehavior, 'setUp', replace_witness):
                self.assertEqual(measure_witness_admission('clean'), (True, True),
                                 'unexpected witness admission reply')

        def host():
            case = HostReadbackContention()
            case.setUp()
            self.addCleanup(case.doCleanups)
            (case.base / 'runner-reset.sh').write_text(shell_output + '\nexit 42\n')
            self.assertEqual(case.run_host(mode=argv_marker).status, 0, 'unexpected host status')

        def syntax():
            with tempfile.TemporaryDirectory() as temp:
                bash = Path(temp) / 'bash'
                bash.write_text('#!/bin/sh\n' + shell_output + '\ncat >&2\nexit 2\n')
                bash.chmod(0o755)
                with (mock.patch.dict(os.environ, PATH=temp + ':/usr/bin:/bin'),
                      mock.patch.object(hardening, 'source_text', return_value=f'# {source_marker}')):
                    self.assertEqual(install_admission_mutant('synthetic.sh', source_marker, argv_marker), '',
                                     'unexpected shell syntax result')

        def pid():
            case = HostObservationLimits()
            case.setUp()
            self.addCleanup(case.doCleanups)
            command = ['bash', '-c', 'printf "%s\\n" "$1" > "$RUNNER_CASE/supervisor-pid"',
                       'bash', argv_marker]
            with mock.patch.object(case, 'observation_command', return_value=command):
                case.measure_lifecycle(('supervisor',))

        # Exercise the original collector boundary inside the timeout test body.
        timeout_body = HostObservationLimits.test_timeout_reaps_transport_and_validator_and_releases_lock.__wrapped__

        def timeout_pid():
            case = HostObservationLimits('test_timeout_reaps_transport_and_validator_and_releases_lock')
            case.setUp()
            self.addCleanup(case.doCleanups)
            observe = case.observe

            def corrupt_pid(*args, **kwargs):
                measured = observe(*args, **kwargs)
                (case.base / 'validator-pid').write_text(argv_marker)
                return measured

            with mock.patch.object(case, 'observe', corrupt_pid):
                timeout_body(case)

        def timeout_launch():
            case = HostObservationLimits('test_timeout_reaps_transport_and_validator_and_releases_lock')
            case.setUp()
            self.addCleanup(case.doCleanups)
            with mock.patch.object(subprocess, 'run', side_effect=OSError(argv_marker)):
                timeout_body(case)

        def descendant_pid():
            case = HostReadbackContention()
            case.setUp()
            self.addCleanup(case.doCleanups)

            def corrupt_pid():
                (case.base / 'escaped-pids').write_text(argv_marker)

            with mock.patch.object(case, 'run_host', corrupt_pid):
                case.check_release_descendant_cleanup('success')

        def source_write():
            with tempfile.TemporaryDirectory(prefix=argv_marker) as temp:
                rewrite_fixture(Path(temp), (source_marker, argv_marker), source=source_marker)

        operation_failed = 'fixture process or file operation failed'
        forbidden = (argv_marker, source_marker, 'import os, pathlib, signal, time', 'UnicodeDecodeError',
                     'JSONDecodeError', 'ValueError', 'IsADirectoryError', 'During handling of the above exception')
        for control, errors, diagnostic in (
                (reset, 1, operation_failed),
                (witness, 0, 'unexpected witness admission reply'),
                (host, 0, 'unexpected host status'),
                (syntax, 0, 'unexpected shell syntax result'),
                (pid, 1, operation_failed),
                (timeout_pid, 1, operation_failed),
                (timeout_launch, 1, operation_failed),
                (descendant_pid, 1, operation_failed),
                (source_write, 1, operation_failed)):
            collector = control.__name__
            with self.subTest(collector=collector):
                output = io.StringIO()
                with mock.patch.dict(os.environ, PATH='/usr/bin:/bin', LC_ALL='C',
                                     TMPDIR=tempfile.gettempdir(),
                                     SYNTHETIC_SENTINEL=DIAGNOSTIC_SENTINEL, clear=True):
                    result = unittest.TextTestRunner(stream=output).run(unittest.FunctionTestCase(control))
                rendered = output.getvalue()
                self.assertEqual(
                    (len(result.failures), len(result.errors),
                     any(line.endswith(f': {diagnostic}') for line in rendered.splitlines()),
                     diagnostic_leaks(rendered), sum(marker in rendered for marker in forbidden)),
                    (1 - errors, errors, True, (), 0), 'unexpected collector diagnostic or outcome')


if __name__ == '__main__':
    unittest.main()
