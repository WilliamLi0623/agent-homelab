"""Benchmark verdicts on controlled measurements; no real process load or timing gate."""
import copy
import io
import json
from pathlib import Path
import subprocess
import unittest
from unittest import mock

import benchmark_runner_scan as benchmark


class BenchmarkVerdicts(unittest.TestCase):
    def setUp(self):
        self.measurements = {
            name: dict(scans=100, scan_ms=dict(zip(('p50', 'p90', 'p99'), values)),
                       cpu_ms=dict(zip(('p50', 'p90', 'p99'), values)), errors={},
                       pids_min=3010, pids_max=3010)
            for name, values in (('before', (274, 450, 500)), ('after', (32, 55, 74)))}
        self.witnesses = [dict(exit_code=0, scans=50, gap=False, wall_seconds=10,
                               cpu_seconds=.1, cpu_percent_one_core=1) for _ in range(2)]
        self.child = mock.Mock(pid=123, **{'poll.return_value': None})
        self.context = mock.Mock()
        self.churn = self.context.Process.return_value
        self.churn.is_alive.return_value = False
        self.churn.exitcode = 0
        self.reader, self.writer = mock.Mock(), mock.Mock()
        self.context.Pipe.return_value = self.reader, self.writer
        self.reader.poll.return_value = True
        self.reader.recv.return_value = dict(spawned=10, failure=None)

    def run_benchmark(self, sleepers=3000, scan_results=None, spawn_error=None, cleanup_error=None):
        args = ['benchmark_runner_scan.py', '--before-identity',
                str(benchmark.hardening.DEPLOY / 'worker_identity.py'),
                '--before-witness', str(benchmark.hardening.DEPLOY / 'job-witness.sh'),
                '--sleepers', str(sleepers)]
        output = io.StringIO()
        with mock.patch('sys.argv', args), mock.patch('sys.stdout', output), \
                mock.patch.object(benchmark, 'fixture', return_value=(Path('helper'), object())), \
                mock.patch.object(benchmark, 'scans', side_effect=scan_results or
                                  [copy.deepcopy(self.measurements) for _ in range(3)]), \
                mock.patch.object(benchmark, 'idle_witness', side_effect=self.witnesses), \
                mock.patch.object(benchmark, 'spawn_sleep', return_value=self.child,
                                  side_effect=spawn_error), \
                mock.patch.object(benchmark, 'stop_children', return_value=None,
                                  side_effect=cleanup_error), \
                mock.patch.object(benchmark.os, 'readlink', return_value='/usr/bin/sleep'), \
                mock.patch.object(benchmark.time, 'sleep'), \
                mock.patch.object(benchmark.multiprocessing, 'get_context', return_value=self.context):
            status = benchmark.main()
        return status, [json.loads(line) for line in output.getvalue().splitlines()]

    def test_complete_run_reports_quantiles_and_checked_target(self):
        status, records = self.run_benchmark()
        self.assertEqual(status, 0, records)
        summary = records[-1]
        self.assertEqual(summary['phase'], 'summary')
        self.assertTrue(summary['complete'])
        self.assertEqual(summary['missing'], [])
        self.assertEqual(summary['failed'], [])
        self.assertEqual(summary['acceptance']['status'], 'pass')
        self.assertEqual(summary['acceptance']['scan_ms'],
                         {name: data['scan_ms'] for name, data in self.measurements.items()})
        self.assertEqual(summary['acceptance']['target'],
                         'p99 scan time at 3,000 steady processes <= 100 ms and at least '
                         '4x lower than the pre-change p99 measured in the same run')

    def test_p99_limits_and_same_run_speedup_determine_exit_status(self):
        for before, after, passed in ((400, 100, True), (500, 100.0001, False),
                                      (399.9999, 100, False), (500, 125, False)):
            with self.subTest(before=before, after=after):
                self.measurements['before']['scan_ms']['p99'] = before
                self.measurements['after']['scan_ms']['p99'] = after
                status, records = self.run_benchmark()
                self.assertEqual(status == 0, passed)
                self.assertEqual(records[-1]['acceptance']['status'], 'pass' if passed else 'fail')

    def test_other_process_counts_cannot_claim_acceptance(self):
        status, records = self.run_benchmark(sleepers=2999)
        self.assertNotEqual(status, 0)
        self.assertEqual(records[-1]['acceptance']['status'], 'not_checked')

    def test_each_witness_failure_makes_run_incomplete(self):
        for version in range(2):
            for fault in (dict(exit_code=2), dict(gap=True), dict(scans=0),
                          dict(cpu_seconds=float('nan')),
                          subprocess.TimeoutExpired('synthetic-witness', 1)):
                with self.subTest(version=version, fault=fault):
                    good = self.witnesses[version]
                    self.witnesses[version] = ({**good, **fault} if isinstance(fault, dict) else fault)
                    try:
                        status, records = self.run_benchmark()
                        self.assertNotEqual(status, 0)
                        self.assertFalse(records[-1]['complete'])
                    finally:
                        self.witnesses[version] = good

    def test_scan_errors_or_missing_measurements_cannot_pass(self):
        for phase in range(3):
            for fault in (dict(errors={'synthetic failure': 1}), dict(scans=0),
                          dict(scan_ms={}), dict(scan_ms={'p50': 1, 'p90': 2, 'p99': float('nan')})):
                with self.subTest(phase=phase, fault=fault):
                    results = [copy.deepcopy(self.measurements) for _ in range(3)]
                    results[phase]['after'].update(fault)
                    status, records = self.run_benchmark(scan_results=results)
                    self.assertNotEqual(status, 0)
                    self.assertFalse(records[-1]['complete'])

    def test_storm_cleanup_checks_exit_and_child_report(self):
        for exit_code, report in ((1, dict(spawned=10, failure=None)),
                                  (0, dict(spawned=10, failure='synthetic failure')),
                                  (0, dict(spawned=0, failure=None)), (0, None)):
            with self.subTest(exit_code=exit_code, report=report):
                self.churn.exitcode = exit_code
                self.reader.recv.return_value = report
                status, records = self.run_benchmark()
                self.assertNotEqual(status, 0)
                self.assertIn('storm_cleanup', records[-1]['failed'])
                self.assertFalse(records[-1]['complete'])

    def test_early_failure_still_reports_checked_completeness(self):
        status, records = self.run_benchmark(spawn_error=OSError('synthetic process limit'))
        self.assertNotEqual(status, 0)
        self.assertEqual(records[-1]['phase'], 'summary')
        self.assertFalse(records[-1]['complete'])
        self.assertIn('fork_storm', records[-1]['missing'])

    def test_dead_sleepers_and_cleanup_failures_cannot_pass(self):
        self.child.poll.return_value = 0
        status, records = self.run_benchmark()
        self.assertNotEqual(status, 0)
        self.assertIn('sleepers', records[-1]['failed'])
        self.assertEqual(records[-1]['acceptance']['status'], 'not_checked')
        self.child.poll.return_value = None
        status, records = self.run_benchmark(cleanup_error=OSError('synthetic cleanup failure'))
        self.assertNotEqual(status, 0)
        self.assertIn('sleepers_cleanup', records[-1]['failed'])

    def test_storm_timeout_or_missing_pipe_report_is_incomplete(self):
        for fault in ('timeout', 'no-report', 'eof'):
            with self.subTest(fault=fault):
                self.churn.is_alive.return_value = fault == 'timeout'
                self.reader.poll.return_value = fault != 'no-report'
                self.reader.recv.side_effect = EOFError() if fault == 'eof' else None
                status, records = self.run_benchmark()
                self.assertNotEqual(status, 0)
                self.assertIn('storm_cleanup', records[-1]['failed'])
                self.assertFalse(records[-1]['complete'])
        self.churn.terminate.assert_called_once()

    def test_quantiles_keep_threshold_precision(self):
        values = [32] * 50 + [55] * 40 + [100.0001] * 10
        self.assertEqual(benchmark.quantiles(values), dict(p50=32, p90=55, p99=100.0001))


if __name__ == '__main__':
    unittest.main()
