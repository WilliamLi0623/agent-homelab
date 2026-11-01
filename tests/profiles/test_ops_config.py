"""Single ops.env contract: synthetic bytes only, no launch or network."""
import contextlib
import io
import json
import os
from pathlib import Path
import stat
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

import ops_config as ops
import validate_ops_env as validator
from validate_templates import validate_ops_consumer, TemplateError

ROOT = Path(__file__).resolve().parents[2]
SECRET = 'synthetic-ops-secret-marker'


def values():
    values = {
        'PVE_BASE_URL': 'https://pve-node.example.invalid:8006',
        'PVE_NODE': 'pve-node', 'PVE_TOKEN': SECRET,
        'SSH_HOSTS': 'worker.example.invalid,vm101.example.invalid',
        'VM101_HOST': 'vm101.example.invalid', 'SSH_BINARY': '/usr/bin/ssh',
        'STATE_PATH': '/srv/private/ops/journal.json',
        'AUDIT_PATH': '/srv/private/ops/audit.ndjson',
        'MAX_WORKERS': '2', 'MAX_LARGE': '1', 'CLIENT_GENERATION': '1',
        'WORKER_HOSTS_FILE': '/srv/private/trust/worker_hosts_file',
        'SSH_KNOWN_HOSTS_FILE': '/srv/private/trust/input-b',
        'SSH_IDENTITY_FILE': '/srv/private/trust/input-c',
        'SSH_LOGIN_FILE': '/srv/private/trust/input-d',
        'PVE_CA_FILE': '/srv/private/trust/pve_ca_file',
        'CUSTODY_ROOT': '/srv/private/trust/custody_root',
        'RUN_RUNTIME_SECONDS': '60', 'RUN_FILE_SIZE_BYTES': '1048576',
    }
    return {'HOMELAB_OPS_MCP_' + k: v for k, v in values.items()}


def bundle():
    return {**values(), 'HOMELAB_OPS_LAUNCH_USER': 'homelab-ops',
            'HOMELAB_OPS_LAUNCH_BINARY': '/usr/local/libexec/homelab-ops-mcp',
            'HOMELAB_OPS_LAUNCH_TMPDIR': '/var/lib/homelab-ops/tmp'}


def encode(data):
    return ''.join(k + '=' + v + '\n' for k, v in data.items()).encode('ascii')


def corpus_case(case, names):
    try:
        validator.parse_env(case['bytes'].encode('latin-1'), names)
        accepted = True
    except validator.Refusal as error:
        assert error.category == 'parser'
        accepted = False
    # Keep the oracle separate so the inverted-expectation test detects its removal.
    assert accepted == case['accept'], case['id']


def snapshot(root):
    result = {}
    for path in sorted(root.rglob('*')):
        info = path.lstat()
        result[str(path.relative_to(root))] = (
            info.st_ino, info.st_mode, info.st_nlink, info.st_uid, info.st_gid,
            info.st_size, info.st_mtime_ns, info.st_ctime_ns,
            path.read_bytes() if stat.S_ISREG(info.st_mode) else
            os.readlink(path) if path.is_symlink() else None)
    return result


class OpsEnvTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        self.path = self.root / 'synthetic-private-path-marker'
        self.path.write_bytes(encode(bundle()))
        self.path.chmod(0o600)

    def check(self, category=None, path=None):
        before = snapshot(self.root)
        result = subprocess.run([sys.executable, '-B', str(ROOT / 'tests/profiles/validate_ops_env.py'),
                                 str(path or self.path)], capture_output=True, timeout=10)
        self.assertEqual(result.returncode, int(category is not None))
        self.assertEqual(result.stdout, ('ops.env: ' + ('ok' if category is None else
                         'refused ' + category) + '\n').encode())
        self.assertEqual(result.stderr, b'')
        self.assertEqual(snapshot(self.root), before)

    def test_ok_and_read_only(self):
        self.check()
        # Maximum file size is inclusive. A literal token may include spaces/equals.
        data = encode(bundle())
        self.path.write_bytes(data.replace(SECRET.encode(), b'x' * (65536 - len(data) + len(SECRET))))
        self.check()

    def test_cli_without_bytecode_flag_creates_nothing(self):
        for name in ('validate_ops_env.py', 'ops_config.py'):
            (self.root / name).write_bytes((ROOT / 'tests/profiles' / name).read_bytes())
        before = snapshot(self.root)
        result = subprocess.run([sys.executable, '-E', str(self.root / 'validate_ops_env.py'),
                                 str(self.path)], capture_output=True)
        self.assertEqual((result.returncode, result.stdout, result.stderr),
                         (0, b'ops.env: ok\n', b''))
        self.assertEqual(snapshot(self.root), before)

    def test_file_refusals(self):
        self.check('file', self.root / 'missing-marker')
        link = self.root / 'symlink-marker'
        link.symlink_to(self.path)
        self.check('file', link)
        for mode in (0o400, 0o640, 0o644, 0o700, 0o1600, 0o2600, 0o4600):
            self.path.chmod(mode)
            self.check('mode')
        self.path.chmod(0o600)
        hardlink = self.root / 'hardlink-marker'
        os.link(self.path, hardlink)
        self.check('nlink')
        hardlink.unlink()
        directory = self.root / 'directory-marker'
        directory.mkdir(mode=0o700)
        self.check('type', directory)
        fifo = self.root / 'fifo-marker'
        os.mkfifo(fifo, 0o600)
        self.check('type', fifo)  # O_NONBLOCK must prevent a hang.
        self.path.write_bytes(b'synthetic-size-marker' * 4000)
        self.check('size')

    def test_owner_checked_only_as_root_and_skipped_status(self):
        real_fstat = os.fstat
        def foreign(fd):
            fields = list(real_fstat(fd))
            fields[4:6] = [12345, 12345]
            return os.stat_result(fields)
        with mock.patch.object(validator.os, 'geteuid', return_value=0), \
                mock.patch.object(validator.os, 'fstat', side_effect=foreign):
            out, err = io.StringIO(), io.StringIO()
            with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
                self.assertEqual(validator.main([str(self.path)]), 1)
            self.assertEqual(out.getvalue(), 'ops.env: refused owner\n')
            self.assertEqual(err.getvalue(), '')
        with mock.patch.object(validator.os, 'geteuid', return_value=12345), \
                mock.patch.object(validator.os, 'fstat', side_effect=foreign):
            self.assertEqual(validator.validate_file(self.path), 'skipped')

    def test_one_handle_bounded_read_and_io_errors(self):
        real_open, real_read = os.open, os.read
        opened = []

        def short_read(fd, count):
            self.assertEqual(fd, opened[0])
            return real_read(fd, min(count, 7))

        def tracked_open(path, flags):
            self.assertTrue(flags & os.O_NOFOLLOW)
            self.assertTrue(flags & os.O_NONBLOCK)
            fd = real_open(path, flags)
            opened.append(fd)
            return fd

        before = snapshot(self.root)
        with mock.patch.object(validator.os, 'open', side_effect=tracked_open), \
                mock.patch.object(validator.os, 'read', side_effect=short_read):
            validator.validate_file(self.path)
        self.assertEqual(len(opened), 1)
        self.assertEqual(snapshot(self.root), before)
        with self.assertRaises(OSError):
            os.fstat(opened[0])  # No leaked descriptor on success.

        for operation in ('open', 'fstat', 'read'):
            out, err = io.StringIO(), io.StringIO()
            with mock.patch.object(validator.os, operation, side_effect=OSError(SECRET)), \
                    contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
                self.assertEqual(validator.main([str(self.path)]), 1)
            self.assertEqual(out.getvalue(), 'ops.env: refused file\n')
            self.assertEqual(err.getvalue(), '')

    def test_changed_metadata_and_growth_refuse(self):
        real_fstat = os.fstat
        calls = 0

        def changed(fd):
            nonlocal calls
            calls += 1
            info = real_fstat(fd)
            if calls == 1:
                return info
            fields = list(info)
            fields[6] += 1
            return os.stat_result(fields)

        with mock.patch.object(validator.os, 'fstat', side_effect=changed):
            with self.assertRaises(validator.Refusal) as caught:
                validator.validate_file(self.path)
        self.assertEqual(caught.exception.category, 'file')
        with mock.patch.object(validator.os, 'read', return_value=b'x' * 65537):
            with self.assertRaises(validator.Refusal) as caught:
                validator.validate_file(self.path)
        self.assertEqual(caught.exception.category, 'size')

    def test_arguments_are_value_free(self):
        for args in ([], [str(self.path), SECRET], ['--help'], ['bad\0' + SECRET]):
            # NUL cannot be passed as argv by exec; call the same main directly.
            out, err = io.StringIO(), io.StringIO()
            with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
                self.assertEqual(validator.main(args), 1)
            self.assertIn(out.getvalue(), ('ops.env: refused arguments\n', 'ops.env: refused file\n'))
            self.assertEqual(err.getvalue(), '')

    def test_exact_names(self):
        data = bundle()
        self.assertEqual(len(ops.INPUTS), 19)
        self.assertEqual(len(data), 22)
        for name in data:
            with self.subTest(name=name):
                missing = dict(data)
                del missing[name]
                self.path.write_bytes(encode(missing))
                self.check('parser')
                self.path.write_bytes(encode(data) + (name + '=synthetic-duplicate-marker\n').encode())
                self.check('parser')
        for name in ('UNKNOWN_MARKER', 'HOMELAB_OPS_MCP_VM101_MAX_RUNS',
                     'PROXMOX_API_URL', 'PROXMOX_SSH_TARGET'):
            self.path.write_bytes(encode({**data, name: 'synthetic-unknown-marker'}))
            self.check('parser')

    def test_every_parser_rule_value_free(self):
        corpus = json.loads((ROOT / 'tests/profiles/fixtures/ops-env-cases.json').read_text())
        for case in corpus['cases']:
            if case['accept']:
                continue
            raw = case['bytes'].encode('latin-1').replace(b'FIRST', b'HOMELAB_OPS_MCP_PVE_TOKEN')
            raw = raw.replace(b'SECOND', b'HOMELAB_OPS_LAUNCH_USER')
            remaining = bundle()
            del remaining['HOMELAB_OPS_MCP_PVE_TOKEN'], remaining['HOMELAB_OPS_LAUNCH_USER']
            with self.subTest(case=case['id']):
                self.path.write_bytes(encode(remaining) + raw)
                self.check('parser')

    def test_corpus_and_inverted_expectation(self):
        corpus = json.loads((ROOT / 'tests/profiles/fixtures/ops-env-cases.json').read_text())
        self.assertGreaterEqual(len(corpus['cases']), 30)
        self.assertEqual(len({c['id'] for c in corpus['cases']}), len(corpus['cases']))
        for case in corpus['cases']:
            with self.subTest(case=case['id']):
                corpus_case(case, corpus['names'])
                inverted = {**case, 'accept': not case['accept']}
                with self.assertRaises(AssertionError):
                    corpus_case(inverted, corpus['names'])

    def reject_value(self, name, value, category='values'):
        data = bundle()
        data['HOMELAB_OPS_MCP_' + name] = value
        self.path.write_bytes(encode(data))
        self.check(category)

    def test_value_rules(self):
        mutations = {
            'PVE_BASE_URL': ['https://pve-node.example.invalid:8006/api2/json',
                             'http://pve-node.example.invalid',
                             'https://' + SECRET + '@pve-node.example.invalid',
                             'https://pve-node.example.invalid/?' + SECRET,
                             'https://pve-node.example.invalid/#' + SECRET,
                             'https://pve-node.example.invalid:bad', 'https://'],
            'STATE_PATH': ['relative', '/srv/private/ops/../ops/journal.json',
                           '/srv/private/ops//journal.json', '/journal.json',
                           '/srv/private/ops/audit.ndjson'],
            'AUDIT_PATH': ['/srv/private/ops/journal.json', '/srv/private/other/audit.ndjson'],
            'SSH_BINARY': ['ssh', '/usr/bin/../bin/ssh'],
            'SSH_HOSTS': ['worker.example.invalid,,vm101.example.invalid', '-oProxyCommand=x',
                          'worker@' + 'worker.example.invalid,vm101.example.invalid',
                          '*.example.invalid,vm101.example.invalid'],
            'SSH_LOGIN_FILE': ['worker', '/srv/private/trust/user name', '/srv/private/%h'],
            'CUSTODY_ROOT': ['/srv/private/ops', '/srv/private/ops/custody', '/srv/private'],
            'VM101_HOST': ['unlisted.example.invalid'],
            'CLIENT_GENERATION': ['0', '-1', '01', '18446744073709551616'],
            'MAX_WORKERS': ['-1', 'not-an-int'], 'MAX_LARGE': ['3'],
        }
        mutations.update({
            'PVE_NODE': ['', '-node', 'n' * 97, 'synthetic node marker'],
            'PVE_TOKEN': ['<synthetic-marker>'],
            'RUN_RUNTIME_SECONDS': ['0', '-1', '86401', '99999999999', 'synthetic-runtime-marker'],
            'RUN_FILE_SIZE_BYTES': ['0', '-1', '1048575', '1073741825', 'synthetic-size-marker'],
        })
        mutations['PVE_BASE_URL'] += ['https://pve-node.example.invalid:0',
            'https://pve-node.example.invalid:65536', 'https://pve%20node.example.invalid',
            'https://pve-node.example.invalid/?', 'https://pve-node.example.invalid/#',
            'https://pve-node.example.invalid'.replace('pve-node', 'pve node')]
        mutations['SSH_HOSTS'] += ['vm101.example.invalid,VM101.example.invalid',
            'worker.example.invalid,', 'a' * 254 + ',vm101.example.invalid']
        mutations['MAX_WORKERS'] += ['2147483648', '99999999999']
        mutations['MAX_LARGE'] += ['-1', '2147483648', 'synthetic-limit-marker']
        mutations['CLIENT_GENERATION'] += ['1' * 21, 'synthetic-generation-marker']
        for name, bad_values in mutations.items():
            for value in bad_values:
                # Parser failures precede semantic validation.
                category = 'parser' if not value or any(c in value for c in "#\\") else 'values'
                with self.subTest(field=name, value=value):
                    self.reject_value(name, value, category)
        for name in ('SSH_BINARY', 'WORKER_HOSTS_FILE', 'SSH_KNOWN_HOSTS_FILE',
                     'SSH_IDENTITY_FILE', 'SSH_LOGIN_FILE', 'PVE_CA_FILE', 'CUSTODY_ROOT'):
            for value in ('/', 'relative-marker', '/srv/../marker', '/srv//marker',
                          '/srv/./marker', '/srv/marker/', '/srv/marker space',
                          '/srv/%h', '/srv/~user'):
                with self.subTest(field=name, value=value):
                    self.reject_value(name, value)
        for name in ops.INPUTS:
            for value in ('', ' marker', 'marker ', '<synthetic-marker>', '${MISSING}', 'marker\t'):
                self.path.write_bytes(encode({**bundle(), name: value}))
                self.check('values' if '<' in value else 'parser')

    def test_launcher_keys(self):
        for name, bad_values in {
            'USER': ['Root', '0user', '-user', 'u' * 33, 'user.name', 'synthetic user'],
            'BINARY': ['relative-marker', '/', '/usr/../marker', '/usr//marker', '/usr/./marker', '/usr/marker/'],
            'TMPDIR': ['relative-marker', '/', '/var/../marker', '/var//marker', '/var/./marker', '/var/marker/'],
        }.items():
            for value in bad_values:
                with self.subTest(field=name, value=value):
                    self.path.write_bytes(encode({**bundle(), 'HOMELAB_OPS_LAUNCH_' + name: value}))
                    self.check('launcher')
        for user in ('_ops', 'ops-user_1', 'u' * 32):
            self.path.write_bytes(encode({**bundle(), 'HOMELAB_OPS_LAUNCH_USER': user}))
            self.check()

    def test_actual_loader_names_are_checked_independently(self):
        source = (ROOT / 'internal/opsmcp/server.go').read_text()
        validate_ops_consumer(source)
        for name in (*ops.INPUTS, 'HOMELAB_OPS_MCP_VM101_MAX_RUNS'):
            with self.subTest(name=name), self.assertRaises(TemplateError):
                validate_ops_consumer(source.replace(name, name + '_CHANGED'))


if __name__ == '__main__':
    unittest.main()
