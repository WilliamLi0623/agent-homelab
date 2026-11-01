"""Exercise the shipped offline preflight CLI with two synthetic artifact sites."""
import json
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest

# PR-G1 lives in this already registered contract module. No launcher or pin
# change is needed; the CI inventory also accounts for these test classes.
import contextlib
import copy
import hashlib
import importlib.machinery
import importlib.util
import io
import os
import stat
from unittest import mock


ENROLL = Path(__file__).resolve().parents[2] / 'tools/enroll/homelab-worker-enroll'


def enroll_module():
    loader = importlib.machinery.SourceFileLoader('offline_enroll', str(ENROLL))
    spec = importlib.util.spec_from_loader(loader.name, loader)
    module = importlib.util.module_from_spec(spec)
    loader.exec_module(module)
    return module


class EnrollContracts(unittest.TestCase):
    def setUp(self):
        self.e = enroll_module()
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name) / 'enroll'
        self.root.mkdir(mode=0o700)
        (self.root / 'slots').mkdir(mode=0o700)
        self.write(self.root / '.lock', b'')
        self.write(self.root / 'policy.json',
                   (ENROLL.parent / 'policy.example.json').read_bytes())
        self.write(self.root / 'homelab-worker-enroll', ENROLL.read_bytes(), 0o700)
        self.policy = json.loads((self.root / 'policy.json').read_bytes())
        # The sandbox is deliberately not a root-owned FH deployment. Only
        # the fixture's external ancestors are exempted, by dev/inode, and
        # the expected uid/gid are changed in memory. Production has no switch.
        external = {(p.stat().st_dev, p.stat().st_ino) for p in self.root.parents}
        original = self.e.check_directory

        def fixture_directory(st, private=False):
            if (st.st_dev, st.st_ino) not in external:
                original(st, private)

        patches = {
            'ENROLL_ROOT': str(self.root), 'HELPER_PATH': str(self.root / 'homelab-worker-enroll'),
            '__file__': str(self.root / 'homelab-worker-enroll'),
            'POLICY_PATH': str(self.root / 'policy.json'),
            'OWNER_UID': os.getuid(), 'OWNER_GID': os.getgid(),
            'check_directory': fixture_directory,
        }
        for key, value in patches.items():
            patcher = mock.patch.object(self.e, key, value)
            patcher.start()
            self.addCleanup(patcher.stop)

    def write(self, path, data, mode=0o600):
        path.write_bytes(data)
        path.chmod(mode)

    def snapshot(self):
        return {str(p.relative_to(self.root)): (p.lstat().st_mode,
                p.read_bytes() if p.is_file() and not p.is_symlink() else None)
                for p in self.root.rglob('*')}

    def cli(self, *argv):
        output = io.StringIO()
        with contextlib.redirect_stdout(output), contextlib.redirect_stderr(output):
            code = self.e.main(list(argv))
        return code, output.getvalue()

    def mint(self, vmid='3000', host='192.0.2.10'):
        before = set((self.root / 'slots').iterdir())
        self.assertEqual(self.cli('mint', '--vmid', vmid, '--host', host),
                         (0, 'ok mint state=minted\n'))
        return (set((self.root / 'slots').iterdir()) - before).pop().name

    def store(self):
        return self.e.context()

    def histories(self, serial):
        return [json.loads(p.read_bytes()) for p in sorted(
            (self.root / 'slots' / serial / 'events').glob('*.json'))]

    def raw_event(self, serial, event_type, **data):
        ctx = self.store()
        history = self.histories(serial)
        return self.e.event(event_type, serial, len(history) + 1, ctx.digests, **data)

    def append(self, serial, event_type, **data):
        ctx = self.store()
        ctx.append(serial, self.raw_event(serial, event_type, **data))

    def advance(self, serial, target):
        if target == 'minted':
            return
        self.assertEqual(self.cli('render', '--serials', serial, '--out',
                                 str(self.root / ('public-' + serial)))[0], 0)
        if target == 'rendered':
            return
        self.assertEqual(self.cli('bind', '--serial', serial, '--bundle-digest', 'a' * 64,
                                 '--check-config-receipt', 'b' * 64)[0], 0)
        if target == 'bound':
            return
        minted = self.histories(serial)[0]
        self.append(serial, 'observed', vmid=minted['vmid'], host=minted['host'],
                    public_key=minted['public_key'], boot_id='1' * 32,
                    create_key='card-one:attempt:1:create')
        if target == 'created':
            return
        for step in self.e.ENROLL_STEPS:
            self.effect(serial, step)
            if target == 'enrolling':
                return
        if target == 'enrolled':
            return
        self.effect(serial, 'verify')
        if target == 'verified':
            return
        self.assertEqual(self.cli('record-probe', '--serial', serial,
                                 '--receipt', 'ok:' + 'c' * 64)[0], 0)
        if target == 'probed':
            return
        for step in self.e.PREPARE_STEPS:
            self.effect(serial, step)
            if target == 'preparing':
                return
        if target == 'prepared':
            return
        self.assertEqual(self.cli('record-consumed', '--serial', serial,
                                 '--run-alias', 'run-one')[0], 0)

    def intent(self, serial, step):
        minted = self.histories(serial)[0]
        args = {
            'E1a': dict(name='eth0', bridge=self.policy['bridge'],
                        hwaddr='02:00:00:00:00:01', type='veth',
                        ip=minted['host'] + '/24', gw=self.policy['gateway'], firewall=True),
            'E1b': dict(group=self.policy['firewall_group']), 'E1c': dict(enable=True),
            'E2a': {}, 'E2b': dict(public_key=minted['public_key']),
            'E2c': dict(public_key=minted['public_key']),
            'E2d': dict(host=minted['host'], worker_id=minted['vmid']), 'E2e': {},
            'E3a': {}, 'verify': {}, 'destroy-key': {},
            'P1': dict(bundle_digest='d' * 64),
            'P2': dict(bundle_effect=serial + '-P1', base='e' * 40, branch='refs/heads/result'),
            'P3': dict(objective_digest='f' * 64),
        }[step]
        return dict(effect_id=serial + '-' + step, substep=step, vmid=minted['vmid'],
                    boot_id='1' * 32, kind=self.e.KINDS[step], arguments=args,
                    claim=self.e.CLAIMS[step])

    def effect(self, serial, step, success=True):
        effect_id = serial + '-' + step
        self.append(serial, 'intent', **self.intent(serial, step))
        boundary = self.e.BOUNDARIES[step]
        self.append(serial, 'exited', effect_id=effect_id, status=0 if success else 1,
                    host='exhausted', guest='exhausted' if 'G' in boundary else 'na',
                    delegate='terminal' if 'D' in boundary else 'na')
        if success:
            self.append(serial, 'readback', effect_id=effect_id, result='match',
                        host='exhausted', guest='exhausted' if 'G' in boundary else 'na')
        self.append(serial, 'settled', effect_id=effect_id,
                    result='succeeded' if success else 'failed')

    def test_closed_classification_before_io_and_all_argument_grammars(self):
        bad = [[], ['reconcile'], ['status'], ['status', '--serial', 'bad'],
               ['status', '--serial', 'a' * 32, '--serial', 'a' * 32],
               ['status', '--serial', 'a' * 32, '--extra', 'x'],
               ['mint', '--vmid=3000', '--host', '192.0.2.10'],
               ['mint', '--vmid', '03000', '--host', '192.0.2.10'],
               ['mint', '--vmid', '3899\n', '--host', '192.0.2.10'],
               ['mint', '--vmid', '2999', '--host', '192.0.2.10'],
               ['mint', '--vmid', '3900', '--host', '192.0.2.10']]
        for value in ('user@host', '-host', '192.0.2.01', '192.0.2.10\n', 'x/y', 'x x'):
            bad.append(['mint', '--vmid', '3000', '--host', value])
        for flag, command in (('--bundle-digest', 'bind'), ('--check-config-receipt', 'bind')):
            for value in ('a' * 63, 'A' * 64, 'g' * 64, 'a' * 64 + '\n', '/a/file'):
                args = ['bind', '--serial', 'a' * 32, '--bundle-digest', 'a' * 64,
                        '--check-config-receipt', 'b' * 64]
                args[args.index(flag) + 1] = value
                bad.append(args)
        for value in ('', 'bad\nreason', 'x\x00y', 'x' * 161, 'secret/path', 'x\x7fy'):
            bad.append(['retire', '--serial', 'a' * 32, '--reason', value])
        for value in ('../x', 'A', 'a b', 'a\n', 'x' * 65):
            bad.append(['record-consumed', '--serial', 'a' * 32, '--run-alias', value])
        for value in ('a' * 64, 'ok:bad', 'maybe:' + 'a' * 64):
            bad.append(['record-probe', '--serial', 'a' * 32, '--receipt', value])
        for value in ('a' * 32 + ',' + 'a' * 32, 'a' * 32 + ',', ''):
            bad.append(['render', '--serials', value, '--out', str(self.root / 'out')])
        for value in ('relative', '/tmp/out', str(self.root), str(self.root / '../out'),
                      str(self.root / 'slots/out'), str(self.root / 'x//y')):
            bad.append(['render', '--serials', 'a' * 32, '--out', value])
        with mock.patch.object(self.e, 'context', side_effect=AssertionError('IO before classify')):
            for args in bad:
                with self.subTest(args=args):
                    code, output = self.cli(*args)
                    self.assertEqual(code, 2)
                    self.assertIn(output, ('refused arguments\n', 'refused subcommand\n'))

    def test_live_commands_are_fixed_refusals_even_without_store(self):
        with mock.patch.object(self.e, 'context', side_effect=AssertionError('live IO')):
            for command in ('observe', 'enroll', 'verify', 'destroy-key', 'prepare'):
                for args in ([], ['--serial', 'a' * 32], ['--anything', 'secret-marker']):
                    self.assertEqual(self.cli(command, *args), (2, 'refused not-implemented\n'))

    def test_policy_closed_schema_and_semantics(self):
        self.e.validate_policy(self.policy)
        mutations = [dict(self.policy, rehearsal=True), dict(self.policy, attempt_limit=2),
                     dict(self.policy, worker_range=[2999, 3899]),
                     dict(self.policy, worker_range=[3000, True]),
                     dict(self.policy, denylist=[]), dict(self.policy, pool='other'),
                     dict(self.policy, tags=['other']), dict(self.policy, bridge='x;y'),
                     dict(self.policy, address_block='192.0.2.1/24'),
                     dict(self.policy, firewall_group='../group'),
                     dict(self.policy, gateway='198.51.100.1')]
        for data in mutations:
            with self.subTest(data=data), self.assertRaises(self.e.Refused):
                self.e.validate_policy(data)
        self.write(self.root / 'policy.json', b'{"attempt_limit":1,"attempt_limit":1}')
        self.assertEqual(self.cli('status', '--serial', 'a' * 32)[0], 2)

    def test_mint_render_bind_and_retire_preserve_private_material(self):
        first = self.mint()
        second = self.mint('3001', '192.0.2.11')
        for serial in (first, second):
            key = self.root / 'slots' / serial / 'host-key'
            self.assertEqual(stat.S_IMODE(key.stat().st_mode), 0o600)
            # OpenSSH independently parses the private container and derives
            # the public key. This subprocess is a test oracle only.
            result = subprocess.run(['/usr/bin/ssh-keygen', '-y', '-f', str(key)],
                                    capture_output=True, timeout=10)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(result.stdout.decode().strip(), self.histories(serial)[0]['public_key'])
        output = self.root / 'public'
        self.assertEqual(self.cli('render', '--serials', first + ',' + second,
                                 '--out', str(output)), (0, 'ok render state=rendered\n'))
        rows = json.loads((output / 'worker-hosts.json').read_bytes())
        self.assertEqual([(r['vmid'], r['host']) for r in rows],
                         [(3000, '192.0.2.10'), (3001, '192.0.2.11')])
        self.assertEqual((output / 'known_hosts').read_text(), ''.join(
            r['host'] + ' ' + r['public_key'] + '\n' for r in rows))
        self.assertEqual((output / 'SSH_HOSTS').read_text(),
                         '192.0.2.10,192.0.2.11,vm101.example.invalid\n')
        self.assertEqual(self.cli('bind', '--serial', first, '--bundle-digest', 'a' * 64,
                                 '--check-config-receipt', 'b' * 64)[0], 0)
        self.assertEqual(self.cli('retire', '--serial', first, '--reason', 'unused')[0], 0)
        before = self.snapshot()
        self.assertEqual(self.cli('status', '--serial', first), (0,
            'ok status state=retired key_destroyed=false interrupted=false\n'))
        self.assertEqual(self.snapshot(), before)
        self.assertTrue((self.root / 'slots' / first / 'host-key').exists())
        self.assertEqual([e['type'] for e in self.histories(first)],
                         ['minted', 'rendered', 'bound', 'retired'])

    def test_every_local_transition_and_every_illegal_pair_preserve_tree(self):
        states = ('minted', 'rendered', 'bound', 'created', 'enrolling', 'enrolled',
                  'verified', 'probed', 'preparing', 'prepared', 'consumed', 'held', 'retired')
        allowed = {'render': {'minted'}, 'bind': {'rendered'}, 'record-probe': {'verified'},
                   'record-consumed': {'prepared'},
                   'retire': {'minted', 'rendered', 'bound', 'held', 'consumed'}}
        for index, state in enumerate(states):
            serial = self.mint(str(3000 + index), '192.0.2.' + str(10 + index))
            self.advance(serial, 'created' if state == 'held' else
                         'minted' if state == 'retired' else state)
            if state == 'held':
                self.effect(serial, 'E1a', success=False)
            if state == 'retired':
                self.cli('retire', '--serial', serial, '--reason', 'unused')
            before = self.snapshot()
            status = self.cli('status', '--serial', serial)
            self.assertEqual(status[0], 0)
            self.assertIn('state=' + state + ' ', status[1])
            self.assertEqual(self.snapshot(), before)
            minted = self.histories(serial)[0]
            repeated_mint = dict(minted, seq=len(self.histories(serial)) + 1)
            with self.assertRaises(self.e.Refused):
                self.store().append(serial, repeated_mint)
            observed = self.raw_event(serial, 'observed', vmid=minted['vmid'],
                host=minted['host'], public_key=minted['public_key'], boot_id='1' * 32,
                create_key='card-one:attempt:1:create')
            if state == 'bound':
                self.assertEqual(self.e.fold(self.histories(serial) + [observed],
                                             self.policy, serial)['state'], 'created')
            else:
                with self.assertRaises(self.e.Refused):
                    self.store().append(serial, observed)
            self.assertEqual(self.snapshot(), before)
            for command in allowed:
                args = {
                    'render': ['render', '--serials', serial, '--out', str(self.root / ('out-' + serial))],
                    'bind': ['bind', '--serial', serial, '--bundle-digest', 'a' * 64,
                             '--check-config-receipt', 'b' * 64],
                    'record-probe': ['record-probe', '--serial', serial, '--receipt', 'ok:' + 'c' * 64],
                    'record-consumed': ['record-consumed', '--serial', serial, '--run-alias', 'run-one'],
                    'retire': ['retire', '--serial', serial, '--reason', 'unused'],
                }[command]
                if state not in allowed[command]:
                    before = self.snapshot()
                    self.assertEqual(self.cli(*args), (2, 'refused transition\n'), (state, command))
                    self.assertEqual(self.snapshot(), before, (state, command))

    def test_every_effect_sequence_and_all_wrong_successors(self):
        serial = self.mint()
        self.advance(serial, 'created')
        for expected in (*self.e.ENROLL_STEPS, 'verify', *self.e.PREPARE_STEPS):
            if expected == 'P1':
                self.cli('record-probe', '--serial', serial, '--receipt', 'ok:' + 'c' * 64)
            for step in self.e.KINDS:
                if step == expected or (step == 'destroy-key' and expected.startswith('P')):
                    continue
                before = self.snapshot()
                with self.subTest(expected=expected, step=step), self.assertRaises(self.e.Refused):
                    self.append(serial, 'intent', **self.intent(serial, step))
                self.assertEqual(self.snapshot(), before)
            self.effect(serial, expected)
        self.cli('record-consumed', '--serial', serial, '--run-alias', 'run-one')
        self.effect(serial, 'destroy-key')  # synthetic event only; no G1 deletion
        self.assertEqual(self.cli('status', '--serial', serial), (0,
            'ok status state=consumed key_destroyed=true interrupted=false\n'))
        self.assertTrue((self.root / 'slots' / serial / 'host-key').exists())

    def test_interrupted_failed_and_retired_effects_never_admit_successors(self):
        for index, failed in enumerate((False, True)):
            serial = self.mint(str(3000 + index), '192.0.2.' + str(10 + index))
            self.advance(serial, 'created')
            if failed:
                self.effect(serial, 'E1a', success=False)
            else:
                self.append(serial, 'intent', **self.intent(serial, 'E1a'))
            self.assertIn('state=held', self.cli('status', '--serial', serial)[1])
            for step in self.e.KINDS:
                before = self.snapshot()
                with self.assertRaises(self.e.Refused):
                    self.append(serial, 'intent', **self.intent(serial, step))
                self.assertEqual(self.snapshot(), before)
            old = self.histories(serial)
            self.assertEqual(self.cli('retire', '--serial', serial, '--reason', 'evidence')[0], 0)
            self.assertEqual(self.histories(serial)[:-1], old)
            with self.assertRaises(self.e.Refused):
                self.append(serial, 'intent', **self.intent(serial, 'destroy-key'))
            self.assertTrue((self.root / 'slots' / serial / 'host-key').exists())

    def test_schema_seq_gap_duplicate_and_corrupt_files(self):
        serial = self.mint()
        path = next((self.root / 'slots' / serial / 'events').iterdir())
        original = path.read_bytes()
        for payload in (original.replace(b'"seq":1', b'"seq":true'),
                        original[:-1] + b',"unknown":1}',
                        original[:-1] + b',"seq":1}', b'[]', b'{}', b'x' * 32769):
            self.write(path, payload)
            self.assertEqual(self.cli('status', '--serial', serial)[0], 2)
        self.write(path, original)
        path.rename(path.with_name('000002-minted.json'))
        self.assertEqual(self.cli('status', '--serial', serial), (2, 'refused store-corrupt\n'))
        path.with_name('000002-minted.json').rename(path)
        duplicate = path.with_name('000001-retired.json')
        self.write(duplicate, original)
        self.assertEqual(self.cli('status', '--serial', serial), (2, 'refused store-corrupt\n'))
        duplicate.unlink()
        self.append(serial, 'rendered', artifacts_digest='a' * 64)
        second = path.with_name('000002-rendered.json')
        second.rename(path.with_name('000003-rendered.json'))
        self.assertEqual(self.cli('status', '--serial', serial), (2, 'refused store-corrupt\n'))

    def test_fh_symlinks_modes_owner_links_and_changed_read_no_retry(self):
        serial = self.mint()
        path = next((self.root / 'slots' / serial / 'events').iterdir())
        original = path.read_bytes()
        for mode in (0o644, 0o620, 0o1600, 0o4600):
            path.chmod(mode)
            self.assertEqual(self.cli('status', '--serial', serial)[0], 2)
        path.chmod(0o600)
        hardlink = self.root / 'hardlink'
        os.link(path, hardlink)
        self.assertEqual(self.cli('status', '--serial', serial)[0], 2)
        hardlink.unlink()
        saved = path.with_name('saved')
        path.rename(saved)
        path.symlink_to(saved)
        self.assertEqual(self.cli('status', '--serial', serial)[0], 2)
        path.unlink()
        saved.rename(path)
        for parent in (self.root, self.root / 'slots', path.parent):
            parent.chmod(0o720)
            self.assertEqual(self.cli('status', '--serial', serial)[0], 2)
            parent.chmod(0o700)
        directory = path.parent
        moved = directory.with_name('saved-events')
        directory.rename(moved)
        directory.symlink_to(moved, target_is_directory=True)
        self.assertEqual(self.cli('status', '--serial', serial)[0], 2)
        directory.unlink()
        moved.rename(directory)
        with mock.patch.object(self.e, 'OWNER_UID', os.getuid() + 1):
            self.assertEqual(self.cli('status', '--serial', serial)[0], 2)
        reads = []
        real_read = os.read

        def changing(fd, count):
            value = real_read(fd, count)
            reads.append(value)
            if len(reads) == 1:
                path.write_bytes(b' ' + original[1:])
            return value

        with mock.patch.object(self.e.os, 'read', side_effect=changing):
            with self.assertRaises(self.e.Refused):
                self.e.read_path(str(path), 0o600, 32768)
        self.assertEqual(len([r for r in reads if r]), 1)

    def test_no_replace_publication_and_interrupted_stage_are_preserved(self):
        fd = self.e.open_directory(str(self.root), private=True)
        self.addCleanup(os.close, fd)
        self.write(self.root / 'immutable', b'original')
        with self.assertRaises(self.e.Refused):
            self.e.publish(fd, 'immutable', b'new')
        self.assertEqual((self.root / 'immutable').read_bytes(), b'original')
        self.assertTrue(list(self.root.glob('.stage-*')))
        with mock.patch.object(self.e, 'rename_noreplace', side_effect=self.e.Refused('publication')):
            with self.assertRaises(self.e.Refused):
                self.e.publish(fd, 'never-published', b'evidence')
        self.assertFalse((self.root / 'never-published').exists())

    def test_fail_closed_without_renameat2_and_ordered_durability(self):
        with mock.patch.object(self.e.ctypes, 'CDLL', side_effect=OSError()):
            with self.assertRaises(self.e.Refused):
                self.e.rename_noreplace(1, 'a', 1, 'b')
        fd = self.e.open_directory(str(self.root), private=True)
        self.addCleanup(os.close, fd)
        operations = []
        real_fsync, real_rename = os.fsync, self.e.rename_noreplace
        def sync(handle):
            operations.append('directory' if stat.S_ISDIR(os.fstat(handle).st_mode) else 'file')
            real_fsync(handle)
        def rename(*args):
            operations.append('rename')
            real_rename(*args)
        with mock.patch.object(self.e.os, 'fsync', side_effect=sync), mock.patch.object(
                self.e, 'rename_noreplace', side_effect=rename):
            self.e.publish(fd, 'durable', b'evidence')
        self.assertEqual(operations, ['file', 'rename', 'directory'])

    def test_output_and_events_never_contain_secret_or_private_path(self):
        private_marker = b'-----BEGIN OPENSSH ' + b'PRIVATE KEY-----'
        secret_marker = b'synthetic-secret-distinct-71'
        path_marker = b'/synthetic/private-binding-distinct-82'
        original = self.e.keypair
        def marked():
            public, secret = original()
            return public, secret + secret_marker + path_marker
        with mock.patch.object(self.e, 'keypair', side_effect=marked):
            serial = self.mint()
        outputs = [self.cli('render', '--serials', serial, '--out', str(self.root / 'public'))[1],
                   self.cli('bind', '--serial', serial, '--bundle-digest', 'a' * 64,
                            '--check-config-receipt', 'b' * 64)[1],
                   self.cli('status', '--serial', serial)[1],
                   self.cli('retire', '--serial', serial, '--reason', 'unused')[1]]
        public_bytes = '\n'.join(outputs).encode() + b''.join(p.read_bytes() for p in
            (self.root / 'slots' / serial / 'events').iterdir()) + b''.join(
                p.read_bytes() for p in (self.root / 'public').iterdir())
        for marker in (private_marker, secret_marker, path_marker,
                       str(self.root / 'slots' / serial / 'host-key').encode()):
            self.assertNotIn(marker, public_bytes)

    def test_isolated_python_ignores_python_environment_and_no_live_imports(self):
        poison = Path(self.tmp.name) / 'poison'
        poison.mkdir()
        (poison / 'sitecustomize.py').write_text('raise RuntimeError("poison")')
        (poison / 'json.py').write_text('raise RuntimeError("poison")')
        env = dict(os.environ, PYTHONPATH=str(poison), PYTHONHOME=str(poison),
                   PYTHONSTARTUP=str(poison / 'sitecustomize.py'), PYTHONINSPECT='1')
        result = subprocess.run([sys.executable, '-I', str(ENROLL), 'observe'], env=env,
                                capture_output=True, timeout=10)
        self.assertEqual((result.returncode, result.stdout, result.stderr),
                         (2, b'refused not-implemented\n', b''))
        self.assertNotIn('subprocess', ENROLL.read_text())
        self.assertNotIn('import socket', ENROLL.read_text())

    def test_self_check_pins_helper_policy_runtime_read_only_and_value_free(self):
        runtime = os.path.realpath(sys.executable)
        sheet = {'schema': 1, 'helper_sha256': hashlib.sha256(ENROLL.read_bytes()).hexdigest(),
                 'policy_sha256': hashlib.sha256((self.root / 'policy.json').read_bytes()).hexdigest(),
                 'runtime': {'path': runtime, 'version': self.e.runtime_version(),
                             'sha256': hashlib.sha256(Path(runtime).read_bytes()).hexdigest()}}
        sheet_path = self.root / 'digest-sheet.json'
        self.write(sheet_path, json.dumps(sheet).encode())
        # Runtime trust ancestry cannot be exercised as root here; keep the
        # actual opened binary and hash, exempt only its ownership metadata.
        real_read = self.e.read_path
        def read(path, mode, bound):
            if path == runtime:
                return Path(path).read_bytes()
            return real_read(path, mode, bound)
        with mock.patch.object(self.e, 'read_path', side_effect=read):
            before = self.snapshot()
            self.assertEqual(self.cli('self-check', '--digest-sheet', str(sheet_path)), (0,
                'ok self-check helper=match policy=match runtime_path=match runtime_version=match runtime_sha256=match\n'))
            self.assertEqual(self.snapshot(), before)
            for field in ('helper_sha256', 'policy_sha256'):
                changed = copy.deepcopy(sheet)
                changed[field] = '0' * 64
                self.write(sheet_path, json.dumps(changed).encode())
                self.assertEqual(self.cli('self-check', '--digest-sheet', str(sheet_path)),
                                 (2, 'refused digest-pin\n'))
            for field, value in (('path', '/synthetic/interpreter'), ('version', '0.0.0'),
                                 ('sha256', '0' * 64)):
                changed = copy.deepcopy(sheet)
                changed['runtime'][field] = value
                self.write(sheet_path, json.dumps(changed).encode())
                before = self.snapshot()
                self.assertEqual(self.cli('self-check', '--digest-sheet', str(sheet_path)),
                                 (2, 'refused runtime-pin\n'))
                self.assertEqual(self.snapshot(), before)

    def test_rfc8032_public_key_vectors(self):
        # Published RFC 8032 section 7.1 test inputs; not deployment secrets.
        for seed, expected in (
            ('9d61b19deffd5a60ba844af492ec2cc44449c5697b326919703bac031cae7f60',
             'd75a980182b10ab7d54bfed3c964073a0ee172f3daa62325af021a68f707511a'),
            ('4ccd089b28ff96da9db6c346ec114e0f5b8a319f35aba624da8cf6ed4fb8a6fb',
             '3d4017c3e843895a92b70aa74d1b7ebc9c982ccf2ec4968cc0cd55f12af4660c')):
            self.assertEqual(self.e.ed25519_public(bytes.fromhex(seed)), bytes.fromhex(expected))

    def test_legal_local_edges_failed_probe_and_clean_retirement(self):
        for index, source in enumerate(('minted', 'rendered', 'bound', 'consumed')):
            serial = self.mint(str(3000 + index), '192.0.2.' + str(10 + index))
            self.advance(serial, source)
            self.assertEqual(self.cli('retire', '--serial', serial, '--reason', 'unused'),
                             (0, 'ok retire state=retired\n'))
            intent = self.intent(serial, 'destroy-key')
            if source in ('minted', 'rendered', 'bound'):
                intent['boot_id'] = None  # Store-only removal, no guest observed.
            self.append(serial, 'intent', **intent)
            self.assertIn('state=held', self.cli('status', '--serial', serial)[1])
        serial = self.mint('3010', '192.0.2.30')
        self.advance(serial, 'verified')
        self.assertEqual(self.cli('record-probe', '--serial', serial, '--receipt', 'failed:' + 'a' * 64),
                         (0, 'ok record-probe state=held\n'))
        self.assertEqual(self.cli('retire', '--serial', serial, '--reason', 'evidence')[0], 0)
        with self.assertRaises(self.e.Refused):
            self.append(serial, 'intent', **self.intent(serial, 'destroy-key'))

    def test_effect_admission_matrix_including_destroy_key(self):
        states = ('minted', 'rendered', 'bound', 'created', 'enrolling', 'enrolled',
                  'verified', 'probed', 'preparing', 'prepared', 'consumed', 'retired')
        expected = {'created': {'E1a'}, 'enrolling': {'E1b'}, 'enrolled': {'verify'},
                    'verified': {'destroy-key'}, 'probed': {'P1', 'destroy-key'},
                    'preparing': {'P2', 'destroy-key'}, 'prepared': {'destroy-key'},
                    'consumed': {'destroy-key'}, 'retired': {'destroy-key'}}
        for index, state in enumerate(states):
            serial = self.mint(str(3000 + index), '192.0.2.' + str(10 + index))
            self.advance(serial, 'minted' if state == 'retired' else state)
            if state == 'retired':
                self.cli('retire', '--serial', serial, '--reason', 'unused')
            history = self.histories(serial)
            for step in self.e.KINDS:
                values = self.intent(serial, step)
                if state == 'retired' and step == 'destroy-key':
                    values['boot_id'] = None
                candidate = self.e.event('intent', serial, len(history) + 1,
                                         self.store().digests, **values)
                before = self.snapshot()
                if step in expected.get(state, set()):
                    result = self.e.fold(history + [candidate], self.policy, serial)
                    self.assertEqual(result['state'], 'held')
                else:
                    with self.subTest(state=state, step=step), self.assertRaises(self.e.Refused):
                        self.store().append(serial, candidate)
                self.assertEqual(self.snapshot(), before)

    def test_effect_events_closed_schemas_types_and_exact_argument_inventory(self):
        serial = self.mint()
        self.advance(serial, 'consumed')
        self.cli('retire', '--serial', serial, '--reason', 'unused')
        history = self.histories(serial)
        for e in history:
            self.e.validate_event(e)
            for changed in (dict(e, unexpected=True), dict(e, seq=True),
                            dict(e, helper_sha256=False), dict(e, serial=['bad'])):
                with self.subTest(kind=e['type']), self.assertRaises(self.e.Refused):
                    self.e.validate_event(changed)
            # Duplicate keys are rejected even when nested inside arguments.
            payload = self.e.encode(e)
            with self.assertRaises(self.e.Refused):
                self.e.closed_json(payload[:-1] + b',"seq":1}')
        for step in self.e.KINDS:
            values = self.intent(serial, step)
            candidate = self.e.event('intent', serial, 1, self.store().digests, **values)
            for arguments in (dict(values['arguments'], unknown='x'), [], None):
                candidate['arguments'] = arguments
                with self.assertRaises(self.e.Refused):
                    self.e.validate_event(candidate)
                    self.e.effect_arguments(candidate, history[0], self.policy)
        for payload in (b'{"x":{"y":1,"y":2}}', b'{"x":NaN}', b'\xff', b'{}\n{}'):
            with self.assertRaises(self.e.Refused):
                self.e.closed_json(payload)

    def test_out_of_order_effect_events_and_missing_or_ambiguous_proofs(self):
        serial = self.mint()
        self.advance(serial, 'created')
        history = self.histories(serial)
        digests = self.store().digests
        intent = self.e.event('intent', serial, len(history) + 1, digests,
                              **self.intent(serial, 'E1a'))
        eid = intent['effect_id']
        exited = self.e.event('exited', serial, len(history) + 2, digests, effect_id=eid,
                              status=0, host='exhausted', guest='na', delegate='terminal')
        readback = self.e.event('readback', serial, len(history) + 3, digests, effect_id=eid,
                                result='match', host='exhausted', guest='na')
        settled = self.e.event('settled', serial, len(history) + 4, digests,
                               effect_id=eid, result='succeeded')
        for suffix in ([exited], [intent, readback], [intent, settled],
                       [intent, exited, exited], [intent, exited, settled],
                       [intent, exited, readback, readback]):
            bad = copy.deepcopy(suffix)
            for number, item in enumerate(bad, len(history) + 1):
                item['seq'] = number
            with self.assertRaises(self.e.Refused):
                self.e.fold(history + bad, self.policy, serial)
        for field, value in (('status', 1), ('host', 'not-exhausted'),
                             ('delegate', 'not-terminal')):
            changed = dict(exited, **{field: value})
            self.assertEqual(self.e.fold(history + [intent, changed], self.policy, serial)['state'], 'held')
            with self.assertRaises(self.e.Refused):
                self.e.fold(history + [intent, changed, readback, settled], self.policy, serial)
            failure = dict(settled, seq=changed['seq'] + 1, result='failed')
            result = self.e.fold(history + [intent, changed, failure], self.policy, serial)
            self.assertEqual((result['state'], result['interrupted']), ('held', False))
        for field, value in (('result', 'mismatch'), ('result', 'refused-destination'),
                             ('result', 'refused-input'), ('result', 'not-exhausted'),
                             ('host', 'not-exhausted')):
            changed = dict(readback, **{field: value})
            with self.assertRaises(self.e.Refused):
                self.e.fold(history + [intent, exited, changed, settled], self.policy, serial)
            result = self.e.fold(history + [intent, exited, changed,
                                          dict(settled, result='failed')], self.policy, serial)
            self.assertEqual(result['state'], 'held')
        # An HG kind additionally requires guest exhaustion for exit AND check.
        serial2 = self.mint('3001', '192.0.2.11')
        self.advance(serial2, 'enrolled')
        history2 = self.histories(serial2)
        intent2 = self.e.event('intent', serial2, len(history2) + 1, digests,
                               **self.intent(serial2, 'verify'))
        exit2 = self.e.event('exited', serial2, len(history2) + 2, digests,
                             effect_id=serial2 + '-verify', status=0, host='exhausted',
                             guest='not-exhausted', delegate='na')
        self.assertEqual(self.e.fold(history2 + [intent2, exit2], self.policy, serial2)['state'], 'held')

    def test_pins_vmid_boot_id_and_nonsecret_argument_bindings_are_enforced(self):
        serial = self.mint()
        self.advance(serial, 'created')
        for field, value in (('vmid', True), ('vmid', 3001), ('boot_id', '2' * 32),
                             ('effect_id', 'e' * 32 + '-E1a'), ('kind', 'other'),
                             ('claim', 'secret-marker'), ('helper_sha256', 'c' * 64),
                             ('policy_sha256', 'c' * 64)):
            candidate = self.raw_event(serial, 'intent', **self.intent(serial, 'E1a'))
            candidate[field] = value
            before = self.snapshot()
            with self.assertRaises(self.e.Refused):
                self.store().append(serial, candidate)
            self.assertEqual(self.snapshot(), before)
        for field, value in (('ip', '192.0.2.99/24'), ('bridge', 'other'),
                             ('gw', '192.0.2.99'), ('firewall', 1), ('hwaddr', 'bad')):
            candidate = self.raw_event(serial, 'intent', **self.intent(serial, 'E1a'))
            candidate['arguments'][field] = value
            with self.assertRaises(self.e.Refused):
                self.store().append(serial, candidate)

    def test_new_output_only_and_batch_preflight_before_any_write(self):
        first = self.mint()
        second = self.mint('3001', '192.0.2.11')
        self.advance(second, 'bound')
        before = self.snapshot()
        self.assertEqual(self.cli('render', '--serials', first + ',' + second,
                                 '--out', str(self.root / 'public')),
                         (2, 'refused transition\n'))
        self.assertEqual(self.snapshot(), before)
        for kind in ('directory', 'symlink', 'file'):
            destination = self.root / ('existing-' + kind)
            if kind == 'directory':
                destination.mkdir(mode=0o700)
            elif kind == 'file':
                self.write(destination, b'original')
            else:
                destination.symlink_to(self.root / 'slots', target_is_directory=True)
            before = self.snapshot()
            self.assertEqual(self.cli('render', '--serials', first, '--out', str(destination))[0], 2)
            self.assertEqual(self.snapshot(), before)

    def test_vmid_and_host_generations_are_not_relabelled_copies(self):
        serial = self.mint()
        before = self.snapshot()
        for args in (('3000', '192.0.2.11'), ('3001', '192.0.2.10'),
                     ('3001', '192.0.2.0'), ('3001', '192.0.2.255'),
                     ('3001', '192.0.2.1'), ('3001', '198.51.100.1')):
            self.assertEqual(self.cli('mint', '--vmid', args[0], '--host', args[1])[0], 2)
            self.assertEqual(self.snapshot(), before)
        self.cli('retire', '--serial', serial, '--reason', 'unused')
        # Clean retired generation: VMID reusable, host never reusable.
        self.mint('3000', '192.0.2.11')
        policy = copy.deepcopy(self.policy)
        policy['denylist'].append(3002)
        self.write(self.root / 'policy.json', json.dumps(policy).encode())
        self.assertEqual(self.cli('mint', '--vmid', '3002', '--host', '192.0.2.12')[0], 2)

    def test_fh_nonregular_leaves_private_ancestry_and_metadata_changes(self):
        path = self.root / 'leaf'
        path.mkdir(mode=0o700)
        with self.assertRaises(self.e.Refused):
            self.e.read_path(str(path), 0o600, 32)
        path.rmdir()
        os.mkfifo(path, 0o600)
        with self.assertRaises(self.e.Refused):
            self.e.read_path(str(path), 0o600, 32)
        path.unlink()
        self.write(path, b'bound')
        with self.assertRaises(self.e.Refused):
            self.e.read_path(str(path), 0o600, 4)
        for path_value in (str(path) + '/', str(self.root / 'x/../leaf'),
                           str(self.root) + '//leaf', str(path) + '\n'):
            with self.assertRaises(self.e.Refused):
                self.e.read_path(path_value, 0o600, 32)
        fd = os.open(path, os.O_RDONLY)
        self.addCleanup(os.close, fd)
        original = os.fstat(fd)
        for field in ('st_dev', 'st_ino', 'st_size', 'st_mode', 'st_uid', 'st_gid',
                      'st_nlink', 'st_mtime_ns', 'st_ctime_ns'):
            changed = mock.Mock(**{key: getattr(original, key) for key in
                                  ('st_dev', 'st_ino', 'st_size', 'st_mode', 'st_uid',
                                   'st_gid', 'st_nlink', 'st_mtime_ns', 'st_ctime_ns')})
            setattr(changed, field, getattr(original, field) + 1)
            os.lseek(fd, 0, os.SEEK_SET)
            with mock.patch.object(self.e.os, 'fstat', side_effect=[original, changed]):
                with self.assertRaises(self.e.Refused):
                    self.e.read_fd(fd, 0o600, 32)

    def test_fh_creation_flags_owner_mode_before_write_and_no_extra_ctypes(self):
        fd = self.e.open_directory(str(self.root), private=True)
        self.addCleanup(os.close, fd)
        flags = []
        real_open, real_write = os.open, os.write
        def opening(name, mode, *args, **kwargs):
            flags.append(mode)
            return real_open(name, mode, *args, **kwargs)
        def writing(handle, payload):
            st = os.fstat(handle)
            self.assertEqual((st.st_uid, st.st_gid, stat.S_IMODE(st.st_mode), st.st_nlink),
                             (os.getuid(), os.getgid(), 0o600, 1))
            return real_write(handle, payload)
        with mock.patch.object(self.e.os, 'open', side_effect=opening), mock.patch.object(
                self.e.os, 'write', side_effect=writing):
            self.e.publish(fd, 'flags', b'evidence')
        self.assertTrue(flags[0] & os.O_EXCL)
        self.assertTrue(flags[0] & os.O_NOFOLLOW)
        self.assertTrue(flags[0] & os.O_CLOEXEC)
        self.assertNotIn('prctl', ENROLL.read_text())

    def test_observed_create_key_matches_the_existing_ops_card_grammar(self):
        serial = self.mint()
        self.advance(serial, 'bound')
        history = self.histories(serial)
        minted = history[0]
        for card in ('1', 'Card_One', 'a' * 96):
            observed = self.raw_event(serial, 'observed', vmid=minted['vmid'],
                host=minted['host'], public_key=minted['public_key'], boot_id='1' * 32,
                create_key=card + ':attempt:1:create')
            self.assertEqual(self.e.fold(history + [observed], self.policy, serial)['state'], 'created')
        for key in ('card:attempt:2:create', 'card:attempt:01:create', 'card:attempt:1:destroy',
                    '../card:attempt:1:create', 'card:attempt:1:create\n'):
            observed = self.raw_event(serial, 'observed', vmid=minted['vmid'],
                host=minted['host'], public_key=minted['public_key'], boot_id='1' * 32, create_key=key)
            with self.assertRaises(self.e.Refused):
                self.e.fold(history + [observed], self.policy, serial)

ROOT = Path(__file__).resolve().parents[2]
FIXTURES = Path(__file__).resolve().parent / 'fixtures'


class DualSiteCLI(unittest.TestCase):
    def probe(self, site, artifacts):
        result = subprocess.run([sys.executable, str(ROOT / 'tools/provisioning/preflight.py'),
            '--offline', '--manifest', str(FIXTURES / ('site-' + site + '.json')),
            '--artifact-dir', str(artifacts)], capture_output=True, text=True, timeout=20)
        self.assertEqual(result.stderr, '')
        return result.returncode, json.loads(result.stdout)

    def test_both_sites_exact_bytes_and_cross_site_substitution(self):
        for site, other in (('a', 'b'), ('b', 'a')):
            with self.subTest(site=site):
                first = self.probe(site, FIXTURES / ('artifacts-' + site))
                self.assertEqual(first[0], 0)
                self.assertEqual(first[1]['status'], 'ready')
                self.assertIn({'location': '/artifacts/4', 'consumer': 'homelab-ops-launch',
                               'status': 'verified'}, first[1]['plan'])
                self.assertEqual(first, self.probe(site, FIXTURES / ('artifacts-' + site)))
                code, result = self.probe(site, FIXTURES / ('artifacts-' + other))
                self.assertEqual(code, 3)
                self.assertEqual(result['status'], 'blocked')

    def test_each_site_rejects_only_the_other_sites_launcher(self):
        for site, other in (('a', 'b'), ('b', 'a')):
            with self.subTest(site=site), tempfile.TemporaryDirectory() as tmp:
                artifacts = Path(tmp) / 'artifacts'
                shutil.copytree(FIXTURES / ('artifacts-' + site), artifacts)
                filename = 'homelab-ops-launch.txt'
                shutil.copyfile(FIXTURES / ('artifacts-' + other) / filename, artifacts / filename)
                code, result = self.probe(site, artifacts)
                self.assertEqual(code, 3)
                self.assertEqual(result['diagnostics'], [
                    {'location': '/artifacts/4', 'category': 'digest_mismatch'}])

    def test_each_site_rejects_every_corrupt_or_missing_artifact(self):
        for site in ('a', 'b'):
            with tempfile.TemporaryDirectory() as tmp:
                artifacts = Path(tmp) / 'artifacts'
                shutil.copytree(FIXTURES / ('artifacts-' + site), artifacts)
                for path in sorted(artifacts.iterdir()):
                    original = path.read_bytes()
                    for mutation in ('corrupt', 'missing'):
                        with self.subTest(site=site, file=path.name, mutation=mutation):
                            if mutation == 'corrupt':
                                path.write_bytes(b'synthetic corruption')
                            else:
                                path.unlink()
                            code, result = self.probe(site, artifacts)
                            self.assertEqual(code, 3)
                            self.assertEqual(result['status'], 'blocked')
                            self.assertIn('digest_mismatch' if mutation == 'corrupt' else 'artifact_missing',
                                          [d['category'] for d in result['diagnostics']])
                            path.write_bytes(original)
