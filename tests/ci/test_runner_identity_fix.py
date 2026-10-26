"""W11c review regressions: retained uncertainty and trusted account ownership."""
import os
from pathlib import Path
import shutil
import subprocess
import sys
import unittest
from unittest import mock

import test_runner_update as update
import test_runner_hardening as hardening


class RunnerIdentityFix(unittest.TestCase):
    fixture = update.RunnerUpdate.fixture
    update = update.RunnerUpdate.update

    def test_observed_a_b_a_layout_change_is_sticky(self):
        for name in ('bin', 'externals'):
            with self.subTest(name=name):
                case = self.fixture()
                self.update(case)
                module = case.helper()
                original = Path.iterdir

                def enumeration(path):
                    if path == case.proc:
                        self.update(case, '2.339.0', names=(name,))
                    return original(path)

                with mock.patch.object(Path, 'iterdir', enumeration):
                    with self.assertRaisesRegex(ValueError, 'identity changed'):
                        module.workers()
                link = case.install / name
                link.unlink()
                link.symlink_to(name + '.2.338.0')
                for scan in (module.identity, module.workers, module.workers):
                    with self.assertRaisesRegex(ValueError, 'identity changed'):
                        scan()
                # Only a new observer can pin again; durable gap is the
                # witness's responsibility, exercised separately below.
                self.assertEqual(case.helper().workers(), set())

    def test_witness_observed_a_b_a_records_gap_and_stops_progress(self):
        for name in ('bin', 'externals'):
            for change_scan in (1, 2):
                with self.subTest(name=name, change_scan=change_scan):
                    case = self.fixture()
                    self.update(case)
                    shutil.copytree(case.install / (name + '.2.338.0'),
                                    case.install / (name + '.2.339.0'))
                    helper = case.base / 'worker_identity.py'
                    # Switch after entry validation, before scan-end validation.
                    # A disk marker makes this a one-time change across restart.
                    injection = f"""
    marker = Path(__file__).parent / 'changed'
    count = Path(__file__).parent / 'scan-count'
    n = int(count.read_text()) + 1 if count.exists() else 1
    count.write_text(str(n))
    if n == {change_scan} and not marker.exists():
        marker.touch()
        link = Path({str(case.install / name)!r})
        link.unlink()
        link.symlink_to({name + '.2.339.0'!r})
"""
                    helper.write_text(helper.read_text().replace(
                        '    found = set()', injection + '    found = set()'))
                    witness = case.shared_witness()
                    # Restore A only AFTER the real helper observes B, but
                    # BEFORE the real whole-scan retry handler sees the error.
                    witness.scan_fixture(f"""    try:
        return _real_workers()
    except ValueError as error:
        if 'identity changed' in str(error):
            link = Path({str(case.install / name)!r})
            link.unlink()
            link.symlink_to({name + '.2.338.0'!r})
        raise""", sleeps=3)
                    result = witness.run_witness()
                    self.assertNotEqual(result.returncode, 0, result.stderr)
                    self.assertIn('identity changed', result.stderr)
                    self.assertEqual(witness.attempts(), [str(n) for n in range(1, change_scan + 1)])
                    self.assertTrue((witness.state / 'gap').exists())
                    self.assertEqual((witness.state / 'gap').read_text(), '1\n')
                    self.assertEqual((witness.state / 'jobs-seen').read_text(), '1\n')
                    self.assertEqual((witness.state / 'observer-active').read_text(), '1\n')
                    progress = witness.state / 'scan-progress'
                    if change_scan == 1:
                        self.assertFalse(progress.exists())
                        self.assertEqual(witness.notifications(), [])
                    else:
                        self.assertEqual(progress.read_text(), '1\n10000000000\n')
                        self.assertEqual(witness.notifications(), ['READY=1', 'WATCHDOG=1'])
                    self.assertEqual(witness.assert_dirty().stdout, 'observation-gap\n')
                    # Healthy restart and graceful stop cannot clear the gap.
                    restarted = witness.run_witness()
                    self.assertEqual(restarted.returncode, 0, restarted.stderr)
                    self.assertEqual(witness.assert_dirty().stdout, 'observation-gap\n')
                    self.assertEqual((witness.state / 'jobs-seen').read_text(), '2\n')
                    prepared = witness.run_witness('--set-clean-baseline', 'clean-synthetic',
                        'runner-test.service', '--confirm-runner-stopped', WITNESS_SERVICE_STATE='inactive')
                    self.assertEqual(prepared.returncode, 0, prepared.stderr)
                    self.assertFalse((witness.state / 'gap').exists())
                    self.assertFalse((witness.state / 'observer-active').exists())
                    self.assertEqual((witness.state / 'jobs-seen').read_text(), '0\n')

    def test_executable_owner_is_runner_account_not_directory_owner(self):
        runner_uid = os.getuid() or 1001
        other_uid = runner_uid + 10001
        for directory_uid, executable_uid, accepted in (
                (0, runner_uid, True), (other_uid, runner_uid, True),
                (other_uid, 0, True), (other_uid, other_uid, False),
                (0, other_uid, False)):
            for name in ('Runner.Worker', 'Runner.Listener'):
                with self.subTest(directory_uid=directory_uid, executable_uid=executable_uid, name=name):
                    case = self.fixture()
                    self.update(case)
                    original = Path.stat
                    leaf = case.install / 'bin.2.338.0' / name

                    def metadata(path, *args, **kwargs):
                        info = original(path, *args, **kwargs)
                        if path == case.install or path.parent == leaf.parent:
                            values = list(info)
                            values[4] = directory_uid if path == case.install else executable_uid if path == leaf else 0
                            return os.stat_result(values)
                        return info

                    with mock.patch.object(Path, 'stat', metadata), mock.patch.object(
                            Path, 'lstat', lambda path: metadata(path, follow_symlinks=False)):
                        if accepted:
                            try:
                                case.helper().identity()
                            except (OSError, ValueError) as error:
                                self.fail(f'permitted account-owned executable refused: {error}')
                        else:
                            with self.assertRaises(ValueError):
                                case.helper().identity()

    def test_runner_uid_config_is_required_and_strict(self):
        case = self.fixture()
        directory = f'RUNNER_DIR={case.install}\n'
        for suffix in ('', 'RUNNER_UID=\n', 'RUNNER_UID=0\n', 'RUNNER_UID=-1\n',
                       'RUNNER_UID=01\n', 'RUNNER_UID=+1\n', 'RUNNER_UID=1.0\n',
                       'RUNNER_UID=4294967295\n', 'RUNNER_UID=99999999999999999999\n',
                       'RUNNER_UID=runner\n', 'RUNNER_UID=1001',
                       'RUNNER_UID=1001\nRUNNER_UID=1001\n'):
            with self.subTest(suffix=suffix):
                case.config.write_text(directory + suffix)
                with self.assertRaises(ValueError):
                    case.helper().identity()
        case.config.unlink()
        with self.assertRaises(OSError):
            case.helper().identity()

    def test_config_uid_change_and_invalid_layout_cannot_be_restored_clean(self):
        for damage in ('uid', 'missing-target', 'invalid-config'):
            with self.subTest(damage=damage):
                case = self.fixture()
                self.update(case)
                module = case.helper()
                original = Path.stat

                def metadata(path, *args, **kwargs):
                    info = original(path, *args, **kwargs)
                    if path.name in ('Runner.Worker', 'Runner.Listener'):
                        values = list(info)
                        values[4] = 0  # Both UIDs may own a root executable.
                        return os.stat_result(values)
                    return info

                with mock.patch.object(Path, 'stat', metadata), mock.patch.object(
                        Path, 'lstat', lambda path: metadata(path, follow_symlinks=False)):
                    module.workers()
                    config = case.config.read_text()
                    if damage == 'uid':
                        case.config.write_text(config.replace(f'RUNNER_UID={os.getuid() or 1001}',
                            f'RUNNER_UID={(os.getuid() or 1001) + 1}'))
                    elif damage == 'invalid-config':
                        case.config.write_text('invalid\n')
                    else:
                        (case.install / 'bin').unlink()
                    with self.assertRaisesRegex(ValueError, 'identity changed'):
                        module.workers()
                    case.config.write_text(config)
                    if damage == 'missing-target':
                        (case.install / 'bin').symlink_to('bin.2.338.0')
                    with self.assertRaisesRegex(ValueError, 'identity changed'):
                        module.workers()

    def test_host_and_guest_uid_must_agree(self):
        for mismatch in (False, True):
            with self.subTest(mismatch=mismatch):
                case = self.fixture()
                expected = (os.getuid() or 1001) + int(mismatch)
                result = subprocess.run([sys.executable, '-I', '-S', str(case.base / 'worker_identity.py'),
                    '--probe', str(case.install), str(expected)], capture_output=True, text=True)
                self.assertEqual(result.returncode, 2 if mismatch else 10, result.stderr)
                self.assertEqual(result.stdout, '')
                # The real host caller must forward the expected UID.
                config = case.base / 'reset.conf'
                lines = [line for line in config.read_text().splitlines() if not line.startswith('RUNNER_UID=')]
                config.write_text('\n'.join(lines) + f'\nRUNNER_UID={expected}\n')
                result, calls = case.case.run_case('identity-fixture', mode='--status')
                if mismatch:
                    self.assertNotEqual(result.returncode, 0, result.stderr)
                    self.assertIn('Worker probe unknown', result.stderr)
                else:
                    self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(case.case.mutations(calls), [])

    def test_host_uid_config_missing_or_invalid_refuses_before_transport(self):
        for uid in (None, '', '0', '-1', '01', '4294967295', '99999999999', 'runner'):
            with self.subTest(uid=uid):
                case = self.fixture()
                config = case.base / 'reset.conf'
                lines = [line for line in config.read_text().splitlines() if not line.startswith('RUNNER_UID=')]
                if uid is not None:
                    lines.append('RUNNER_UID=' + uid)
                config.write_text('\n'.join(lines) + '\n')
                result, calls = case.case.run_case('identity-fixture', mode='--status')
                self.assertNotEqual(result.returncode, 0, result.stderr)
                self.assertEqual(calls, [])

    def test_installer_refuses_service_account_mismatch(self):
        case = hardening.InstallBehavior()
        case.setUp()
        self.addCleanup(case.doCleanups)
        # Synthetic service account lookup; no real account is consulted.
        script = case.bin / 'systemctl'
        script.write_text(script.read_text().replace(
            "if name == 'systemctl' and args[0] == 'show':",
            "if name == 'systemctl' and args[:3] == ['show', '-p', 'User']: print('runner-fixture'); sys.exit(0)\n"
            "if name == 'systemctl' and args[0] == 'show':"))
        script = case.bin / 'id'
        script.write_text('#!/bin/sh\nprintf "%s\\n" ' + str((os.getuid() or 1001) + 1) + '\n')
        script.chmod(0o755)
        result, calls = case.run_install('--apply')
        self.assertNotEqual(result.returncode, 0, result.stderr)
        self.assertFalse(any(call.startswith(('nft ', 'install ', 'systemctl enable ', 'systemctl restart ')) for call in calls))
