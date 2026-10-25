"""Strict offline Hermes-to-ops rendering contract (standard library only).

No environment fallback, filesystem enrollment, model, network or launch. The
CLI is a test bridge: JSON in/out may contain resolved values and must stay on
private pipes. Use validate_templates.py --check-ops-inputs for a value-free
prelaunch check. Neither command installs a runtime admission gate.
"""
import ipaddress
import json
from pathlib import PurePosixPath
import re
import sys
from urllib.parse import urlsplit

PROFILES = ('shared', 'planner', 'scheduler', 'runner', 'vm101-runner')
INPUTS = tuple('HOMELAB_OPS_MCP_' + name for name in (
    'PVE_BASE_URL', 'PVE_NODE', 'PVE_TOKEN', 'SSH_HOSTS', 'VM101_HOST',
    'SSH_BINARY', 'WORKER_HOSTS_FILE', 'SSH_KNOWN_HOSTS_FILE',
    'SSH_IDENTITY_FILE', 'SSH_LOGIN_FILE', 'PVE_CA_FILE', 'CUSTODY_ROOT',
    'STATE_PATH', 'CLIENT_GENERATION', 'AUDIT_PATH', 'MAX_WORKERS', 'MAX_LARGE',
    'RUN_RUNTIME_SECONDS', 'RUN_FILE_SIZE_BYTES'))
ENVIRONMENT = {name: '${' + name + '}' for name in INPUTS}
ENVIRONMENT['HOMELAB_OPS_MCP_VM101_MAX_RUNS'] = '0'


class ConfigError(ValueError):
    def __init__(self):
        # Even unknown keys, YAML/parser errors and paths may contain secrets.
        super().__init__('invalid ops configuration')


def exact_keys(value, keys):
    if type(value) is not dict or set(value) != set(keys):
        raise ConfigError()


def unique_object(pairs):
    result = {}
    for key, value in pairs:
        if key in result:
            raise ConfigError()
        result[key] = value
    return result


def read_json(stream):
    try:
        text = stream.read(1_048_577)
        if len(text) > 1_048_576:
            raise ConfigError()
        return json.loads(text, object_pairs_hook=unique_object)
    except (ValueError, RecursionError, UnicodeError, OSError):
        raise ConfigError() from None


def absolute_path(value):
    path = PurePosixPath(value)
    if (not path.is_absolute() or str(path) != value or value.startswith('//') or
            '..' in path.parts or '\\' in value):
        raise ConfigError()
    return path


def valid_host(host):
    try:
        ipaddress.ip_address(host)
        return True
    except ValueError:
        return (0 < len(host) <= 253 and all(
            re.fullmatch(r'[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?', label)
            for label in host.split('.')))


def validate_values(env):
    for value in env.values():
        if (type(value) is not str or not value or value.strip() != value or
                '${' in value or '<' in value or '>' in value or
                any(ord(c) < 32 or ord(c) == 127 for c in value)):
            raise ConfigError()
    get = lambda name: env['HOMELAB_OPS_MCP_' + name]
    try:
        raw = get('PVE_BASE_URL')
        url = urlsplit(raw)
        if (url.scheme != 'https' or not url.hostname or url.username is not None or
                url.password is not None or url.path not in ('', '/') or
                '?' in raw or '#' in raw or '\\' in raw or '%' in url.netloc or
                any(c.isspace() for c in raw) or
                (url.port is not None and not 1 <= url.port <= 65535)):
            raise ConfigError()
    except ValueError:
        raise ConfigError() from None
    if re.fullmatch(r'[A-Za-z0-9][A-Za-z0-9_-]{0,95}', get('PVE_NODE')) is None:
        raise ConfigError()
    hosts = get('SSH_HOSTS').split(',')
    if (len({h.lower() for h in hosts}) != len(hosts) or get('VM101_HOST') not in hosts or
            any(not valid_host(h) for h in hosts)):
        raise ConfigError()
    for name in ('MAX_WORKERS', 'MAX_LARGE'):
        value = get(name)
        if re.fullmatch(r'[0-9]{1,10}', value) is None or int(value) > 2**31 - 1:
            raise ConfigError()
    if int(get('MAX_LARGE')) > int(get('MAX_WORKERS')) or get('VM101_MAX_RUNS') != '0':
        raise ConfigError()
    for name, low, high in (('RUN_RUNTIME_SECONDS', 1, 86400),
                            ('RUN_FILE_SIZE_BYTES', 1048576, 1073741824)):
        value = get(name)
        if re.fullmatch(r'[0-9]{1,10}', value) is None or not low <= int(value) <= high:
            raise ConfigError()
    generation = get('CLIENT_GENERATION')
    if re.fullmatch(r'[1-9][0-9]{0,19}', generation) is None or int(generation) > 2**64 - 1:
        raise ConfigError()
    state, audit = absolute_path(get('STATE_PATH')), absolute_path(get('AUDIT_PATH'))
    # Fixed, distinct leaf names also avoid aliasing the journal's .lock or
    # .run-* files. Text checks cannot prove mount, symlink or inode identity.
    if (state.name != 'journal.json' or audit.name != 'audit.ndjson' or
            state.parent != audit.parent or state.parent == PurePosixPath('/')):
        raise ConfigError()
    absolute_path(get('SSH_BINARY'))
    for name in ('WORKER_HOSTS_FILE', 'SSH_KNOWN_HOSTS_FILE', 'SSH_IDENTITY_FILE',
                 'SSH_LOGIN_FILE', 'PVE_CA_FILE', 'CUSTODY_ROOT'):
        value = get(name)
        if any(c.isspace() or c in ("%", "~", "\\", '"', "'") for c in value):
            raise ConfigError()
        if absolute_path(value) == PurePosixPath('/'):
            raise ConfigError()
    custody = absolute_path(get('CUSTODY_ROOT'))
    if custody == state.parent or custody in state.parents or state.parent in custody.parents:
        raise ConfigError()


def render(templates, bindings):
    """Return the complete bundle only after every profile passes.

    Inputs are the effective ops-only secret-scope bindings for each profile,
    plus 'shared' as the canonical deployment values. Provider credentials do
    not belong in these maps. One logical service requires identical values.
    """
    exact_keys(templates, PROFILES)
    exact_keys(bindings, PROFILES)
    rendered = {}
    for profile in PROFILES:
        template, values = templates[profile], bindings[profile]
        exact_keys(template, ENVIRONMENT)
        if template != ENVIRONMENT:
            raise ConfigError()
        exact_keys(values, INPUTS)
        env = {key: values[key] if key in INPUTS else value
               for key, value in template.items()}
        validate_values(env)
        rendered[profile] = env
        if env != rendered['shared']:
            raise ConfigError()
    return rendered


def main():
    try:
        payload = read_json(sys.stdin)
        exact_keys(payload, ('templates', 'bindings'))
        result = render(payload['templates'], payload['bindings'])
    except ConfigError:
        print('invalid ops configuration', file=sys.stderr)
        return 1
    # Private test bridge output, never diagnostics or a deployment log.
    json.dump(result, sys.stdout)
    return 0


if __name__ == '__main__':
    sys.exit(main())
