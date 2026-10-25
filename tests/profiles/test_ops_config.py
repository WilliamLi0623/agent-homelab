"""Offline W8 configuration contract; no installed Hermes, network or model."""
import json
from pathlib import Path
import subprocess
import sys
import unittest

import yaml
import ops_config as ops
from validate_templates import validate_ops_consumer, TemplateError

ROOT = Path(__file__).resolve().parents[2]
SECRET = 'synthetic-w8-secret'


def templates():
    result = {}
    for profile in ops.PROFILES:
        filename = 'mcp.example.yaml' if profile == 'shared' else (
            'profiles/' + profile + '/config.example.yaml')
        document = yaml.safe_load((ROOT / 'deploy/hermes' / filename).read_text())
        result[profile] = document['mcp_servers']['homelab-ops-mcp']['env']
    return result


def bindings():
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
    return {p: {'HOMELAB_OPS_MCP_' + k: v for k, v in values.items()}
            for p in ops.PROFILES}


class OpsConfigurationTests(unittest.TestCase):
    def reject(self, template=None, inputs=None):
        with self.assertRaises(ops.ConfigError) as caught:
            ops.render(template if template is not None else templates(),
                       inputs if inputs is not None else bindings())
        self.assertEqual(str(caught.exception), 'invalid ops configuration')
        self.assertNotIn(SECRET, str(caught.exception))

    def test_run_budgets_refuse_out_of_range_and_profile_drift(self):
        for field, values in {
            'RUN_RUNTIME_SECONDS': ('0', '-1', '86401'),
            'RUN_FILE_SIZE_BYTES': ('0', '-1', '1048575', '1073741825'),
        }.items():
            for value in values:
                data = bindings()
                for profile in ops.PROFILES:
                    data[profile]['HOMELAB_OPS_MCP_' + field] = value
                self.reject(inputs=data)
        data = bindings()
        data['runner']['HOMELAB_OPS_MCP_RUN_RUNTIME_SECONDS'] = '61'
        self.reject(inputs=data)

    def test_actual_templates_render_one_complete_disabled_service(self):
        rendered = ops.render(templates(), bindings())
        for env in rendered.values():
            self.assertEqual(set(env), set(ops.ENVIRONMENT))
            self.assertEqual(env, rendered['shared'])
            self.assertEqual(env['HOMELAB_OPS_MCP_VM101_MAX_RUNS'], '0')

    def test_each_missing_blank_unresolved_or_unused_input_refuses(self):
        for profile in ops.PROFILES:
            for name in bindings()[profile]:
                for bad in (None, '', ' ', '${MISSING}', '<private-value>', SECRET + '\n'):
                    data = bindings()
                    if bad is None:
                        del data[profile][name]
                    else:
                        data[profile][name] = bad
                    with self.subTest(profile=profile, name=name, kind=type(bad).__name__):
                        self.reject(inputs=data)
            for name in ('PROXMOX_API_URL', 'PROXMOX_SSH_TARGET', 'UNUSED',
                         'HOMELAB_OPS_MCP_VM101_MAX_RUNS', SECRET):
                data = bindings()
                data[profile][name] = SECRET
                self.reject(inputs=data)

    def test_template_names_references_and_vm101_cannot_drift(self):
        for profile in ops.PROFILES:
            for name in ops.ENVIRONMENT:
                data = templates()
                data[profile].pop(name, None)
                self.reject(template=data)
                data = templates()
                data[profile][name] = '${UNUSED}'
                self.reject(template=data)
            for name in ('PROXMOX_API_URL', 'PROXMOX_SSH_TARGET', SECRET):
                data = templates()
                data[profile][name] = SECRET
                self.reject(template=data)
            data = templates()
            data[profile]['HOMELAB_OPS_MCP_VM101_MAX_RUNS'] = '1'
            self.reject(template=data)

    def test_actual_loader_names_are_checked_independently_of_templates(self):
        source = (ROOT / 'internal/opsmcp/server.go').read_text()
        validate_ops_consumer(source)
        for name in ops.ENVIRONMENT:
            with self.subTest(name=name), self.assertRaises(TemplateError):
                validate_ops_consumer(source.replace(name, name + '_CHANGED'))

    def test_cross_profile_paths_and_service_settings_refuse(self):
        for profile in ops.PROFILES:
            for key, value in (
                    ('STATE_PATH', '/srv/private/other/journal.json'),
                    ('AUDIT_PATH', '/srv/private/other/audit.ndjson'),
                    ('PVE_TOKEN', SECRET + '-different'), ('MAX_WORKERS', '3'),
                    ('CLIENT_GENERATION', '2')):
                data = bindings()
                data[profile]['HOMELAB_OPS_MCP_' + key] = value
                self.reject(inputs=data)
            data = bindings()
            data[profile]['HOMELAB_OPS_MCP_STATE_PATH'] = '/srv/private/other/journal.json'
            data[profile]['HOMELAB_OPS_MCP_AUDIT_PATH'] = '/srv/private/other/audit.ndjson'
            self.reject(inputs=data)

    def test_origin_paths_hosts_and_limits_fail_closed_without_values(self):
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
        for name, bad_values in mutations.items():
            for value in bad_values:
                data = bindings()
                for env in data.values():
                    env['HOMELAB_OPS_MCP_' + name] = value
                with self.subTest(field=name):
                    self.reject(inputs=data)

    def test_all_ssh_and_trust_paths_reject_expansion_syntax(self):
        for name in ('SSH_BINARY', 'WORKER_HOSTS_FILE', 'SSH_KNOWN_HOSTS_FILE',
                     'SSH_IDENTITY_FILE', 'SSH_LOGIN_FILE', 'PVE_CA_FILE', 'CUSTODY_ROOT'):
            for component in ('${LANG}', '$LANG', '~user', '%h', '%%'):
                data = bindings()
                for env in data.values():
                    env['HOMELAB_OPS_MCP_' + name] = '/srv/private/trust/' + component
                with self.subTest(field=name, component=component):
                    self.reject(inputs=data)

    def test_cli_refuses_without_partial_output_or_secret_diagnostics(self):
        payload = {'templates': templates(), 'bindings': bindings()}
        payload['bindings']['runner'][SECRET] = SECRET
        for raw in (json.dumps(payload), '{"' + SECRET + '":',
                    '{"templates":{},"templates":{},"bindings":{}}'):
            result = subprocess.run([sys.executable, str(Path(ops.__file__))],
                                    input=raw, text=True, capture_output=True)
            self.assertEqual(result.returncode, 1)
            self.assertEqual(result.stdout, '')
            self.assertEqual(result.stderr, 'invalid ops configuration\n')

    def test_prelaunch_check_prints_only_result(self):
        command = [sys.executable, str(ROOT / 'tests/profiles/validate_templates.py'),
                   '--check-ops-inputs']
        result = subprocess.run(command, input=json.dumps(bindings()), text=True, capture_output=True)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertNotIn(SECRET, result.stdout + result.stderr)
        for bad in ('{}', '{"' + SECRET + '":', json.dumps({'unused': SECRET})):
            result = subprocess.run(command, input=bad, text=True, capture_output=True)
            self.assertEqual(result.returncode, 1)
            self.assertNotIn(SECRET, result.stdout + result.stderr)
            self.assertEqual(result.stdout, '')


if __name__ == '__main__':
    unittest.main()
