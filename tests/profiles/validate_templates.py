"""Offline template structure and synthetic artifact validation only.

This is NOT an installed Hermes resolver, credential-scope, hook-store or
deployment probe. Unknown fields fail closed; adding configuration requires
reviewing this contract. The fixture preflight verifies synthetic bytes only.
"""
import importlib.util
import json
from pathlib import Path
import re
import sys

import yaml
import ops_config

ROOT = Path(__file__).resolve().parents[2]
SPEC = importlib.util.spec_from_file_location('preflight', ROOT / 'tools/provisioning/preflight.py')
PREFLIGHT = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(PREFLIGHT)


class TemplateError(ValueError):
    pass


class UniqueLoader(yaml.SafeLoader):
    def compose_node(self, parent, index):
        if self.check_event(yaml.AliasEvent):
            raise TemplateError('YAML aliases are unsupported')
        return super().compose_node(parent, index)

    def construct_mapping(self, node, deep=False):
        mapping = {}
        for key_node, value_node in node.value:
            key = self.construct_object(key_node, deep=deep)
            if type(key) is not str or key in mapping:
                raise TemplateError('duplicate or non-string YAML key')
            mapping[key] = self.construct_object(value_node, deep=deep)
        return mapping


READ_TOOLS = ['list_workers', 'get_worker', 'get_run', 'tail_run', 'collect_run']
RECONCILE_TOOLS = ['reconcile_worker', 'reconcile_run']
RUN_TOOLS = ['create_worker', 'list_workers', 'get_worker', 'destroy_worker',
             'start_run', 'get_run', 'tail_run', 'cancel_run', 'retain_run', 'collect_run'] + RECONCILE_TOOLS
PROFILE_TOOLS = {
    # Worker reconciliation can submit config/boot; only runners may call it.
    # collect_run reads completion metadata, without a backend export.
    'planner': READ_TOOLS + ['reconcile_run'],
    'scheduler': READ_TOOLS,
    'runner': RUN_TOOLS,
    'vm101-runner': [],  # Dormant lane: no VM101 tools until separately approved.
}
DISABLED = ['terminal', 'browser', 'code_execution', 'delegation',
            'cronjob', 'file', 'computer_use', 'skills']


def server(tools):
    return {'command': '/usr/local/bin/homelab-ops-mcp', 'args': ['stdio'],
            'cwd': '/home/<user>', 'connect_timeout': 60, 'timeout': 300,
            'env': dict(ops_config.ENVIRONMENT),
            'tools': {'include': tools, 'exclude': []}}


def contracts():
    """Closed schemas pin nesting, tool authority and dispatcher safety values.

    No hooks, script/no_agent cron, plugins, additional servers or built-in
    execution opt-ins are admitted at any depth. Live home stores are separate.
    """
    result = {
        'kanban.example.yaml': {
            'kanban': {'dispatch_in_gateway': True, 'dispatch_interval_seconds': 60,
                       'dispatch_profiles': ['planner', 'runner'],
                       'auto_decompose': False, 'auto_decompose_per_tick': 3,
                       'review_dispatch': True, 'reconcile_orphans': True,
                       'dispatch_stale_timeout_seconds': 14400, 'failure_limit': 1,
                       'max_in_progress': None, 'max_in_progress_per_profile': 1},
            'auxiliary': {'kanban_decomposer': {
                'provider': 'anthropic', 'model': 'claude-sonnet-5-5'}}},
        'mcp.example.yaml': {'mcp_servers': {'homelab-ops-mcp': server([])}},
    }
    for profile, tools in PROFILE_TOOLS.items():
        result['profiles/' + profile + '/config.example.yaml'] = {
            'model': {'provider': 'anthropic' if profile == 'planner' else 'zai',
                      'default': 'claude-sonnet-5-5' if profile == 'planner' else 'glm-5.3-flash'},
            'agent': {'disabled_toolsets': DISABLED},
            'platform_toolsets': {'cli': ['kanban']}, 'toolsets': ['kanban'],
            'mcp_servers': {'homelab-ops-mcp': server(tools)},
        }
    return result


def validate_ops_consumer(source):
    """Pin names to the actual loader, including its indirect token/limit and X1 trust-path keys.

    This intentionally narrow source check fails closed if the loader's shape
    changes. Native Go tests separately exercise its semantics and transports.
    """
    try:
        loader = source.split('func LoadConfig(env map[string]string) (Config, error) {', 1)[1]
        loader = loader.split('\n}\n', 1)[0]
    except IndexError:
        raise TemplateError('ops loader shape changed; review the template contract') from None
    names = set(re.findall(r'"(HOMELAB_OPS_MCP_[A-Z0-9_]+)"', loader))
    if names != set(ops_config.ENVIRONMENT):
        raise TemplateError('ops loader input names differ from the template contract')


def template_environments(template_dir):
    result = {}
    for profile in ops_config.PROFILES:
        name = 'mcp.example.yaml' if profile == 'shared' else (
            'profiles/' + profile + '/config.example.yaml')
        document = yaml.load((Path(template_dir) / name).read_text(encoding='utf-8'),
                             Loader=UniqueLoader)
        result[profile] = document['mcp_servers']['homelab-ops-mcp']['env']
    return result


def validate_bundle(template_dir, fixtures_dir):
    if yaml.__version__ != '6.0.3':
        raise TemplateError('install the exact tests/requirements.txt parser pin')
    template_dir, fixtures_dir = Path(template_dir), Path(fixtures_dir)
    expected = contracts()
    paths = [p for p in template_dir.rglob('*') if p.suffix.lower() in ('.yaml', '.yml')]
    if {p.relative_to(template_dir).as_posix() for p in paths} != set(expected):
        raise TemplateError('Hermes YAML inventory must contain exactly the six reviewed templates')
    try:
        budget_text = (template_dir / 'kanban.example.yaml').read_text(encoding='utf-8')
        budget_lines = re.findall(r'^  # run_budget_contract: (.+)$', budget_text, re.MULTILINE)
        expected_budget = {'claim_ttl_seconds': 900, 'heartbeat_seconds': 60,
                           'readback_grace_seconds': 300}
        if (len(budget_lines) != 1 or
                json.loads(budget_lines[0], object_pairs_hook=ops_config.unique_object) != expected_budget):
            raise TemplateError('Kanban claim/heartbeat budget contract changed')
        validate_ops_consumer((ROOT / 'internal/opsmcp/server.go').read_text(encoding='utf-8'))
        for name, contract in expected.items():
            path = template_dir / name
            if path.is_symlink():
                raise TemplateError('template symlinks are unsupported')
            document = yaml.load(path.read_text(encoding='utf-8'), Loader=UniqueLoader)
            # JSON comparison distinguishes bool from int and null from empty;
            # parsed mapping order/comments do not affect structural acceptance.
            if json.dumps(document, sort_keys=True) != json.dumps(contract, sort_keys=True):
                raise TemplateError(name + ': structure differs from the reviewed contract')
        for site in ('a', 'b'):
            manifest = json.loads((fixtures_dir / ('site-' + site + '.json')).read_text(),
                                  object_pairs_hook=PREFLIGHT._object)
            result = PREFLIGHT.evaluate(manifest, fixtures_dir / ('artifacts-' + site))
            if result['status'] != 'ready':
                raise TemplateError('synthetic site-' + site + ': offline artifact verification failed')
    except (OSError, UnicodeError, yaml.YAMLError, ValueError, TypeError, RecursionError) as error:
        if isinstance(error, TemplateError):
            raise
        # Never echo malformed configuration values or file contents.
        raise TemplateError('invalid template or synthetic artifact input') from None
    return len(expected)


def main():
    try:
        if sys.argv[1:] not in ([], ['--check-ops-inputs']):
            raise TemplateError('unsupported validation arguments')
        validate_bundle(ROOT / 'deploy/hermes', ROOT / 'tests/provisioning/fixtures')
        if sys.argv[1:]:
            # No environment fallback and no launch/output of resolved values.
            ops_config.render(template_environments(ROOT / 'deploy/hermes'),
                              ops_config.read_json(sys.stdin))
    except (TemplateError, ops_config.ConfigError) as error:
        print('FAIL: ' + str(error), file=sys.stderr)
        return 1
    if sys.argv[1:]:
        print('Ops inputs: OK (offline only; no launch or installed resolver)')
        return 0
    print('Six Hermes templates and two synthetic artifact sets: OK (structure only; no installed resolver)')
    return 0


if __name__ == '__main__':
    sys.exit(main())
