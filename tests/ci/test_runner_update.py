"""2026-10-24 self-update outage: real disk layouts, private proc and fake services."""
import os
from pathlib import Path
import shutil
import subprocess
import sys
import unittest
from unittest import mock

import test_runner_identity as identity


class RunnerUpdate(unittest.TestCase):
    def fixture(self):
        case = identity.WorkerIdentity()
        case.setUp()
        self.addCleanup(case.doCleanups)
        (case.install / 'externals').mkdir(exist_ok=True)
        return case

    def update(self, case, version='2.338.0', absolute=False, names=('bin', 'externals')):
        for name in names:
            link = case.install / name
            if link.is_symlink():
                source = link.resolve(strict=True)
                link.unlink()
            else:
                source = case.install / (name + '.2.337.0')
                link.rename(source)
            target = case.install / (name + '.' + version)
            shutil.copytree(source, target)
            link.symlink_to(target if absolute else target.name)

    def pair(self, case):
        # Kernel exe links expose the resolved image, never the launch alias.
        parent = case.process('201', (case.install / 'bin/Runner.Listener').resolve(),
                              comm='Runner.Listener')
        child = case.process('202', (case.install / 'bin/Runner.Worker').resolve(), parent='201')
        return parent, child

    def assert_accepted(self, case, expected):
        try:
            self.assertEqual(case.helper().workers(), expected)
        except (ValueError, OSError) as error:
            self.fail(f'stable updater layout refused: {error}')
        result = subprocess.run([sys.executable, '-I', '-S', str(case.base / 'worker_identity.py'),
                                 '--probe', str(case.install), str(os.getuid() or 1001)], capture_output=True, text=True)
        self.assertEqual(result.returncode, 0 if expected else 10, result.stderr)
        witness = case.shared_witness()
        witness.scan_fixture(sleeps=2)
        result = witness.run_witness()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(witness.notifications(), ['READY=1', 'WATCHDOG=1', 'WATCHDOG=1'])
        self.assertEqual((witness.state / 'jobs-seen').read_text(), f'{len(expected)}\n')
        self.assertFalse((witness.state / 'gap').exists())

    def assert_refused(self, case):
        with self.assertRaises((ValueError, OSError)):
            case.helper().workers()
        result = subprocess.run([sys.executable, '-I', '-S', str(case.base / 'worker_identity.py'),
                                 '--probe', str(case.install), str(os.getuid() or 1001)], capture_output=True, text=True)
        self.assertEqual(result.returncode, 2, result.stderr)
        self.assertEqual(result.stdout, '')
        witness = case.shared_witness()
        witness.scan_fixture()
        result = witness.run_witness()
        witness.assert_scan_refused(result)
        self.assertEqual(witness.attempts(), ['1', '2', '3'])

    def test_oct24_2026_runner_self_update_outage(self):
        for absolute in (False, True):
            with self.subTest(absolute=absolute):
                case = self.fixture()
                self.update(case, absolute=absolute)
                _, child = self.pair(case)
                self.assertTrue((case.install / 'bin.2.337.0/Runner.Worker').is_file())
                self.assert_accepted(case, {child.name})
                try:
                    resolved = case.helper().canonical_binary(case.install / 'bin/Runner.Worker', os.getuid() or 1001)
                except (ValueError, OSError) as error:
                    self.fail(f'updater binary refused: {error}')
                self.assertEqual(resolved, str(case.install / 'bin.2.338.0/Runner.Worker'))

    def test_pre_update_and_independent_directory_links(self):
        for names in ((), ('bin',), ('externals',)):
            for version in ('1.2', '1.2.3.4'):
                with self.subTest(names=names, version=version):
                    case = self.fixture()
                    self.update(case, version=version, names=names)
                    self.assert_accepted(case, set())

    def test_updated_live_thread_and_listener_use_resolved_images(self):
        case = self.fixture()
        self.update(case)
        _, child = self.pair(case)
        case.terminal_group(child, thread_state='S')
        (child / 'task/303/exe').symlink_to(case.install / 'bin.2.338.0/Runner.Worker')
        self.assert_accepted(case, {child.name})

    def test_only_versioned_sibling_links_are_accepted(self):
        # Rejected paths exist where possible, so refusal cannot merely be ENOENT.
        for name in ('bin', 'externals'):
            for damage in ('outside-relative', 'outside-absolute', 'nested', 'chain',
                           'versionless', 'one-component', 'five-components', 'suffix',
                           'wrong-name', 'dot', 'dotdot', 'double-slash', 'dangling', 'file'):
                with self.subTest(name=name, damage=damage):
                    case = self.fixture()
                    self.update(case)
                    link = case.install / name
                    target = case.install / (name + '.2.338.0')
                    link.unlink()
                    bad = target
                    if damage.startswith('outside'):
                        bad = case.base / target.name
                        shutil.copytree(target, bad)
                        if damage == 'outside-relative':
                            bad = '../' + target.name
                    elif damage == 'nested':
                        bad = case.install / 'nested' / target.name
                        shutil.copytree(target, bad)
                    elif damage == 'chain':
                        bad = case.install / (name + '.2.339.0')
                        bad.symlink_to(target.name)
                    elif damage in ('versionless', 'one-component', 'five-components', 'suffix', 'wrong-name'):
                        suffix = {'versionless': '.current', 'one-component': '.2',
                                  'five-components': '.1.2.3.4.5', 'suffix': '.2.338.0-job',
                                  'wrong-name': '.2.338.0'}[damage]
                        bad = case.install / (('job' if damage == 'wrong-name' else name) + suffix)
                        shutil.copytree(target, bad)
                    elif damage == 'dot':
                        bad = './' + target.name
                    elif damage == 'dotdot':
                        bad = '../runner/' + target.name
                    elif damage == 'double-slash':
                        bad = str(case.install) + '//' + target.name
                    elif damage == 'dangling':
                        bad = name + '.9.9'
                    elif damage == 'file':
                        bad = case.install / (name + '.9.9')
                        bad.write_text('synthetic non-directory')
                    link.symlink_to(bad)
                    self.assert_refused(case)

    def test_symlinked_install_or_parent_and_executable_aliases_refuse(self):
        for damage in ('install', 'parent', 'worker', 'listener', 'job-alias'):
            with self.subTest(damage=damage):
                case = self.fixture()
                self.update(case)
                if damage in ('install', 'parent'):
                    if damage == 'install':
                        alias = case.base / 'job-alias'
                        alias.symlink_to(case.install)
                    else:
                        alias_parent = case.base / 'job-parent'
                        alias_parent.symlink_to(case.base)
                        alias = alias_parent / 'runner'
                    case.config.write_text(f'RUNNER_DIR={alias}\nRUNNER_UID={os.getuid() or 1001}\n')
                    # Probe expected directory must match, to exercise ancestry.
                    case.install = alias
                elif damage == 'job-alias':
                    (case.install / 'bin').unlink()
                    alias = case.install / 'job-bin'
                    alias.symlink_to('bin.2.338.0')
                    (case.install / 'bin').symlink_to(alias.name)
                else:
                    leaf = case.install / 'bin' / ('Runner.Worker' if damage == 'worker' else 'Runner.Listener')
                    alias = case.base / 'job-image'
                    shutil.copy2(leaf, alias)
                    leaf.unlink()
                    leaf.symlink_to(alias)
                self.assert_refused(case)

    def test_executable_modes_and_owners(self):
        for name in ('Runner.Worker', 'Runner.Listener'):
            for mode in (0o775, 0o757, 0o644):
                with self.subTest(name=name, mode=mode):
                    case = self.fixture()
                    self.update(case)
                    (case.install / 'bin' / name).chmod(mode)
                    self.assert_refused(case)
        case = self.fixture()
        self.update(case)
        leaf = case.install / 'bin.2.338.0/Runner.Worker'
        original = Path.stat
        for uid, accepted in ((0, True), (os.getuid(), True), (os.getuid() + 10001, False)):
            def metadata(path, *args, **kwargs):
                info = original(path, *args, **kwargs)
                if path == leaf:
                    values = list(info)
                    values[4] = uid
                    return os.stat_result(values)
                return info
            with self.subTest(uid=uid), mock.patch.object(Path, 'stat', metadata), \
                    mock.patch.object(Path, 'lstat', lambda path: metadata(path, follow_symlinks=False)):
                if accepted:
                    try:
                        case.helper().identity()
                    except (OSError, ValueError) as error:
                        self.fail(f'allowed executable owner refused: {error}')
                else:
                    with self.assertRaises(ValueError):
                        case.helper().identity()

    def test_noncurrent_worker_or_listener_image_is_unknown(self):
        for role in ('worker', 'listener', 'thread'):
            case = self.fixture()
            self.update(case)
            parent, child = self.pair(case)
            link = (parent if role == 'listener' else child) / 'exe'
            if role == 'thread':
                case.terminal_group(child, thread_state='S')
                link = child / 'task/303/exe'
            else:
                link.unlink()
            link.symlink_to(case.install / 'bin.2.337.0' /
                            ('Runner.Listener' if role == 'listener' else 'Runner.Worker'))
            with self.subTest(role=role):
                self.assert_refused(case)

    def test_layout_is_rechecked_at_scan_end_and_pin_survives_retry(self):
        for name in ('bin', 'externals'):
            case = self.fixture()
            self.update(case)
            module = case.helper()
            original = Path.iterdir
            changed = False
            def enumeration(path):
                nonlocal changed
                if path == case.proc and not changed:
                    changed = True
                    self.update(case, '2.339.0', names=(name,))
                return original(path)
            with self.subTest(name=name), mock.patch.object(Path, 'iterdir', enumeration):
                with self.assertRaisesRegex(ValueError, 'identity changed'):
                    module.workers()
                with self.assertRaisesRegex(ValueError, 'identity changed'):
                    module.workers()

    def test_witness_update_between_scans_cannot_repin_or_publish_progress(self):
        for name in ('bin', 'externals'):
            with self.subTest(name=name):
                case = self.fixture()
                self.update(case)
                shutil.copytree(case.install / (name + '.2.338.0'), case.install / (name + '.2.339.0'))
                witness = case.shared_witness()
                witness.scan_fixture(f"""    if _fixture_attempts == 2:
        link = Path({str(case.install / name)!r})
        link.unlink()
        link.symlink_to({name + '.2.339.0'!r})""", sleeps=3)
                result = witness.run_witness()
                self.assertNotEqual(result.returncode, 0, result.stderr)
                self.assertIn('identity changed', result.stderr)
                self.assertEqual(witness.attempts(), ['1', '2'])
                self.assertTrue((witness.state / 'gap').exists())
                self.assertEqual(witness.notifications(), ['READY=1', 'WATCHDOG=1'])
                self.assertEqual((witness.state / 'scan-progress').read_text(), '1\n10000000000\n')
                self.assertTrue((witness.state / 'observer-active').exists())
                # The service is now failed; the fake systemctl otherwise
                # always reports active with a frozen, still-fresh clock.
                read = witness.run_witness('--read-counter', 'clean-synthetic',
                                           WITNESS_SERVICE_STATE='inactive')
                self.assertNotEqual(read.returncode, 0)
                restarted = witness.run_witness()
                self.assertEqual(restarted.returncode, 0, restarted.stderr)
                self.assertTrue((witness.state / 'gap').exists())
                witness.assert_dirty()

    def test_witness_mid_scan_update_refuses_all_retries_before_ready(self):
        for name in ('bin', 'externals'):
            with self.subTest(name=name):
                case = self.fixture()
                self.update(case)
                shutil.copytree(case.install / (name + '.2.338.0'), case.install / (name + '.2.339.0'))
                helper = case.base / 'worker_identity.py'
                injection = f"""
    changed = Path(__file__).parent / 'update-happened'
    if not changed.exists():
        changed.touch()
        link = Path({str(case.install / name)!r})
        link.unlink()
        link.symlink_to({name + '.2.339.0'!r})
"""
                helper.write_text(helper.read_text().replace('    found = set()', injection + '    found = set()'))
                witness = case.shared_witness()
                witness.scan_fixture()
                result = witness.run_witness()
                self.assertNotEqual(result.returncode, 0, result.stderr)
                self.assertIn('identity changed', result.stderr)
                self.assertEqual(witness.attempts(), ['1'])
                self.assertEqual(witness.notifications(), [])
                self.assertFalse((witness.state / 'scan-progress').exists())
                self.assertTrue((witness.state / 'observer-active').exists())
                self.assertEqual((witness.state / 'jobs-seen').read_text(), '1\n')
                self.assertEqual(witness.assert_dirty().stdout, 'observation-gap\n')

    def test_unknown_probe_alert_does_not_consume_busy_ticks(self):
        case = self.fixture()
        case.worker_pair(wrong_parent=True)
        for mode in ('--status', '--dry-run', '--live', '--live'):
            with self.subTest(mode=mode):
                result, calls = case.case.run_case('identity-fixture', mode=mode)
                self.assertNotEqual(result.returncode, 0, result.stderr)
                self.assertIn('ALERT: Worker probe unknown', result.stderr)
                self.assertIn('ALERT: Worker probe unknown', (case.base / 'events').read_text())
                self.assertFalse((case.case.state / 'dirty-busy').exists())
                self.assertFalse((case.case.state / 'stuck').exists())
                self.assertFalse(any(c[0] in ('shutdown', 'rollback', 'start') for c in calls))
                if mode != '--live':
                    self.assertEqual(case.case.mutations(calls), [])
