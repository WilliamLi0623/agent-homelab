"""Ephemeral witness publication with real entry points and filesystem calls.

Only private state, process/service fixtures and clocks are substituted. These
tests model lost/torn writes and reboot clocks; they do not prove power-loss
behaviour of a deployed filesystem or close A01/C-01.
"""
import json
import shlex
import stat
import types
import unittest

import test_runner_admission as admission
import test_runner_hardening as hardening


class WitnessLiveness(unittest.TestCase):
    def setUp(self):
        self.case = hardening.WitnessBehavior()
        self.case.setUp()
        self.addCleanup(self.case.doCleanups)

    def inject(self, body):
        path = self.case.script
        anchor = 'try:\n    baseline_mode'
        source = path.read_text()
        self.assertEqual(source.count(anchor), 1)
        path.write_text(source.replace(anchor, body + '\n' + anchor))

    def trace_io(self):
        # Wrap the actual syscalls, logging only AFTER each one completes.
        # Keep write() itself intact, including flush/close/rename ordering.
        self.inject(r'''
_write, _fsync, _replace, _notify = write, os.fsync, os.replace, notify
_writing = None
def trace(event, **fields):
    with (state.parent / 'io-trace').open('a') as log:
        log.write(json.dumps(dict(event=event, name=_writing, **fields)) + '\n')
def traced_write(name, value):
    global _writing
    _writing = name
    trace('begin')
    try:
        _write(name, value)
        trace('end')
    finally:
        _writing = None
def traced_fsync(fd):
    _fsync(fd)
    trace('directory' if stat.S_ISDIR(os.fstat(fd).st_mode) else 'file')
def traced_replace(src, dst):
    _replace(src, dst)
    trace('rename', value=Path(dst).read_text(), mode=stat.S_IMODE(Path(dst).stat().st_mode))
def traced_notify(message):
    trace(message, progress=read('scan-progress'), observation=json.loads(read('observation')),
          generation=number('generation'), counter=counter())
    _notify(message)
write, os.fsync, os.replace, notify = traced_write, traced_fsync, traced_replace, traced_notify
''')

    def events(self):
        return [json.loads(line) for line in (self.case.base / 'io-trace').read_text().splitlines()]

    def test_scan_failure_logs_attempt_and_attempt_duration_only(self):
        case = self.case
        case.scan_fixture("""    if _fixture_attempts in (1, 2, 4):
        _fixture_ns += {1: 12_345_000, 2: 25_500_000, 4: 7_000_000}[_fixture_attempts]
        raise ValueError('synthetic transient')""", sleeps=2)
        result = case.run_witness(WITNESS_SYNTHETIC_SECRET='synthetic-private-value')
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stderr.splitlines(), [
            'ValueError: synthetic transient attempt=1 duration_ms=12.345',
            'ValueError: synthetic transient attempt=2 duration_ms=25.500',
            'ValueError: synthetic transient attempt=1 duration_ms=7.000',
        ])
        self.assertEqual(case.attempts(), ['1', '2', '3', '4', '5'])
        self.assertEqual(case.notifications(), ['READY=1', 'WATCHDOG=1', 'WATCHDOG=1'])
        self.assertFalse((case.state / 'gap').exists())

    def assert_writes(self, names, expected):
        events = self.events()
        for name in names:
            with self.subTest(name=name):
                writes = [event for event in events if event['name'] == name]
                self.assertTrue(writes, name)
                self.assertEqual([event['event'] for event in writes],
                                 expected * sum(event['event'] == 'begin' for event in writes))
                for event in writes:
                    if event['event'] == 'rename':
                        self.assertEqual(event['mode'], 0o600)

    def test_liveness_writes_are_atomic_without_file_or_directory_fsync(self):
        case = self.case
        case.worker(301)
        case.scan_fixture(sleeps=2)
        self.trace_io()
        result = case.run_witness()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assert_writes(('scan-progress', 'observation'), ['begin', 'rename', 'end'])
        self.assert_writes(('jobs-seen', 'generation', 'observer-active'),
                           ['begin', 'file', 'rename', 'directory', 'end'])
        self.assertEqual(case.notifications(), ['READY=1', 'WATCHDOG=1', 'WATCHDOG=1'])

    def test_new_counter_is_durable_before_observation_reports_it(self):
        case = self.case
        case.worker(301)
        case.scan_fixture()
        self.trace_io()
        result = case.run_witness()
        self.assertEqual(result.returncode, 0, result.stderr)
        events = self.events()
        counter = [event['event'] for event in events if event['name'] == 'jobs-seen']
        self.assertEqual(counter, ['begin', 'file', 'rename', 'directory', 'end'])
        committed = next(i for i, event in enumerate(events)
                         if event['name'] == 'jobs-seen' and event['event'] == 'directory')
        published = next(i for i, event in enumerate(events)
                         if event['name'] == 'observation' and event['event'] == 'rename')
        self.assertLess(committed, published)
        self.assertEqual(json.loads(events[published]['value']),
                         dict(generation='1', count=1, workers=['301'], scanned=case.now))

    def test_baseline_and_restart_authority_writes_remain_durable(self):
        case = self.case
        self.trace_io()
        result = case.run_witness('--set-clean-baseline', 'clean-synthetic',
                                  'runner-test.service', '--confirm-runner-stopped',
                                  WITNESS_SERVICE_STATE='inactive')
        self.assertEqual(result.returncode, 0, result.stderr)
        # A retained active marker models an interrupted witness; gap must be
        # durable before the dirty counter, generation or any fresh observation.
        case.put('observer-active', '1\n')
        case.scan_fixture()
        result = case.run_witness()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assert_writes(('jobs-seen', 'generation', 'observer-active', 'gap', 'clean-baseline'),
                           ['begin', 'file', 'rename', 'directory', 'end'])
        events = self.events()
        gap = next(i for i, event in enumerate(events)
                   if event['name'] == 'gap' and event['event'] == 'directory')
        dirty = next(i for i, event in enumerate(events)
                     if event['name'] == 'jobs-seen' and event['event'] == 'rename' and event['value'] == '1\n')
        self.assertLess(gap, dirty)

    def sample(self, damage='valid'):
        case = self.case
        case.put('generation', '2\n')
        case.put('observer-active', '2\n')
        stamp = case.now
        generation = '2'
        if damage == 'stale': stamp -= 1_000_000_001
        if damage == 'future': stamp += 1
        # A prior boot's timestamp can fall inside the new boot's freshness
        # window. Time alone cannot reject it; the durable generation must.
        if damage == 'preboot':
            stamp -= 100_000_000
            generation = '1'
        if damage == 'wrong-generation': generation = '3'
        progress = f'{generation}\n{stamp}\n'
        observation = json.dumps(dict(generation=generation, count=0, workers=[], scanned=stamp)) + '\n'
        if damage == 'empty': progress = observation = ''
        if damage == 'torn':
            progress = generation + '\n'
            observation = '{"generation":'
        for name, value in (('scan-progress', progress), ('observation', observation)):
            case.put(name, value)
            if damage == 'missing': (case.state / name).unlink()
            if damage == 'mode': (case.state / name).chmod(0o644)

    def test_readers_reject_missing_stale_preboot_wrong_generation_and_torn_files(self):
        case = self.case
        for damage in ('valid', 'missing', 'stale', 'future', 'preboot', 'wrong-generation', 'empty', 'torn', 'mode'):
            self.sample(damage)
            for command in ('--read-observation', '--read-counter', '--read-admission'):
                with self.subTest(damage=damage, command=command):
                    result = case.run_witness(command, 'clean-synthetic')
                    self.assertEqual(result.returncode == 0, damage == 'valid', result.stderr)
                    if damage != 'valid':
                        self.assertEqual(result.stdout, '', 'corrupt evidence became a clean zero')

    def test_admission_monitor_vetoes_real_reader_refusals(self):
        case = self.case
        # Use the actual admission subprocess adapter and actual witness reader;
        # only systemd remains the existing private service-state fixture.
        production = types.ModuleType('liveness_admission')
        exec(compile(hardening.source_text('admission.py'), 'admission.py', 'exec'), production.__dict__)
        wrapper = case.base / 'read-witness'
        wrapper.write_text('#!/bin/sh\nPATH=' + shlex.quote(case.env['PATH']) +
                           ' exec python3 -I -S ' + shlex.quote(str(case.script)) +
                           ' ' + shlex.quote(str(case.state)) + ' "$@"\n')
        wrapper.chmod(0o755)
        production.WITNESS = str(wrapper)
        for damage in ('missing', 'stale', 'future', 'preboot', 'wrong-generation', 'empty', 'torn', 'mode'):
            with self.subTest(damage=damage):
                gate = admission.AdmissionGuest()
                gate.setUp()
                try:
                    gate.gate.witness = production.witness
                    gate.gate.observation = production.observation
                    gate.generation = '2'
                    self.sample()
                    gate.release()
                    gate.active = True
                    gate.gate.monitor()
                    self.assertTrue(gate.active, 'valid witness evidence must stay admitted')
                    self.assertEqual(gate.record()['phase'], 'RELEASED')
                    self.sample(damage)
                    gate.gate.monitor()
                    self.assertFalse(gate.active)
                    self.assertEqual(gate.record()['phase'], 'VETO')
                    self.assertEqual(gate.record()['stop'], 'CLOSED')
                    self.assertFalse(gate.marker.exists())
                finally:
                    gate.doCleanups()

    def test_startup_replaces_retained_liveness_before_ready(self):
        case = self.case
        original = case.script.read_text()
        for damage in ('preboot', 'empty', 'torn'):
            with self.subTest(damage=damage):
                case.script.write_text(original)
                self.sample(damage)
                # Model a graceful prior stop followed by a boot clock reset.
                # An unclean prior stop additionally retains the durable gap.
                (case.state / 'observer-active').unlink()
                case.put('generation', '1\n')
                (case.base / 'io-trace').unlink(missing_ok=True)
                case.scan_fixture()
                self.trace_io()
                result = case.run_witness()
                self.assertEqual(result.returncode, 0, result.stderr)
                events = self.events()
                ready = next(i for i, event in enumerate(events) if event['event'] == 'READY=1')
                for name in ('scan-progress', 'observation'):
                    self.assertTrue(any(event['name'] == name and event['event'] == 'rename'
                                        for event in events[:ready]), name)
                    self.assertEqual(stat.S_IMODE((case.state / name).stat().st_mode), 0o600)
                self.assertEqual(events[ready]['generation'], 2)
                self.assertEqual(events[ready]['progress'], f'2\n{case.now}\n')
                self.assertEqual(events[ready]['observation'],
                                 dict(generation='2', count=0, workers=[], scanned=case.now))

    def test_startup_crash_cannot_revalidate_numerically_fresh_preboot_files(self):
        case = self.case
        self.sample('preboot')
        case.put('generation', '1\n')
        (case.state / 'observer-active').unlink()
        self.inject('''
_write = write
def write(name, value):
    _write(name, value)
    if name == 'observer-active':
        sys.exit('synthetic crash before first scan')
''')
        result = case.run_witness()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn('synthetic crash', result.stderr)
        self.assertEqual(case.notifications(), [])
        self.assertEqual((case.state / 'generation').read_text(), '2\n')
        self.assertEqual((case.state / 'observer-active').read_text(), '2\n')
        self.assertEqual(json.loads((case.state / 'observation').read_text())['generation'], '1')
        # Even an incorrectly active service fixture cannot make the old boot's
        # timestamp authoritative after the new generation is committed.
        for command in ('--read-observation', '--read-counter', '--read-admission'):
            with self.subTest(command=command):
                result = case.run_witness(command, 'clean-synthetic')
                self.assertNotEqual(result.returncode, 0, result.stdout)
                self.assertEqual(result.stdout, '')


if __name__ == '__main__':
    unittest.main()
