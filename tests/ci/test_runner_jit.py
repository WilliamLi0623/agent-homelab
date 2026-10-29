"""JIT source-only regression suite; all GitHub and pct operations are fakes."""
import contextlib
import base64
import datetime
import importlib.util
import io
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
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
            root = 'rootfs: pool:subvol-241-disk-0\nunprivileged: 1\nhostname: pve-node\n'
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
                self.exit_ready = True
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
        self.api = self.jit.GitHub(settings(), self.http.transport, self.signer, lambda: self.http.now)
        self.pct = FakePct(self.jit)
        self.pct.api = self.http
        self.guest = self.jit.Guest(settings(), self.pct.run, lambda _: None)
        self.cycle = self.jit.Cycle(self.journal, self.api, self.guest, lambda _: None)

    def phase(self, phase, **extra):
        self.journal.begin(1)
        self.journal.save(phase=phase, boot=self.pct.boot, runner_id=123, **extra)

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
            with self.assertRaises(self.jit.Refusal):
                self.cycle.run(n)
        self.assertEqual(self.journal.record['phase'], 'POST_PENDING')
        self.assert_no_mint()
        self.assertEqual(self.http.count('DELETE'), 0)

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

    def test_stop_idle_deletes_and_reads_absence_before_stop(self):
        self.phase('RUNNING')
        self.pct.started = True
        self.http.runner = dict(id=123, name='homelab-runner-g1', busy=False)
        self.cycle.run(1, stop_idle=True)
        self.assertEqual(self.journal.record['phase'], 'COMPLETE')
        self.assertEqual(self.http.count('DELETE'), 1)
        self.assertTrue(any(c[4:6] == ['systemctl', 'stop'] for c in self.pct.calls))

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

    def test_no_secret_in_output_state_or_command_arguments(self):
        out, err = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            self.cycle.run(1)
        observed = out.getvalue() + err.getvalue() + str(self.pct.calls)
        observed += ''.join(p.read_text() for p in self.state.iterdir())
        self.assertNotIn(self.http.secret, observed)
        self.assertNotIn('synthetic-signature', observed)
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
        cfg['runner_uid'] = os.getuid()
        patches = (mock.patch.object(self.guest, 'preflight'), mock.patch.object(self.guest, 'trusted'),
                   mock.patch.object(self.guest.pwd, 'getpwnam', return_value=mock.Mock(pw_gid=os.getgid())))
        with patches[0], patches[1], patches[2]:
            self.guest.receive(cfg, '1', io.BytesIO(FakeAPI.secret.encode()))
            target = self.guest.RUNTIME / 'config-1'
            self.assertEqual(target.stat().st_mode & 0o777, 0o400)
            self.assertEqual(target.stat().st_uid, os.getuid())
            with self.assertRaises(FileExistsError):
                self.guest.receive(cfg, '1', io.BytesIO(b'replacement'))
            self.assertEqual(target.read_bytes(), FakeAPI.secret.encode())

    def test_preflight_refuses_persistent_registration_and_enabled_or_active_service(self):
        cfg = settings()
        install = self.base / 'runner'
        install.mkdir()
        cfg['runner_dir'] = str(install)
        with mock.patch.object(self.guest, 'tmpfs'), mock.patch.object(self.guest, 'stopped', return_value=True), \
                mock.patch.object(self.guest, 'run', side_effect=['disabled\n', '']):
            (install / '.credentials').touch()
            with self.assertRaises(ValueError):
                self.guest.preflight(cfg, '1')
        for enabled in ('enabled', 'static', ''):
            with mock.patch.object(self.guest, 'tmpfs'), mock.patch.object(self.guest, 'stopped', return_value=True), \
                    mock.patch.object(self.guest, 'run', return_value=enabled):
                with self.assertRaises(ValueError):
                    self.guest.preflight(cfg, '1')
        with mock.patch.object(self.guest, 'tmpfs'), mock.patch.object(self.guest, 'stopped', return_value=False):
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


if __name__ == '__main__':
    unittest.main()
