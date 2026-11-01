"""Schema/structure and synthetic artifact checks, NOT an installed Hermes resolver."""
import copy
import json
from pathlib import Path
import shutil
import tempfile
import unittest

import yaml
from validate_templates import contracts, validate_bundle, TemplateError

ROOT = Path(__file__).resolve().parents[2]
PROFILES = ('planner', 'scheduler', 'runner', 'vm101-runner')
FILES = ('kanban.example.yaml', 'mcp.example.yaml') + tuple(
    'profiles/' + profile + '/config.example.yaml' for profile in PROFILES)
FORBIDDEN = ('terminal', 'browser', 'code_execution', 'delegation',
             'cronjob', 'file', 'computer_use', 'skills')


class TemplateTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.templates = Path(self.tmp.name) / 'hermes'
        self.fixtures = Path(self.tmp.name) / 'fixtures'
        shutil.copytree(ROOT / 'deploy/hermes', self.templates)
        shutil.copytree(ROOT / 'tests/provisioning/fixtures', self.fixtures)

    def validate(self):
        return validate_bundle(self.templates, self.fixtures)

    def reject_mutation(self, filename, mutate):
        path = self.templates / filename
        original = path.read_text()
        document = yaml.safe_load(original)
        mutate(document)
        # Preserve the separately validated budget comment so structural
        # mutations still exercise their own schema refusal.
        budget = ''.join(line + '\n' for line in original.splitlines()
                         if line.startswith('  # run_budget_contract: '))
        path.write_text(budget + yaml.safe_dump(document))
        try:
            with self.assertRaises(TemplateError):
                self.validate()
        finally:
            path.write_text(original)

    def test_all_six_actual_templates_and_both_artifact_sets(self):
        self.assertEqual(self.validate(), 6)

    def test_mcp_uses_only_no_argument_root_launcher(self):
        expected = contracts()
        for filename in FILES[1:]:
            document = yaml.safe_load((self.templates / filename).read_text())
            for source, config in (('template', document), ('validator', expected[filename])):
                with self.subTest(file=filename, source=source):
                    entry = config['mcp_servers']['homelab-ops-mcp']
                    self.assertEqual(entry['command'], '/usr/bin/sudo')
                    self.assertEqual(entry['args'], ['-n', '/usr/local/libexec/homelab-ops-launch'])
                    self.assertEqual(entry['env'], {})
            self.assertNotIn('${HOMELAB_OPS_MCP_', (self.templates / filename).read_text())

    def test_mcp_launcher_mutations_in_every_template(self):
        for filename in FILES[1:]:
            for mutation in (
                    {'command': '/usr/local/bin/homelab-ops-mcp'},
                    {'command': '/bin/sudo'},
                    {'args': ['-n', '/usr/local/libexec/homelab-ops-launch', 'check']},
                    {'args': ['/usr/local/libexec/homelab-ops-launch']},
                    {'args': []}, {'args': ['stdio']},
                    {'env': {'UNUSED': 'synthetic-marker'}},
                    {'env': {'HOMELAB_OPS_MCP_PVE_TOKEN': '${HOMELAB_OPS_MCP_PVE_TOKEN}'}}):
                with self.subTest(file=filename, mutation=mutation):
                    self.reject_mutation(filename, lambda d:
                        d['mcp_servers']['homelab-ops-mcp'].update(mutation))
            # Even a comment must not suggest restoring profile secret bindings.
            path = self.templates / filename
            original = path.read_text()
            path.write_text(original + '\n# ${HOMELAB_OPS_MCP_PVE_TOKEN}\n')
            try:
                with self.assertRaises(TemplateError):
                    self.validate()
            finally:
                path.write_text(original)

    def test_sudoers_matches_design_no_argument_rule(self):
        expected = ['<hermes-user> ALL=(root) NOPASSWD: <launcher> ""',
                    'Defaults!<launcher> env_reset, !use_pty, !setenv']
        text = (self.templates / 'ops-launch.sudoers.example').read_text()
        self.assertIn('EXAMPLE', text)
        self.assertIn('not installed', text)
        self.assertEqual([line for line in text.splitlines()
                          if line.strip() and not line.startswith('#')], expected)
        design = (ROOT / 'docs/design/w12-custody-enrollment.md').read_text()
        self.assertIn('\n'.join(expected), design)

    def test_claim_heartbeat_contract_cannot_drift(self):
        path = self.templates / 'kanban.example.yaml'
        original = path.read_text()
        for changed in (original.replace('"heartbeat_seconds":60', '"heartbeat_seconds":900'),
                        original.replace('"readback_grace_seconds":300', '"readback_grace_seconds":0'),
                        original.replace('run_budget_contract:', 'unreviewed_budget:'),
                        original.replace('{"claim_ttl_seconds":900', '{malformed')):
            path.write_text(changed)
            with self.assertRaises(TemplateError):
                self.validate()
        path.write_text(original)

    def test_planner_and_scheduler_reject_worker_continuation(self):
        for profile in ('planner', 'scheduler'):
            filename = 'profiles/' + profile + '/config.example.yaml'
            with self.subTest(profile=profile):
                document = yaml.safe_load((self.templates / filename).read_text())
                tools = document['mcp_servers']['homelab-ops-mcp']['tools']['include']
                self.assertNotIn('reconcile_worker', tools)
                self.reject_mutation(filename, lambda d:
                    d['mcp_servers']['homelab-ops-mcp']['tools']['include'].append(
                        'reconcile_worker'))

    def test_only_runner_can_retain_results(self):
        for profile in PROFILES:
            filename = 'profiles/' + profile + '/config.example.yaml'
            tools = yaml.safe_load((self.templates / filename).read_text())['mcp_servers']['homelab-ops-mcp']['tools']['include']
            self.assertEqual('retain_run' in tools, profile == 'runner')
            if profile != 'runner':
                self.reject_mutation(filename, lambda d:
                    d['mcp_servers']['homelab-ops-mcp']['tools']['include'].append('retain_run'))

    def test_runner_comments_disclose_mutating_worker_continuation(self):
        for profile in ('runner', 'vm101-runner'):
            with self.subTest(profile=profile):
                text = (self.templates / 'profiles' / profile /
                        'config.example.yaml').read_text()
                comments = ' '.join(line.strip().removeprefix('#').strip()
                                    for line in text.splitlines()
                                    if line.lstrip().startswith('#'))
                self.assertNotIn('settle-only reconcile', comments)
                self.assertIn('worker continuation can write config/boot', comments)

    def test_every_required_top_level_mapping_cannot_be_misnested(self):
        for filename in FILES:
            document = yaml.safe_load((self.templates / filename).read_text())
            for key in document:
                def move(d, key=key):
                    d['misnested'] = {key: d.pop(key)}
                with self.subTest(file=filename, key=key):
                    self.reject_mutation(filename, move)
        self.reject_mutation('kanban.example.yaml', lambda d:
            d['auxiliary'].update(failure_limit=d['kanban'].pop('failure_limit')))

    def test_exact_mcp_allowlists_and_server_shape(self):
        for filename in FILES[1:]:
            for value in (['*'], ['terminal'], [], ['create_worker'], ['get_run', 'get_run']):
                document = yaml.safe_load((self.templates / filename).read_text())
                if value == document['mcp_servers']['homelab-ops-mcp']['tools']['include']:
                    continue
                with self.subTest(file=filename, tools=value):
                    self.reject_mutation(filename, lambda d, value=value:
                        d['mcp_servers']['homelab-ops-mcp']['tools'].update(include=value))
            self.reject_mutation(filename, lambda d: d['mcp_servers'].update(extra={}))
            self.reject_mutation(filename, lambda d:
                d['mcp_servers']['homelab-ops-mcp'].update(tool_timeout=300))

    def test_every_forbidden_builtin_and_platform_opt_in(self):
        for profile in PROFILES:
            filename = 'profiles/' + profile + '/config.example.yaml'
            for tool in FORBIDDEN:
                with self.subTest(profile=profile, tool=tool):
                    self.reject_mutation(filename, lambda d, tool=tool:
                        d['agent']['disabled_toolsets'].remove(tool))
                    self.reject_mutation(filename, lambda d, tool=tool:
                        d['platform_toolsets']['cli'].append(tool))
                    self.reject_mutation(filename, lambda d, tool=tool:
                        d['toolsets'].append(tool))

    def test_hooks_script_cron_and_unknown_execution_surfaces(self):
        for filename in FILES:
            for key, value in (('hooks', {'before_tool': 'echo synthetic'}),
                               ('cron', {'script': 'synthetic.sh'}),
                               ('cronjob', {'no_agent': True}), ('plugins', ['synthetic'])):
                with self.subTest(file=filename, key=key):
                    self.reject_mutation(filename, lambda d, key=key, value=value:
                        d.update({key: value}))
            # Also reject hidden execution keys inside an otherwise valid mapping.
            first = next(iter(yaml.safe_load((self.templates / filename).read_text())))
            self.reject_mutation(filename, lambda d: d[first].update(hooks={'command': 'synthetic'}))

    def test_artifact_digest_and_bytes_mutations_fail_actual_preflight(self):
        for site in ('a', 'b'):
            manifest_path = self.fixtures / ('site-' + site + '.json')
            original = manifest_path.read_text()
            manifest = json.loads(original)
            for index in range(len(manifest['artifacts'])):
                for field in ('artifact', 'recipe', 'notice'):
                    changed = copy.deepcopy(manifest)
                    record = changed['artifacts'][index]
                    if field == 'recipe':
                        record = record['build_recipe']
                    elif field == 'notice':
                        record = record['provenance']['notice']
                    record['sha256'] = '0' * 64
                    manifest_path.write_text(json.dumps(changed))
                    with self.subTest(site=site, index=index, field=field), self.assertRaises(TemplateError):
                        self.validate()
                    manifest_path.write_text(original)
            artifact = self.fixtures / ('artifacts-' + site) / 'hermes-launcher.txt'
            artifact.write_text('synthetic changed launcher')
            with self.assertRaises(TemplateError):
                self.validate()
            shutil.copyfile(ROOT / 'tests/provisioning/fixtures' / ('artifacts-' + site) /
                            'hermes-launcher.txt', artifact)

    def test_inventory_and_ambiguous_yaml_fail_closed(self):
        path = self.templates / 'mcp.example.yaml'
        original = path.read_text()
        for suffix in ('\nmcp_servers: {}\n', '\nextra: &a [*a]\n', '\n---\n{}\n'):
            path.write_text(original + suffix)
            with self.assertRaises(TemplateError):
                self.validate()
        path.write_text(original)
        path.rename(self.templates / 'missing.yaml')
        with self.assertRaises(TemplateError):
            self.validate()
