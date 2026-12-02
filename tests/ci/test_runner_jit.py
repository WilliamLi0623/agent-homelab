"""JIT source-only regression suite; all GitHub and pct operations are fakes."""
import contextlib
import base64
import datetime
import fcntl
import importlib.util
import io
import json
import os
from pathlib import Path
import stat
import subprocess
import sys
import tempfile
import time
import select
import types
import unittest
from unittest import mock

ROOT = Path(__file__).resolve().parents[2]


def load(name):
    spec = importlib.util.spec_from_file_location(name, ROOT / 'deploy/runner' / (name + '.py'))
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


class JITRegression(unittest.TestCase):
    def test_lost_reply_never_mints_twice(self):
        jit = load('runner_jit')
        with tempfile.TemporaryDirectory() as directory:
            state = jit.Journal(Path(directory), 'synthetic-identity')
            state.begin(1)
            state.save(phase='POST_PENDING')
            api = mock.Mock()
            api.find.return_value = None
            guest = mock.Mock()
            cycle = jit.Cycle(state, api, guest)
            for _ in range(2):
                with self.assertRaises(jit.Refusal):
                    cycle.run(1)
            api.generate.assert_not_called()
            guest.deliver.assert_not_called()
            self.assertEqual(state.record['phase'], 'POST_PENDING')


def settings():
    return dict(app_id=7, installation_id=9, private_key_file='/synthetic-key',
                api_url='https://example.invalid', repository='fixture/repo',
                vmid=241, snapshot='runner-clean', hostname='pve-node',
                runner_dir='/opt/runner', runner_uid=1001,
                persistent_service='runner-test.service',
                reset_lockfile='/var/lib/homelab-runner-reset/runner.lock',
                runner_group_id=1, labels=['self-hosted', 'Linux', 'X64'])


def jit_unit(generation):
    return 'homelab-runner-jit@' + str(generation) + '.service'


def invalid_witness_cases():
    # Wire bytes, including successful-but-invalid responses and failed commands
    # that happen to print a clean-looking value. No real secret is used.
    return [
        ('baseline-mismatch', b'baseline-mismatch\n', 0),
        ('malformed', b'malformed-witness-output\n', 0),
        ('empty', b'', 0),
        ('nonzero-exit', b'0\n', 1),
        ('blank-line', b'\n', 0),
        ('extra-line', b'0\n\n', 0),
        ('multiple-results', b'0\n1\n', 0),
        ('leading-space', b' 0\n', 0),
        ('trailing-space', b'0 \n', 0),
        ('crlf', b'0\r\n', 0),
        ('leading-zero', b'00\n', 0),
        ('signed-zero', b'+0\n', 0),
        ('negative', b'-1\n', 0),
        ('unicode-decimal', '٠\n'.encode(), 0),
        ('non-utf8', b'\xff\n', 0),
        ('out-of-range', b'100000000000000000000\n', 0),
        ('secret-output', b'SyntheticSecretSentinel\n', 0),
    ]


VALID_LXC_CONFIG = 'rootfs: pool:subvol-241-disk-0\nunprivileged: 1\nhostname: pve-node\n'


def lxc_config_cases():
    """Shared inputs for the real resetter validator and the JIT admission path."""
    valid = VALID_LXC_CONFIG
    cases = [
        ('valid', valid, True),
        ('comments-and-empty-lines', '# synthetic fixture\n\n' + valid, True),
        ('blank-separators', valid.replace(': ', ':\t \t'), True),
        ('no-separators', valid.replace(': ', ':'), True),
        ('template-zero', valid + 'template: 0\n', True),
        ('template-empty', valid + 'template:\n', True),
        ('template-blank', valid + 'template: \t\n', True),
        ('duplicate-nonidentity', valid + 'features: nesting=1\nfeatures: nesting=0\n', True),
        ('ordinary-key', valid + 'Feature_1: synthetic:value\n', True),
        ('rootfs-trailing-space', valid.replace('disk-0\n', 'disk-0 \n'), True),
    ]
    for key in ('lxc.mount.entry', 'lxc.cgroup2.devices.allow', 'lxc.cgroup.devices.allow',
                'lxc.hook.pre-start', 'lxc.hook.post-stop', 'odd.key', 'odd-key',
                'odd/key', '_key', '1key', 'key ', ' key', 'kéy', '', 'mp0', 'mp12'):
        cases.append((key or 'empty-key', valid + key + ': /synthetic/shared shared none bind,create=dir 0 0\n', False))
    for name, line in (('missing-colon', 'malformed'), ('whitespace-line', ' \t'),
                       ('indented-comment', ' # comment'), ('odd-line-break', '\vhostname: pve-node')):
        cases.append((name, valid + line + '\n', False))
    for key, value in (('rootfs', 'pool:subvol-241-disk-0'), ('unprivileged', '1'),
                       ('hostname', 'pve-node'), ('template', '0')):
        text = valid + ('template: 0\n' if key == 'template' else '')
        cases.append(('duplicate-' + key, text + key + ': ' + value + '\n', False))
        if key != 'template':
            cases.append(('missing-' + key, valid.replace(key + ': ' + value + '\n', ''), False))
            cases.append(('empty-' + key, valid.replace(key + ': ' + value, key + ':'), False))
    cases.extend([
        ('privileged', valid.replace('unprivileged: 1', 'unprivileged: 0'), False),
        ('unprivileged-trailing-space', valid.replace('unprivileged: 1', 'unprivileged: 1 '), False),
        ('unprivileged-nonblank-separator', valid.replace('unprivileged: 1', 'unprivileged:\v1'), False),
        ('template-one', valid + 'template: 1\n', False),
        ('template-trailing-space', valid + 'template: 0 \n', False),
        ('duplicate-empty-template', valid + 'template:\ntemplate: 0\n', False),
        ('hostname-mismatch', valid.replace('hostname: pve-node', 'hostname: other-node'), False),
        ('hostname-trailing-space', valid.replace('hostname: pve-node', 'hostname: pve-node '), False),
        ('crlf', valid.replace('\n', '\r\n'), False),
    ])
    return cases


class FakeAPI:
    """Injected HTTP transport; no sockets, credential reads or network."""
    now = 1800000000
    secret = 'SyntheticSecretSentinel'

    def __init__(self, jit):
        self.jit, self.calls, self.runner = jit, [], None
        self.post_status, self.token_status, self.delete_status = 201, 201, 204
        self.post_lost, self.delete_lost, self.delete_retained = False, False, False
        self.after_delete = lambda: None
        self.journal = None
        self.extra_list = None
        self.find_unavailable = False

    def transport(self, method, path, auth, body):
        self.calls.append((method, path, body))
        if path.endswith('/access_tokens'):
            if self.token_status != 201:
                raise self.jit.APIError(self.token_status)
            expiry = datetime.datetime.fromtimestamp(self.now + 3600, datetime.timezone.utc)
            return 201, dict(token=self.secret, expires_at=expiry.isoformat())
        if method == 'POST':
            assert self.journal.record['phase'] == 'POST_PENDING'
            disk = json.loads((self.journal.directory / ('generation-' + str(self.journal.record['generation']) + '.json')).read_bytes())
            assert disk['phase'] == 'POST_PENDING', 'POST before durable intent'
            if self.post_status not in (201, 500, 503):
                raise self.jit.APIError(self.post_status)
            self.runner = dict(id=123, name=body['name'], busy=False)
            if self.post_lost:
                raise self.jit.APIError()
            if self.post_status != 201:
                raise self.jit.APIError(self.post_status)
            return 201, {'runner': self.runner.copy(), 'encoded_jit_config': self.secret}
        if method == 'GET':
            if self.find_unavailable:
                raise self.jit.APIError()
            if self.extra_list is not None:
                return 200, self.extra_list
            runners = [self.runner.copy()] if self.runner else []
            return 200, dict(total_count=len(runners), runners=runners)
        if method == 'DELETE':
            assert self.journal.record['phase'] == 'DELETE_PENDING'
            if not self.delete_retained:
                self.runner = None
            self.after_delete()
            if self.delete_lost:
                raise self.jit.APIError()
            return self.delete_status, {}
        raise AssertionError('unexpected API command')

    def count(self, method):
        return sum(m == method and not path.endswith('/access_tokens') for m, path, _ in self.calls)


class FakePct:
    """Exercises the real host Guest adapter's argv and stdin boundaries."""
    def __init__(self, jit):
        self.jit, self.calls, self.boot = jit, [], 'boot-1'
        self.running, self.worker, self.counter = True, False, '0'
        self.exit_ready, self.started, self.received = True, False, False
        self.bad_preflight, self.bad_config, self.fail = False, False, None
        self.current_config = self.snapshot_config = VALID_LXC_CONFIG
        self.stop_exit_ready = True
        self.boot_number = 1
        self.deliveries = []
        self.api = None

    def run(self, argv, payload=None, timeout=30):
        self.calls.append(argv)
        assert argv[0] == 'pct'
        assert argv[2] == '241'
        action = argv[1]
        if self.fail == action:
            raise self.jit.Refusal('synthetic command failure')
        if action == 'config':
            root = self.snapshot_config if '--snapshot' in argv else self.current_config
            return (root + ('mp0: synthetic\n' if self.bad_config else '')).encode()
        if action == 'status':
            return b'status: running\n' if self.running else b'status: stopped\n'
        if action == 'shutdown':
            self.running = False
            return b''
        if action == 'rollback':
            assert not self.running
            self.counter, self.received, self.started = '0', False, False
            return b''
        if action == 'start':
            self.boot_number += 1
            self.boot = 'boot-' + str(self.boot_number)
            self.running = True
            return b''
        assert action == 'exec' and argv[3] == '--'
        if 'job-witness.sh' in argv[4]:
            return self.counter.encode()
        if argv[4] == '/bin/bash':
            if self.worker:
                raise self.jit.Refusal('Worker present or unknown')
            return b'absent'
        if argv[4] == 'systemctl':
            if argv[5] == 'start':
                assert self.received
                self.started, self.counter = True, '1'
                if self.fail == 'unit-start':
                    raise self.jit.Refusal('unit start outcome unknown')
            elif argv[5] == 'stop':
                assert self.api.runner is None, 'stop before DELETE read-back'
                self.exit_ready = self.stop_exit_ready
            else:
                raise AssertionError('unexpected systemctl command')
            return b''
        assert argv[4:7] == ['python3', '-I', '-S']
        action = argv[8]
        if action == 'preflight':
            if self.bad_preflight:
                raise self.jit.Refusal('preflight refused')
            cfg = settings()
            return json.dumps(dict(boot_id=self.boot, persistent_service=cfg['persistent_service'],
                                   runner_dir=cfg['runner_dir'], runner_uid=cfg['runner_uid'])).encode()
        if action == 'receive':
            assert payload == FakeAPI.secret.encode()
            self.deliveries.append(payload)
            self.received = True
            if self.fail == 'receive':
                raise self.jit.Refusal('delivery outcome unknown')
            return b''
        if action == 'status':
            if self.fail == 'exit-readback':
                raise self.jit.Refusal('synthetic exit readback unavailable')
            return json.dumps(dict(boot_id=self.boot, exited=self.started and self.exit_ready)).encode()
        raise AssertionError('unexpected guest helper command')


class CycleTests(unittest.TestCase):
    def setUp(self):
        self.jit = load('runner_jit')
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.base = Path(self.temp.name)
        self.reset = self.base / 'reset'
        self.reset.mkdir()
        self.state = self.base / 'state'
        self.state.mkdir()
        self.jit.RESET_STATE = self.reset
        self.journal = self.jit.Journal(self.state, 'synthetic-identity')
        self.http = FakeAPI(self.jit)
        self.http.journal = self.journal
        self.signer = mock.Mock(return_value=b'synthetic-signature')
        self.cfg = settings()
        key = self.base / 'synthetic-key'
        key.write_bytes(b'synthetic-key-content')
        self.cfg['private_key_file'] = str(key)
        self.api = self.jit.GitHub(self.cfg, self.http.transport, self.signer, lambda: self.http.now)
        self.pct = FakePct(self.jit)
        self.pct.api = self.http
        self.guest = self.jit.Guest(settings(), self.pct.run, lambda _: None)
        self.cycle = self.jit.Cycle(self.journal, self.api, self.guest, lambda _: None)

    def phase(self, phase, **extra):
        self.journal.begin(1)
        self.journal.save(phase=phase, boot=self.pct.boot, runner_id=123, **extra)

    def restart(self):
        # Keep only the fake external platform and persisted files, not the old
        # Journal record, Cycle, Guest adapter or installation-token cache.
        self.journal = self.jit.Journal(self.state, 'synthetic-identity')
        self.http.journal = self.journal
        self.api = self.jit.GitHub(self.cfg, self.http.transport, self.signer, lambda: self.http.now)
        self.guest = self.jit.Guest(self.cfg, self.pct.run, lambda _: None)
        self.cycle = self.jit.Cycle(self.journal, self.api, self.guest, lambda _: None)
        self.assertIsNone(self.journal.record)

    def assert_no_mint(self):
        self.assertEqual(self.http.count('POST'), 0)
        self.assertFalse(self.pct.deliveries)

    def test_normal_cycle_resets_on_exit_cleans_orphan_and_reruns_idempotently(self):
        self.cycle.run(1)
        self.assertEqual(self.journal.record['phase'], 'COMPLETE')
        self.assertEqual(self.journal.record['name'], 'homelab-runner-g1')
        self.assertEqual(self.http.count('POST'), 1)
        self.assertEqual(self.http.count('DELETE'), 1)
        before = len(self.http.calls), len(self.pct.calls)
        self.cycle.run(1)
        self.assertEqual(before, (len(self.http.calls), len(self.pct.calls)))
        self.cycle.run(2)
        self.assertEqual(self.journal.record['name'], 'homelab-runner-g2')
        self.assertEqual(self.http.count('POST'), 2)
        # One initial bootstrap, then exactly one exit-triggered reset per job.
        self.assertEqual(sum(c[1] == 'rollback' for c in self.pct.calls), 3)

    def test_server_auto_deregistration_requires_no_delete(self):
        self.phase('EXITED')
        self.cycle.run(1)
        self.assertEqual(self.journal.record['phase'], 'COMPLETE')
        self.assertEqual(self.http.count('DELETE'), 0)

    def test_lost_post_reply_or_5xx_reads_back_and_deletes_orphan(self):
        for status in (201, 500, 503):
            with self.subTest(status=status):
                self.setUp()
                self.http.post_status = status
                self.http.post_lost = status == 201
                self.cycle.run(1)
                self.assertEqual(self.journal.record['phase'], 'COMPLETE')
                self.assertEqual(self.http.count('POST'), 1)
                self.assertEqual(self.http.count('DELETE'), 1)
                self.assertFalse(self.pct.deliveries)
                self.cycle.run(1)
                self.assertEqual(self.http.count('POST'), 1)

    def test_lost_post_absent_remains_unknown_across_restart_and_blocks_new_generation(self):
        self.phase('POST_PENDING')
        for n in (1, 1, 2):
            self.restart()
            with self.assertRaises(self.jit.Refusal):
                self.cycle.run(n)
            self.assertEqual(json.loads((self.state / 'generation-1.json').read_bytes())['phase'], 'POST_PENDING')
        self.assert_no_mint()
        self.assertEqual(self.http.count('DELETE'), 0)

    def test_fresh_restart_recovers_post_pending_orphan_without_minting(self):
        self.phase('POST_PENDING')
        self.http.runner = dict(id=123, name='homelab-runner-g1', busy=False)
        self.restart()
        self.cycle.run(1)
        self.assertEqual(self.journal.record['phase'], 'COMPLETE')
        self.assert_no_mint()
        self.assertEqual(self.http.count('DELETE'), 1)

    def test_crash_after_successful_post_before_id_persistence_never_remints(self):
        class Crash(BaseException):
            pass
        save = self.journal.save
        def crash_before_id(**fields):
            if fields.get('phase') == 'REGISTERED':
                raise Crash()
            save(**fields)
        with mock.patch.object(self.journal, 'save', side_effect=crash_before_id):
            with self.assertRaises(Crash):
                self.cycle.run(1)
        record = json.loads((self.state / 'generation-1.json').read_bytes())
        self.assertEqual(record['phase'], 'POST_PENDING')
        self.assertNotIn('runner_id', record)
        self.assertIsNotNone(self.http.runner)
        self.assertEqual(self.http.count('POST'), 1)
        for _ in range(2):
            self.restart()
            self.cycle.run(1)
            self.assertEqual(self.journal.record['phase'], 'COMPLETE')
        self.assertEqual(self.http.count('POST'), 1)
        self.assertEqual(self.http.count('DELETE'), 1)
        self.assertFalse(self.pct.deliveries)

    def test_401_403_409_429_are_latched_with_no_retry(self):
        for status in (401, 403, 409, 429):
            with self.subTest(status=status):
                self.setUp()
                self.http.post_status = status
                with self.assertRaises(self.jit.Refusal):
                    self.cycle.run(1)
                self.assertEqual(self.journal.record['phase'], 'REJECTED')
                before = len(self.http.calls)
                with self.assertRaises(self.jit.Refusal):
                    self.cycle.run(1)
                self.assertEqual(len(self.http.calls), before)
                self.assertEqual(self.http.count('POST'), 1)

    def test_token_401_or_403_latches_before_jit_post(self):
        for status in (401, 403):
            with self.subTest(status=status):
                self.setUp()
                self.http.token_status = status
                for _ in range(2):
                    with self.assertRaises(self.jit.Refusal):
                        self.cycle.run(1)
                self.assertEqual(len(self.http.calls), 1)
                self.assertEqual(self.journal.record['phase'], 'REJECTED')
                self.assert_no_mint()

    def test_latches_refuse_before_any_pct_or_api_call(self):
        for name in ('pending', 'stuck', 'admission-veto', 'bootstrap-pending'):
            latch = self.reset / name
            latch.touch()
            with self.assertRaises(self.jit.Refusal):
                self.cycle.run(1)
            self.assertFalse(self.http.calls)
            self.assertFalse(self.pct.calls)
            latch.unlink()

    def test_worker_dirty_gap_inactive_unit_and_target_preconditions(self):
        for field, value in (('worker', True), ('counter', '1'), ('counter', 'observation-gap'),
                             ('running', False), ('bad_preflight', True), ('bad_config', True)):
            with self.subTest(field=field, value=value):
                self.setUp()
                setattr(self.pct, field, value)
                with self.assertRaises(self.jit.Refusal):
                    self.cycle.run(1)
                self.assert_no_mint()
                self.assertFalse(any(c[1] in ('shutdown', 'rollback', 'start') for c in self.pct.calls))

    def test_config_fence_refuses_invalid_current_and_snapshot_before_any_post(self):
        for name, raw, accepted in lxc_config_cases():
            if accepted:
                continue
            for side in ('current_config', 'snapshot_config'):
                with self.subTest(case=name, side=side):
                    self.setUp()
                    setattr(self.pct, side, raw)
                    with self.assertRaises(self.jit.Refusal):
                        self.cycle.run(1)
                    self.assertFalse(self.http.calls, 'config refusal must precede even the token POST')
                    self.assertFalse(any(c[1] in ('shutdown', 'rollback', 'start') for c in self.pct.calls))

    def test_config_fence_accepts_valid_controls(self):
        for name, raw, accepted in lxc_config_cases():
            if not accepted:
                continue
            with self.subTest(case=name):
                self.setUp()
                self.pct.current_config = self.pct.snapshot_config = raw
                self.cycle.run(1)
                self.assertEqual(self.journal.record['phase'], 'COMPLETE')
                self.assertEqual(self.http.count('POST'), 1)

    def test_config_validator_matches_real_reset_function(self):
        source = (ROOT / 'deploy/runner/runner-reset.sh').read_text()
        # Extract only this real function: sourcing the script would run its live
        # entrypoint. Fixtures are arguments, never interpolated shell code.
        start = source.index('validate_config() {\n')
        end = source.index('\n}\n', start) + len('\n}\n')
        harness = ('set -euo pipefail\nrefuse() { exit 1; }\nEXPECT_HOSTNAME=$1\n'
                   + source[start:end] + '\nvalidate_config "$2" "$3"\n')
        for name, raw, accepted in lxc_config_cases():
            for label in ('current', 'snapshot'):
                with self.subTest(case=name, label=label):
                    result = subprocess.run(['bash', '-p', '-c', harness, 'config-parity',
                                             self.cfg['hostname'], raw, label],
                                            stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                                            env={**os.environ, 'LC_ALL': 'C'}, timeout=5)
                    self.assertIn(result.returncode, (0, 1), result.stderr.decode())
                    self.assertEqual(result.returncode == 0, accepted, 'Bash fixture expectation')
                    self.pct.current_config = self.pct.snapshot_config = raw
                    try:
                        self.guest.target()
                    except self.jit.Refusal:
                        python_accepted = False
                    else:
                        python_accepted = True
                    self.assertEqual(python_accepted, result.returncode == 0, 'Python/Bash parity')

    def test_post_cleanup_delete_lost_reply_404_and_retained_entry(self):
        for lost, retained, status in ((True, False, 204), (False, False, 404), (True, True, 204), (False, True, 404)):
            with self.subTest(lost=lost, retained=retained, status=status):
                self.setUp()
                self.http.delete_lost, self.http.delete_retained, self.http.delete_status = lost, retained, status
                if retained:
                    for _ in range(2):
                        with self.assertRaises(self.jit.Refusal):
                            self.cycle.run(1)
                    self.assertEqual(self.journal.record['phase'], 'DELETE_PENDING')
                else:
                    self.cycle.run(1)
                    self.assertEqual(self.journal.record['phase'], 'COMPLETE')
                self.assertEqual(self.http.count('DELETE'), 1)
                self.assertEqual(self.http.count('POST'), 1)

    def test_delete_id_mismatch_or_remote_busy_refuses(self):
        for runner in (dict(id=999, name='homelab-runner-g1', busy=False),
                       dict(id=123, name='homelab-runner-g1', busy=True)):
            self.setUp()
            self.phase('CLEANUP', reset_boot=self.pct.boot)
            self.http.runner = runner
            with self.assertRaises(self.jit.Refusal):
                self.cycle.run(1)
            self.assertEqual(self.http.count('DELETE'), 0)
            self.assert_no_mint()

    def test_delete_readback_failure_survives_restart_without_repeating_delete(self):
        for lost in (False, True):
            for retained in (False, True):
                with self.subTest(lost=lost, retained=retained):
                    self.setUp()
                    self.http.delete_lost, self.http.delete_retained = lost, retained
                    self.http.after_delete = lambda: setattr(self.http, 'find_unavailable', True)
                    with self.assertRaises(self.jit.APIError):
                        self.cycle.run(1)
                    self.assertEqual(self.journal.record['phase'], 'DELETE_PENDING')
                    self.restart()
                    with self.assertRaises(self.jit.APIError):
                        self.cycle.run(1)
                    self.http.find_unavailable = False
                    self.restart()
                    if retained:
                        with self.assertRaises(self.jit.Refusal):
                            self.cycle.run(1)
                        self.assertEqual(self.journal.record['phase'], 'DELETE_PENDING')
                    else:
                        self.cycle.run(1)
                        self.assertEqual(self.journal.record['phase'], 'COMPLETE')
                    self.assertEqual(self.http.count('DELETE'), 1)
                    self.assertEqual(self.http.count('POST'), 1)

    def test_stop_idle_deletes_and_reads_absence_before_stop(self):
        self.phase('RUNNING')
        self.pct.started = True
        self.http.runner = dict(id=123, name='homelab-runner-g1', busy=False)
        self.cycle.run(1, stop_idle=True)
        self.assertEqual(self.journal.record['phase'], 'COMPLETE')
        self.assertEqual(self.http.count('DELETE'), 1)
        self.assertTrue(any(c[4:6] == ['systemctl', 'stop'] for c in self.pct.calls))

    def assert_unconfirmed_stop_is_latched(self, failure):
        self.phase('RUNNING')
        self.pct.started = True
        self.http.runner = dict(id=123, name='homelab-runner-g1', busy=False)
        if failure == 'false':
            self.pct.stop_exit_ready = False
        elif failure == 'unavailable':
            self.pct.fail = 'exit-readback'
        elif failure == 'reboot':
            self.pct.boot = 'unexpected-boot'
        else:
            self.fail('unknown fixture')
        with self.assertRaises(self.jit.Refusal):
            self.cycle.run(1, stop_idle=True)
        self.assertEqual(self.http.count('DELETE'), 1)
        self.assertEqual(sum(c[4:6] == ['systemctl', 'stop'] for c in self.pct.calls), 1)
        record_path = self.state / 'generation-1.json'
        record = json.loads(record_path.read_bytes())
        # Separate subtests keep the restart assertion running even if a mutant
        # persists EXITED early: both the on-disk authority and its use are tested.
        with self.subTest(evidence='first invocation'):
            self.assertNotEqual(record['phase'], 'EXITED')
            self.assertEqual(record['phase'], 'STOP_UNCONFIRMED')
            self.assertNotIn('EXITED', [event['phase'] for event in record['events']])
            self.assertFalse(any(c[1] in ('shutdown', 'rollback', 'start') for c in self.pct.calls))
        # Even a later healthy-looking probe cannot silently clear the latch.
        self.pct.fail = None
        self.pct.exit_ready = True
        before = list(self.http.calls), list(self.pct.calls), record_path.read_bytes()
        for generation, stop_idle in ((1, False), (1, True), (2, False)):
            with self.subTest(restart_generation=generation, stop_idle=stop_idle):
                self.restart()
                with self.assertRaises(self.jit.Refusal):
                    self.cycle.run(generation, stop_idle=stop_idle)
                self.assertEqual((self.http.calls, self.pct.calls, record_path.read_bytes()), before,
                                 'fresh invocation must not progress, POST, DELETE, stop or reset')

    def test_stop_idle_false_readback_latches_across_fresh_restart(self):
        self.assert_unconfirmed_stop_is_latched('false')

    def test_stop_idle_unavailable_readback_latches_across_fresh_restart(self):
        self.assert_unconfirmed_stop_is_latched('unavailable')

    def test_stop_idle_changed_boot_latches_across_fresh_restart(self):
        self.assert_unconfirmed_stop_is_latched('reboot')

    def test_stop_idle_cannot_create_a_new_generation(self):
        with self.assertRaises(self.jit.Refusal):
            self.cycle.run(1, stop_idle=True)
        self.assert_no_mint()
        self.assertFalse(any(c[1] in ('shutdown', 'rollback', 'start') for c in self.pct.calls))

    def test_delete_vs_assignment_race_never_stops_busy_runner(self):
        self.phase('RUNNING')
        self.pct.started = True
        self.http.runner = dict(id=123, name='homelab-runner-g1', busy=False)
        self.http.after_delete = lambda: setattr(self.pct, 'worker', True)
        with self.assertRaises(self.jit.Refusal):
            self.cycle.run(1, stop_idle=True)
        self.assertEqual(self.journal.record['phase'], 'REMOTE_ABSENT')
        self.assertFalse(any(c[1] in ('shutdown', 'rollback') or c[4:6] == ['systemctl', 'stop'] for c in self.pct.calls))

    def test_lost_delivery_start_or_reset_reply_is_not_replayed(self):
        for fail, phase in (('receive', 'DELIVERY_PENDING'), ('unit-start', 'START_PENDING'),
                            ('shutdown', 'SHUTDOWN_PENDING'), ('rollback', 'ROLLBACK_PENDING'), ('start', 'BOOT_PENDING')):
            with self.subTest(fail=fail):
                self.setUp()
                self.pct.fail = fail
                with self.assertRaises(self.jit.Refusal):
                    self.cycle.run(1)
                self.assertEqual(self.journal.record['phase'], phase)
                before = len(self.pct.calls), self.http.count('POST')
                with self.assertRaises(self.jit.Refusal):
                    self.cycle.run(1)
                self.assertEqual(before, (len(self.pct.calls), self.http.count('POST')))

    def test_crash_after_id_record_before_start_discards_config_and_removes_orphan(self):
        for phase in ('REGISTERED', 'DELIVERED'):
            self.setUp()
            self.phase(phase)
            self.http.runner = dict(id=123, name='homelab-runner-g1', busy=False)
            self.cycle.run(1)
            self.assert_no_mint()
            self.assertEqual(self.journal.record['phase'], 'COMPLETE')
            self.assertEqual(self.http.count('DELETE'), 1)
            self.assertFalse(any(c[4:6] == ['systemctl', 'start'] for c in self.pct.calls))

    def test_unit_exit_is_trigger_not_idle_or_witness_gap(self):
        self.phase('RUNNING')
        self.pct.started, self.pct.exit_ready = True, False
        self.pct.counter = 'observation-gap'
        sleeps = []
        def sleep(_):
            self.assertFalse(any(c[1] == 'shutdown' for c in self.pct.calls))
            sleeps.append(1)
            self.pct.exit_ready = True
        self.cycle.sleep = sleep
        self.cycle.run(1)
        self.assertEqual(sleeps, [1])
        self.assertEqual(self.journal.record['phase'], 'COMPLETE')

    def test_multiple_job_witness_latches_without_reset(self):
        self.phase('EXITED')
        self.pct.counter = '2'
        with self.assertRaises(self.jit.Refusal):
            self.cycle.run(1)
        self.assertFalse(any(c[1] == 'shutdown' for c in self.pct.calls))
        self.assertEqual(self.journal.record['status'], 'witness-multiple-jobs')
        self.pct.counter = '0'
        with self.assertRaises(self.jit.Refusal):
            self.cycle.run(1)
        self.assertFalse(any(c[1] == 'shutdown' for c in self.pct.calls))
        self.assertEqual(self.journal.record['status'], 'witness-multiple-jobs')

    def assert_witness_refusal_is_durable(self, stage, raw, returncode=0):
        if stage not in ('normal-start', 'NEW', 'post-boot', 'bootstrap-reset'):
            self.phase(stage if stage != 'idle' else 'RUNNING')
            self.pct.started = stage in ('RUNNING', 'idle')
            if stage in ('POST_PENDING', 'REGISTERED', 'DELIVERED', 'ORPHAN', 'idle'):
                self.http.runner = dict(id=123, name='homelab-runner-g1', busy=False)
        reads, observed = 0, []
        def run(argv, payload=None, timeout=30):
            nonlocal reads
            if len(argv) > 4 and argv[4].endswith('/job-witness.sh'):
                reads += 1
                inject = (self.pct.started if stage == 'normal-start' else
                          self.pct.boot_number > 1 if stage == 'post-boot' else
                          reads == 2 if stage == 'bootstrap-reset' else True)
                if inject:
                    observed.append(len(self.pct.calls))
                    self.pct.calls.append(argv)
                    # Exercise command()'s actual exit-status check as well as
                    # Guest's parser, without spawning pct or a real witness.
                    result = subprocess.CompletedProcess(argv, returncode, raw)
                    with mock.patch.object(self.jit.subprocess, 'run', return_value=result):
                        return self.jit.command(argv, payload, timeout)
            return self.pct.run(argv, payload, timeout)
        self.guest.run = run
        with self.assertRaises(self.jit.Refusal) as caught:
            self.cycle.run(1, stop_idle=stage == 'idle')
        self.assertEqual(len(observed), 1, 'invalid evidence must not be polled away')
        record_path = self.state / 'generation-1.json'
        record = json.loads(record_path.read_bytes())
        self.assertEqual(record['phase'], 'HALTED')
        expected = ('witness-unavailable' if returncode else
                    'witness-baseline-mismatch' if raw == b'baseline-mismatch\n' else
                    'witness-multiple-jobs' if raw in (b'2\n', b'99999999999999999999\n') else
                    'witness-not-clean' if raw in (b'1\n', b'observation-gap\n') else
                    'witness-invalid-output')
        self.assertEqual(record['status'], expected)
        self.assertNotIn('COMPLETE', [event['phase'] for event in record['events']])
        for operation in ('shutdown', 'rollback', 'start'):
            self.assertEqual(sum(c[1] == operation for c in self.pct.calls),
                             int(stage in ('normal-start', 'post-boot')),
                             'only the initial valid bootstrap may have reset before refusal')
        self.assertFalse(any(c[1] in ('shutdown', 'rollback', 'start')
                             for c in self.pct.calls[observed[0]:]))
        self.assertEqual(self.http.count('POST'), int(stage == 'normal-start'))
        if stage in ('NEW', 'READY', 'bootstrap-reset', 'post-boot'):
            self.assertFalse(self.http.calls)
        self.assertNotIn(FakeAPI.secret, record_path.read_text() + str(caught.exception))
        # Discard every host object/cache; the platform now looks healthy. The
        # retained refusal must still prohibit both reconciliation and N+1.
        self.pct.counter = '0'
        before = list(self.http.calls), list(self.pct.calls), record_path.read_bytes()
        for generation, stop_idle in ((1, False), (1, True), (2, False)):
            self.restart()
            with self.assertRaises(self.jit.Refusal):
                self.cycle.run(generation, stop_idle=stop_idle)
            self.assertEqual((self.http.calls, self.pct.calls, record_path.read_bytes()), before)
        self.assertFalse((self.state / 'generation-2.json').exists())

    def check_invalid_witness_stages(self, *stages):
        for stage in stages:
            for name, raw, returncode in invalid_witness_cases():
                with self.subTest(stage=stage, response=name):
                    self.setUp()
                    self.assert_witness_refusal_is_durable(stage, raw, returncode)

    def test_invalid_witness_after_listener_exit_latches_across_restart(self):
        self.check_invalid_witness_stages('normal-start', 'RUNNING', 'EXITED')

    def test_invalid_witness_orphan_recovery_latches_across_restart(self):
        self.check_invalid_witness_stages('POST_PENDING', 'REGISTERED', 'DELIVERED', 'ORPHAN')

    def test_invalid_witness_idle_stop_latches_across_restart(self):
        self.check_invalid_witness_stages('idle')

    def test_invalid_witness_pre_mint_latches_across_restart(self):
        self.check_invalid_witness_stages('NEW', 'READY')

    def test_invalid_witness_bootstrap_reset_latches_across_restart(self):
        self.check_invalid_witness_stages('bootstrap-reset')

    def test_invalid_witness_after_boot_is_not_retried_or_completed(self):
        self.check_invalid_witness_stages('post-boot')

    def test_pre_mint_accepts_only_zero_and_latches_dirty_or_gap(self):
        for stage in ('NEW', 'READY', 'post-boot'):
            for raw in (b'1\n', b'2\n', b'99999999999999999999\n', b'observation-gap\n'):
                with self.subTest(stage=stage, response=raw):
                    self.setUp()
                    self.assert_witness_refusal_is_durable(stage, raw)

    def test_witness_reset_positive_controls_and_multiple_job_latch(self):
        for stage in ('RUNNING', 'ORPHAN', 'idle'):
            for value in ('0', '1', 'observation-gap', '2', '99999999999999999999'):
                with self.subTest(stage=stage, response=value):
                    self.setUp()
                    if value in ('2', '99999999999999999999'):
                        self.assert_witness_refusal_is_durable(stage, (value + '\n').encode())
                        continue
                    self.phase(stage if stage != 'idle' else 'RUNNING')
                    self.pct.started = stage in ('RUNNING', 'idle')
                    self.pct.counter = value + '\n'
                    try:
                        self.cycle.run(1, stop_idle=stage == 'idle')
                    except self.jit.Refusal:
                        self.fail('recognised reset result was refused')
                    self.assertEqual(self.journal.record['phase'], 'COMPLETE')
                    self.assertEqual(sum(c[1] == 'rollback' for c in self.pct.calls), 1)
                    self.assert_no_mint()

    def test_no_secret_in_output_state_or_command_arguments(self):
        out, err = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            self.cycle.run(1)
        observed = out.getvalue() + err.getvalue() + str(self.pct.calls)
        observed += ''.join(p.read_text() for p in self.state.iterdir())
        self.assertNotIn(self.http.secret, observed)
        self.assertNotIn('synthetic-signature', observed)
        self.assertNotIn(self.cfg['private_key_file'], observed)
        self.assertEqual(self.pct.deliveries, [self.http.secret.encode()])

    def test_jwt_is_signed_via_stdin_and_token_request_is_scoped(self):
        self.api.authorize()
        argv, signing = self.signer.call_args.args
        self.assertEqual(argv[:4], ['openssl', 'dgst', '-sha256', '-sign'])
        header, claims = signing.decode().split('.')
        decode = lambda x: json.loads(base64.urlsafe_b64decode(x + '=' * (-len(x) % 4)))
        self.assertEqual(decode(header)['alg'], 'RS256')
        self.assertEqual(decode(claims)['iss'], '7')
        self.assertLessEqual(decode(claims)['exp'] - decode(claims)['iat'], 600)
        self.assertEqual(self.http.calls[0][2], {'repositories': ['repo'], 'permissions': {'administration': 'write'}})
        self.api.authorize()
        self.assertEqual(len(self.http.calls), 1)
        self.http.now += 3600
        self.api.authorize()
        self.assertEqual(len(self.http.calls), 2)

    def test_list_rejects_duplicates_truncation_wrong_name_and_untyped_busy(self):
        for result in (dict(total_count=2, runners=[]), dict(total_count=1, runners=[]),
                       dict(total_count=1, runners=[dict(id=123, name='other', busy=False)]),
                       dict(total_count=1, runners=[dict(id=123, name='homelab-runner-g1', busy=0)])):
            self.http.extra_list = result
            with self.assertRaises(self.jit.APIError):
                self.api.find('homelab-runner-g1')

    def test_existing_name_conflict_is_not_adopted(self):
        self.http.runner = dict(id=456, name='homelab-runner-g1', busy=False)
        with self.assertRaises(self.jit.Refusal):
            self.cycle.run(1)
        self.assertEqual(self.journal.record['phase'], 'REJECTED')
        self.assertEqual(self.http.count('DELETE'), 0)
        self.assert_no_mint()

    def test_fsync_failure_before_post_submits_nothing(self):
        self.phase('READY')
        fsync = self.jit.os.fsync
        def failure(fd):
            if self.journal.record['phase'] == 'POST_PENDING':
                raise OSError('synthetic disk error')
            fsync(fd)
        with mock.patch.object(self.jit.os, 'fsync', side_effect=failure):
            with self.assertRaises(OSError):
                self.cycle.run(1)
        self.assert_no_mint()

    def test_post_intent_sync_order_and_directory_sync_failure(self):
        for fail_directory in (False, True):
            with self.subTest(fail_directory=fail_directory):
                self.setUp()
                self.phase('READY')
                events = []
                fsync, replace, transport = self.jit.os.fsync, self.jit.os.replace, self.api.transport
                def sync(fd):
                    if self.journal.record['phase'] == 'POST_PENDING':
                        directory = stat.S_ISDIR(os.fstat(fd).st_mode)
                        events.append('directory-fsync' if directory else 'file-fsync')
                        if directory and fail_directory:
                            raise OSError('synthetic directory sync failure')
                    fsync(fd)
                def rename(source, destination):
                    if self.journal.record['phase'] == 'POST_PENDING':
                        events.append('replace')
                    replace(source, destination)
                def post(method, path, auth, body):
                    if method == 'POST' and path.endswith('/generate-jitconfig'):
                        events.append('POST')
                        self.assertEqual(events, ['file-fsync', 'replace', 'directory-fsync', 'POST'])
                    return transport(method, path, auth, body)
                self.api.transport = post
                with mock.patch.object(self.jit.os, 'fsync', side_effect=sync), \
                        mock.patch.object(self.jit.os, 'replace', side_effect=rename):
                    if fail_directory:
                        with self.assertRaises(OSError):
                            self.cycle.run(1)
                        self.assert_no_mint()
                        self.assertEqual(events, ['file-fsync', 'replace', 'directory-fsync'])
                    else:
                        self.cycle.run(1)
                        self.assertEqual(self.http.count('POST'), 1)
                        self.assertEqual(events, ['file-fsync', 'replace', 'directory-fsync', 'POST'])

    def test_damaged_generation_or_identity_cannot_renew_authority(self):
        for raw in ('{}', '{"generation":1}', '{"generation":1,"generation":1}'):
            with self.subTest(raw=raw):
                (self.state / 'generation-1.json').write_text(raw)
                with self.assertRaises(self.jit.Refusal):
                    self.cycle.run(1)
                self.assert_no_mint()

    def test_timeout_and_reboot_never_reset_a_running_listener(self):
        self.phase('RUNNING')
        self.pct.started, self.pct.exit_ready = True, False
        times = iter((0, 3301))
        self.cycle.clock = lambda: next(times)
        with self.assertRaises(self.jit.Refusal):
            self.cycle.run(1)
        self.assertEqual(self.journal.record['status'], 'listener-timeout-no-automatic-stop')
        self.pct.boot = 'unexpected-boot'
        self.cycle.clock = lambda: 0
        with self.assertRaises(self.jit.Refusal):
            self.cycle.run(1)
        self.assertFalse(any(c[1] == 'shutdown' for c in self.pct.calls))

    def test_api_transport_redacts_error_body_and_refuses_redirect(self):
        import urllib.error
        error = urllib.error.HTTPError('https://example.invalid', 403, FakeAPI.secret,
                                       {}, io.BytesIO(FakeAPI.secret.encode()))
        with mock.patch.object(self.jit.urllib.request, 'build_opener') as builder:
            builder.return_value.open.side_effect = error
            with self.assertRaises(self.jit.APIError) as caught:
                self.api.http('POST', '/synthetic', FakeAPI.secret, {})
            self.assertEqual(caught.exception.status, 403)
            self.assertNotIn(FakeAPI.secret, str(caught.exception))
            self.assertEqual(builder.return_value.open.call_count, 1)
        self.assertIsNone(self.jit.NoRedirect().redirect_request(None, None, 307, '', {}, 'https://example.invalid/elsewhere'))

    def test_child_output_timeout_and_cli_exception_do_not_leak_to_journal(self):
        # A real child process represents an injected command, never pct or API.
        journal = self.base / 'synthetic-journal.log'
        child = 'import sys; value=sys.stdin.read(); print(value); print(value, file=sys.stderr); sys.exit(1)'
        with journal.open('w') as sink, contextlib.redirect_stdout(sink), contextlib.redirect_stderr(sink):
            with self.assertRaises(self.jit.Refusal):
                self.jit.command([sys.executable, '-c', child], FakeAPI.secret.encode())
            with mock.patch.object(self.jit.subprocess, 'run', side_effect=subprocess.TimeoutExpired(
                    'synthetic', 1, output=FakeAPI.secret, stderr=FakeAPI.secret)):
                with self.assertRaises(self.jit.Refusal) as caught:
                    self.jit.command(['synthetic'])
                self.assertNotIn(FakeAPI.secret, str(caught.exception))
            with mock.patch.object(self.jit.os, 'geteuid', return_value=0), \
                    mock.patch.object(self.jit.resource, 'setrlimit'), \
                    mock.patch.object(self.jit.os, 'umask'), \
                    mock.patch.object(self.jit, 'config', side_effect=ValueError(FakeAPI.secret)):
                self.assertEqual(self.jit.main(['--config', '/synthetic-config', '--generation', '1']), 1)
        self.assertNotIn(FakeAPI.secret, journal.read_text())

    def test_config_refuses_wrong_target_unknown_keys_and_insecure_origin(self):
        target = self.base / 'jit.json'
        for key, value in (('vmid', 101), ('vmid', 210), ('vmid', 3000), ('vmid', 3990),
                           ('vmid', 4000), ('api_url', 'http://example.invalid'),
                           ('api_url', 'https://fixture@example.invalid'),
                           ('runner_uid', True), ('labels', ['self-hosted']),
                           ('unexpected', 'setting')):
            cfg = settings()
            cfg[key] = value
            target.write_text(json.dumps(cfg))
            with self.subTest(key=key, value=value), mock.patch.object(self.jit, 'trusted'), \
                    mock.patch.object(Path, 'exists', return_value=False):
                with self.assertRaises(self.jit.Refusal):
                    self.jit.config(target)
        with self.assertRaises(self.jit.Refusal):
            self.jit.config(self.base / 'reset.conf')

    def test_config_and_key_require_exact_0600(self):
        target = self.base / 'jit.json'
        target.write_text(json.dumps(settings()))
        with mock.patch.object(self.jit, 'trusted') as trusted, mock.patch.object(Path, 'exists', return_value=False):
            self.assertEqual(self.jit.config(target), settings())
        self.assertEqual(trusted.call_args_list, [mock.call(target, 0o600), mock.call('/synthetic-key', 0o600)])
        # Real non-root file and symlink must fail the production trust guard.
        with self.assertRaises(self.jit.Refusal):
            self.jit.trusted(target, 0o600)
        link = self.base / 'link'
        link.symlink_to(target)
        with self.assertRaises(self.jit.Refusal):
            self.jit.trusted(link, 0o600)


class WitnessProtocolTests(unittest.TestCase):
    def test_real_witness_and_resetter_result_parity(self):
        import test_runner_hardening as hardening
        jit = load('runner_jit')
        fixture = hardening.WitnessBehavior()
        self.addCleanup(fixture.doCleanups)
        fixture.setUp()
        source = (ROOT / 'deploy/runner/runner-reset.sh').read_text()
        start = source.index('dirty_state() {\n')
        end = source.index('\n}\n', start) + len('\n}\n')
        mismatch_guard = next(line for line in source.splitlines()
                              if line.startswith('[[ $dirty != mismatch ]]'))
        # Execute the real classifier AND its mismatch refusal. No live shell
        # entrypoint is sourced; timeout/pct/log/admission are synthetic inputs.
        harness = ('set -euo pipefail\nVMID=241\nSNAPSHOT=clean-synthetic\n'
                   'wire=$1; rc=$2; authorized=$3\n'
                   'timeout() { printf "%s" "$wire"; return "$rc"; }\n'
                   'log() { :; }\nrefuse() { exit 1; }\n'
                   'admission_authorized() { [[ $authorized == yes ]]; }\n'
                   + source[start:end] + '\ndirty=$(dirty_state)\nprintf "%s" "$dirty"\n'
                   + mismatch_guard + '\n')
        # These fixtures execute the shipped witness Python body via the
        # existing isolated state/clock/systemctl harness, not a duplicate model.
        cases = [
            ('zero', '0\n', 'clean-synthetic', None, 'zero', 'clean'),
            ('one', '1\n', 'clean-synthetic', None, 'one', 'dirty'),
            ('multiple', '2\n', 'clean-synthetic', None, 'multiple', 'dirty'),
            ('maximum', '99999999999999999999\n', 'clean-synthetic', None, 'multiple', 'dirty'),
            ('baseline-mismatch', '0\n', 'other-snapshot', None, 'baseline-mismatch', 'mismatch'),
            ('gap', '1\n', 'clean-synthetic', '1\n', 'observation-gap', 'dirty'),
            ('bad-counter', 'malformed\n', 'clean-synthetic', None, 'unavailable', 'dirty'),
            ('empty-counter', '', 'clean-synthetic', None, 'unavailable', 'dirty'),
        ]
        results = []
        for name, count, snapshot, gap, category, reset_state in cases:
            fixture.put('jobs-seen', count)
            fixture.put('generation', '1\n')
            fixture.put('observer-active', '1\n')
            fixture.put('scan-progress', '1\n10000000000\n')
            if gap:
                fixture.put('gap', gap)
            else:
                (fixture.state / 'gap').unlink(missing_ok=True)
            result = fixture.run_witness('--read-counter', snapshot)
            with self.subTest(witness=name):
                self.assertEqual(result.returncode == 0, category != 'unavailable', result.stderr)
                if category == 'baseline-mismatch':
                    self.assertEqual(result.stdout, 'baseline-mismatch\n')
                elif category == 'observation-gap':
                    self.assertEqual(result.stdout, 'observation-gap\n')
                elif category != 'unavailable':
                    self.assertEqual(result.stdout, count)
            results.append((name, result.stdout.encode(), result.returncode, category, reset_state))
        # Malformed successful output cannot be emitted by a healthy witness;
        # simulate transport/protocol corruption for the very same consumers.
        results += [(name, raw, rc,
                     'unavailable' if rc else 'baseline-mismatch' if name == 'baseline-mismatch' else 'invalid',
                     'mismatch' if name == 'baseline-mismatch' else 'dirty')
                    for name, raw, rc in invalid_witness_cases() if name in
                    ('baseline-mismatch', 'malformed', 'empty', 'nonzero-exit')]
        for name, raw, rc, category, reset_state in results:
            for authorized in ('yes', 'no'):
                with self.subTest(response=name, authorized=authorized):
                    result = subprocess.run(['bash', '-p', '-c', harness, 'witness-parity',
                                             raw.decode(), str(rc), authorized],
                                            stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=5)
                    expected = 'authorized' if category == 'one' and authorized == 'yes' else reset_state
                    self.assertEqual(result.stdout.decode(), expected, result.stderr.decode())
                    self.assertEqual(result.returncode, int(category == 'baseline-mismatch'))
                    if not rc:
                        self.assertEqual(jit.witness_result(raw), category)
                    for clean in (False, True):
                        guest = jit.Guest(settings(), run=jit.command)
                        completed = subprocess.CompletedProcess(['synthetic'], rc, raw)
                        allowed = category == 'zero' or (not clean and category in ('one', 'observation-gap'))
                        with mock.patch.object(jit.subprocess, 'run', return_value=completed):
                            if allowed:
                                self.assertEqual(guest.counter(clean=clean), category)
                            else:
                                with self.assertRaises(jit.Refusal):
                                    guest.counter(clean=clean)


class WitnessMutations(unittest.TestCase):
    def test_witness_guards_reject_in_memory_mutants(self):
        path = ROOT / 'deploy/runner/runner_jit.py'
        source = path.read_text()
        original_load = load
        paths = {
            'exit': 'test_invalid_witness_after_listener_exit_latches_across_restart',
            'orphan': 'test_invalid_witness_orphan_recovery_latches_across_restart',
            'idle': 'test_invalid_witness_idle_stop_latches_across_restart',
            'mint': 'test_invalid_witness_pre_mint_latches_across_restart',
            'boot': 'test_invalid_witness_after_boot_is_not_retried_or_completed',
        }
        mutations = []
        for category, status in (('baseline-mismatch', 'witness-baseline-mismatch'),
                                 ('invalid', 'witness-invalid-output'),
                                 ('unavailable', 'witness-unavailable')):
            needle = f"'{category}': ('{status}', '{status}')"
            for stage, method in paths.items():
                mutations.append((category + '-' + stage, needle, f"'{category}': (None, None)", method))
        for stage in ('exit', 'orphan', 'idle'):
            mutations.append(('omit-reset-read-' + stage, '        self.guest.counter()\n', '', paths[stage]))
        mutations += [
            ('loose-whitespace', "token = raw.removesuffix(b'\\n')", 'token = raw.strip()', paths['mint']),
            ('loose-decimal', "rb'(0|[1-9][0-9]{0,19})'", "rb'[0-9]+'", paths['exit']),
            ('unknown-is-zero', "}.get(token, 'invalid')", "}.get(token, 'zero')", paths['exit']),
            ('ignore-command-exit', 'if result.returncode or len(result.stdout) > LIMIT:',
             'if len(result.stdout) > LIMIT:', paths['mint']),
            ('omit-clean-read', '        self.counter(clean=True)\n', '', paths['mint']),
            ('nonzero-is-clean', '        self.counter(clean=True)', '        self.counter()',
             'test_pre_mint_accepts_only_zero_and_latches_dirty_or_gap'),
            ('omit-ready-preflight', "        if phase == 'READY':\n            boot = self.guest.preconditions(generation)",
             "        if phase == 'READY':\n            boot = r['boot']", paths['mint']),
            ('retry-invalid-boot', '            except WitnessRefusal:\n                # Readiness retries must never erase invalid witness evidence.\n                raise\n',
             '', paths['boot']),
            ('omit-durable-halt', "self.j.save(phase='HALTED', status=error.status)",
             'self.j.save(status=error.status)', paths['exit']),
            ('omit-halt-restart-fence', "if phase in ('HALTED', 'REJECTED', 'STOP_UNCONFIRMED'):",
             "if phase in ('REJECTED', 'STOP_UNCONFIRMED'):", paths['exit']),
            ('allow-next-generation', " or latest.get('phase') != 'COMPLETE':", ':', paths['exit']),
            ('allow-multiple-jobs', "'multiple': ('witness-multiple-jobs', 'witness-multiple-jobs')",
             "'multiple': (None, None)", 'test_witness_reset_positive_controls_and_multiple_job_latch'),
            ('refuse-permitted-gap', "'observation-gap': (None, 'witness-not-clean')",
             "'observation-gap': ('witness-not-clean', 'witness-not-clean')",
             'test_witness_reset_positive_controls_and_multiple_job_latch'),
        ]
        for name, needle, replacement, method in mutations:
            with self.subTest(mutant=name):
                self.assertEqual(source.count(needle), 1, 'mutation must target one exact guard')
                code = compile(source.replace(needle, replacement), str(path), 'exec')
                def mutant_load(module_name):
                    if module_name != 'runner_jit':
                        return original_load(module_name)
                    module = types.ModuleType(module_name)
                    exec(code, module.__dict__)
                    return module
                result = unittest.TestResult()
                result.failfast = True
                with mock.patch.dict(globals(), load=mutant_load):
                    CycleTests(method).run(result)
                self.assertEqual(result.errors, [], 'runtime/harness errors are not mutation kills')
                self.assertGreater(len(result.failures), 0, 'safety mutant survived')
                print('Witness mutant killed: ' + name, flush=True)
        self.assertEqual(path.read_text(), source, 'shipped source must remain untouched')


@unittest.skipUnless(hasattr(os, 'fork'), 'requires POSIX processes and flock')
class CLILockTests(unittest.TestCase):
    def setUp(self):
        self.jit = load('runner_jit')
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.base = Path(self.temp.name)
        self.jit.STATE = self.base / 'state'
        self.jit.STATE.mkdir()
        self.jit.RESET_STATE = self.base / 'reset'
        self.jit.RESET_STATE.mkdir()
        self.cfg = settings()
        self.cfg['reset_lockfile'] = str(self.jit.RESET_STATE / 'reset.lock')
        key = self.base / 'synthetic-key'
        key.write_bytes(b'synthetic-key-content')
        self.cfg['private_key_file'] = str(key)
        identity = self.jit.hashlib.sha256(json.dumps(self.cfg, sort_keys=True).encode()).hexdigest()
        journal = self.jit.Journal(self.jit.STATE, identity)
        journal.begin(1)
        journal.save(phase='READY', boot='boot-1')
        self.posts = self.base / 'posts'
        self.posts.touch()
        self.children = set()
        self.addCleanup(self.reap_children)

    def reap_children(self):
        for pid in list(self.children):
            self.wait_child(pid)

    def wait_child(self, pid):
        deadline = time.monotonic() + 10
        while time.monotonic() < deadline:
            done, status = os.waitpid(pid, os.WNOHANG)
            if done:
                self.children.remove(pid)
                return os.waitstatus_to_exitcode(status)
            time.sleep(0.01)
        os.kill(pid, 9)
        os.waitpid(pid, 0)
        self.children.remove(pid)
        self.fail('synthetic CLI child timed out')

    def start_cli(self, ready=None, release=None):
        pid = os.fork()
        if pid:
            self.children.add(pid)
            return pid
        jit = self.jit
        try:
            http, pct = FakeAPI(jit), FakePct(jit)
            pct.api = http
            api = jit.GitHub(self.cfg, http.transport, mock.Mock(return_value=b'synthetic-signature'), lambda: http.now)
            def transport(method, path, auth, body):
                result = http.transport(method, path, auth, body)
                if method == 'POST' and path.endswith('/generate-jitconfig'):
                    with self.posts.open('ab', buffering=0) as stream:
                        stream.write(b'POST\n')
                return result
            api.transport = transport
            guest = jit.Guest(self.cfg, pct.run, lambda _: None)
            preconditions = guest.preconditions
            def gate(generation):
                nonlocal ready
                if ready is not None:
                    # Hold the first caller at READY, before POST_PENDING. With
                    # neither flock, both callers can authorize the same POST.
                    os.write(ready, b'1')
                    os.read(release, 1)
                    ready = None
                return preconditions(generation)
            guest.preconditions = gate
            real_journal = jit.Journal
            def journal(*args):
                http.journal = real_journal(*args)
                return http.journal
            with mock.patch.object(jit, 'config', return_value=self.cfg), \
                    mock.patch.object(jit, 'trusted'), \
                    mock.patch.object(jit.os, 'geteuid', return_value=0), \
                    mock.patch.object(jit, 'Journal', side_effect=journal), \
                    mock.patch.object(jit, 'GitHub', return_value=api), \
                    mock.patch.object(jit, 'Guest', return_value=guest), \
                    contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
                result = jit.main(['--config', '/synthetic-config', '--generation', '1', '--action', 'cycle'])
            os._exit(result)
        except BaseException:
            os._exit(99)

    def test_concurrent_cli_invocations_submit_one_registration(self):
        ready_read, ready_write = os.pipe()
        release_read, release_write = os.pipe()
        try:
            first = self.start_cli(ready_write, release_read)
            try:
                self.assertTrue(select.select([ready_read], [], [], 10)[0], 'first CLI did not reach READY')
                self.assertEqual(os.read(ready_read, 1), b'1')
                second_status = self.wait_child(self.start_cli())
            finally:
                os.write(release_write, b'1')
                first_status = self.wait_child(first)
            self.assertEqual(self.posts.read_text().splitlines(), ['POST'])
            self.assertEqual((first_status, second_status), (0, 1))
            record = json.loads((self.jit.STATE / 'generation-1.json').read_bytes())
            self.assertEqual(record['phase'], 'COMPLETE')
        finally:
            for fd in (ready_read, ready_write, release_read, release_write):
                os.close(fd)

    def test_each_host_lock_refuses_a_contending_cli(self):
        for lockpath in (Path(self.cfg['reset_lockfile']), self.jit.STATE / 'jit.lock'):
            with self.subTest(lock=lockpath.name), lockpath.open('a') as lock:
                fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
                result = self.wait_child(self.start_cli())
                self.assertEqual(result, 1)
                self.assertEqual(self.posts.read_bytes(), b'')
                record = json.loads((self.jit.STATE / 'generation-1.json').read_bytes())
                self.assertEqual(record['phase'], 'READY')


class KeyCustodyTests(unittest.TestCase):
    def test_authorize_passes_only_an_inherited_key_descriptor_to_child(self):
        jit = load('runner_jit')
        with tempfile.TemporaryDirectory() as directory:
            cfg = settings()
            key = Path(directory) / 'SyntheticPrivateKeyPathSentinel'
            key.write_bytes(b'synthetic-key-content')
            cfg['private_key_file'] = str(key)
            real_run = subprocess.run
            for returncode in (0, 1):
                with self.subTest(returncode=returncode):
                    descriptors, arguments = [], []
                    def child(argv, **kwargs):
                        arguments.append(argv)
                        self.assertNotIn(str(key), str(argv))
                        fd, = kwargs['pass_fds']
                        descriptors.append(fd)
                        self.assertEqual(argv, ['openssl', 'dgst', '-sha256', '-sign', '/dev/fd/' + str(fd)])
                        # A real synthetic child proves command() forwards pass_fds.
                        script = ('import pathlib,sys; '
                                  'assert pathlib.Path(sys.argv[1]).read_bytes() == b"synthetic-key-content"; '
                                  'assert sys.stdin.buffer.read(); '
                                  'sys.stdout.buffer.write(b"synthetic-signature"); '
                                  'sys.exit(int(sys.argv[2]))')
                        replacement = [sys.executable, '-c', script, argv[-1], str(returncode)]
                        arguments.append(replacement)
                        return real_run(replacement, **kwargs)
                    http = FakeAPI(jit)
                    api = jit.GitHub(cfg, http.transport, now=lambda: http.now)
                    out, err = io.StringIO(), io.StringIO()
                    with mock.patch.object(jit.subprocess, 'run', side_effect=child), \
                            contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
                        if returncode:
                            with self.assertRaises(jit.Refusal) as caught:
                                api.authorize()
                            self.assertNotIn(str(key), str(caught.exception))
                            self.assertFalse(http.calls)
                        else:
                            api.authorize()
                            self.assertEqual(api.token, FakeAPI.secret)
                    self.assertEqual(len(descriptors), 1)
                    with self.assertRaises(OSError):
                        os.fstat(descriptors[0])
                    self.assertNotIn(str(key), str(arguments) + out.getvalue() + err.getvalue())

    def test_authorize_key_open_error_does_not_expose_path(self):
        jit = load('runner_jit')
        with tempfile.TemporaryDirectory() as directory:
            cfg = settings()
            cfg['private_key_file'] = str(Path(directory) / 'SyntheticMissingKeyPathSentinel')
            with mock.patch.object(jit.subprocess, 'run') as child:
                with self.assertRaises(jit.Refusal) as caught:
                    jit.GitHub(cfg).authorize()
                self.assertNotIn(cfg['private_key_file'], str(caught.exception))
                child.assert_not_called()

    def test_external_config_refuses_repository_key_before_signing(self):
        jit = load('runner_jit')
        with tempfile.TemporaryDirectory() as directory:
            base = Path(directory)
            target = base / 'jit.json'
            cfg = settings()
            real_exists = Path.exists
            def fixture_exists(path):
                # Some sandboxes place .git markers above every writable root.
                # Hide only those ambient markers, never our real fixture marker.
                if path.name == '.git' and base not in path.parents:
                    return False
                return real_exists(path)
            for marker_kind in ('directory', 'file'):
                with self.subTest(marker_kind=marker_kind):
                    repo = base / ('repository-' + marker_kind)
                    repo.mkdir()
                    key = repo / 'synthetic-key'
                    key.write_bytes(b'synthetic-key-content')
                    key.chmod(0o600)
                    cfg['private_key_file'] = str(key)
                    target.write_text(json.dumps(cfg))
                    target.chmod(0o600)
                    marker = repo / '.git'
                    if marker_kind == 'directory':
                        marker.mkdir()
                    else:
                        marker.write_text('gitdir: synthetic-worktree')
                    signer = mock.Mock(return_value=b'synthetic-signature')
                    http = FakeAPI(jit)
                    # Model root-owned trusted files, preserving the real ancestry check.
                    with mock.patch.object(jit, 'trusted'), mock.patch.object(Path, 'exists', new=fixture_exists):
                        with self.assertRaisesRegex(jit.Refusal, 'private key must be outside'):
                            parsed = jit.config(target)
                            jit.GitHub(parsed, http.transport, signer, lambda: http.now).authorize()
                    signer.assert_not_called()
                    self.assertFalse(http.calls)


class GuestTests(unittest.TestCase):
    def setUp(self):
        self.guest = load('jit_guest')
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.base = Path(self.temp.name)
        self.guest.RUNTIME = self.base / 'run'
        self.guest.BOOT = self.base / 'boot'
        self.guest.BOOT.write_text('synthetic-boot')

    def test_receive_is_exclusive_0400_and_runner_owned(self):
        cfg = settings()
        cfg['runner_uid'] = os.getuid() + 10001
        runner_gid = os.getgid() + 10001
        ownership = []
        def chown(fd, uid, gid):
            # Observe the real open descriptor without requiring chown privilege.
            info = os.fstat(fd)
            ownership.append((info.st_dev, info.st_ino, uid, gid))
            self.assertEqual(info.st_size, len(FakeAPI.secret))
        patches = (mock.patch.object(self.guest, 'preflight'), mock.patch.object(self.guest, 'trusted'),
                   mock.patch.object(self.guest.pwd, 'getpwnam', return_value=mock.Mock(pw_gid=runner_gid)))
        with patches[0], patches[1], patches[2], mock.patch.object(self.guest.os, 'fchown', side_effect=chown):
            self.guest.receive(cfg, '1', io.BytesIO(FakeAPI.secret.encode()))
            target = self.guest.RUNTIME / 'config-1'
            self.assertEqual(target.stat().st_mode & 0o777, 0o400)
            info = target.stat()
            self.assertEqual(ownership, [(info.st_dev, info.st_ino, cfg['runner_uid'], runner_gid)])
            with self.assertRaises(FileExistsError):
                self.guest.receive(cfg, '1', io.BytesIO(b'replacement'))
            self.assertEqual(target.read_bytes(), FakeAPI.secret.encode())

    def test_real_trusted_guard_rejects_ownership_mode_symlink_and_ancestors(self):
        parent = self.base / 'protected'
        parent.mkdir(mode=0o755)
        target = parent / 'launch.json'
        target.write_text('{}')
        target.chmod(0o644)
        link = self.base / 'link'
        link.symlink_to(target)
        dirlink = self.base / 'dirlink'
        dirlink.symlink_to(parent, target_is_directory=True)
        real_lstat = Path.lstat
        bad_owner = None
        def root_owned(path):
            fields = list(real_lstat(path))
            fields[4] = 12345 if path == bad_owner else 0
            # Model trusted deployment ancestors outside our isolated fixture.
            if path != self.base and self.base not in path.parents:
                fields[0] &= ~0o022
            return os.stat_result(fields)
        with mock.patch.object(Path, 'lstat', new=root_owned):
            self.guest.trusted(target, 0o644)
            self.guest.trusted(parent, 0o755, directory=True)
            for bad_owner in (target, parent):
                with self.subTest(owner=bad_owner.name), self.assertRaises(ValueError):
                    self.guest.trusted(target, 0o644)
            bad_owner = None
            for mode in (0o600, 0o664, 0o646):
                target.chmod(mode)
                with self.subTest(mode=mode), self.assertRaises(ValueError):
                    self.guest.trusted(target, 0o644)
            target.chmod(0o644)
            for mode in (0o775, 0o757):
                parent.chmod(mode)
                with self.subTest(ancestor_mode=mode), self.assertRaises(ValueError):
                    self.guest.trusted(target, 0o644)
            parent.chmod(0o755)
            for path in (link, dirlink / target.name, parent, Path('relative'), parent / '..' / 'protected' / target.name):
                with self.subTest(path=str(path)), self.assertRaises(ValueError):
                    self.guest.trusted(path, 0o644)
            with self.assertRaises(ValueError):
                self.guest.trusted(target, directory=True)

    def test_configuration_rejects_invalid_launch_templates_before_launch(self):
        cfg = {key: settings()[key] for key in ('runner_dir', 'runner_uid', 'persistent_service')}
        argv = [cfg['runner_dir'] + '/bin/Runner.Listener', 'run', '--jitconfig', '{jitconfig}']
        valid = {**cfg, 'argv': argv}
        self.guest.CONFIG = self.base / 'launch.json'
        cases = {
            'missing-config': None,
            'missing-argv': cfg,
            'empty-argv': {**cfg, 'argv': []},
            'wrong-executable': {**cfg, 'argv': ['/synthetic-other', '{jitconfig}']},
            'no-placeholder': {**cfg, 'argv': argv[:-1]},
            'two-placeholders': {**cfg, 'argv': argv + ['{jitconfig}']},
            'two-in-one-argument': {**cfg, 'argv': argv[:-1] + ['{jitconfig}{jitconfig}']},
        }
        with mock.patch.object(self.guest, 'trusted'), \
                mock.patch.object(self.guest.pwd, 'getpwnam', return_value=mock.Mock(pw_uid=cfg['runner_uid'])), \
                mock.patch.object(self.guest.os, 'umask'), \
                mock.patch.object(self.guest, 'launch') as launch, \
                contextlib.redirect_stderr(io.StringIO()):
            for name, value in cases.items():
                with self.subTest(case=name):
                    if value is not None:
                        self.guest.CONFIG.write_text(json.dumps(value))
                    with self.assertRaises((ValueError, OSError)):
                        self.guest.configuration()
                    self.assertEqual(self.guest.main(['launch', '1']), 1)
                    launch.assert_not_called()
            self.guest.CONFIG.write_text(json.dumps(valid))
            self.assertEqual(self.guest.configuration(), valid)
            self.assertEqual(self.guest.main(['launch', '1']), 0)
            launch.assert_called_once_with(valid, '1')

    def test_preflight_refuses_persistent_registration(self):
        with self.preflight_fixture() as cfg:
            marker = Path(cfg['runner_dir']) / '.credentials'
            marker.touch()
            with self.assertRaises(ValueError):
                self.guest.preflight(cfg, '1')
            marker.unlink()
            self.assertEqual(self.guest.preflight(cfg, '1')['boot_id'], 'synthetic-boot')

    @contextlib.contextmanager
    def preflight_fixture(self, *, enabled='disabled', active_unit=None, listed_units=()):
        cfg = settings()
        install = self.base / 'runner'
        install.mkdir(exist_ok=True)
        self.assertEqual(list(install.iterdir()), [], 'each service fixture must be registration-free')
        cfg['runner_dir'] = str(install)
        current_unit = jit_unit(1)
        units = {cfg['persistent_service'], current_unit, *listed_units}
        def stopped(unit, *, missing=False, failed=True):
            self.assertIn(unit, units)
            self.assertEqual(missing, unit == current_unit)
            self.assertFalse(failed, 'preflight requires inactive, not failed')
            return unit != active_unit
        def run(argv):
            if argv == ['systemctl', 'show', '--property=UnitFileState', '--value', '--', cfg['persistent_service']]:
                return enabled + '\n'
            if argv == ['systemctl', 'list-units', '--all', '--plain', '--no-legend', 'homelab-runner-jit@*.service']:
                return ''.join(unit + ' loaded ' + ('active running' if unit == active_unit else 'inactive dead')
                               + ' synthetic unit\n' for unit in listed_units)
            self.fail('unexpected systemctl command: ' + repr(argv))
        with mock.patch.object(self.guest, 'tmpfs'), \
                mock.patch.object(self.guest, 'stopped', side_effect=stopped), \
                mock.patch.object(self.guest, 'run', side_effect=run):
            yield cfg

    def test_preflight_accepts_inactive_disabled_or_masked_units(self):
        for enabled in ('disabled', 'masked'):
            with self.subTest(enabled=enabled), self.preflight_fixture(
                    enabled=enabled, listed_units=(jit_unit(2),)) as cfg:
                self.assertEqual(self.guest.preflight(cfg, '1'), {
                    'boot_id': 'synthetic-boot', 'persistent_service': cfg['persistent_service'],
                    'runner_dir': cfg['runner_dir'], 'runner_uid': cfg['runner_uid']})

    def test_preflight_refuses_active_persistent_unit(self):
        with self.preflight_fixture(active_unit=settings()['persistent_service']) as cfg:
            with self.assertRaises(ValueError):
                self.guest.preflight(cfg, '1')

    def test_preflight_refuses_enabled_static_or_unknown_persistent_unit(self):
        for enabled in ('enabled', 'static', 'unknown', ''):
            with self.subTest(enabled=enabled), self.preflight_fixture(enabled=enabled) as cfg:
                with self.assertRaises(ValueError):
                    self.guest.preflight(cfg, '1')

    def test_preflight_refuses_active_current_jit_instance(self):
        with self.preflight_fixture(active_unit=jit_unit(1)) as cfg:
            with self.assertRaises(ValueError):
                self.guest.preflight(cfg, '1')

    def test_preflight_refuses_another_active_generation(self):
        other = jit_unit(2)
        with self.preflight_fixture(active_unit=other, listed_units=(other,)) as cfg:
            with self.assertRaises(ValueError):
                self.guest.preflight(cfg, '1')

    def test_tmpfs_required_including_nested_disk_mount(self):
        self.guest.RUNTIME = Path('/run/homelab-runner-jit')
        for mounts in ('1 0 0:1 / / rw - ext4 /dev/synthetic rw\n',
                       '1 0 0:1 / /run rw - tmpfs tmpfs rw\n2 0 0:2 / /run/homelab-runner-jit rw - ext4 /dev/synthetic rw\n'):
            with mock.patch.object(Path, 'read_text', return_value=mounts):
                with self.assertRaises(ValueError):
                    self.guest.tmpfs()
        with mock.patch.object(Path, 'read_text', return_value='1 0 0:1 / /run rw - tmpfs tmpfs rw\n'):
            self.guest.tmpfs()

    def test_exit_receipt_and_empty_systemd_unit_are_both_required(self):
        self.guest.RUNTIME.mkdir()
        with mock.patch.object(self.guest, 'tmpfs'), mock.patch.object(self.guest, 'trusted'), \
                mock.patch.object(self.guest, 'stopped', return_value=False) as stopped:
            self.assertFalse(self.guest.status('1')['exited'])
            self.guest.exited('1')
            self.assertFalse(self.guest.status('1')['exited'])
            stopped.return_value = True
            self.assertTrue(self.guest.status('1')['exited'])
            self.guest.BOOT.write_text('different-boot')
            with self.assertRaises(ValueError):
                self.guest.status('1')

    def test_guest_errors_never_print_secret_exception_or_stdin(self):
        out, err = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err), \
                mock.patch.object(self.guest.os, 'geteuid', return_value=0), \
                mock.patch.object(self.guest.os, 'umask'), \
                mock.patch.object(self.guest, 'configuration', side_effect=ValueError(FakeAPI.secret)):
            self.assertEqual(self.guest.main(['receive', '1']), 1)
        self.assertNotIn(FakeAPI.secret, out.getvalue() + err.getvalue())

    def test_unit_is_single_invocation_and_journal_does_not_capture_listener_output(self):
        unit = (ROOT / 'deploy/runner/homelab-runner-jit@.service').read_text()
        for line in ('Restart=no', 'User=runner', 'StandardOutput=null', 'StandardError=null',
                     'BindsTo=homelab-runner-egress.service', 'KillMode=control-group'):
            self.assertIn(line, unit.splitlines())
        self.assertNotIn('runsvc.sh', '\n'.join(x for x in unit.splitlines() if not x.startswith('#')))
        self.assertNotIn('BindsTo=homelab-runner-witness', unit)

    def test_launch_uses_only_injected_template_without_a_shell(self):
        cfg = settings()
        cfg['runner_uid'] = os.getuid()
        cfg['argv'] = ['/opt/runner/bin/Runner.Listener', 'run', '--jitconfig', '{jitconfig}']
        self.guest.RUNTIME.mkdir()
        target = self.guest.RUNTIME / 'config-1'
        target.write_text(FakeAPI.secret)
        target.chmod(0o400)
        with mock.patch.object(self.guest, 'tmpfs'), mock.patch.object(self.guest, 'trusted'), \
                mock.patch.object(self.guest.os, 'chdir'), mock.patch.object(self.guest.os, 'execve') as execute, \
                mock.patch.object(self.guest.pwd, 'getpwnam', return_value=mock.Mock(pw_dir='/synthetic-home')):
            self.guest.launch(cfg, '1')
        executable, argv, env = execute.call_args.args
        self.assertEqual(executable, cfg['argv'][0])
        self.assertEqual(argv, cfg['argv'][:-1] + [FakeAPI.secret])
        self.assertNotIn(FakeAPI.secret, str(env))

    def test_stopped_refuses_live_cgroup_pending_job_or_ambiguous_state(self):
        self.guest.CGROUP = self.base
        group = self.base / 'test-unit'
        group.mkdir()
        (group / 'cgroup.events').write_text('populated 1\nfrozen 0\n')
        base = dict(LoadState='loaded', ActiveState='inactive', MainPID='0', ControlPID='0', Job='', ControlGroup='')
        for overrides in (dict(ControlGroup='/test-unit'), dict(MainPID='7'), dict(ControlPID='8'),
                          dict(Job='9'), dict(ActiveState='deactivating')):
            with mock.patch.object(self.guest, 'unit_state', return_value={**base, **overrides}):
                self.assertFalse(self.guest.stopped('synthetic.service'))
        with mock.patch.object(self.guest, 'unit_state', return_value=base):
            self.assertTrue(self.guest.stopped('synthetic.service'))


class TmpfsMountTests(unittest.TestCase):
    """Synthetic mountinfo only; mount IDs, not text order, establish custody."""
    runtime = Path('/run/homelab-runner-jit')

    @staticmethod
    def mount(mid, parent, mount='/run', fs='tmpfs', root='/'):
        def escape(path):
            return (str(path).replace('\\', r'\134').replace(' ', r'\040')
                    .replace('\t', r'\011').replace('\n', r'\012'))
        return (f'{mid} {parent} 0:{mid} {escape(root)} {escape(mount)} rw shared:7 '
                f'- {fs} synthetic rw\n')

    def check_mounts(self, mounts, accepts, runtime=None):
        guest = load('jit_guest')
        guest.RUNTIME = self.runtime if runtime is None else runtime
        with mock.patch.object(Path, 'read_text', return_value=mounts) as read:
            if accepts:
                guest.tmpfs()
            else:
                with self.assertRaises(ValueError):
                    guest.tmpfs()
            read.assert_called_once_with()

    def check_orders(self, rows, accepts, runtime=None):
        from itertools import permutations
        for order in permutations(rows):
            with self.subTest(order=[row.split()[0] for row in order]):
                self.check_mounts(''.join(order), accepts, runtime)

    def test_single_tmpfs_accepts(self):
        for source in ('synthetic', '-'):
            with self.subTest(source=source):
                self.check_mounts(self.mount(11, 1).replace('synthetic', source), True)

    def test_disk_over_tmpfs_refuses_both_line_orders(self):
        # Exact R3-B3 reproduction, without optional mountinfo fields.
        self.check_orders(('11 1 0:11 / /run rw - tmpfs tmpfs rw\n',
                           '12 11 0:12 / /run rw - ext4 /dev/synthetic rw\n'), False)

    def test_tmpfs_over_disk_accepts_only_the_visible_child(self):
        # Smaller child ID: IDs can be reused, so numeric order is not authority.
        self.check_orders((self.mount(42, 1, fs='ext4'), self.mount(11, 42)), True)

    def test_three_mount_stack_uses_full_chain_in_every_order(self):
        for fs, accepts in (('ext4', False), ('tmpfs', True)):
            with self.subTest(visible_fs=fs):
                self.check_orders((self.mount(42, 1), self.mount(11, 42, fs='ext4'),
                                   self.mount(7, 11, fs=fs)), accepts)

    def test_ambiguous_same_point_refuses_even_when_all_are_tmpfs(self):
        cases = (
            (self.mount(11, 1), self.mount(12, 1)),  # unrelated siblings
            (self.mount(11, 1), self.mount(12, 99)),  # missing link
            (self.mount(11, 1), self.mount(12, 11), self.mount(13, 11)),  # fork
        )
        for rows in cases:
            self.check_orders(rows, False)

    def test_cycles_and_disconnected_chain_refuse(self):
        cases = (
            (self.mount(11, 11),),
            (self.mount(11, 12), self.mount(12, 11)),
            # A unique apparent leaf is insufficient: a detached cycle remains.
            (self.mount(11, 12), self.mount(12, 11), self.mount(13, 1)),
        )
        for rows in cases:
            self.check_orders(rows, False)

    def test_deeper_disk_bind_mount_refuses(self):
        self.check_orders((self.mount(11, 1),
                           self.mount(12, 11, self.runtime, fs='ext4', root='/bound subtree')), False)

    def test_deeper_tmpfs_bind_mount_accepts(self):
        self.check_orders((self.mount(11, 1, fs='ext4'),
                           self.mount(12, 11, self.runtime, root='/bound subtree')), True)

    def test_hidden_or_disconnected_deeper_tmpfs_refuses(self):
        for parent in (11, 99):
            with self.subTest(parent=parent):
                self.check_orders((self.mount(11, 1), self.mount(12, 11, fs='ext4'),
                                   self.mount(13, parent, self.runtime)), False)

    def test_stack_under_visible_ancestor_accepts(self):
        self.check_orders((self.mount(11, 1, mount='/', fs='ext4'),
                           self.mount(12, 11, fs='ext4'), self.mount(13, 12)), True)

    def test_parent_mount_must_cover_its_child(self):
        for parent_mount in ('/elsewhere', str(self.runtime)):
            with self.subTest(parent_mount=parent_mount):
                self.check_orders((self.mount(11, 1, mount=parent_mount, fs='ext4'),
                                   self.mount(12, 11)), False)

    def test_escaped_mount_points_and_bind_roots(self):
        # Include a literal backslash followed by 040: decoding is one pass.
        for suffix in ('space name', 'tab\tname', 'line\nname', r'back\040name'):
            runtime = Path('/run') / suffix / 'jit'
            for fs, accepts in (('ext4', False), ('tmpfs', True)):
                with self.subTest(suffix=suffix, fs=fs):
                    self.check_orders((self.mount(11, 1), self.mount(
                        12, 11, runtime.parent, fs=fs, root='/source ' + suffix)), accepts, runtime)

    def test_noncovering_prefix_mount_is_ignored(self):
        self.check_orders((self.mount(11, 1), self.mount(
            12, 11, str(self.runtime) + '-other', fs='ext4')), True)

    def test_no_covering_mount_refuses(self):
        for mounts in ('', self.mount(11, 1, mount='/elsewhere')):
            with self.subTest(mounts=mounts):
                self.check_mounts(mounts, False)

    def test_unreadable_mountinfo_refuses(self):
        for error in (PermissionError(), FileNotFoundError(), OSError(),
                      UnicodeDecodeError('utf-8', b'\xff', 0, 1, 'synthetic')):
            with self.subTest(error=type(error).__name__):
                guest = load('jit_guest')
                with mock.patch.object(Path, 'read_text', side_effect=error):
                    with self.assertRaises(type(error)):
                        guest.tmpfs()

    def test_malformed_mountinfo_refuses(self):
        valid = self.mount(11, 1)
        cases = {
            'missing-separator': valid.replace(' - ', ' '),
            'repeated-separator': valid.rstrip('\n') + ' - tmpfs synthetic rw\n',
            'missing-device': valid.replace('0:11 ', ''),
            'invalid-device': valid.replace('0:11', 'device'),
            'missing-options': valid.replace('/run rw', '/run'),
            'missing-super-options': valid.replace('synthetic rw', 'synthetic'),
            'extra-field': valid.replace('synthetic rw', 'synthetic rw extra'),
            'nonnumeric-id': valid.replace('11 1 ', 'bad 1 ', 1),
            'zero-id': valid.replace('11 1 ', '0 1 ', 1),
            'nonnumeric-parent': valid.replace('11 1 ', '11 bad ', 1),
            'negative-parent': valid.replace('11 1 ', '11 -1 ', 1),
            'duplicate-id': valid + self.mount(11, 1, mount='/other'),
            'relative-mount': valid.replace('/run', 'run'),
            'relative-root': valid.replace(' / /run', ' relative /run'),
            'dotdot-mount': valid.replace('/run', '/run/../run'),
            'invalid-escape': valid.replace('/run', r'/run\999'),
            'invalid-root-escape': valid.replace(' / /run', r' /bad\999 /run'),
            'truncated-row': valid + '12 11\n',
            'blank-row': valid + '\n',
            'nul': valid.replace('/run', '/run\x00'),
        }
        for name, mounts in cases.items():
            with self.subTest(case=name):
                self.check_mounts(mounts, False)

    def test_receive_refuses_disk_overlay_before_reading_or_writing_config(self):
        guest = load('jit_guest')
        guest.RUNTIME = self.runtime
        stream = mock.Mock()
        mounts = self.mount(11, 1) + self.mount(12, 11, fs='ext4')
        with mock.patch.object(Path, 'read_text', return_value=mounts), \
                mock.patch.object(guest, 'stopped') as stopped, \
                mock.patch.object(guest, 'run', side_effect=ValueError), \
                mock.patch.object(guest.os, 'open') as opened:
            with self.assertRaises(ValueError):
                guest.receive(settings(), '1', stream)
        stopped.assert_not_called()
        stream.read.assert_not_called()
        opened.assert_not_called()


class MinimalJITTests(unittest.TestCase):
    """JIT2: real parser/policy/journal with a separately tracked remote world."""

    def setUp(self):
        spec = importlib.util.spec_from_file_location('jit2_driver', ROOT / 'deploy/runner/runner_jit_minimal.py')
        self.m = importlib.util.module_from_spec(spec)
        sys.modules[spec.name] = self.m
        spec.loader.exec_module(self.m)
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.path = Path(self.tmp.name) / 'slot.jsonl'
        m = self.m
        self.cert = m.Certificate('fixture/scratch', 19, 20, 242,
                                  '00000000-0000-4000-8000-000000000001',
                                  m.Target(241, 'pve-node', 'pool:subvol-241-disk-0',
                                           'a' * 64, 'jit-scratch-baseline', 1234,
                                           'jit-scratch-' + 'b' * 32, 'c' * 64,
                                           'd' * 64, 'e' * 64), '100:1:101', 'f' * 40, 7, 9)
        m.Journal.initialize(self.path, self.cert)
        # Bulk combinatorial tests exercise actual append/read and injected
        # persistence outcomes. Dedicated syscall tests cover real fsync below.
        sync = mock.patch.object(m, 'fsync', return_value=None)
        sync.start()
        self.addCleanup(sync.stop)
        self.world = self.World(self)

    class ModelInvariant(BaseException):
        pass

    class World:
        def __init__(self, case):
            self.case, self.calls, self.approvals = case, [], []
            self.outstanding, self.created, self.dispatched = set(), set(), []
            self.inject = lambda request, reply: reply
            self.before = lambda request: None
            self.after_approval = lambda phase: None
            self.boot = case.cert.boot
            self.started = self.delivered = self.released = self.exited = self.restored = False
            self.power = 'running'
            self.max_outstanding = 0
            self.bad_before_dispatch = False

        def approve(self, request):
            self.approvals.append(request.phase)
            self.after_approval(request.phase)
            return True

        def __call__(self, request):
            try:
                return self.perform(request)
            except AssertionError:
                raise self.case.ModelInvariant('remote model invariant') from None

        def perform(self, request):
            m, case = self.case.m, self.case
            p, op = request.phase, request.operation
            # The model inspects disk independently, before *every* remote call.
            rows = [json.loads(line) for line in case.path.read_text().splitlines()]
            self.case.assertEqual(rows[-1]['state'], 'acting' if request.mutation else 'observing')
            self.case.assertEqual(rows[-1]['nonce'], request.nonce)
            self.before(request)
            self.calls.append(request)
            status = 200
            data = None
            target = dict(vars(case.cert.target))
            target['snapshot_config_time'] = case.cert.target.snapshot_time
            target['attachments'] = []
            target['unprivileged'] = True
            local = dict(target=target, boot=self.boot, generation=request.generation,
                         runner_id=request.runner, worker=False, witness=0,
                         unit='stopped', listener=False, delivered=False, exit=False,
                         job=case.cert.job, head=case.cert.head)
            if op == 'local':
                local['delivered'] = self.delivered
                if self.started and not self.released:
                    local.update(unit='running', listener=True)
                if self.released:
                    self.exited = True  # independent remote completion after release
                    local.update(exit=True, witness=1, delivered=True)
                data = local
            elif op == 'scope':
                data = dict(id=case.cert.repository_id, full_name=case.cert.repository, private=True)
            elif op == 'token':
                status = 201
                data = dict(token='synthetic-token', expires_in=3600,
                            repository_ids=[case.cert.repository_id], permissions={'administration': 'write'})
            elif op == 'list':
                data = dict(total_count=len(self.outstanding), runners=[
                    dict(id=rid, name=request.name, status='offline', busy=False)
                    for rid in sorted(self.outstanding)])
            elif op == 'register':
                case.assertEqual(self.outstanding, set(), 'second outstanding registration')
                rid = 100 + request.generation
                self.restored = False
                self.created.add((request.generation, rid))
                self.outstanding.add(rid)
                self.max_outstanding = max(self.max_outstanding, len(self.outstanding))
                status = 201
                data = dict(runner=dict(id=rid, name=request.name, status='offline', busy=False),
                            encoded_jit_config='c3ludGhldGlj')
            elif op == 'runner':
                if request.runner not in self.outstanding:
                    status, data = 404, {}
                else:
                    data = dict(id=request.runner, name=request.name, busy=False,
                                status='online' if p in (m.Phase.QUALIFY_ID, m.Phase.RELEASE_ID) else 'offline')
            elif op in ('deliver', 'start', 'release', 'shutdown', 'boot'):
                case.assertIn((request.generation, request.runner), self.created)
                if op == 'release':
                    case.assertTrue(self.started and self.delivered and not self.released)
                    self.released = True
                    case.assertFalse(self.bad_before_dispatch)
                    self.dispatched.append(request.generation)
                if op == 'deliver':
                    case.assertFalse(self.started)
                    self.delivered = True
                if op == 'start':
                    case.assertTrue(self.delivered)
                    self.started = True
                if op == 'shutdown':
                    case.assertTrue(self.started and self.exited)
                    self.power = 'stopped'
                if op == 'boot':
                    case.assertTrue(self.restored and self.power == 'stopped')
                    self.started = self.delivered = self.released = self.exited = False
                    self.power = 'running'
                    self.boot = f'00000000-0000-4000-8000-{request.generation + 1:012x}'
                data = dict(generation=request.generation, runner_id=request.runner,
                            nonce=request.nonce, target=target, boot=request.boot,
                            job=case.cert.job, head=case.cert.head)
            elif op == 'stopped':
                data = dict(target=target, power=self.power)
            elif op == 'rollback':
                case.assertTrue(self.power == 'stopped' and self.started and self.exited)
                self.restored = True
                case.assertIn((request.generation, request.runner), self.created)
                data = dict(task='fixture-task-' + str(request.generation), target=target,
                            generation=request.generation, nonce=request.nonce)
            elif op == 'task':
                data = dict(task=request.task, target=target, generation=request.generation,
                            status='stopped', exitstatus='OK')
            elif op == 'delete':
                case.assertTrue(self.restored and not self.started and not self.delivered)
                case.assertIn((request.generation, request.runner), self.created)
                self.outstanding.remove(request.runner)
                status, data = 204, None
            elif op == 'revoke':
                status, data = 204, None
            else:
                raise AssertionError('unmodeled operation ' + op)
            reply = m.Reply(request.nonce, status, b'' if status == 204 else json.dumps(data).encode(), True)
            return self.inject(request, reply)

    def run_driver(self, **kwargs):
        return self.m.Driver(self.path, self.cert, self.world, self.world.approve, **kwargs).run()

    def assert_fenced(self):
        before = len(self.world.calls)
        for _ in range(2):
            with self.assertRaises(self.m.Halt):
                self.run_driver()
        self.assertEqual(len(self.world.calls), before)

    def test_full_cycle_and_successor_have_one_registration_and_owned_cleanup(self):
        self.assertEqual(self.run_driver(), 'idle')
        self.assertEqual(self.world.outstanding, set())
        self.cert = self.m.replace(self.cert, job='100:2:102')
        # The certificate pins the baseline, not a new file per generation;
        # its initial boot is used only for generation one.
        self.assertEqual(self.run_driver(), 'idle')
        self.assertEqual(self.world.max_outstanding, 1)
        self.assertEqual(self.world.dispatched, [1, 2])
        self.assertEqual(sum(r.operation == 'register' for r in self.world.calls), 2)
        raw = self.path.read_text()
        for secret in ('synthetic-token', 'c3ludGhldGlj'):
            self.assertNotIn(secret, raw)
            self.assertNotIn(secret, repr(self.world.calls))

    def test_null_plural_truncated_and_wrong_types_at_every_read(self):
        self.run_driver()
        phases = list(dict.fromkeys(r.phase.name for r in self.world.calls if not r.mutation))
        for phase in phases:
            for payload in (None, [], [None], {}, {'total_count': 1, 'runners': [None]},
                            {'total_count': 2, 'runners': []},
                            {'total_count': 0, 'runners': [None]}):
                with self.subTest(phase=phase, payload=payload):
                    self.setUp()
                    hits = []
                    def inject(req, rep):
                        if req.phase.name == phase:
                            hits.append(req)
                            return self.m.replace(rep, status=200, body=json.dumps(payload).encode())
                        return rep
                    self.world.inject = inject
                    with self.assertRaises(self.m.Halt):
                        self.run_driver()
                    self.assertEqual(len(hits), 1)
                    self.assertEqual(self.world.calls[-1].phase.name, phase)
                    self.assert_fenced()

    def test_populated_name_listing_never_adopted_or_retried(self):
        for entries in (1, 2):
            self.setUp()
            def inject(req, rep):
                if req.operation == 'list':
                    row = dict(id=777, name=req.name, status='online', busy=True)
                    return self.m.replace(rep, body=json.dumps(dict(total_count=entries,
                                                                   runners=[row] * entries)).encode())
                return rep
            self.world.inject = inject
            with self.assertRaises(self.m.Halt):
                self.run_driver()
            self.assertFalse(self.world.created)
            self.assert_fenced()

    def test_busy_and_online_are_not_overridden_by_later_idle_or_local_state(self):
        for phase in ('REGISTER', 'DELIVER_ID', 'START_ID', 'QUALIFY_ID', 'RELEASE_ID', 'CLEANUP_ID', 'DELETE_ID'):
            for status, busy in (('offline', True), ('online', True), ('online', False)):
                if phase in ('QUALIFY_ID', 'RELEASE_ID') and not busy:
                    continue
                with self.subTest(phase=phase, status=status, busy=busy):
                    self.setUp()
                    def inject(req, rep):
                        if req.phase.name == phase:
                            data = json.loads(rep.body)
                            row = data['runner'] if phase == 'REGISTER' else data
                            row.update(status=status, busy=busy)
                            return self.m.replace(rep, body=json.dumps(data).encode())
                        return rep
                    self.world.inject = inject
                    with self.assertRaises(self.m.Halt):
                        self.run_driver()
                    self.assertEqual(self.world.calls[-1].phase.name, phase)
                    self.assert_fenced()

    def test_http_classes_truncation_duplicate_keys_and_wrong_request_at_every_call(self):
        self.run_driver()
        phases = list(dict.fromkeys(r.phase.name for r in self.world.calls))
        for phase in phases:
            for fault in (0, 301, 400, 401, 403, 404, 409, 429, 500, 503, 'nonce', 'partial', 'duplicate', 'bytes'):
                if fault == 404 and phase in ('CLEANUP_ID', 'DELETE_ID', 'DELETED_ID'):
                    continue  # The separate exact-ID+scope controls exercise this path.
                with self.subTest(phase=phase, fault=fault):
                    self.setUp()
                    def inject(req, rep):
                        if req.phase.name == phase:
                            if isinstance(fault, int):
                                return self.m.replace(rep, status=fault)
                            if fault == 'nonce':
                                return self.m.replace(rep, nonce='foreign')
                            if fault == 'partial':
                                return self.m.replace(rep, complete=False)
                            if fault == 'duplicate':
                                return self.m.replace(rep, status=200, body=b'{"id":1,"id":1}')
                            return self.m.replace(rep, body=b'x' * (self.m.LIMIT + 1))
                        return rep
                    self.world.inject = inject
                    with self.assertRaises(self.m.Halt):
                        self.run_driver()
                    self.assertEqual(self.world.calls[-1].phase.name, phase)
                    self.assert_fenced()

    def test_scoped_404_is_separate_read_and_scope_failure_never_absence(self):
        for phase in ('CLEANUP_ID', 'DELETE_ID', 'DELETED_ID'):
            for scope_ok in (False, True):
                with self.subTest(phase=phase, scope_ok=scope_ok):
                    self.setUp()
                    def inject(req, rep):
                        if req.phase.name == phase:
                            self.world.outstanding.discard(req.runner)
                            return self.m.replace(rep, status=404, body=b'{}')
                        if req.phase.name.endswith('_SCOPE') and req.phase.name != 'TOKEN_SCOPE' and not scope_ok:
                            return self.m.replace(rep, status=404)
                        return rep
                    self.world.inject = inject
                    if scope_ok:
                        self.assertEqual(self.run_driver(), 'idle')
                    else:
                        with self.assertRaises(self.m.Halt):
                            self.run_driver()
                        self.assert_fenced()

    def test_target_boot_witness_and_launch_changes_after_approval(self):
        for field, value in (('boot', 'foreign'), ('worker', True), ('witness', 2),
                             ('listener', True), ('target', {})):
            self.setUp()
            def inject(req, rep):
                if req.phase == self.m.Phase.MINT_CLEAN:
                    data = json.loads(rep.body)
                    data[field] = value
                    return self.m.replace(rep, body=json.dumps(data).encode())
                return rep
            self.world.inject = inject
            with self.assertRaises(self.m.Halt):
                self.run_driver()
            self.assertEqual(self.world.approvals, [self.m.Phase.MINT_CLEAN])
            self.assertEqual([r.operation for r in self.world.calls], ['local'])
            self.assert_fenced()

    def test_every_journal_write_failure_stops_calls_and_preserves_restart_fence(self):
        self.run_driver()
        count = len(self.path.read_text().splitlines()) - 1
        for index in range(1, count + 1):
            for after in (False, True):
                with self.subTest(index=index, after=after):
                    self.setUp()
                    writes, calls_at_fault = [], []
                    original = self.m.Journal.append
                    def append(journal, *args, **kwargs):
                        writes.append(1)
                        if len(writes) == index:
                            calls_at_fault.append(len(self.world.calls))
                            if after:
                                original(journal, *args, **kwargs)
                            journal.poisoned = True
                            raise self.m.JournalError('synthetic-write')
                        return original(journal, *args, **kwargs)
                    with mock.patch.object(self.m.Journal, 'append', append):
                        with self.assertRaises(self.m.Halt):
                            self.run_driver()
                    self.assertEqual(len(calls_at_fault), 1)
                    self.assertEqual(len(self.world.calls), calls_at_fault[0])
                    state = json.loads(self.path.read_text().splitlines()[-1])['state']
                    if state == 'idle':
                        self.assertFalse(self.world.outstanding)
                    else:
                        self.assert_fenced()

    def test_failed_halt_write_after_conflict_cannot_leave_idle(self):
        self.world.inject = lambda req, rep: self.m.replace(rep, body=b'null') if req.operation == 'list' else rep
        original = self.m.Journal.append
        def append(journal, state, *args, **kwargs):
            if state == 'halted':
                journal.poisoned = True
                raise self.m.JournalError('synthetic-full-disk')
            return original(journal, state, *args, **kwargs)
        with mock.patch.object(self.m.Journal, 'append', append), self.assertRaises(self.m.Halt):
            self.run_driver()
        self.assertEqual(json.loads(self.path.read_text().splitlines()[-1])['state'], 'observing')
        self.assert_fenced()

    def test_restart_at_every_remote_boundary_never_calls_platform(self):
        self.run_driver()
        phases = list(dict.fromkeys(r.phase.name for r in self.world.calls))
        class Crash(BaseException):
            pass
        for phase in phases:
            for after in (False, True):
                self.setUp()
                def crash(req, rep=None):
                    if req.phase.name == phase:
                        raise Crash()
                    return rep
                if after:
                    self.world.inject = crash
                else:
                    self.world.before = crash
                with self.assertRaises(Crash):
                    self.run_driver()
                self.world.before = lambda req: None
                self.world.inject = lambda req, rep: rep
                self.assert_fenced()

    def test_missing_torn_nonidle_foreign_journals_and_lock_contention(self):
        original = self.path.read_bytes()
        for data in (b'', b'null\n', b'{}\n', original + b'{', original.replace(b'idle', b'acting')):
            self.path.write_bytes(data)
            with self.assertRaises(self.m.Halt):
                self.run_driver()
            self.assertEqual(self.world.calls, [])
        self.path.write_bytes(original)
        with self.m.Journal(self.path, self.cert):
            with self.assertRaises(self.m.Halt):
                self.run_driver()
        self.path.unlink()
        with self.assertRaises(self.m.Halt):
            self.run_driver()
        self.assertEqual(self.world.calls, [])

    def test_total_policy_and_source_boundary(self):
        import ast
        m = self.m
        # Independent allow-list, rather than a table derived from implementation.
        allowed = {
            'MINT_CLEAN': {'CLEAN'}, 'TOKEN': {'TOKEN'}, 'TOKEN_SCOPE': {'SCOPE'},
            'NAME': {'ABSENT'}, 'REGISTER_CLEAN': {'CLEAN'}, 'REGISTER': {'OFFLINE'},
            'DELIVER_ID': {'OFFLINE'}, 'DELIVER_CLEAN': {'CLEAN'}, 'DELIVER': {'ACK'},
            'DELIVERY': {'DELIVERED'}, 'START_ID': {'OFFLINE'}, 'START_LOCAL': {'DELIVERED'},
            'START': {'ACK'}, 'QUALIFY_ID': {'ONLINE', 'OFFLINE'},
            'QUALIFY_LOCAL': {'RUNNING', 'WAIT'}, 'RELEASE_ID': {'ONLINE'},
            'RELEASE_LOCAL': {'RUNNING'}, 'RELEASE': {'ACK'}, 'EXIT': {'EXITED', 'RUNNING'},
            'CLEANUP_ID': {'OFFLINE', 'MISSING'}, 'CLEANUP_SCOPE': {'ABSENT'},
            'SHUTDOWN_EXIT': {'EXITED'}, 'SHUTDOWN': {'ACK'}, 'STOPPED': {'STOPPED'},
            'TARGET': {'STOPPED'}, 'ROLLBACK': {'TASK'}, 'TASK': {'DONE', 'WAIT'},
            'BOOT_CHECK': {'STOPPED'}, 'BOOT': {'ACK'}, 'RESTORED': {'RESTORED'},
            'DELETE_ID': {'OFFLINE', 'MISSING'}, 'DELETE_LOCAL': {'CLEAN'}, 'DELETE_SCOPE': {'ABSENT'},
            'DELETE': {'ACK'}, 'DELETED_ID': {'MISSING'}, 'DELETED_SCOPE': {'ABSENT'},
            'REVOKE': {'ACK'}, 'HALTED': set(), 'IDLE': set(),
        }
        self.assertEqual(set(allowed), {p.name for p in m.Phase})
        normal = ('MINT_CLEAN TOKEN TOKEN_SCOPE NAME REGISTER_CLEAN REGISTER DELIVER_ID DELIVER_CLEAN '
                  'DELIVER DELIVERY START_ID START_LOCAL START QUALIFY_ID QUALIFY_LOCAL RELEASE_ID RELEASE_LOCAL '
                  'RELEASE EXIT CLEANUP_ID SHUTDOWN_EXIT SHUTDOWN STOPPED TARGET ROLLBACK TASK BOOT_CHECK BOOT '
                  'RESTORED DELETE_ID DELETE_LOCAL DELETE DELETED_ID DELETED_SCOPE REVOKE IDLE').split()
        expected_next = dict(zip(normal, normal[1:]))
        expected_next.update(CLEANUP_SCOPE='SHUTDOWN_EXIT', DELETE_SCOPE='REVOKE')
        branches = {('QUALIFY_ID', 'OFFLINE'): 'QUALIFY_ID', ('QUALIFY_LOCAL', 'WAIT'): 'QUALIFY_ID',
                    ('EXIT', 'RUNNING'): 'EXIT', ('TASK', 'WAIT'): 'TASK',
                    ('CLEANUP_ID', 'MISSING'): 'CLEANUP_SCOPE', ('DELETE_ID', 'MISSING'): 'DELETE_SCOPE'}
        for phase in m.Phase:
            for kind in m.Kind:
                self.assertEqual(m.decide(phase, kind) != m.Phase.HALTED, kind.name in allowed[phase.name],
                                 (phase, kind))
                expected = (branches.get((phase.name, kind.name), expected_next.get(phase.name))
                            if kind.name in allowed[phase.name] else 'HALTED')
                self.assertEqual(m.decide(phase, kind).name, expected, (phase, kind))
        self.assertEqual(m.decide(None, None), m.Phase.HALTED)
        source = (ROOT / 'deploy/runner/runner_jit_minimal.py').read_text()
        self.assertLessEqual(len(source.splitlines()), 700)
        tree = ast.parse(source)
        calls, raw_access, creations = [], [], []
        for node in tree.body:
            for item in ast.walk(node):
                if isinstance(item, ast.Call) and isinstance(item.func, ast.Attribute) and item.func.attr == 'transport':
                    calls.append(node.name)
                if isinstance(item, ast.Attribute) and isinstance(item.value, ast.Name) and item.value.id == 'reply':
                    raw_access.append(node.name)
                if isinstance(item, ast.Call) and isinstance(item.func, ast.Name) and item.func.id == 'Observation':
                    creations.append(node.name)
        self.assertEqual(calls, ['Driver'])
        self.assertEqual(set(raw_access), {'parse'})
        for node in tree.body:
            for item in ast.walk(node):
                if isinstance(item, ast.Attribute) and item.attr in ('body', 'status', 'complete'):
                    self.assertEqual(node.name, 'parse')
        transport = [n for n in ast.walk(tree) if isinstance(n, ast.Call)
                     and isinstance(n.func, ast.Attribute) and n.func.attr == 'transport'][0]
        self.assertTrue(any(isinstance(n, ast.Call) and isinstance(n.func, ast.Name) and n.func.id == 'parse'
                            and len(n.args) == 3 and n.args[1] is transport for n in ast.walk(tree)))
        self.assertEqual(set(creations), {'parse'})
        # Interpreter receives raw bytes solely at parse(call(...)); it cannot inspect them.
        driver = next(n for n in tree.body if isinstance(n, ast.ClassDef) and n.name == 'Driver')
        self.assertFalse(any(isinstance(n, ast.Subscript) for n in ast.walk(driver)))

    def test_random_fault_interleavings_against_independent_world(self):
        import random
        rng = random.Random(61201)
        for trial in range(120):
            self.setUp()
            limit, mode = rng.randrange(1, 55), rng.choice(('lost', 'null', 'busy', 'journal', 'clean'))
            seen = []
            def inject(req, rep):
                seen.append(req)
                if len(seen) == limit:
                    if mode == 'lost':
                        raise OSError('synthetic lost response')
                    if mode == 'null':
                        return self.m.replace(rep, body=b'null')
                    if mode == 'busy' and req.operation in ('runner', 'register'):
                        data = json.loads(rep.body)
                        if isinstance(data, dict) and rep.status != 404:
                            (data['runner'] if req.operation == 'register' else data)['busy'] = True
                            self.world.bad_before_dispatch = not bool(self.world.dispatched)
                            return self.m.replace(rep, body=json.dumps(data).encode())
                    if mode == 'journal':
                        raise self.m.JournalError('synthetic storage lost')
                return rep
            self.world.inject = inject
            try:
                self.run_driver()
            except self.m.Halt:
                self.assert_fenced()
            self.assertLessEqual(self.world.max_outstanding, 1)
            self.assertTrue(all((r.generation, r.runner) in self.world.created for r in self.world.calls
                                if r.operation in ('delete', 'rollback', 'shutdown')))


    def test_real_fsync_order_partial_writes_and_fsync_failure_poison(self):
        # Keep a real successful control: every remote operation observes a
        # completed real fsync for its current intent, not just a write call.
        synced = []
        def sync(fd):
            os.fsync(fd)
            synced.append(self.path.read_bytes())
        previous = self.world.before
        def before(req):
            previous(req)
            self.assertIn(req.nonce.encode(), synced[-1])
        self.world.before = before
        with mock.patch.object(self.m, 'fsync', side_effect=sync):
            self.assertEqual(self.run_driver(), 'idle')
        self.assertGreater(len(synced), len(self.world.calls))
        for stage in ('short', 'write', 'fsync'):
            self.setUp()
            with self.m.Journal(self.path, self.cert) as journal:
                req = self.m.Request(self.m.Phase.MINT_CLEAN, 'local', False, 'fixture-nonce',
                                     1, 'jit-scratch-g1', 0, self.cert.boot, '', self.cert)
                original = os.write
                calls = []
                def write(fd, data):
                    calls.append(1)
                    if stage == 'short' and len(calls) == 1:
                        return original(fd, data[:13])
                    raise OSError('synthetic ENOSPC')
                if stage == 'fsync':
                    patch = mock.patch.object(self.m, 'fsync', side_effect=OSError('synthetic EIO'))
                else:
                    patch = mock.patch.object(self.m.os, 'write', side_effect=write)
                with patch, self.assertRaises(self.m.JournalError):
                    journal.append('observing', req)
                self.assertTrue(journal.poisoned)
                with self.assertRaises(self.m.JournalError):
                    journal.append('observing', req)
            if stage != 'write':
                self.assert_fenced()
            else:
                self.assertEqual(self.world.calls, [])  # no bytes/call; original idle remains safe

    def test_initialization_is_exclusive_and_directory_fsync_is_required(self):
        before = self.path.read_bytes()
        with self.assertRaises(FileExistsError):
            self.m.Journal.initialize(self.path, self.cert)
        self.assertEqual(self.path.read_bytes(), before)
        path = self.path.parent / 'other.jsonl'
        synced = []
        def sync(fd):
            synced.append(stat.S_ISDIR(os.fstat(fd).st_mode))
            if synced[-1]:
                raise OSError('synthetic directory fsync failure')
        with mock.patch.object(self.m, 'fsync', side_effect=sync), self.assertRaises(OSError):
            self.m.Journal.initialize(path, self.cert)
        self.assertEqual(synced, [False, True])
        self.assertEqual(self.world.calls, [])

    def test_every_identity_field_and_registration_field_type_is_checked(self):
        for phase in ('MINT_CLEAN', 'DELIVER_CLEAN', 'START_LOCAL', 'SHUTDOWN_EXIT', 'TARGET', 'TASK', 'RESTORED'):
            for field in (*vars(self.cert.target), 'snapshot_config_time', 'attachments', 'unprivileged'):
                with self.subTest(phase=phase, field=field):
                    self.setUp()
                    def inject(req, rep):
                        if req.phase.name == phase:
                            data = json.loads(rep.body)
                            data['target'][field] = None
                            return self.m.replace(rep, body=json.dumps(data).encode())
                        return rep
                    self.world.inject = inject
                    with self.assertRaises(self.m.Halt):
                        self.run_driver()
                    self.assertEqual(self.world.calls[-1].phase.name, phase)
                    self.assert_fenced()
        for field in ('id', 'name', 'status', 'busy'):
            for value in (None, [], {}, 0, 1.0, 'false'):
                self.setUp()
                def inject(req, rep):
                    if req.operation == 'register':
                        data = json.loads(rep.body)
                        data['runner'][field] = value
                        return self.m.replace(rep, body=json.dumps(data).encode())
                    return rep
                self.world.inject = inject
                with self.assertRaises(self.m.Halt):
                    self.run_driver()
                self.assertEqual(self.world.calls[-1].operation, 'register')
                self.assert_fenced()

    def test_declined_approval_expired_token_and_poll_exhaustion_are_absorbing(self):
        for phase in tuple(p.name for p in self.m.APPROVALS):
            self.setUp()
            original = self.world.approve
            def approve(req):
                return False if req.phase.name == phase else original(req)
            self.world.approve = approve
            with self.assertRaises(self.m.Halt):
                self.run_driver()
            self.assertNotEqual(self.world.calls[-1].phase.name if self.world.calls else None, phase)
            self.assert_fenced()
        self.setUp()
        now = [0]
        def expire(phase):
            if phase == self.m.Phase.NAME:
                now[0] = 3601
        self.world.after_approval = expire
        with self.assertRaises(self.m.Halt):
            self.run_driver(clock=lambda: now[0])
        self.assertEqual(self.world.calls[-1].phase, self.m.Phase.TOKEN_SCOPE)
        self.assert_fenced()
        self.setUp()
        def pending(req, rep):
            if req.phase == self.m.Phase.QUALIFY_ID:
                data = json.loads(rep.body)
                data['status'] = 'offline'
                return self.m.replace(rep, body=json.dumps(data).encode())
            return rep
        self.world.inject = pending
        with self.assertRaises(self.m.Halt):
            self.run_driver(polls=2, sleep=lambda _: None)
        self.assert_fenced()

    def test_behavioral_mutation_controls_fail_at_safety_assertions(self):
        # Seed the two reviewed bug classes into policy, preserving fixture API.
        # A survivor or fixture error fails this test. Each unsafe mutant makes
        # the same safety assertion fail; the ordinary implementation passes.
        for phase, bad_kind, permissive in (('NAME', 'MALFORMED', 'REGISTER_CLEAN'),
                                            ('REGISTER', 'BUSY', 'DELIVER_ID')):
            for mutate in (False, True):
                self.setUp()
                def inject(req, rep):
                    if req.phase.name == phase:
                        if phase == 'NAME':
                            return self.m.replace(rep, body=b'null')
                        data = json.loads(rep.body)
                        data['runner']['busy'] = True
                        return self.m.replace(rep, body=json.dumps(data).encode())
                    return rep
                self.world.inject = inject
                original = self.m.decide
                def decide(p, observation):
                    if mutate and p.name == phase and observation.kind.name == bad_kind:
                        return self.m.Phase[permissive]
                    return original(p, observation)
                def safety_assertion():
                    with self.assertRaises(self.m.Halt):
                        self.run_driver()
                with mock.patch.object(self.m, 'decide', side_effect=decide):
                    if mutate:
                        with self.assertRaises(AssertionError):
                            safety_assertion()
                        self.assertEqual(self.world.dispatched, [1])
                    else:
                        safety_assertion()
                        self.assertFalse(self.world.dispatched)
                self.assertTrue(any(r.phase.name == phase for r in self.world.calls))


    def test_completed_journal_cannot_omit_or_reorder_receipts(self):
        self.run_driver()
        original = [json.loads(line) for line in self.path.read_text().splitlines()]
        self.cert = self.m.replace(self.cert, job='100:2:102')
        for omitted in ('REGISTER', 'START', 'RELEASE', 'EXIT', 'ROLLBACK', 'TASK', 'RESTORED', 'DELETED_SCOPE'):
            rows = [dict(row) for row in original if row['phase'] != omitted]
            for index, row in enumerate(rows):
                row['sequence'] = index
            self.path.write_text(''.join(json.dumps(row) + '\n' for row in rows))
            with self.subTest(omitted=omitted):
                self.assert_fenced()
        self.path.write_text(''.join(json.dumps(row) + '\n' for row in original))
        self.assertEqual(self.run_driver(), 'idle')

    def test_initial_boot_is_pinned_and_completed_job_is_not_released_twice(self):
        self.cert = self.m.replace(self.cert, boot='00000000-0000-4000-8000-000000000099')
        with self.assertRaises(self.m.Halt):
            self.run_driver()
        self.assertEqual(self.world.calls, [])
        self.setUp()
        self.run_driver()
        self.assert_fenced()  # same immutable run:attempt:job, even though idle

    def test_delete_prompt_rechecks_boot_worker_witness_and_exit_job_is_bound(self):
        for phase, field, value in (('DELETE_LOCAL', 'boot', 'foreign'),
                                    ('DELETE_LOCAL', 'worker', True),
                                    ('DELETE_LOCAL', 'witness', 1),
                                    ('SHUTDOWN_EXIT', 'job', '100:2:102'),
                                    ('EXIT', 'head', '0' * 40)):
            self.setUp()
            def inject(req, rep):
                if req.phase.name == phase:
                    data = json.loads(rep.body)
                    data[field] = value
                    return self.m.replace(rep, body=json.dumps(data).encode())
                return rep
            self.world.inject = inject
            with self.assertRaises(self.m.Halt):
                self.run_driver()
            self.assertEqual(self.world.calls[-1].phase.name, phase)
            self.assert_fenced()

    def test_absence_cannot_be_constructed_from_null_and_mutation_null_is_not_ack(self):
        with self.assertRaises(self.m.Halt):
            self.m.Observation(self.m.Kind.ABSENT)
        for operation in ('register', 'deliver', 'start', 'release', 'shutdown', 'rollback', 'boot', 'delete', 'revoke'):
            self.setUp()
            def inject(req, rep):
                return self.m.replace(rep, body=b'null') if req.operation == operation else rep
            self.world.inject = inject
            with self.assertRaises(self.m.Halt):
                self.run_driver()
            self.assertEqual(self.world.calls[-1].operation, operation)
            self.assert_fenced()

    def test_callback_exception_text_never_reaches_journal(self):
        def approve(req):
            raise self.m.Halt('synthetic-secret-marker')
        self.world.approve = approve
        with self.assertRaises(self.m.Halt) as error:
            self.run_driver()
        self.assertNotIn('synthetic-secret-marker', str(error.exception) + self.path.read_text())
        self.assert_fenced()

    def test_random_multi_generation_storage_transport_and_restart_campaigns(self):
        import random
        rng = random.Random(12061201)
        exercised = set()
        for campaign in range(60):
            self.setUp()
            for attempt in range(4):
                self.cert = self.m.replace(self.cert, job=f'100:{campaign + 1}:{attempt + 1}')
                call_fault = rng.randrange(1, 45)
                write_fault = rng.randrange(1, 140)
                mode = rng.choice(('lost', 'null', 'clean'))
                calls, writes = [], []
                original = self.m.Journal.append
                def append(journal, *args, **kwargs):
                    writes.append(1)
                    if len(writes) == write_fault:
                        exercised.add('storage')
                        if rng.choice((False, True)):
                            original(journal, *args, **kwargs)
                        journal.poisoned = True
                        raise self.m.JournalError('synthetic EIO')
                    return original(journal, *args, **kwargs)
                def inject(req, rep):
                    calls.append(req)
                    if len(calls) == call_fault and mode != 'clean':
                        exercised.add(mode)
                        if mode == 'lost':
                            raise OSError('synthetic transport loss')
                        return self.m.replace(rep, status=200, body=b'null')
                    return rep
                self.world.inject = inject
                with mock.patch.object(self.m.Journal, 'append', append):
                    try:
                        self.run_driver()
                    except self.m.Halt:
                        pass
                self.assertLessEqual(self.world.max_outstanding, 1)
                state = json.loads(self.path.read_text().splitlines()[-1])['state']
                if state != 'idle':
                    self.assert_fenced()
                    exercised.add('restart')
                    break
                self.assertFalse(self.world.outstanding)
        self.assertEqual(exercised, {'storage', 'lost', 'null', 'restart'})


    def test_idle_boot_tampering_refuses_before_any_remote_call(self):
        self.run_driver()
        self.cert = self.m.replace(self.cert, job='100:2:102')
        rows = [json.loads(line) for line in self.path.read_text().splitlines()]
        rows[-1]['boot'] = '00000000-0000-4000-8000-000000000099'
        self.path.write_text(''.join(json.dumps(row) + '\n' for row in rows))
        self.assert_fenced()

    def test_past_generation_rollback_task_cannot_authorize_boot(self):
        self.run_driver()
        self.cert = self.m.replace(self.cert, job='100:2:102')
        def stale(req, rep):
            if req.operation in ('rollback', 'task'):
                data = json.loads(rep.body)
                data['task'] = 'fixture-task-1'
                return self.m.replace(rep, body=json.dumps(data).encode())
            return rep
        self.world.inject = stale
        with self.assertRaises(self.m.Halt):
            self.run_driver()
        self.assertEqual(self.world.calls[-1].operation, 'rollback')
        self.assert_fenced()

    def test_model_invariant_failures_cannot_be_swallowed_as_transport_faults(self):
        def violate(req):
            self.assertTrue(False, 'synthetic model invariant violation')
        self.world.before = violate
        with self.assertRaises(self.ModelInvariant):
            try:
                self.run_driver()
            except self.m.Halt:
                pass


    def test_attributed_running_job_waits_but_worker_at_exit_never_resets(self):
        for running in (True, False):
            self.setUp()
            seen = []
            def worker(req, rep):
                if req.phase == self.m.Phase.EXIT and not seen:
                    seen.append(req)
                    data = json.loads(rep.body)
                    data['worker'] = True
                    if running:
                        data.update(unit='running', listener=True, exit=False)
                    return self.m.replace(rep, body=json.dumps(data).encode())
                return rep
            self.world.inject = worker
            if running:
                try:
                    result = self.run_driver(sleep=lambda _: None)
                except self.m.Halt:
                    self.fail('the attributed running job must wait for exit')
                self.assertEqual(result, 'idle')
                self.assertEqual(sum(r.phase == self.m.Phase.EXIT for r in self.world.calls), 2)
            else:
                with self.assertRaises(self.m.Halt):
                    self.run_driver()
                self.assertEqual(self.world.calls[-1].phase, self.m.Phase.EXIT)
                self.assert_fenced()



if __name__ == '__main__':
    unittest.main()
