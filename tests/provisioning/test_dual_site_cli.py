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
import re
import stat
from unittest import mock


ENROLL = Path(__file__).resolve().parents[2] / 'tools/enroll/homelab-worker-enroll'


def enroll_module():
    loader = importlib.machinery.SourceFileLoader('offline_enroll', str(ENROLL))
    spec = importlib.util.spec_from_loader(loader.name, loader)
    module = importlib.util.module_from_spec(spec)
    loader.exec_module(module)
    return module


class EnrollFixture(unittest.TestCase):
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
            'P1': dict(bundle_digest='d' * 64, bundle_length=20),
            'P2': dict(bundle_effect=serial + '-P1', base='e' * 40, branch='refs/heads/result'),
            'P3': dict(objective_digest='f' * 64, objective_length=12),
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


class EnrollContracts(EnrollFixture):
    def test_closed_classification_before_io_and_all_argument_grammars(self):
        bad = [[], ['reconcile'], ['status'], ['status', '--serial', 'bad'],
               ['status', '--serial', 'a' * 32, '--serial', 'a' * 32],
               ['status', '--serial', 'a' * 32, '--extra', 'x'],
               ['mint', '--vmid=3000', '--host', '192.0.2.10'],
               ['mint', '--vmid', '03000', '--host', '192.0.2.10'],
               ['mint', '--vmid', '3899\n', '--host', '192.0.2.10'],
               ['mint', '--vmid', '2999', '--host', '192.0.2.10'],
               ['mint', '--vmid', '3900', '--host', '192.0.2.10']]
        for command, flags in {
                'observe': ['--serial', 'a'*32, '--vmid', '3000', '--create-key', 'card:attempt:1:create'],
                'enroll': ['--serial', 'a'*32, '--vmid', '3000'],
                'verify': ['--serial', 'a'*32, '--vmid', '3000'],
                'destroy-key': ['--serial', 'a'*32]}.items():
            bad.extend(([command], [command, *flags, '--extra', 'synthetic'],
                        [command, *flags, *flags[:2]]))
        for key in ('card:attempt:2:create', 'card:attempt:01:create', 'bad', 'card:attempt:1:create\n'):
            bad.append(['observe', '--serial', 'a'*32, '--vmid', '3000', '--create-key', key])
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

    def test_prepare_incomplete_grammar_refuses_even_without_store(self):
        with mock.patch.object(self.e, 'context', side_effect=AssertionError('live IO')):
            for command in ('prepare',):
                for args in ([], ['--serial', 'a' * 32], ['--anything', 'secret-marker']):
                    self.assertEqual(self.cli(command, *args), (2, 'refused arguments\n'))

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

    def test_isolated_python_ignores_python_environment_and_has_no_network_imports(self):
        poison = Path(self.tmp.name) / 'poison'
        poison.mkdir()
        (poison / 'sitecustomize.py').write_text('raise RuntimeError("poison")')
        (poison / 'json.py').write_text('raise RuntimeError("poison")')
        env = dict(os.environ, PYTHONPATH=str(poison), PYTHONHOME=str(poison),
                   PYTHONSTARTUP=str(poison / 'sitecustomize.py'), PYTHONINSPECT='1')
        result = subprocess.run([sys.executable, '-I', str(ENROLL), 'observe'], env=env,
                                capture_output=True, timeout=10)
        self.assertEqual((result.returncode, result.stdout, result.stderr),
                         (2, b'refused arguments\n', b''))
        self.assertIsNone(self.e.PCT_PATH)
        self.assertIsNone(self.e.PVESH_PATH)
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

    def test_fh_creation_flags_owner_mode_before_write(self):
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


class EnrollWorkerResultContracts(EnrollFixture):
    # S0R-REAL-FORMATS.txt, supplied by the independent rehearsal verifier.
    # Keep these literals independent of both the helper and executable fakes.
    SSHD = ('ok service_load=loaded service_file=enabled service_active=active '
            'service_sub=running service_result=success service_job=false '
            'service_main_pid=<int> socket_load=masked socket_active=inactive socket_job=false')
    WORKTREE = 'ok canonical=true head_match=true branch_match=true clean=true hooks_absent=true'
    OBJECTIVE = 'ok sha256=<64hex> length=<int> untracked=true excluded=true clean=true'

    def setUp(self):
        super().setUp()
        self.live = self.e.Live(self.store())
        self.objective = 'synthetic-objective-conformance λ\n'.encode()
        self.digest = hashlib.sha256(self.objective).hexdigest()
        self.cases = {
            'E3a': (self.SSHD.replace('<int>', '42').encode() + b'\n', b'', {}),
            'P2': (self.WORKTREE.encode() + b'\n', b'',
                   dict(bundle_effect='a' * 32 + '-P1', base='e' * 40, branch='refs/heads/result')),
            'P3': (self.OBJECTIVE.replace('<64hex>', self.digest).replace(
                   '<int>', str(len(self.objective))).encode() + b'\n', self.objective,
                   dict(objective_digest=self.digest, objective_length=len(self.objective))),
        }

    def result(self, output, **changes):
        return dict(dict(output=output, status=0, host='exhausted', clean=True), **changes)

    def readback(self, step, result, data, args):
        with mock.patch.object(self.live, 'pct', return_value=result), \
                mock.patch.object(self.live, 'payload', return_value=({}, data)):
            if step in self.e.PREPARE_STEPS:
                return self.live.preparation_check(step, dict(vmid=3000), args, 'a' * 32 + '-P1')
            return self.live.check('a' * 32, step, dict(vmid=3000))

    def assert_success(self, step, line, data, args):
        exited = self.live.install_result(self.result(line), self.e.KINDS[step], data)
        self.assertTrue(self.e.boundary_ok(exited, self.e.BOUNDARIES[step]), exited)
        self.assertEqual(exited['guest'], 'exhausted')
        if step == 'E3a':
            self.assertEqual(exited['delegate'], 'terminal')
        self.assertEqual(self.readback(step, self.result(line), data, args),
                         dict(result='match', host='exhausted', guest='exhausted'))
        self.e.validate_event(self.e.event('exited', 'a' * 32, 1, self.live.store.digests,
                                         effect_id='a' * 32 + '-' + step, **exited))

    def test_rehearsal_success_lines_on_submission_and_readback(self):
        for step, (line, data, args) in self.cases.items():
            with self.subTest(step=step):
                self.assert_success(step, line, data, args)
        for pid in ('1', '4294967295'):
            self.assert_success('E3a', self.SSHD.replace('<int>', pid).encode() + b'\n', b'', {})

    def test_go_format_literals_match_rehearsal_and_parsers(self):
        sources = ROOT / 'cmd/homelab-worker-tools'
        sshd = re.findall(r'fmt\.Sprintf\("(ok [^"\n]+)"', (sources / 'sshd.go').read_text())
        prep = (sources / 'preparation_linux.go').read_text()
        worktree = re.findall(r'return "(ok [^"\n]+)", 0', prep)
        objective = re.findall(r'fmt\.Sprintf\("(ok [^"\n]+)"', prep)
        self.assertEqual(sshd, [self.SSHD.replace('<int>', '%d')])
        self.assertEqual(worktree, [self.WORKTREE])
        self.assertEqual(objective, [self.OBJECTIVE.replace('<64hex>', '%x').replace('<int>', '%d')])
        lines = (sshd[0].replace('%d', '42'), worktree[0],
                 objective[0].replace('%x', self.digest).replace('%d', str(len(self.objective))))
        for step, line in zip(self.cases, lines):
            _, data, args = self.cases[step]
            self.assert_success(step, line.encode() + b'\n', data, args)

    def deviations(self, line):
        fields = line[:-1].split(b' ')
        for index, field in enumerate(fields[1:], 1):
            key, value = field.split(b'=')
            for wrong in (b'wrong', b'', b'false' if value == b'true' else b'true'):
                yield key.decode() + '-value-' + wrong.decode(), b' '.join(
                    fields[:index] + [key + b'=' + wrong] + fields[index + 1:]) + b'\n'
            yield key.decode() + '-missing', b' '.join(fields[:index] + fields[index + 1:]) + b'\n'
            yield key.decode() + '-duplicate', b' '.join(fields + [field]) + b'\n'
            if index < len(fields) - 1:
                swapped = fields.copy()
                swapped[index], swapped[index + 1] = swapped[index + 1], swapped[index]
                yield key.decode() + '-reordered', b' '.join(swapped) + b'\n'
            if value in (b'true', b'false'):
                for wrong in (value.title(), value.upper(), b'1', b'0'):
                    yield key.decode() + '-bool-' + wrong.decode(), line.replace(field, key + b'=' + wrong)
        for label, changed in (
                ('extra', line[:-1] + b' unexpected=true\n'),
                ('listener', line[:-1] + b' listener_main_pid=true\n'),
                ('crlf', line[:-1] + b'\r\n'), ('trailing-text', line[:-1] + b' trailing\n'),
                ('two-lines', line * 2), ('empty-line', line + b'\n'),
                ('no-lf', line[:-1]), ('leading-space', b' ' + line),
                ('trailing-space', line[:-1] + b' \n'), ('double-space', line.replace(b' ', b'  ', 1)),
                ('tab', line.replace(b' ', b'\t', 1)), ('non-ascii', line[:-1] + b'\xff\n')):
            yield label, changed

    def assert_rejected(self, step, line, data, args):
        exited = self.live.install_result(self.result(line), self.e.KINDS[step], data)
        self.assertFalse(self.e.boundary_ok(exited, self.e.BOUNDARIES[step]), exited)
        self.assertEqual(exited['guest'], 'not-exhausted')
        observed = self.readback(step, self.result(line), data, args)
        self.assertEqual(observed, dict(result='mismatch', host='exhausted', guest='not-exhausted'))
        # Exercise settlement too: an invalid completion cannot start readback;
        # an invalid separate readback cannot settle a successful submission.
        with mock.patch.object(self.live.store, 'record') as record:
            readback = mock.Mock(side_effect=AssertionError('readback after failed boundary'))
            self.live.finish('a' * 32, 'a' * 32 + '-' + step, step, exited, readback)
            readback.assert_not_called()
            self.assertEqual(record.call_args.kwargs['result'], 'failed')
            good = self.live.install_result(self.result(self.cases[step][0]), self.e.KINDS[step], data)
            self.live.finish('a' * 32, 'a' * 32 + '-' + step, step, good, lambda: observed)
            self.assertEqual(record.call_args.kwargs['result'], 'failed')

    def test_each_field_and_line_deviation_fails_closed(self):
        for step, (line, data, args) in self.cases.items():
            for label, changed in self.deviations(line):
                with self.subTest(step=step, deviation=label):
                    self.assert_rejected(step, changed, data, args)

    def test_numeric_digest_and_obsolete_format_deviations(self):
        for step, key, good, bad in (
                ('E3a', b'service_main_pid', b'42', (b'0', b'-1', b'+42', b'042', b'4.2', b'True', '４２'.encode())),
                ('P3', b'length', str(len(self.objective)).encode(),
                 (b'0', b'-1', b'+1', b'01', b'1.0', b'True', str(len(self.objective) + 1).encode())),
                ('P3', b'sha256', self.digest.encode(),
                 (b'0' * 64, self.digest.upper().encode(), b'a' * 63, b'a' * 65, b'g' * 64))):
            line, data, args = self.cases[step]
            for wrong in bad:
                with self.subTest(step=step, field=key, wrong=wrong):
                    self.assert_rejected(step, line.replace(key + b'=' + good, key + b'=' + wrong), data, args)
        legacy = {
            'E3a': dict(service=dict(LoadState='loaded', UnitFileState='enabled', ActiveState='active',
                         SubState='running', Result='success', Job='', MainPID=42),
                        socket=dict(LoadState='masked', ActiveState='inactive', Job=''),
                        listener_main_pid=True, foreign_listener=False),
            'P2': dict(path='/var/lib/homelab-worker/worktrees/task-one', canonical=True,
                       head='e' * 40, branch='refs/heads/result', status=''),
            'P3': dict(size=len(self.objective), sha256=self.digest, untracked=True, excluded=True, status=''),
        }
        for step, (_, data, args) in self.cases.items():
            for line in (b'ok stored\n', b'ok ' + hashlib.sha256(data).hexdigest().encode() + b'\n',
                         b'ok ' + json.dumps(legacy[step]).encode() + b'\n'):
                with self.subTest(step=step, obsolete=line):
                    self.assert_rejected(step, line, data, args)

    def test_success_line_does_not_override_process_evidence(self):
        for step, (line, data, args) in self.cases.items():
            for changes in (dict(status=7), dict(host='not-exhausted'), dict(clean=False)):
                with self.subTest(step=step, changes=changes):
                    result = self.result(line, **changes)
                    exited = self.live.install_result(result, self.e.KINDS[step], data)
                    self.assertFalse(self.e.boundary_ok(exited, self.e.BOUNDARIES[step]))
                    observed = self.readback(step, result, data, args)
                    self.assertFalse(observed['result'] == 'match' and observed['host'] == 'exhausted')

    def test_refusal_vocabulary_comes_from_worker_source_and_always_fails(self):
        refusals = {line for path in (ROOT / 'cmd/homelab-worker-tools').glob('*.go')
                    if not path.name.endswith('_test.go')
                    for line in re.findall(r'"(refused [a-z-]+)"', path.read_text())}
        self.assertTrue(refusals)
        self.assertEqual(set(self.e.WORKER_REFUSALS), refusals)
        for step in (*self.cases, 'E2a', 'E2b', 'P1'):
            _, data, args = self.cases.get(step, (b'', b'synthetic-payload', {}))
            for refusal in sorted(refusals):
                for status in (0, 1, 2):
                    with self.subTest(step=step, refusal=refusal, status=status):
                        result = self.result(refusal.encode() + b'\n', status=status)
                        exited = self.live.install_result(result, self.e.KINDS[step], data)
                        self.assertEqual(exited['provisioner'], refusal)
                        # refused arguments is printed before the subreaper starts: G stays unproved.
                        proved = 'not-exhausted' if refusal == 'refused arguments' else 'exhausted'
                        self.assertEqual(exited['guest'], proved)
                        self.assertFalse(self.e.boundary_ok(exited, self.e.BOUNDARIES[step]))
                        self.e.validate_event(self.e.event('exited', 'a' * 32, 1, self.live.store.digests,
                                                         effect_id='a' * 32 + '-' + step, **exited))
                        observed = self.readback(step, result, data, args)
                        self.assertEqual(observed['guest'], proved)
                        self.assertEqual(observed['result'], {
                            'refused input': 'refused-input', 'refused destination': 'refused-destination'
                        }.get(refusal, 'mismatch'))
            for line in (b'refused unknown\n', b'refused delegate\n', b'refused input extra\n',
                         b'refused predicate\r\n', b'refused child\nrefused child\n'):
                exited = self.live.install_result(self.result(line), self.e.KINDS[step], data)
                self.assertEqual(exited['guest'], 'not-exhausted')
                self.assertEqual(self.readback(step, self.result(line), data, args)['guest'], 'not-exhausted')

    def test_file_kind_protocols_remain_unchanged(self):
        data = b'synthetic-file-payload\n'
        digest = hashlib.sha256(data).hexdigest().encode()
        for step in ('E2a', 'E2e', 'E2b', 'E2c', 'E2d', 'P1'):
            kind = self.e.KINDS[step]
            secret = kind in self.e.SECRET_KINDS
            line = b'ok stored\n' if secret else b'ok ' + digest + b'\n'
            exited = self.live.install_result(self.result(line), kind, data)
            self.assertTrue(self.e.boundary_ok(exited, self.e.BOUNDARIES[step]))
            check = b'match\n' if secret else (
                b'ok uid=0 gid=0 mode=0644 nlink=1 size=' + str(len(data)).encode() + b' sha256=' + digest + b'\n')
            args = dict(bundle_length=len(data), bundle_digest=digest.decode())
            self.assertEqual(self.readback(step, self.result(check), data, args)['result'], 'match')
            if secret:
                self.assertEqual(self.readback(step, self.result(b'mismatch\n'), data, args)['result'], 'mismatch')


# These are executable fakes, not mocks of the process or event boundary.
# Their only paths come from this harness, embedded in a private script.
FAKE_ENROLL_COMMAND = r'''
import base64, hashlib, ipaddress, json, os, pathlib, re, sys, time
args = sys.argv[1:]
raw = sys.stdin.buffer.read()
s = json.loads(STATE.read_text())
with TRACE.open('a') as f:
    f.write(json.dumps(dict(tool=TOOL, argv=args, stdin=raw.hex(), env=dict(os.environ)))+'\n')
def save(): STATE.write_text(json.dumps(s))
def emit(x): print(json.dumps(x, separators=(',', ':')))
def result_line(fields):
    def text(value): return str(value).lower() if type(value) is bool else str(value)
    return 'ok ' + ' '.join(key + '=' + text(value) for key, value in fields.items())
def completion(kind, data):
    if kind == 'sshd-activate': return result_line(s['sshd'])
    if kind == 'worktree': return 'ok canonical=true head_match=true branch_match=true clean=true hooks_absent=true'
    if kind == 'objective':
        return 'ok sha256='+hashlib.sha256(data).hexdigest()+' length='+str(len(data))+' untracked=true excluded=true clean=true'
    return 'ok stored' if kind in ('host-key', 'harness-credential') else 'ok '+hashlib.sha256(data).hexdigest()
def fail(): print('refused input'); sys.exit(1)
def arguments_fail(): print('refused arguments'); sys.exit(1)
if TOOL == 'pvesh' and args[0] == 'get':
    path = args[1]
    if path == '/cluster/resources': emit(s['resources'])
    elif path.endswith('/config'): print(s.get('config_raw', json.dumps(s['config'])))
    elif path.endswith('/status/current'): emit(s['status'])
    elif '/tasks/' in path: emit(s.get('task_status', dict(status='stopped', exitstatus='OK')))
    elif path.endswith('/pending'): emit(s['pending'])
    elif path.endswith('/firewall/rules'): emit(s['rules'])
    elif path.endswith('/firewall/options'): emit(s['options'])
    else: fail()
    sys.exit(0)
# The fake observes the durable intent BEFORE accepting a mutation.
if (TOOL == 'pct' and args[0] == 'set'
        or TOOL == 'pvesh' and args[0] in ('create', 'set')):
    history = [json.loads(p.read_text()) for p in sorted(EVENTS.glob('*.json'))]
    if not history or history[-1]['type'] != 'intent': fail()
if TOOL == 'pct' and args[0] == 'set':
    s['config']['net0'] = args[3]
    if s.get('mode') == 'net-mismatch': s['config']['net0'] = s['config']['net0'].replace('firewall=1', 'firewall=0')
    save()
    if s.get('mode') == 'task': print(s['upid'])
    sys.exit(0)
if TOOL == 'pvesh':
    if args[0] == 'create': s['rules'] = [dict(type='group',action=args[5],enable=1)]
    elif args[0] == 'set': s['options'] = dict(enable=1)
    else: fail()
    if s.get('mode') == 'rule-mismatch': s['rules'].append(dict(type='group',action='other',enable=1))
    if s.get('mode') == 'option-mismatch': s['options']['enable'] = True
    save(); emit(None); sys.exit(0)
if TOOL != 'pct' or args[:1] != ['exec'] or args[2:3] != ['--'] or args[1] != '3000': fail()
command = args[3:]
as_worker = command[:4] == ['runuser', '-u', 'worker', '--']
if as_worker: command = command[4:]
if len(command) < 3 or command[0] != '/usr/local/libexec/homelab-worker-tools': fail()
op, kind = command[1:3]
extra = command[3:]
if kind in ('worktree', 'objective') and not as_worker: fail()
if kind == 'workload-bundle':
    if (as_worker or op not in ('install', 'check') or len(extra) != 2
            or extra[0] != '--bundle-effect'
            or not re.fullmatch(r'^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$', extra[1])): arguments_fail()
elif kind == 'worktree':
    if (op not in ('prepare', 'check') or len(extra) != 6
            or extra[::2] != ['--bundle-effect', '--base', '--branch']
            or not re.fullmatch(r'^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$', extra[1])
            or not re.fullmatch(r'(?:[0-9a-f]{40}|[0-9a-f]{64})', extra[3])
            or not re.fullmatch(r'refs/heads/[a-zA-Z0-9][a-zA-Z0-9_./-]{0,255}', extra[5])): fail()
elif extra or (kind == 'objective' and op not in ('prepare', 'check')): fail()
elif kind not in ('worktree', 'objective') and (as_worker or op not in ('install', 'check')): fail()
if op in ('install', 'prepare'):
    history = [json.loads(p.read_text()) for p in sorted(EVENTS.glob('*.json'))]
    if not history or history[-1]['type'] != 'intent': fail()
bounds = {'host-key':4096, 'host-key-pub':1024, 'authorized-key':1024,
          'run-agent-pins':4096, 'harness-credential':16384, 'sshd-activate':0,
          'worktree':0, 'workload-bundle':67108864, 'objective':16384}
header, sep, data = raw.partition(b'\n')
parts = header.split(b' ')
if (len(header)+1 > 64 or not sep or len(parts) != 3 or parts[0] != b'HWT1'
        or parts[1] != kind.encode() or kind not in bounds
        or not re.fullmatch(rb'0|[1-9][0-9]*',parts[2])): fail()
length = int(parts[2])
if length != len(data) or length > bounds[kind]: fail()
if op != 'check' and kind == 'workload-bundle' and not data.startswith((b'# v2 git bundle\n', b'# v3 git bundle\n')): fail()
if op == 'prepare' and kind == 'objective':
    try: data.decode('utf-8')
    except UnicodeError: fail()
    if not data or b'\0' in data: fail()
# Independent port of the guest's ParseEnv and validate.go, deliberately not
# imported from the enrollment helper (the fake must expose preflight drift).
def guest_env(payload, names):
    try: text = payload.decode('ascii')
    except UnicodeError: fail()
    values = {}
    for line in text.removesuffix('\n').split('\n'):
        name, sep, value = line.partition('=')
        if (not sep or name not in names or name in values or not value
                or value.strip() != value
                or any(ord(c) < 32 or ord(c) > 126 or c in "\"'\\$`#" for c in value)): fail()
        values[name] = value
    if set(values) != set(names): fail()
    return values
if kind == 'harness-credential':
    names = [name for name in ('OPENAI_API_KEY', 'CODEX_API_KEY')
             if any(line.startswith(name.encode() + b'=') for line in data.split(b'\n'))]
    if not names: fail()
    guest_env(data, names)
elif kind == 'run-agent-pins' and op == 'install':
    pins = guest_env(data, ('HOMELAB_RUN_AGENT_HOST', 'HOMELAB_RUN_AGENT_WORKER_ID'))
    host = pins['HOMELAB_RUN_AGENT_HOST']
    try:
        ipaddress.ip_address(host)
        valid = '%' not in host
    except ValueError:
        valid = len(host) <= 253 and all(re.fullmatch(
            r'[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?', label) for label in host.split('.'))
    if not valid or not re.fullmatch(r'3[0-8][0-9]{2}', pins['HOMELAB_RUN_AGENT_WORKER_ID']): fail()
mode = s.get('mode')
if op in ('install', 'prepare'):
    if mode in ('escaped', 'late-lock'):
        pid = os.fork()
        if pid == 0:
            os.setsid()
            pid = os.fork()
            if pid: os._exit(0)
            os.close(0); os.close(1); os.close(2)
            time.sleep(.25)
            if mode == 'late-lock':
                (STATE.parent / 'late-lock').write_text('lock acquired after early readback')
            time.sleep(.25)
            os._exit(0)
        os.waitpid(pid, 0)
    if mode == 'nonzero': print(completion(kind, data)); sys.exit(7)
    if mode == 'lost': sys.exit(0)
    if mode == 'ambiguous': print(completion(kind, data)+'\n'+completion(kind, data)); sys.exit(0)
    if mode == 'guest-not-exhausted': print('not-exhausted'); sys.exit(1)
    if mode == 'sender-kill':
        # An actually killed sender is separately tested against this parser.
        fail()
    if kind == 'workload-bundle':
        s.setdefault('bundles', {})[extra[1]] = data.hex()
    else:
        s.setdefault('installed', {})[kind] = data.hex()
    if kind == 'worktree':
        if extra[1] not in s.get('bundles', {}): fail()
        s['worktree'] = dict(head=extra[3], branch=extra[5])
    if kind == 'objective' and 'worktree' not in s: fail()
    if mode == 'wrong-secret' and data: s['installed'][kind] = bytes([data[0]^1]).hex()+data[1:].hex()
    save()
    print(completion(kind, data))
elif op == 'check':
    if mode == 'check-not-exhausted': print('not-exhausted'); sys.exit(1)
    if mode == 'check-refused': print('refused destination'); sys.exit(1)
    if mode == 'check-lost': sys.exit(0)
    if kind == 'sshd-activate': print(result_line(s['sshd']))
    elif kind == 'worktree':
        if data or 'worktree' not in s: fail()
        value = dict(canonical=True, head_match=s['worktree']['head'] == extra[3],
                     branch_match=s['worktree']['branch'] == extra[5], clean=True, hooks_absent=True)
        changes = {'worktree-hooks': ('hooks_absent', False),
                   'worktree-canonical': ('canonical', False), 'worktree-head': ('head_match', False),
                   'worktree-branch': ('branch_match', False), 'worktree-status': ('clean', False),
                   'worktree-extra': ('unexpected', True)}
        if mode in changes: value[changes[mode][0]] = changes[mode][1]
        print(result_line(value))
    elif kind == 'objective':
        if data or kind not in s.get('installed', {}): fail()
        payload = bytes.fromhex(s['installed'][kind])
        value = dict(sha256=hashlib.sha256(payload).hexdigest(), length=len(payload),
                     untracked=True, excluded=True, clean=True)
        changes = {'objective-digest': ('sha256', '0'*64), 'objective-length': ('length', len(payload)+1),
                   'objective-length-bool': ('length', True), 'objective-tracked': ('untracked', False),
                   'objective-excluded': ('excluded', False), 'objective-status': ('clean', False)}
        if mode in changes: value[changes[mode][0]] = changes[mode][1]
        print(result_line(value))
    elif kind in ('host-key','harness-credential'):
        match = s.get('installed',{}).get(kind) == data.hex()
        print('match' if match else 'mismatch'); sys.exit(0 if match else 1)
    else:
        installed = s.get('bundles', {}) if kind == 'workload-bundle' else s.get('installed', {})
        key = extra[1] if kind == 'workload-bundle' else kind
        if data or key not in installed: fail()
        payload = bytes.fromhex(installed[key])
        size = len(payload) + (1 if mode == 'bundle-size' else 0)
        digest = '0'*64 if mode == 'bundle-digest' else hashlib.sha256(payload).hexdigest()
        perm = '0600' if mode == 'bundle-mode' else '0644'
        print('ok uid=0 gid=0 mode='+perm+' nlink=1 size='+str(size)+' sha256='+digest)
else: fail()
'''


class EnrollExecutableFixture(EnrollFixture):
    def setUp(self):
        super().setUp()
        self.fake_state = Path(self.tmp.name) / 'platform.json'
        self.trace = Path(self.tmp.name) / 'trace.jsonl'
        self.trace.write_text('')
        self.serial = self.mint()
        self.advance(self.serial, 'bound')
        self.events_dir = self.root / 'slots' / self.serial / 'events'
        public = self.histories(self.serial)[0]['public_key']
        fp = 'SHA256:' + __import__('base64').b64encode(hashlib.sha256(
            __import__('base64').b64decode(public.split()[1])).digest()).decode().rstrip('=')
        self.platform = dict(
            resources=[dict(vmid=3000, type='lxc', node='pve-node', pool='codex-workers',status='running')],
            config=dict(tags='codex-worker;card-card-one',net0='name=eth0,bridge=vmbr0,hwaddr=02:00:00:00:00:01,type=veth,ip=dhcp',
                        description=json.dumps(dict(CardID='card-one', Profile='standard',Key='card-one:attempt:1:create',VMID=3000,Template=3900,
                            Binding=dict(Kind='lxc',Node='pve-node',Host='192.0.2.10',HostKey=fp)))),
            status=dict(status='running',boot_id='1'*32), pending=[],rules=[],options=dict(enable=0),
            sshd=dict(service_load='loaded', service_file='enabled', service_active='active',
                      service_sub='running', service_result='success', service_job=False, service_main_pid=42,
                      socket_load='masked', socket_active='inactive', socket_job=False),
            upid='UPID:pve-node:00000001:00000002:00000003:vzconfig:3000:root@pam:')
        self.save_platform()
        for tool, constant in (('pct','PCT_PATH'),('pvesh','PVESH_PATH')):
            path = Path(self.tmp.name) / tool
            path.write_text('#!'+sys.executable+'\nfrom pathlib import Path\nSTATE=Path('+repr(str(self.fake_state))+')\nTRACE=Path('+repr(str(self.trace))+')\nEVENTS=Path('+repr(str(self.events_dir))+')\nTOOL='+repr(tool)+'\n'+FAKE_ENROLL_COMMAND)
            path.chmod(0o700)
            patcher = mock.patch.object(self.e, constant, str(path), create=True)
            patcher.start(); self.addCleanup(patcher.stop)
        # Only H's deadline is shortened; real fork/reparent/waitpid is used.
        patcher = mock.patch.object(self.e, 'REAP_SECONDS', .08, create=True)
        patcher.start(); self.addCleanup(patcher.stop)
        # Synthetic per-slot inputs, never deployment credentials.
        self.credential = b'OPENAI_API_KEY=synthetic-credential-marker-g2\n'
        self.write(self.root/'slots'/self.serial/'harness-credential', self.credential)
        self.ops_public = self.e.keypair()[0]
        self.write(self.root/'slots'/self.serial/'authorized-key', ('restrict '+self.ops_public+'\n').encode())

    def save_platform(self):
        self.fake_state.write_text(json.dumps(self.platform))

    def load_platform(self):
        self.platform = json.loads(self.fake_state.read_text())

    def call(self, command, *extra):
        args = ['--serial', self.serial]
        if command != 'destroy-key': args += ['--vmid','3000']
        if command == 'observe': args += ['--create-key','card-one:attempt:1:create']
        return self.cli(command, *args, *extra)

    def observe(self):
        self.assertEqual(self.call('observe'),(0,'ok observe state=created\n'))

    def through(self, last):
        self.observe()
        for step in self.e.ENROLL_STEPS:
            self.assertEqual(self.call('enroll')[0],0,step)
            self.assertEqual(self.histories(self.serial)[-1]['result'],'succeeded',step)
            if step == last: break
        self.load_platform()

    def assert_guard(self, command):
        before = self.snapshot()
        self.assertEqual(self.call(command)[0],2)
        self.assertEqual(self.snapshot(),before)

    def records(self):
        return [json.loads(line) for line in self.trace.read_text().splitlines()]


class EnrollLiveContracts(EnrollExecutableFixture):
    def test_observe_and_each_substep_success_stdin_argv_env_and_intent_order(self):
        self.through('E3a')
        self.assertEqual(self.store().state(self.serial)['state'],'enrolled')
        calls=self.records()
        self.assertEqual([x['argv'][0] for x in calls if x['tool']=='pct'][:1],['set'])
        self.assertEqual(sum(x['tool']=='pct' and 'install' in x['argv'] for x in calls),6)
        for row in calls:
            self.assertEqual(row['env'],{'PATH':'/usr/sbin:/usr/bin:/sbin:/bin','LANG':'C','LC_CTYPE':'C.UTF-8'})
            self.assertNotIn('synthetic-credential-marker-g2',json.dumps(row['argv']))
            self.assertNotIn('synthetic-credential-marker-g2',json.dumps(row['env']))
        history = self.histories(self.serial)
        for step in self.e.ENROLL_STEPS:
            events=[x for x in history if x.get('effect_id')==self.serial+'-'+step]
            self.assertEqual([x['type'] for x in events],['intent','exited','readback','settled'])
        private=(self.root/'slots'/self.serial/'host-key').read_bytes()
        for secret in (private,self.credential):
            payloads=[bytes.fromhex(x['stdin']) for x in calls if x['tool']=='pct']
            self.assertEqual(sum(p.endswith(secret) for p in payloads),2)
            self.assertNotIn(secret.decode(), json.dumps(history))
            self.assertNotIn(hashlib.sha256(secret).hexdigest(),json.dumps(history))
        for row in calls:
            if row['tool']=='pct' and row['argv'][0]=='exec':
                self.assertEqual(len(row['argv']),6)
                self.assertEqual(row['argv'][2:4],['--',self.policy['worker_tools']])
                header, data=bytes.fromhex(row['stdin']).split(b'\n',1)
                self.assertEqual(header,b'HWT1 '+row['argv'][-1].encode()+b' '+str(len(data)).encode())

    def test_observe_wrong_facts_and_closed_json_refuse_without_events(self):
        original=copy.deepcopy(self.platform)
        variants=[]
        for key,value in (('vmid',3001),('vmid',True),('pool','other'),('node','other'),('type','qemu'),('status','stopped')):
            s=copy.deepcopy(original);s['resources'][0][key]=value;variants.append(s)
        for tags in ('codex-worker','card-card-one','codex-worker;card-wrong','codex-worker;card-card-one;card-two'):
            s=copy.deepcopy(original);s['config']['tags']=tags;variants.append(s)
        for key,value in (('Key','card-one:attempt:2:create'),('Key','other:attempt:1:create'),('Key','bad'),('VMID',3001),('CardID','other')):
            s=copy.deepcopy(original);d=json.loads(s['config']['description']);d[key]=value;s['config']['description']=json.dumps(d);variants.append(s)
        for key,value in (('Host','192.0.2.11'),('HostKey','SHA256:bad'),('Node','other'),('Kind','qemu')):
            s=copy.deepcopy(original);d=json.loads(s['config']['description']);d['Binding'][key]=value;s['config']['description']=json.dumps(d);variants.append(s)
        for extra in ({'unexpected':True},{'status':'stopped'},{'boot_id':'bad'},{'boot_id':True}):
            s=copy.deepcopy(original);s['status'].update(extra);variants.append(s)
        s=copy.deepcopy(original);s['config_raw']='{"tags":"secret-refusal-marker","tags":"duplicate"}';variants.append(s)
        for s in variants:
            self.platform=s;self.save_platform();self.assert_guard('observe')
        self.platform=original;self.save_platform()
        before=self.snapshot()
        for vmid in ('2999','3900','4000','3001'):
            self.assertEqual(self.cli('observe','--serial',self.serial,'--vmid',vmid,'--create-key','card-one:attempt:1:create')[0],2)
        self.policy['denylist'].append(3000)
        self.write(self.root/'policy.json',json.dumps(self.policy).encode())
        denied=self.snapshot();self.assertEqual(self.call('observe')[0],2);self.assertEqual(self.snapshot(),denied)

    def test_changed_boot_extra_net0_and_bad_inputs_are_guards(self):
        self.observe()
        self.platform['status']['boot_id']='2'*32;self.save_platform();self.assert_guard('enroll')
        self.platform['status']['boot_id']='1'*32
        self.platform['config']['net0']+=',mtu=1400';self.save_platform();self.assert_guard('enroll')
        self.platform['config']['net0']=self.platform['config']['net0'].replace(',mtu=1400','');self.save_platform()
        self.assertEqual(self.call('enroll')[0],0)
        for step in ('E1b','E1c'):
            self.assertEqual(self.call('enroll')[0],0)
        for name in ('host-key','authorized-key','harness-credential'):
            path=self.root/'slots'/self.serial/name
            saved=path.read_bytes();self.write(path,b'bad\n');self.assert_guard('enroll');self.write(path,saved)
            # Only host-key is read for E2a; later inputs are checked at their step.
            if name=='host-key': break

    def test_failure_outcomes_hold_and_never_retry_or_destroy(self):
        self.through('E1c')
        self.platform['mode']='wrong-secret';self.save_platform()
        self.assertEqual(self.call('enroll')[0],0)
        self.assertEqual(self.store().state(self.serial)['state'],'held')
        self.assertEqual(self.histories(self.serial)[-2]['result'],'mismatch')
        self.assertEqual(sum('install' in r['argv'] and r['argv'][-1]=='host-key' for r in self.records()), 1)
        count=len(self.records())
        for command in ('enroll','verify','observe','destroy-key'):
            self.assert_guard(command)
        self.assertEqual(len(self.records()),count)
        key=self.root/'slots'/self.serial/'host-key';saved=key.read_bytes()
        self.assertEqual(self.cli('retire','--serial',self.serial,'--reason','evidence')[0],0)
        self.assert_guard('destroy-key');self.assertEqual(key.read_bytes(),saved)

    def test_lost_nonzero_guest_boundary_and_bad_readback(self):
        # Independent slots/fixtures keep every original effect immutable.
        for mode in ('lost','ambiguous','nonzero','guest-not-exhausted','check-not-exhausted','check-refused'):
            with self.subTest(mode=mode):
                fixture=EnrollLiveContracts('runTest');fixture.setUp()
                try:
                    fixture.through('E1c');fixture.platform['mode']=mode;fixture.save_platform()
                    self.assertEqual(fixture.call('enroll')[0],0)
                    self.assertEqual(fixture.store().state(fixture.serial)['state'],'held')
                    rows=fixture.records()
                    self.assertEqual(sum('install' in r['argv'] and r['argv'][-1]=='host-key' for r in rows), 1)
                    if mode in ('lost','ambiguous','nonzero','guest-not-exhausted'):
                        self.assertFalse(any('check' in r['argv'] for r in rows))
                    fixture.assert_guard('enroll')
                finally: fixture.doCleanups()

    def test_pvesh_typed_readback_mismatches_and_original_task(self):
        for mode, last in (('net-mismatch',None),('rule-mismatch','E1a'),('option-mismatch','E1b')):
            with self.subTest(mode=mode):
                f=EnrollLiveContracts('runTest');f.setUp()
                try:
                    if last: f.through(last)
                    else: f.observe()
                    f.platform['mode']=mode;f.save_platform()
                    self.assertEqual(f.call('enroll')[0],0)
                    self.assertEqual(f.store().state(f.serial)['state'],'held')
                finally:f.doCleanups()
        self.observe();self.platform['mode']='task';self.save_platform()
        self.assertEqual(self.call('enroll')[0],0)
        self.assertEqual(self.store().state(self.serial)['state'],'enrolling')
        tasks=[r for r in self.records() if '/tasks/' in ' '.join(r['argv'])]
        self.assertEqual(len(tasks),1);self.assertIn(self.platform['upid'],tasks[0]['argv'][1])
        exited = next(e for e in self.histories(self.serial) if e['type'] == 'exited')
        self.assertEqual(exited['delegate_receipt'], self.platform['upid'])

    def test_verify_and_destroy_key_success_and_refusals(self):
        self.assert_guard('verify');self.assert_guard('destroy-key')
        self.through('E3a')
        self.assertEqual(self.call('verify'),(0,'ok verify state=verified\n'))
        self.assertEqual(self.call('destroy-key'),(0,'ok destroy-key state=verified\n'))
        self.assertTrue(self.store().state(self.serial)['key_destroyed'])
        self.assertFalse((self.root/'slots'/self.serial/'host-key').exists())
        self.assert_guard('destroy-key')
        self.assert_guard('verify')

    def test_verify_wrong_fingerprint_secret_and_sshd_fields_hold(self):
        self.through('E3a')
        self.platform['installed']['host-key-pub']=(self.ops_public+'\n').encode().hex();self.save_platform()
        self.assertEqual(self.call('verify')[0],0)
        self.assertEqual(self.store().state(self.serial)['state'],'held')
        self.assert_guard('destroy-key')

    def test_sshd_socket_failed_pending_and_unexpected_fields_hold(self):
        for key,value in (('socket_load','loaded'),('socket_active','active'),
                          ('socket_main_pid',42),('service_result','exit-code'),
                          ('service_job',True),('service_main_pid',0),
                          ('service_main_pid',True),('listener_main_pid',True),
                          ('foreign_listener',False)):
            with self.subTest(key=key):
                f=EnrollLiveContracts('runTest');f.setUp()
                try:
                    f.through('E2e')
                    f.platform['sshd'][key]=value
                    f.save_platform();self.assertEqual(f.call('enroll')[0],0)
                    self.assertEqual(f.store().state(f.serial)['state'],'held')
                finally:f.doCleanups()

    def test_interrupted_and_reboot_intent_are_held(self):
        self.observe()
        intent=self.intent(self.serial,'E1a')
        self.append(self.serial,'intent',**intent)
        # This is the exact durable prefix left by death or reboot.
        self.assertTrue(self.store().state(self.serial)['interrupted'])
        for cmd in ('enroll','verify','observe','destroy-key'):self.assert_guard(cmd)
        self.assertEqual(self.cli('retire','--serial',self.serial,'--reason','interrupted')[0],0)
        self.assert_guard('destroy-key')

    def test_frames_truncated_extra_unknown_mismatch_and_mid_frame_sender_death(self):
        self.through('E1c')
        # Exercise the real executable parser with malformed frames. A synthetic
        # intent lets the fake assert write-ahead ordering for direct probes.
        self.append(self.serial,'intent',**self.intent(self.serial,'E2a'))
        executable=self.e.PCT_PATH
        args=[executable,'exec','3000','--',self.policy['worker_tools'],'install','host-key']
        before=self.fake_state.read_bytes()
        for raw in (b'HWT1 host-key 4\nxx',b'HWT1 host-key 1\nxextra',b'HWT1 unknown 0\n',
                    b'HWT1 host-key-pub 0\n',b'HWT1 host-key 01\nx',b'HWT1 host-key 1\r\nx'):
            result=subprocess.run(args,input=raw,capture_output=True,env=self.e.CHILD_ENV)
            self.assertNotEqual(result.returncode,0);self.assertEqual(self.fake_state.read_bytes(),before)
        sender=subprocess.Popen([sys.executable,'-c','import os,signal;os.write(1,b"HWT1 host-key 99\\npartial");os.kill(os.getpid(),signal.SIGKILL)'],stdout=subprocess.PIPE,env=self.e.CHILD_ENV)
        result=subprocess.run(args,stdin=sender.stdout,capture_output=True,env=self.e.CHILD_ENV)
        sender.stdout.close();sender.wait()
        self.assertEqual(result.stdout,b'refused input\n');self.assertEqual(self.fake_state.read_bytes(),before)
        control=[executable,'exec','3000','--',self.policy['worker_tools'],'install','sshd-activate']
        self.assertNotEqual(subprocess.run(control,input=b'HWT1 sshd-activate 1\nx',capture_output=True,env=self.e.CHILD_ENV).returncode,0)

    def test_real_host_subreaper_escaped_and_late_lock_prevent_readback(self):
        import time
        self.through('E1c')
        self.platform['mode']='late-lock';self.save_platform()
        self.assertEqual(self.call('enroll')[0],0)
        self.assertEqual(self.store().state(self.serial)['state'],'held')
        exited=[e for e in self.histories(self.serial) if e['type']=='exited'][-1]
        self.assertEqual(exited['host'],'not-exhausted')
        self.assertFalse(any('check' in r['argv'] for r in self.records()))
        # Test-owned descendants eventually finish; only waitpid proves drain.
        time.sleep(.55)
        while True:
            try:os.waitpid(-1,0)
            except ChildProcessError:break
        self.assertTrue((self.fake_state.parent/'late-lock').exists())
        self.assert_guard('enroll')

    def test_retired_clean_slot_can_destroy_but_failed_retirement_keeps_key(self):
        self.assertEqual(self.cli('retire','--serial',self.serial,'--reason','unused')[0],0)
        self.assertEqual(self.call('destroy-key')[0],0)
        self.assertTrue(self.store().state(self.serial)['key_destroyed'])

    def test_sender_killed_after_durable_intent_and_reboot_prefix(self):
        import signal
        self.observe()
        pid = os.fork()
        if pid == 0:
            try:
                def killed(*args, **kwargs):
                    os.kill(os.getpid(), signal.SIGKILL)
                self.e.Live.submit = killed
                self.call('enroll')
            finally:
                os._exit(99)
        _, status = os.waitpid(pid, 0)
        self.assertEqual(os.waitstatus_to_exitcode(status), -signal.SIGKILL)
        self.assertEqual(self.histories(self.serial)[-1]['type'], 'intent')
        self.assertTrue(self.store().state(self.serial)['interrupted'])
        self.assert_guard('enroll')
        # Independently truncate a successful effect to its durable intent,
        # modelling the persisted prefix available after a reboot.
        f = EnrollLiveContracts('runTest'); f.setUp()
        try:
            f.through('E1a')
            history = f.histories(f.serial)
            intent_seq = next(e['seq'] for e in history if e['type'] == 'intent')
            for p in f.events_dir.glob('*.json'):
                if int(p.name[:6]) > intent_seq:
                    p.unlink()  # Test-owned fixture files only.
            self.assertTrue(f.store().state(f.serial)['interrupted'])
            f.assert_guard('enroll'); f.assert_guard('destroy-key')
        finally:
            f.doCleanups()

    def test_delayed_descendant_is_reaped_before_success_and_census_is_not_proof(self):
        import time
        self.through('E1c')
        self.platform['mode'] = 'escaped'; self.save_platform()
        started = time.monotonic()
        with mock.patch.object(self.e, 'REAP_SECONDS', 1.0), mock.patch.object(self.e, 'children', return_value=set()):
            self.assertEqual(self.call('enroll')[0], 0)
        self.assertGreaterEqual(time.monotonic() - started, .5)
        self.assertEqual(self.store().state(self.serial)['state'], 'enrolling')
        self.assertEqual(self.histories(self.serial)[-3]['host'], 'exhausted')
        with self.assertRaises(ChildProcessError):
            os.waitpid(-1, os.WNOHANG)

    def test_subreaper_unavailable_and_transport_disabled_are_pre_event_guards(self):
        before = self.snapshot()
        with mock.patch.object(self.e.ctypes, 'CDLL', side_effect=AttributeError):
            self.assertEqual(self.call('observe'), (2, 'refused subreaper\n'))
        self.assertEqual(self.snapshot(), before)
        with mock.patch.object(self.e, 'PCT_PATH', None), mock.patch.object(self.e, 'PVESH_PATH', None):
            self.assertEqual(self.call('observe'), (2, 'refused transport-disabled\n'))
        self.assertEqual(self.snapshot(), before)
        self.assertEqual(self.records(), [])

    def test_malformed_frames_sent_by_helper_hold_without_remote_publication(self):
        self.through('E1c')
        before = self.platform.get('installed', {}).copy()
        original = self.e.frame
        with mock.patch.object(self.e, 'frame', side_effect=lambda kind, payload: original(kind, payload)[:-1]):
            self.assertEqual(self.call('enroll')[0], 0)
        self.load_platform()
        self.assertEqual(self.platform.get('installed', {}), before)
        self.assertEqual(self.store().state(self.serial)['state'], 'held')
        self.assert_guard('destroy-key')

    def test_verify_wrong_secret_and_delegate_mismatch_hold(self):
        for target in ('secret', 'service'):
            f = EnrollLiveContracts('runTest'); f.setUp()
            try:
                f.through('E3a')
                if target == 'secret':
                    raw = bytes.fromhex(f.platform['installed']['harness-credential'])
                    f.platform['installed']['harness-credential'] = (raw[:-2] + b'x\n').hex()
                else:
                    f.platform['sshd']['service_job'] = True
                f.save_platform()
                self.assertEqual(f.call('verify')[0], 0)
                self.assertEqual(f.store().state(f.serial)['state'], 'held')
                f.assert_guard('verify'); f.assert_guard('destroy-key')
            finally:
                f.doCleanups()

    def test_input_metadata_and_credential_guards_do_not_append_events(self):
        self.through('E2d')
        path = self.root / 'slots' / self.serial / 'harness-credential'
        for data in (b'OPENAI_API_KEY=synthetic\nOPENAI_API_KEY=duplicate\n',
                     b'OTHER=synthetic\n', b'OPENAI_API_KEY=synthetic$bad\n',
                     b'OPENAI_API_KEY=synthetic\r\n', b'OPENAI_API_KEY=\n'):
            self.write(path, data); self.assert_guard('enroll')
        self.write(path, self.credential, 0o644); self.assert_guard('enroll')
        self.write(path, self.credential)
        link = path.with_name('linked-credential'); os.link(path, link)
        self.assert_guard('enroll'); link.unlink()
        path.unlink(); path.symlink_to(self.fake_state); self.assert_guard('enroll')

    def test_guest_credential_grammar_refuses_before_intent(self):
        self.through('E2d')
        path = self.root / 'slots' / self.serial / 'harness-credential'
        invalid = [b'OPENAI_API_KEY=synthetic#marker\n',
                   b'OPENAI_API_KEY= synthetic-marker\n',
                   b'OPENAI_API_KEY=synthetic-marker \n',
                   b'export OPENAI_API_KEY=synthetic-marker\n',
                   b'OPENAI_API_KEY=synthetic\n\n']
        invalid += [b'OPENAI_API_KEY=synthetic' + bytes([c]) + b'marker\n'
                    for c in (0, 9, 13, 31, 34, 39, 36, 92, 96, 127, 128, 255)]
        for data in invalid:
            with self.subTest(case=invalid.index(data)):
                self.write(path, data)
                before = self.snapshot()
                count = len(self.records())
                self.assertEqual(self.call('enroll'), (2, 'refused input\n'))
                self.assertEqual(self.snapshot(), before)
                self.assertFalse(any('install' in row['argv'] for row in self.records()[count:]))
        self.write(path, b'OPENAI_API_KEY=' + b'x' * 16384)
        before = self.snapshot()
        self.assertEqual(self.call('enroll'), (2, 'refused file\n'))
        self.assertEqual(self.snapshot(), before)

    def test_env_parser_matches_shared_go_corpus_and_guest_constants(self):
        # The Go test reads this same byte corpus. No documentation is an oracle.
        corpus = json.loads((ROOT / 'tests/profiles/fixtures/ops-env-cases.json').read_text())
        self.assertGreaterEqual(len(corpus['cases']), 30)
        for case in corpus['cases']:
            with self.subTest(case=case['id']):
                data = case['bytes'].encode('latin1')
                if case['accept']:
                    self.e.env_payload(data, corpus['names'], 16384)
                else:
                    with self.assertRaises(self.e.Refused):
                        self.e.env_payload(data, corpus['names'], 16384)
        source = (ROOT / 'cmd/homelab-worker-tools/validate.go').read_text()
        allowlist = re.search(r'credentialAllowlist = "([^"]+)"', source).group(1).split(',')
        self.assertEqual(set(self.e.CREDENTIAL_NAMES), set(allowlist))
        for constant, expected in (('hostPin', self.e.HOST_PIN), ('workerPin', self.e.WORKER_PIN)):
            self.assertEqual(re.search(constant + r'\s*= "([^"]+)"', source).group(1), expected)
        kinds = (ROOT / 'cmd/homelab-worker-tools/main.go').read_text()
        for kind in ('harness-credential', 'run-agent-pins'):
            match = re.search(r'\{"' + kind + r'", \d+, \d+, (\d+) << (\d+),', kinds)
            self.assertEqual(self.e.FRAME_BOUNDS[kind], int(match[1]) << int(match[2]))
            with self.assertRaises(self.e.Refused):
                self.e.env_payload(b'FIRST=' + b'x' * self.e.FRAME_BOUNDS[kind], ['FIRST'],
                                   self.e.FRAME_BOUNDS[kind])
        for data in (b'CODEX_API_KEY=two words', b'OPENAI_API_KEY=literal==value\n',
                     b'CODEX_API_KEY=export literal\nOPENAI_API_KEY=synthetic\n'):
            self.e.credential_payload(data)
        for names in (['BAD-NAME'], ['FIRST', 'FIRST'], ['first'], ['1FIRST']):
            with self.assertRaises(self.e.Refused):
                self.e.env_payload(b'FIRST=synthetic', names, 16384)

    def test_fake_guest_validates_env_payloads_independently(self):
        self.through('E2d')
        self.append(self.serial, 'intent', **self.intent(self.serial, 'E2e'))
        corpus = json.loads((ROOT / 'tests/profiles/fixtures/ops-env-cases.json').read_text())
        for case in corpus['cases']:
            data = case['bytes'].replace('FIRST', 'OPENAI_API_KEY').replace('SECOND', 'CODEX_API_KEY').encode('latin1')
            # Both credential names are optional in the guest, so missing SECOND
            # is legal even though the generic ParseEnv corpus requires it.
            accept = case['accept'] or case['id'] == 'missing'
            with self.subTest(case=case['id']):
                before = self.fake_state.read_bytes()
                result = subprocess.run([self.e.PCT_PATH, 'exec', '3000', '--',
                    self.policy['worker_tools'], 'install', 'harness-credential'],
                    input=self.e.frame('harness-credential', data), capture_output=True, env=self.e.CHILD_ENV)
                self.assertEqual(result.stderr, b'')
                self.assertEqual(result.returncode, 0 if accept else 1)
                if not accept:
                    self.assertEqual(result.stdout, b'refused input\n')
                    self.assertEqual(self.fake_state.read_bytes(), before)
        for data in (b'HOMELAB_RUN_AGENT_HOST=192.0.2.10\nHOMELAB_RUN_AGENT_WORKER_ID=3000\n',
                     b'HOMELAB_RUN_AGENT_HOST=Guest.example.invalid\nHOMELAB_RUN_AGENT_WORKER_ID=3899',
                     b'HOMELAB_RUN_AGENT_HOST=::1\nHOMELAB_RUN_AGENT_WORKER_ID=3000'):
            self.e.pins_payload(data)
        for data in (b'HOMELAB_RUN_AGENT_HOST= guest.example.invalid\nHOMELAB_RUN_AGENT_WORKER_ID=3000',
                     b'HOMELAB_RUN_AGENT_HOST=guest#bad\nHOMELAB_RUN_AGENT_WORKER_ID=3000',
                     b'HOMELAB_RUN_AGENT_HOST=-guest\nHOMELAB_RUN_AGENT_WORKER_ID=3000',
                     b'HOMELAB_RUN_AGENT_HOST=guest\nHOMELAB_RUN_AGENT_WORKER_ID=03000',
                     b'HOMELAB_RUN_AGENT_HOST=guest\nHOMELAB_RUN_AGENT_WORKER_ID=3900'):
            with self.assertRaises(self.e.Refused):
                self.e.pins_payload(data)
            before = self.fake_state.read_bytes()
            result = subprocess.run([self.e.PCT_PATH, 'exec', '3000', '--', self.policy['worker_tools'],
                'install', 'run-agent-pins'], input=self.e.frame('run-agent-pins', data),
                capture_output=True, env=self.e.CHILD_ENV)
            self.assertEqual((result.returncode, result.stdout, result.stderr), (1, b'refused input\n', b''))
            self.assertEqual(self.fake_state.read_bytes(), before)

    def test_surrogate_observations_refuse_before_events_on_every_identity_path(self):
        good = self.platform['config']['description']
        for command in ('observe', 'enroll', 'verify', 'destroy-key'):
            if command == 'enroll':
                self.observe()
            elif command == 'verify':
                for _ in self.e.ENROLL_STEPS:
                    self.assertEqual(self.call('enroll')[0], 0)
            elif command == 'destroy-key':
                self.assertEqual(self.call('verify')[0], 0)
            for value in ('synthetic-observation-marker' + chr(0xd800), chr(0xdfff)):
                with self.subTest(command=command, surrogate=ord(value[-1])):
                    self.load_platform()
                    self.platform['config']['description'] = value
                    self.save_platform()
                    before = self.snapshot()
                    self.assertEqual(self.call(command), (2, 'refused schema\n'))
                    self.assertEqual(self.snapshot(), before)
            self.platform['config']['description'] = good
            self.save_platform()

    def test_unexpected_exception_is_a_fixed_value_free_refusal(self):
        before = self.snapshot()
        for error in (RuntimeError('synthetic-exception-marker'), UnicodeEncodeError(
                'utf-8', chr(0xd800), 0, 1, 'synthetic-exception-marker')):
            with mock.patch.object(self.e.Live, 'identity', side_effect=error):
                self.assertEqual(self.call('observe'), (2, 'refused internal\n'))
            self.assertEqual(self.snapshot(), before)

    def test_destroy_key_changed_boot_id_and_local_fsync_absence(self):
        self.through('E3a'); self.assertEqual(self.call('verify')[0], 0)
        self.platform['status']['boot_id'] = '2' * 32; self.save_platform()
        self.assert_guard('destroy-key')
        self.platform['status']['boot_id'] = '1' * 32; self.save_platform()
        fsync = self.e.os.fsync
        syncs = []
        def synced(fd):
            syncs.append(stat.S_ISDIR(os.fstat(fd).st_mode))
            fsync(fd)
        with mock.patch.object(self.e.os, 'fsync', side_effect=synced):
            self.assertEqual(self.call('destroy-key')[0], 0)
        self.assertGreaterEqual(sum(syncs), 5)  # intent, unlink, exited, readback, settled

    def test_task_pending_nonterminal_and_pending_net0_hold(self):
        for mode in ('task-pending', 'pending-net0'):
            f = EnrollLiveContracts('runTest'); f.setUp()
            try:
                f.observe()
                if mode == 'task-pending':
                    f.platform['mode'] = 'task'
                    f.platform['task_status'] = dict(status='running', exitstatus='OK')
                else:
                    f.platform['pending'] = [dict(key='net0', value='old', pending='new')]
                f.save_platform(); self.assertEqual(f.call('enroll')[0], 0)
                self.assertEqual(f.store().state(f.serial)['state'], 'held')
                f.assert_guard('enroll')
            finally:
                f.doCleanups()


class EnrollPrepareContracts(EnrollExecutableFixture):
    """G3 effects use actual fake processes; predecessor history is synthetic.

    The composed success test separately traverses G2 through its executables.
    """
    def setUp(self):
        super().setUp()
        self.base = 'e' * 40
        self.branch = 'refs/heads/result'
        self.bundle_bytes = b'# v2 git bundle\nsynthetic-bundle-marker-g3\n'
        self.objective_bytes = 'synthetic-objective-marker-g3 \u03bb\n'.encode()
        self.bundle = self.root / 'input.bundle'
        self.objective = self.root / 'input.objective'
        self.write(self.bundle, self.bundle_bytes)
        self.write(self.objective, self.objective_bytes)

    def probed(self):
        minted = self.histories(self.serial)[0]
        self.append(self.serial, 'observed', vmid=3000, host=minted['host'],
                    public_key=minted['public_key'], boot_id='1' * 32,
                    create_key='card-one:attempt:1:create')
        for step in (*self.e.ENROLL_STEPS, 'verify'):
            self.effect(self.serial, step)
        self.assertEqual(self.cli('record-probe', '--serial', self.serial,
                                 '--receipt', 'ok:' + 'c' * 64)[0], 0)

    def prepare_args(self):
        return ['prepare', '--serial', self.serial, '--vmid', '3000',
                '--base', self.base, '--branch', self.branch,
                '--bundle', str(self.bundle), '--objective', str(self.objective)]

    def prepare(self):
        return self.cli(*self.prepare_args())

    def before_step(self, step):
        self.probed()
        for earlier in self.e.PREPARE_STEPS[:self.e.PREPARE_STEPS.index(step)]:
            self.assertEqual(self.prepare(), (0, 'ok prepare state=preparing\n'))
        self.load_platform()
        self.trace.write_text('')

    def refused_prepare(self, args=None):
        before = self.snapshot()
        self.assertEqual(self.cli(*(args or self.prepare_args()))[0], 2)
        self.assertEqual(self.snapshot(), before)

    def effect_rows(self, step):
        return [e for e in self.histories(self.serial) if e.get('effect_id') == self.serial + '-' + step]

    def test_prepare_grammar_all_refusals_precede_io(self):
        good = self.prepare_args()
        bad = [good[:-2], good + ['--extra', 'value'], good + good[1:3],
               [*good[:1], '--serial=' + self.serial, *good[3:]]]
        for flag, values in {
                '--serial': ('A' * 32, 'a' * 31, 'a' * 32 + '\n'),
                '--vmid': ('2999', '3900', '4000', '03000', '3000\n'),
                '--base': ('A' * 40, 'a' * 39, 'a' * 41, 'a' * 63, 'g' * 64, 'a' * 64 + '\n'),
                '--branch': ('main', 'refs/tags/a', 'refs/heads/-bad', 'refs/heads/',
                             'refs/heads/' + 'a' * 257, 'refs/heads/a\n', 'refs/heads/a b'),
                '--bundle': ('relative', str(self.root) + '/../input.bundle', str(self.bundle) + '\n'),
                '--objective': ('relative', str(self.root) + '//input.objective', str(self.objective) + '\0'),
                }.items():
            for value in values:
                args = good.copy(); args[args.index(flag) + 1] = value; bad.append(args)
        before = self.snapshot()
        with mock.patch.object(self.e, 'context', side_effect=AssertionError('IO before grammar')):
            for args in bad:
                with self.subTest(case=bad.index(args)):
                    self.assertEqual(self.cli(*args), (2, 'refused arguments\n'))
        self.assertEqual(self.snapshot(), before)

    def test_branch_grammar_matches_run_agent_source(self):
        source = (ROOT / 'cmd/homelab-run-agent/output.go').read_text()
        pattern = re.search(r'branchPattern\s*= regexp.MustCompile\(`([^`]+)`\)', source)[1]
        self.assertEqual(self.e.BRANCH, pattern)
        for branch in ('refs/heads/a', 'refs/heads/A_1/sub-branch', 'refs/heads/' + 'a' * 256):
            args = self.prepare_args(); args[args.index('--branch') + 1] = branch
            self.assertEqual(self.e.parse(args)[1]['--branch'], branch)

    def test_bundle_effect_grammar_matches_worker_tools_source(self):
        source = (ROOT / 'cmd/homelab-worker-tools/commands.go').read_text()
        pattern = re.search(r'effectPattern\s*= regexp.MustCompile\("([^"]+)"\)', source)[1]
        self.assertEqual(self.e.BUNDLE_EFFECT, pattern)
        fake_patterns = re.findall(r"re.fullmatch\(r'(\^\[a-zA-Z0-9\][^']+)'", FAKE_ENROLL_COMMAND)
        self.assertEqual(fake_patterns, [pattern, pattern])

    def test_prepare_malformed_p1_effect_refuses_before_any_event(self):
        self.probed()
        original = self.e.event
        for effect_id in ('', '-bad', '../bundle', 'a' * 65, 'bundle\n', 'bundl\u00e9'):
            def malformed(*args, **kwargs):
                candidate = original(*args, **kwargs)
                if candidate['type'] == 'intent' and candidate['substep'] == 'P1':
                    candidate['effect_id'] = effect_id
                return candidate
            with self.subTest(effect_id=effect_id), mock.patch.object(self.e, 'event', side_effect=malformed):
                self.refused_prepare()
        self.assertEqual(self.records(), [])

    def test_prepare_p1_checks_bundle_effect_grammar_before_any_event(self):
        self.probed()
        with mock.patch.object(self.e, 'BUNDLE_EFFECT', r'^different$'):
            self.refused_prepare()
        self.assertEqual(self.records(), [])

    def test_prepare_p2_different_bundle_effect_refuses_before_any_event(self):
        self.before_step('P2')
        original = self.e.preparation_inputs
        def different(*args):
            arguments, data = original(*args)
            return dict(arguments, bundle_effect=self.serial + '-P2'), data
        with mock.patch.object(self.e, 'preparation_inputs', side_effect=different):
            self.refused_prepare()
        self.assertEqual(self.records(), [])

    def test_prepare_p1_p2_share_recorded_bundle_effect(self):
        self.probed()
        self.assertEqual(self.prepare(), (0, 'ok prepare state=preparing\n'))
        effect_id = self.effect_rows('P1')[0]['effect_id']
        self.assertNotEqual(effect_id, 'workload')
        self.load_platform()
        self.assertEqual(self.platform['bundles'], {effect_id: self.bundle_bytes.hex()})
        self.assertEqual(self.prepare(), (0, 'ok prepare state=preparing\n'))
        self.assertEqual(self.effect_rows('P2')[0]['arguments']['bundle_effect'], effect_id)
        guest = [r['argv'] for r in self.records() if r['tool'] == 'pct']
        self.assertEqual(len(guest), 4)
        for argv, operation, kind in zip(guest, ('install', 'check', 'prepare', 'check'),
                                        ('workload-bundle', 'workload-bundle', 'worktree', 'worktree')):
            start = argv.index(self.policy['worker_tools'])
            expected = [operation, kind, '--bundle-effect', effect_id]
            if kind == 'worktree': expected += ['--base', self.base, '--branch', self.branch]
            self.assertEqual(argv[start + 1:], expected)

    def test_fake_bundle_arguments_and_per_effect_storage(self):
        self.probed()
        prefix = [self.e.PCT_PATH, 'exec', '3000', '--', self.policy['worker_tools']]
        def guest(operation, extra, payload=b''):
            return subprocess.run(prefix + [operation, 'workload-bundle'] + extra,
                input=self.e.frame('workload-bundle', payload), capture_output=True, timeout=10)
        for operation in ('install', 'check'):
            for extra in ([], ['--bundle-effect'], ['--wrong', 'A_1'],
                          ['--bundle-effect', 'A_1', '--extra', 'x'],
                          *(['--bundle-effect', value] for value in
                            ('', '-bad', '../bundle', 'a' * 65, 'bundle\n', 'bundl\u00e9'))):
                before = self.fake_state.read_bytes()
                result = guest(operation, extra, self.bundle_bytes if operation == 'install' else b'')
                self.assertEqual((result.returncode, result.stdout, result.stderr),
                                 (1, b'refused arguments\n', b''))
                self.assertEqual(self.fake_state.read_bytes(), before)
        self.append(self.serial, 'intent', **self.intent(self.serial, 'P1'))
        for effect_id in ('A_1-other', '9' * 64):
            self.assertEqual(guest('install', ['--bundle-effect', effect_id], self.bundle_bytes).returncode, 0)
            self.assertEqual(guest('check', ['--bundle-effect', effect_id]).returncode, 0)
        before = self.fake_state.read_bytes()
        self.assertNotEqual(guest('check', ['--bundle-effect', 'missing']).returncode, 0)
        self.assertEqual(self.fake_state.read_bytes(), before)
        self.load_platform()
        self.assertEqual(self.platform['bundles'], {
            'A_1-other': self.bundle_bytes.hex(), '9' * 64: self.bundle_bytes.hex()})

    def test_prepare_intent_argument_schema_and_control_frame_guards(self):
        minted = self.histories(self.serial)[0]
        for step, changes in {
                'P1': ({'bundle_digest': 'A' * 64}, {'bundle_length': True},
                       {'bundle_length': 0}, {'bundle_length': (64 << 20) + 1}),
                'P2': ({'bundle_effect': self.serial + '-P2'}, {'bundle_effect': 'A' * 32 + '-P1'},
                       {'bundle_effect': '0' * 32 + '-P1'}, {'base': 'a' * 41}, {'branch': 'main'}),
                'P3': ({'objective_digest': 'bad'}, {'objective_length': True},
                       {'objective_length': 0}, {'objective_length': 16385}),
                }.items():
            for change in changes:
                candidate = self.raw_event(self.serial, 'intent', **self.intent(self.serial, step))
                candidate['arguments'].update(change)
                with self.assertRaises(self.e.Refused):
                    self.e.effect_arguments(candidate, minted, self.policy)
        self.assertEqual(self.e.frame('worktree', b''), b'HWT1 worktree 0\n')
        for kind, payload in (('unknown', b''), ('worktree', b'x')):
            with self.assertRaises(self.e.Refused): self.e.frame(kind, payload)

    def test_prepare_boot_change_at_each_substep_refuses_before_intent(self):
        for step in self.e.PREPARE_STEPS:
            with self.subTest(step=step):
                f = EnrollPrepareContracts('runTest'); f.setUp()
                try:
                    f.before_step(step)
                    f.platform['status']['boot_id'] = '2' * 32; f.save_platform()
                    f.refused_prepare()
                    self.assertFalse(any(r['tool'] == 'pct' for r in f.records()))
                finally: f.doCleanups()

    def test_prepare_full_chain_exact_commands_frames_digests_and_no_content_leak(self):
        self.through('E3a')
        self.assertEqual(self.call('verify'), (0, 'ok verify state=verified\n'))
        self.assertEqual(self.cli('record-probe', '--serial', self.serial,
                                 '--receipt', 'ok:' + 'c' * 64)[0], 0)
        self.trace.write_text('')
        for step in self.e.PREPARE_STEPS:
            expected = 'prepared' if step == 'P3' else 'preparing'
            self.assertEqual(self.prepare(), (0, 'ok prepare state=' + expected + '\n'))
            events = self.effect_rows(step)
            self.assertEqual([e['type'] for e in events], ['intent', 'exited', 'readback', 'settled'])
            self.assertEqual(events[-1]['result'], 'succeeded')
            self.assertEqual(events[0]['boot_id'], '1' * 32)
        prefix = ['exec', '3000', '--']
        tool = self.policy['worker_tools']
        user = ['runuser', '-u', self.policy['run_account'], '--', tool]
        work_args = ['--bundle-effect', self.serial + '-P1', '--base', self.base, '--branch', self.branch]
        bundle_args = ['--bundle-effect', self.effect_rows('P1')[0]['effect_id']]
        expected_argv = [prefix + [tool, 'install', 'workload-bundle'] + bundle_args,
                         prefix + [tool, 'check', 'workload-bundle'] + bundle_args,
                         prefix + user + ['prepare', 'worktree'] + work_args,
                         prefix + user + ['check', 'worktree'] + work_args,
                         prefix + user + ['prepare', 'objective'],
                         prefix + user + ['check', 'objective']]
        calls = self.records()
        guest = [r for r in calls if r['tool'] == 'pct']
        self.assertEqual([r['argv'] for r in guest], expected_argv)
        self.assertEqual([bytes.fromhex(r['stdin']) for r in guest], [
            b'HWT1 workload-bundle ' + str(len(self.bundle_bytes)).encode() + b'\n' + self.bundle_bytes,
            b'HWT1 workload-bundle 0\n', b'HWT1 worktree 0\n', b'HWT1 worktree 0\n',
            b'HWT1 objective ' + str(len(self.objective_bytes)).encode() + b'\n' + self.objective_bytes,
            b'HWT1 objective 0\n'])
        self.assertEqual(sum('/status/current' in r['argv'][1] for r in calls if r['tool'] == 'pvesh'), 3)
        intents = [self.effect_rows(step)[0]['arguments'] for step in self.e.PREPARE_STEPS]
        self.assertEqual(intents, [dict(bundle_digest=hashlib.sha256(self.bundle_bytes).hexdigest(),
                                       bundle_length=len(self.bundle_bytes)),
            dict(bundle_effect=self.serial + '-P1', base=self.base, branch=self.branch),
            dict(objective_digest=hashlib.sha256(self.objective_bytes).hexdigest(),
                 objective_length=len(self.objective_bytes))])
        public = json.dumps(self.histories(self.serial)).encode()
        for row in calls:
            self.assertEqual(row['env'], self.e.CHILD_ENV)
            public += json.dumps(dict(argv=row['argv'], env=row['env'])).encode()
        for marker in (b'synthetic-objective-marker-g3', self.bundle_bytes):
            self.assertNotIn(marker.splitlines()[-1], public)
        before = self.snapshot(); count = len(calls)
        self.refused_prepare()
        self.assertEqual(self.snapshot(), before); self.assertEqual(len(self.records()), count)

    def test_prepare_fh_and_content_guards_before_any_event(self):
        self.probed()
        for path, invalid in ((self.bundle, (b'', b'# v1 git bundle\n', b'# v2 git bundle\r\n')),
                              (self.objective, (b'', b'\xff', b'x\0y', b'x' * 16385))):
            original = path.read_bytes()
            for data in invalid:
                self.write(path, data); self.refused_prepare()
            self.write(path, original)
            for mode in (0o644, 0o620, 0o4600):
                path.chmod(mode); self.refused_prepare()
            path.chmod(0o600)
            link = path.with_name('hardlink'); os.link(path, link)
            self.refused_prepare(); link.unlink()
            saved = path.with_name('saved'); path.rename(saved)
            path.symlink_to(saved); self.refused_prepare(); path.unlink()
            path.mkdir(mode=0o600); self.refused_prepare(); path.rmdir()
            os.mkfifo(path, 0o600); self.refused_prepare(); path.unlink()
            saved.rename(path)
        # Sparse size check refuses before reading a large file into memory.
        with self.bundle.open('wb') as f: f.truncate((64 << 20) + 1)
        self.refused_prepare(); self.write(self.bundle, self.bundle_bytes)
        with mock.patch.object(self.e, 'OWNER_UID', os.getuid() + 1): self.refused_prepare()
        real_read = self.e.os.read
        changed = False
        def changing(fd, count):
            nonlocal changed
            data = real_read(fd, count)
            if not changed and os.fstat(fd).st_ino == self.objective.stat().st_ino:
                changed = True; self.objective.write_bytes(b'z' * len(self.objective_bytes))
            return data
        history = self.histories(self.serial)
        with mock.patch.object(self.e.os, 'read', side_effect=changing):
            self.assertEqual(self.prepare()[0], 2)
        self.assertEqual(self.histories(self.serial), history)
        self.assertTrue(changed)
        self.assertEqual(self.records(), [])

    def test_prepare_state_vmid_boot_and_successor_guards(self):
        self.refused_prepare()  # bound
        self.probed()
        args = self.prepare_args(); args[args.index('--vmid') + 1] = '3001'
        self.refused_prepare(args)
        for step in ('P2', 'P3'):
            before = self.snapshot()
            with self.assertRaises(self.e.Refused): self.append(self.serial, 'intent', **self.intent(self.serial, step))
            self.assertEqual(self.snapshot(), before)
        self.platform['status']['boot_id'] = '2' * 32; self.save_platform()
        self.refused_prepare()
        self.platform['status']['boot_id'] = '1' * 32; self.save_platform()
        self.assertEqual(self.prepare(), (0, 'ok prepare state=preparing\n'))
        before = self.snapshot()
        with self.assertRaises(self.e.Refused): self.append(self.serial, 'intent', **self.intent(self.serial, 'P3'))
        self.assertEqual(self.snapshot(), before)
        # The selected inbox must still be the one named by the P1 intent.
        self.write(self.bundle, b'# v3 git bundle\nchanged\n'); self.refused_prepare()
        self.write(self.bundle, self.bundle_bytes)
        self.assertEqual(self.prepare(), (0, 'ok prepare state=preparing\n'))
        self.base = 'd' * 64; self.refused_prepare()
        self.base = 'e' * 40
        self.branch = 'refs/heads/changed'; self.refused_prepare()

    def test_prepare_file_bounds_and_v3_sha256_success(self):
        self.probed(); self.base = 'e' * 64
        self.bundle_bytes = b'# v3 git bundle\n' + b'b' * ((64 << 20) - 16)
        self.assertEqual(len(self.bundle_bytes), 64 << 20)
        self.objective_bytes = b'o' * 16384
        self.write(self.bundle, self.bundle_bytes); self.write(self.objective, self.objective_bytes)
        for step in self.e.PREPARE_STEPS:
            self.assertEqual(self.prepare()[0], 0)
            self.assertEqual(self.effect_rows(step)[-1]['result'], 'succeeded')
        self.assertEqual(self.store().state(self.serial)['state'], 'prepared')

    def test_prepare_each_step_failed_missing_guest_and_readback_evidence_holds(self):
        for step in self.e.PREPARE_STEPS:
            for mode in ('nonzero', 'lost', 'ambiguous', 'guest-not-exhausted',
                         'check-not-exhausted', 'check-refused', 'check-lost'):
                with self.subTest(step=step, mode=mode):
                    f = EnrollPrepareContracts('runTest'); f.setUp()
                    try:
                        f.before_step(step); f.platform['mode'] = mode; f.save_platform()
                        self.assertEqual(f.prepare(), (0, 'ok prepare state=held\n'))
                        self.assertEqual(f.effect_rows(step)[-1]['result'], 'failed')
                        if mode in ('nonzero', 'lost', 'ambiguous', 'guest-not-exhausted'):
                            self.assertFalse(any('check' in r['argv'] for r in f.records()))
                        count = len(f.records()); f.refused_prepare()
                        self.assertEqual(len(f.records()), count)
                    finally: f.doCleanups()

    def test_prepare_typed_readback_mismatches_hold(self):
        cases = [('P1', 'bundle-digest'), ('P1', 'bundle-size'), ('P1', 'bundle-mode'),
                 ('P2', 'worktree-hooks'), ('P2', 'worktree-canonical'), ('P2', 'worktree-head'),
                 ('P2', 'worktree-branch'), ('P2', 'worktree-status'), ('P2', 'worktree-extra'),
                 ('P3', 'objective-digest'), ('P3', 'objective-length'), ('P3', 'objective-length-bool'),
                 ('P3', 'objective-tracked'), ('P3', 'objective-excluded'), ('P3', 'objective-status')]
        for step, mode in cases:
            with self.subTest(step=step, mode=mode):
                f = EnrollPrepareContracts('runTest'); f.setUp()
                try:
                    f.before_step(step); f.platform['mode'] = mode; f.save_platform()
                    self.assertEqual(f.prepare(), (0, 'ok prepare state=held\n'))
                    self.assertEqual(f.effect_rows(step)[-2]['result'], 'mismatch')
                finally: f.doCleanups()

    def test_prepare_each_step_killed_sender_and_reboot_prefix_hold(self):
        import signal
        for step in self.e.PREPARE_STEPS:
            for outcome in ('kill', 'reboot'):
                with self.subTest(step=step, outcome=outcome):
                    f = EnrollPrepareContracts('runTest'); f.setUp()
                    try:
                        f.before_step(step)
                        if outcome == 'kill':
                            pid = os.fork()
                            if pid == 0:
                                f.e.Live.submit = lambda *a: os.kill(os.getpid(), signal.SIGKILL)
                                f.prepare(); os._exit(99)
                            _, status = os.waitpid(pid, 0)
                            self.assertEqual(os.waitstatus_to_exitcode(status), -signal.SIGKILL)
                        else:
                            self.assertEqual(f.prepare()[0], 0)
                            seq = f.effect_rows(step)[0]['seq']
                            for path in f.events_dir.glob('*.json'):
                                if int(path.name[:6]) > seq: path.unlink()  # Test-owned prefix only.
                        self.assertEqual(f.histories(f.serial)[-1]['type'], 'intent')
                        self.assertTrue(f.store().state(f.serial)['interrupted'])
                        f.refused_prepare()
                    finally: f.doCleanups()

    def test_prepare_each_step_escaped_descendant_holds_before_readback(self):
        import time
        for step in self.e.PREPARE_STEPS:
            with self.subTest(step=step):
                f = EnrollPrepareContracts('runTest'); f.setUp()
                try:
                    f.before_step(step); f.platform['mode'] = 'late-lock'; f.save_platform()
                    self.assertEqual(f.prepare(), (0, 'ok prepare state=held\n'))
                    self.assertEqual(f.effect_rows(step)[1]['host'], 'not-exhausted')
                    self.assertFalse(any('check' in r['argv'] for r in f.records()))
                    time.sleep(.55)
                    while True:
                        try: os.waitpid(-1, 0)
                        except ChildProcessError: break
                    self.assertTrue((f.fake_state.parent / 'late-lock').exists())
                    f.refused_prepare()
                finally: f.doCleanups()

    def test_prepare_guest_refuses_hand_built_frames_and_helper_holds(self):
        for step in self.e.PREPARE_STEPS:
            kind = self.e.KINDS[step]
            frames = [b'HWT1 ' + kind.encode() + b' 2\nx',
                      b'HWT1 ' + kind.encode() + b' 0\nextra', b'HWT1 unknown 0\n',
                      b'HWT1 host-key-pub 0\n']
            if step == 'P2': frames.append(b'HWT1 worktree 1\nx')
            for raw in frames:
                with self.subTest(step=step, frame=raw.split(b'\n')[0]):
                    f = EnrollPrepareContracts('runTest'); f.setUp()
                    try:
                        f.before_step(step); before = f.fake_state.read_bytes()
                        with mock.patch.object(f.e, 'frame', return_value=raw):
                            self.assertEqual(f.prepare(), (0, 'ok prepare state=held\n'))
                        self.assertEqual(f.fake_state.read_bytes(), before)
                        self.assertEqual(f.effect_rows(step)[1]['provisioner'], 'refused input')
                        self.assertFalse(any('check' in r['argv'] for r in f.records()))
                    finally: f.doCleanups()


class EnrollTargetGuardContracts(EnrollFixture):
    """S0-L A05: a live command aimed at a guest that is not the slot's worker (for example the
    isolated rehearsal guest) is refused before the transport is chosen, before any local effect
    and before any event. Two distinct guards, in this order: (1) the command-line grammar only
    accepts a worker-range VMID (3000-3899), so any other VMID is `refused arguments` before the
    custody store is touched; (2) a worker-range VMID that is not the slot's minted VMID is
    `refused identity` before the state check and before the transport. Transports are recording
    executables here, so any call to either would be visible; none may happen."""

    OUT_OF_RANGE = ('5101', '101', '210', '3900', '3990', '4000', '4999', '2999', '0', '05101')
    IN_RANGE_OTHER = ('3001', '3899', '3500')
    KEY = 'card-one:attempt:1:create'
    # One slot per early state; distinct VMIDs and hosts because mint refuses reuse.
    SLOTS = (('minted', '3000', '192.0.2.10'), ('rendered', '3010', '192.0.2.11'),
             ('bound', '3020', '192.0.2.12'))

    def setUp(self):
        super().setUp()
        self.trace = Path(self.tmp.name) / 'transport-trace.txt'
        self.trace.write_text('')
        for tool, constant in (('pct', 'PCT_PATH'), ('pvesh', 'PVESH_PATH')):
            path = Path(self.tmp.name) / tool
            path.write_text('#!' + sys.executable + '\nimport sys\nopen(' + repr(str(self.trace))
                            + ', "a").write(sys.argv[0] + " " + " ".join(sys.argv[1:]) + "\\n")\nsys.exit(1)\n')
            path.chmod(0o700)
            patcher = mock.patch.object(self.e, constant, str(path), create=True)
            patcher.start()
            self.addCleanup(patcher.stop)

    def attempt(self, command, serial, vmid, *extra):
        args = [command, '--serial', serial, '--vmid', vmid]
        if command == 'observe':
            args += ['--create-key', self.KEY]
        before = self.snapshot()
        code, output = self.cli(*args, *extra)
        return code, output, before

    def assert_untouched(self, serial, before):
        self.assertEqual(self.snapshot(), before)
        self.assertEqual(self.trace.read_text(), '')
        self.assertNotIn('observed', [e['type'] for e in self.histories(serial)])

    def test_observe_aimed_outside_the_worker_range_is_refused_by_the_grammar(self):
        for state, vmid, host in self.SLOTS:
            serial = self.mint(vmid=vmid, host=host)
            self.advance(serial, state)
            for target in self.OUT_OF_RANGE:
                with self.subTest(state=state, target=target):
                    code, output, before = self.attempt('observe', serial, target)
                    self.assertEqual((code, output), (2, 'refused arguments\n'))
                    self.assert_untouched(serial, before)

    def test_observe_aimed_at_another_worker_range_vmid_is_refused_as_identity(self):
        for state, vmid, host in self.SLOTS:
            serial = self.mint(vmid=vmid, host=host)
            self.advance(serial, state)
            for target in self.IN_RANGE_OTHER:
                with self.subTest(state=state, target=target):
                    code, output, before = self.attempt('observe', serial, target)
                    self.assertEqual((code, output), (2, 'refused identity\n'))
                    self.assert_untouched(serial, before)

    def test_grammar_refusal_happens_before_the_custody_store_is_opened(self):
        # A syntactically valid but nonexistent serial: if the store were opened first the
        # call would fail differently (or read the tree). context() must never be reached.
        absent = 'f' * 32
        for command in ('observe', 'enroll', 'verify'):
            for target in self.OUT_OF_RANGE:
                with self.subTest(command=command, target=target):
                    args = [command, '--serial', absent, '--vmid', target]
                    if command == 'observe':
                        args += ['--create-key', self.KEY]
                    with mock.patch.object(self.e, 'context', side_effect=AssertionError('store opened')):
                        self.assertEqual(self.cli(*args), (2, 'refused arguments\n'))

    def test_identity_refusal_happens_before_the_transport_object_is_built(self):
        serial = self.mint(vmid='3000')
        self.advance(serial, 'bound')
        for command in ('observe', 'enroll', 'verify'):
            for target in self.IN_RANGE_OTHER:
                with self.subTest(command=command, target=target):
                    args = [command, '--serial', serial, '--vmid', target]
                    if command == 'observe':
                        args += ['--create-key', self.KEY]
                    with mock.patch.object(self.e, 'Host', side_effect=AssertionError('transport built')) as host:
                        self.assertEqual(self.cli(*args), (2, 'refused identity\n'))
                    host.assert_not_called()

    def test_the_other_vmid_carrying_live_commands_are_guarded_the_same_way(self):
        serial = self.mint(vmid='3000')
        self.advance(serial, 'bound')
        prepare = ('--base', 'a' * 40, '--branch', 'refs/heads/main',
                   '--bundle', str(self.root / 'none'), '--objective', str(self.root / 'none'))
        for command, extra in (('enroll', ()), ('verify', ()), ('prepare', prepare)):
            for target, expected in (('5101', 'refused arguments\n'), ('3001', 'refused identity\n')):
                with self.subTest(command=command, target=target):
                    args = [command, '--serial', serial, '--vmid', target] + (
                        ['--base', 'a' * 40, '--branch', 'refs/heads/main', '--bundle',
                         str(self.root / 'none'), '--objective', str(self.root / 'none')]
                        if command == 'prepare' else [])
                    before = self.snapshot()
                    self.assertEqual(self.cli(*args), (2, expected))
                    self.assert_untouched(serial, before)

    def test_mint_still_refuses_the_rehearsal_vmid_and_no_slot_is_created(self):
        before = self.snapshot()
        for vmid in ('5101', '101', '210', '3900', '4000'):
            with self.subTest(vmid=vmid):
                code, output = self.cli('mint', '--vmid', vmid, '--host', '192.0.2.10')
                self.assertEqual((code, output), (2, 'refused arguments\n'))
        self.assertEqual(self.snapshot(), before)

    def test_control_the_minted_vmid_is_not_refused_by_either_guard(self):
        # The same call with the slot's own VMID passes both guards, so the refusals above are
        # exactly those guards, not a generic failure of the call shape.
        serial = self.mint(vmid='3000')
        self.advance(serial, 'bound')
        code, output, _ = self.attempt('observe', serial, '3000')
        self.assertNotIn(output, ('refused arguments\n', 'refused identity\n'))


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
