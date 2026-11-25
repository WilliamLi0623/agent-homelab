"""Independent mutation generation against the actual workflow; stdlib only.

Run after unit tests: python3 tests/ci/mutation_sweep.py [report.json]
Every case here must be rejected. The positive control is checked separately.
Mutated YAML is parsed again; no workflow commands/actions are executed.
Launcher containment mutants also run bounded native probes in scratch copies.
"""
import copy
import importlib.util
import json
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import time

sys.dont_write_bytecode = True
ROOT = Path(__file__).resolve().parents[2]
SPEC = importlib.util.spec_from_file_location('policy', ROOT / 'scripts/check-ci-runner-policy.py')
POLICY = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(POLICY)


# Never execute these scripts: they are synthetic inputs to the policy checker.
OLD_OPENSSH_SCRIPT = 'sudo apt-get update && sudo apt-get install --yes openssh-client'
PRIVILEGED_SCRIPTS = (
    OLD_OPENSSH_SCRIPT, 'sudo true', 'SUDO true', 'SuDo true',
    'env sudo true', 'env -i PATH=/usr/bin sudo true', 'command sudo true',
    r'\sudo true', '/usr/bin/sudo true', '"/usr/bin/sudo" true',
    "'sudo' true", '"sudo" true', 's\'u\'d"o" true',
    's""u\'\'do true', r's\u\d\o true',
    'su -c true', '/bin/su -c true', 's"u" -c true', 'env su -c true',
    'apt-get update', 'apt install openssh-client', 'dpkg -i synthetic.deb',
    'APT-GET update', 'a"pt"-get update', "'apt' update", 'd"pkg" -i synthetic.deb',
    'command /usr/bin/apt-get update', 'env /usr/bin/dpkg -i synthetic.deb',
    'tool=sudo; "$tool" true', 'env SYNTHETIC=sudo sh -c \'"$SYNTHETIC" true\'',
    'bash -c "sudo true"', 'eval \'su"do" true\'', 'echo $(sudo true)',
    'echo `sudo true`', 'true;sudo true', 'false || sudo true',
    'true # sudo is forbidden even in comments', 'printf "%s\\n" sudo',
) + tuple('sudo'[:i] + separator + 'sudo'[i:] + ' true'
          for i in range(1, 4) for separator in ('\\\n', "''", '""', '\\'))

# Shell expansion/encoding is not interpreted by the token rule. Exact script
# contracts must also reject these, including those without a forbidden word.
INDIRECT_PRIVILEGED_SCRIPTS = (
    r"$'\x73\x75\x64\x6f' true", r"$'\163\165\144\157' true",
    r"$'\u0073\u0075\u0064\u006f' true", "s$'u'do true",
    'a=su; b=do; "$a$b" true', 's${SYNTHETIC:-}udo true',
    '$(printf "%s%s" su do) true', 'eval "$(printf "%s%s" su do) true"',
    '${SYNTHETIC_COMMAND} true',
)


def parse(text):
    reader = POLICY.BlockYAML(text)
    value = reader.block()
    if reader.peek() is not None:
        raise POLICY.PolicyError('trailing YAML')
    return value


def yaml(value, indent=0):
    """Emit the supported subset, quoting strings and preserving script lines."""
    lines = []
    if isinstance(value, dict):
        items = [(str(key) + ':', item) for key, item in value.items()]
    elif isinstance(value, list):
        if not value:
            return ' ' * indent + '[]\n'
        items = [('-', item) for item in value]
    else:
        raise AssertionError('expected container')
    for key, item in items:
        prefix = ' ' * indent + key
        if isinstance(item, (dict, list)) and item:
            lines.append(prefix + '\n' + yaml(item, indent + 2))
        elif item == []:
            lines.append(prefix + ' []\n')
        elif item is None or item == {}:
            lines.append(prefix + '\n')
        elif '\n' in str(item):
            lines.append(prefix + ' |\n' + ''.join(' ' * (indent + 2) + line + '\n'
                                                   for line in str(item).splitlines()))
        else:
            lines.append(prefix + " '" + str(item).replace("'", "''") + "'\n")
    # Sequence dictionaries use a dash line; our strict reader requires '- key:'.
    text = ''.join(lines)
    if isinstance(value, list):
        text = text.replace(' ' * indent + '-\n' + ' ' * (indent + 2), ' ' * indent + '- ')
    return text


def openssh_script_mutations(script):
    # Semantic removals/weakenings complement single-character changes. These
    # are policy inputs only; never execute a mutated prerequisite script.
    changes = (
        ('tool-path/lookup', '/usr/bin/$tool', '$tool'),
        ('tool-path/relative', '/usr/bin/$tool', './bin/$tool'),
        ('tool-path/alternate', '/usr/bin/$tool', '/bin/$tool'),
        ('tool-path/workspace', '/usr/bin/$tool', '$GITHUB_WORKSPACE/bin/$tool'),
        ('resolver/lookup', '/usr/bin/readlink', 'readlink'),
        ('resolver/alternate', '/usr/bin/readlink', '/bin/readlink'),
        ('resolver/workspace', '/usr/bin/readlink', '$GITHUB_WORKSPACE/bin/readlink'),
        ('resolver/missing-allowed', 'readlink -e -n --', 'readlink -m -n --'),
        ('file/not-regular', '[ ! -f "$resolved" ]', '[ ! -e "$resolved" ]'),
        ('file/directory', '[ ! -f "$resolved" ]', '[ ! -d "$resolved" ]'),
        ('file/remove', '[ ! -f "$resolved" ]', 'false'),
        ('executable/readable', '[ ! -x "$resolved" ]', '[ ! -r "$resolved" ]'),
        ('executable/remove', ' || [ ! -x "$resolved" ]', ''),
        ('conditions/conjunction', ' || ', ' && '),
        ('workspace/unresolved', 'workspace=$(/usr/bin/readlink -e -n -- "$GITHUB_WORKSPACE" && printf x)',
         'workspace="${GITHUB_WORKSPACE}x"'),
        ('workspace/remove-directory-test', '[ ! -d "$workspace" ]', 'false'),
        ('workspace/other-variable', '${GITHUB_WORKSPACE:-}', '${PWD:-}'),
        ('workspace/no-descendants', '"$workspace"|"${workspace%/}/"*', '"$workspace"'),
        ('workspace/no-root', '"$workspace"|"${workspace%/}/"*', '"${workspace%/}/"*'),
        ('workspace/unquoted', '"$workspace"|"${workspace%/}/"*', '$workspace|${workspace%/}/*'),
        ('workspace/no-root-slash-handling', '${workspace%/}/', '${workspace}/'),
        ('workspace/bypass', '"$workspace"|"${workspace%/}/"*', '"/synthetic-excluded"'),
        ('absolute/allow-relative', '/*) ;;', '*) ;;'),
        ('loop/no-ssh', 'for tool in ssh ssh-keygen;', 'for tool in ssh-keygen;'),
        ('loop/no-keygen', 'for tool in ssh ssh-keygen;', 'for tool in ssh;'),
        ('loop/empty', 'for tool in ssh ssh-keygen;', 'for tool in;'),
        ('loop/ambient', 'for tool in ssh ssh-keygen;', 'for tool in $SYNTHETIC_TOOLS;'),
        ('failure/success', 'exit 1', 'exit 0'),
        ('failure/continue', 'exit 1', 'true'),
    )
    for name, before, after in changes:
        assert before in script, 'missing OpenSSH mutation anchor: ' + name
        yield name, script.replace(before, after)
    # Mutate each capture independently: delimiter suppression, sentinel
    # append/removal, resolver status and the failure test are all pinned.
    for variable, path in (('workspace', '$GITHUB_WORKSPACE'), ('resolved', '/usr/bin/$tool')):
        capture = f'{variable}=$(/usr/bin/readlink -e -n -- "{path}" && printf x)'
        strip = f'{variable}=${{{variable}%x}}'
        for name, before, after in (
            ('delimiter', capture, capture.replace(' -n', '')),
            ('sentinel-append', capture, capture.replace(' && printf x', '')),
            ('sentinel-change', capture, capture.replace('printf x', 'printf y')),
            ('sentinel-strip', strip, ':'),
            ('sentinel-strip-wrong', strip, strip.replace('%x', '%y')),
            ('resolver-status', capture, capture.replace(' && ', '; ')),
            ('failure-test', 'if ! ' + capture, 'if ' + capture),
        ):
            assert before in script, 'missing capture mutation anchor: ' + name
            yield f'capture/{variable}/{name}', script.replace(before, after, 1)
    # Isolate all three refusal boundaries, including raw aliases that resolve
    # normally and normal aliases whose resolved workspace contains a line break.
    pattern = r"*$'\n'*|*$'\r'*"
    for boundary, expression, indent in (
        ('raw-workspace', '${GITHUB_WORKSPACE:-}', ''),
        ('resolved-workspace', '$workspace', ''),
        ('resolved-tool', '$resolved', '  '),
    ):
        start = script.index(f'{indent}case "{expression}" in\n')
        end = script.index(';;', start) + 2
        block = script[start:end]
        assert pattern in block, 'missing line-break refusal: ' + boundary
        for name, changed in (
            ('newline', block.replace(pattern, r"*$'\r'*")),
            ('carriage-return', block.replace(pattern, r"*$'\n'*")),
            ('branch', block.split('\n', 1)[0]),
            ('failure', block.replace('exit 1', ':')),
        ):
            yield f'line-break/{boundary}/{name}', script[:start] + changed + script[end:]
    # Every non-whitespace position: path literals, operators, quoting, tests,
    # workspace exclusion, both tool names and diagnostics stay exactly pinned.
    # Outer whitespace is intentionally normalized by the existing policy.
    for index, char in enumerate(script):
        if not char.isspace():
            yield 'character/' + str(index), script[:index] + ('Y' if char == 'X' else 'X') + script[index + 1:]


def history_guard_mutations(script):
    unset = '''while IFS= read -r v; do
  case "$v" in GIT_*) unset "$v" ;; esac
done < <(compgen -e)
'''
    top = ('toplevel=$(git rev-parse --show-toplevel && printf x) || exit 1\n'
           'toplevel=${toplevel%x}')
    cwd = 'cwd_p=$(pwd -P && printf x) || exit 1\ncwd_p=${cwd_p%x}'
    workspace = ('ws_p=$(cd -- "${GITHUB_WORKSPACE:-$PWD}" 2>/dev/null && pwd -P && printf x) || exit 1\n'
                 'ws_p=${ws_p%x}')
    toplevel = '[ "$toplevel" = "$cwd_p" ] && [ "$toplevel" = "$ws_p" ] || exit 1'
    graft_check = '[ -n "$grafts" ] && [ ! -e "$grafts" ] && [ ! -L "$grafts" ] || exit 1'
    changes = (
        ('drop-git-unset', unset, ''),
        ('drop-toplevel-check', toplevel, ':'),
        ('literal-workspace-comparison', '\n'.join((cwd, workspace, toplevel)),
         r'''[ "$toplevel" = "$PWD"$'\n' ] && [ "$toplevel" = "${GITHUB_WORKSPACE:-$PWD}"$'\n' ] || exit 1'''),
        # Keep the common output newline so only physical resolution is lost.
        ('logical-cwd', cwd, r"cwd_p=$PWD$'\n'"),
        ('logical-workspace', workspace, r"ws_p=${GITHUB_WORKSPACE:-$PWD}$'\n'"),
        ('accept-cwd-resolution-failure', cwd, cwd.replace(' && printf x', '; printf x')),
        ('accept-workspace-resolution-failure', workspace, workspace.replace(' && printf x', '; printf x')),
        ('accept-workspace-cd-failure', workspace, workspace.replace('&&', ';', 1)),
        ('drop-graft-check', graft_check, ':'),
        ('drop-graft-environment-check', '[ "$inherited_grafts" != x ] || exit 1', ':'),
        ('accept-graft-probe-failure',
         'grafts=$(git rev-parse --git-path info/grafts) || exit 1',
         'grafts=$(git rev-parse --git-path info/grafts) || true'),
        ('accept-toplevel-probe-failure', top, top.replace(' && printf x', '; printf x')),
        ('drop-no-replace', 'export GIT_NO_REPLACE_OBJECTS=1\n', ''),
        ('unexport-no-replace', 'export GIT_NO_REPLACE_OBJECTS=1', 'GIT_NO_REPLACE_OBJECTS=1'),
        ('drop-shallow-check', '[ "$shallow" = false ] || exit 1', ':'),
        ('accept-shallow-probe-failure',
         'shallow=$(git rev-parse --is-shallow-repository) || exit 1',
         'shallow=$(git rev-parse --is-shallow-repository) || true'),
    )
    for name, before, after in changes:
        assert before in script, 'missing history guard mutation anchor: ' + name
        yield name, script.replace(before, after, 1)
    # Mutate just one capture in one guard at a time, leaving the other two
    # byte-preserving captures intact. Both sentinel append and strip are pinned.
    for name, block in (('toplevel', top), ('cwd', cwd), ('workspace', workspace)):
        capture, strip = block.splitlines()
        assert block in script, 'missing path capture mutation anchor: ' + name
        yield f'drop-{name}-sentinel', script.replace(capture, capture.replace(' && printf x', ''), 1)
        yield f'drop-{name}-sentinel-strip', script.replace(strip + '\n', '', 1)
    first_git = top + '\n'
    assert first_git in script
    yield 'late-git-unset', script.replace(unset, '', 1).replace(first_git, first_git + unset, 1)


def scope_script_mutations(script):
    changes = (
        ('inert-always-true', 'inert() {', 'inert() { return 0;'),
        ('drop-ancestor', 'git merge-base --is-ancestor "${parents[1]}" "${parents[2]}"', 'true'),
        ('drop-nonempty', '[ "$n" -gt 0 ] || full=true', ':'),
        ('drop-diff-status', 'wait "$diff_pid" || full=true', ':'),
        ('drop-submodule-override', ' --ignore-submodules=none', ''),
        ('abbreviated-base', 'base=$(git merge-base "$base_ref" "$head")',
         'base=$(git merge-base "origin/$BASE_REF" "$head")'),
        ('dwim-base', 'base_ref=$(commit_id "refs/remotes/origin/$BASE_REF")',
         'base_ref=$(git rev-parse --verify --end-of-options "refs/remotes/origin/$BASE_REF^{commit}")'),
        ('dwim-ref-lookup', 'oid=$(git show-ref --verify --hash -- "$1")',
         'oid=$(git rev-parse --verify --end-of-options "$1")'),
        ('drop-ref-status', 'oid=$(git show-ref --verify --hash -- "$1") || return 1',
         'oid=$(git show-ref --verify --hash -- "$1")'),
        ('drop-base-validation', 'plain_branch "$BASE_REF"', 'true'),
        ('drop-parent-status', 'parent_line=$(git rev-list --parents -n 1 "$head" --)',
         'read -r parent_line < <(git rev-list --parents -n 1 "$head" --)'),
        ('drop-tree-equality', '[ "$head_tree" = "$parent_tree" ]', 'true'),
        ('diff-tree-equality', '[ "$head_tree" = "$parent_tree" ]',
         'git diff --quiet --no-ext-diff "${parents[2]}" "$head" --'),
        ('allow-octopus', '[ "${#parents[@]}" -eq 3 ]', '[ "${#parents[@]}" -ge 3 ]'),
        ('drop-nul', "read -r -d '' p", 'read -r p'),
        ('dispatch-skip', 'workflow_dispatch) full=true', 'workflow_dispatch) full=false'),
        ('unknown-allowed', '*) exit 1 ;;', '*) full=false ;;'),
    )
    for name, before, after in changes:
        assert before in script, 'missing scope mutation anchor: ' + name
        yield name, script.replace(before, after, 1)


def history_script_mutations(script):
    """History range regressions, applied only in memory or scratch YAML."""
    yield from history_guard_mutations(script)
    changes = [
        ('abbreviated-range', 'range="$base_id..$head_id"', 'range="origin/$BASE_REF..HEAD"'),
        ('narrow-range', 'range="$base_id..$head_id"', 'range="$head_id^..$head_id"'),
        ('empty-range', 'range="$base_id..$head_id"', 'range="$head_id..$head_id"'),
        ('dwim-ref-lookup', 'oid=$(git show-ref --verify --hash -- "$1")',
         'oid=$(git rev-parse --verify --end-of-options "$1")'),
        ('drop-ref-status', 'oid=$(git show-ref --verify --hash -- "$1") || return 1',
         'oid=$(git show-ref --verify --hash -- "$1")'),
        ('drop-commit-status', 'git rev-parse --verify --end-of-options "$oid^{commit}"',
         'git rev-parse --verify --end-of-options "$oid^{commit}" || true'),
        ('drop-base-validation', 'plain_branch "$BASE_REF" || exit 1', ':'),
        ('drop-base-status', 'base_id=$(commit_id "refs/remotes/origin/$BASE_REF") || exit 1',
         'base_id=$(commit_id "refs/remotes/origin/$BASE_REF") || true'),
        ('drop-head-status', 'head_id=$(commit_id HEAD) || exit 1',
         'head_id=$(commit_id HEAD) || true'),
    ]
    if 'gitleaks git ' in script:
        changes += [
            ('push-abbreviated-range', 'range="$base_id..$head_id"\n    fi',
             'range="$PUSH_BEFORE..HEAD"\n    fi'),
            ('push-drop-before-validation', '[[ "$PUSH_BEFORE" =~ ^[0-9a-f]{40}$ ]] || exit 1', ':'),
            ('push-drop-before-status',
             'base_id=$(git rev-parse --verify --end-of-options "$PUSH_BEFORE^{commit}") || exit 1',
             'base_id=$(git rev-parse --verify --end-of-options "$PUSH_BEFORE^{commit}") || true'),
            ('push-drop-before-equality', '[ "$base_id" = "$PUSH_BEFORE" ] || exit 1', ':'),
            ('first-push-narrow-range', 'range="$head_id"', 'range="$head_id^..$head_id"'),
            ('dispatch-narrow-range', 'range="$head_id"\n    ;;', 'range="$head_id^..$head_id"\n    ;;'),
            ('first-push-symbolic-head', 'range="$head_id"', 'range=HEAD'),
            ('dispatch-symbolic-head', 'range="$head_id"\n    ;;', 'range=HEAD\n    ;;'),
        ]
    for name, before, after in changes:
        assert before in script, 'missing history mutation anchor: ' + name
        yield name, script.replace(before, after, 1)


def speedup_cases(base):
    """Keep both umasks covered and reject legacy race job shapes."""
    def changed(name, path, key, value=None, remove=False):
        workflow = copy.deepcopy(base)
        target = workflow
        for segment in path:
            target = target[segment]
        if remove:
            del target[key]
        else:
            target[key] = value
        return 'speedup/' + name, workflow

    go_steps = base['jobs']['go']['steps']
    umask_step = ['jobs', 'go', 'steps', len(go_steps) - 1]
    umask_script = go_steps[-1]['run']
    for name, script in (('missing-077', umask_script.removeprefix('umask 077\n')),
                         ('replace-077', umask_script.replace('umask 077', 'umask 022'))):
        yield changed('umask/' + name, umask_step, 'run', script)
    yield changed('umask/restore-matrix', ['jobs', 'go'], 'strategy',
                  {'fail-fast': 'false', 'matrix': {'umask': ['022', '077']}})
    yield changed('umask/setup-failure-ignored', umask_step, 'if', 'always()')
    yield changed('umask/skipped-after-full-go-failure', umask_step, 'if', remove=True)
    for name, script in (
        ('missing-022', 'go test -p 4 ./... -count=1'),
        ('wrong-umask', 'umask 077\ngo test -p 4 ./... -count=1'),
        ('late-umask', 'go test -p 4 ./... -count=1\numask 022'),
        ('missing-package-limit', 'umask 022\ngo test ./... -count=1'),
    ):
        yield changed('go/' + name, ['jobs', 'go', 'steps', len(go_steps) - 2], 'run', script)
    for job in ('go', 'race', 'python-contracts'):
        yield changed('hosted-worker/' + job, ['jobs', job], 'runs-on', 'ubuntu-24.04')
    race = ['jobs', 'race']
    for name, runner in (('latest', 'ubuntu-latest'), ('ubuntu', 'ubuntu-24.04'),
                         ('label-list', ['ubuntu-24.04'])):
        yield changed('race/runner/' + name, race, 'runs-on', runner)
    for name, permissions in (('none', {'contents': 'none'}), ('write', {'contents': 'write'}),
                              ('token', {'contents': 'read', 'id-token': 'write'})):
        yield changed('race/permissions/' + name, race, 'permissions', permissions)
    steps = copy.deepcopy(base['jobs']['race']['steps'])
    steps.insert(0, copy.deepcopy(go_steps[0]))
    yield changed('race/checkout', race, 'steps', steps)
    yield changed('race/secret', race + ['steps', 0], 'env',
                  {'SYNTHETIC': '${{ secrets.SYNTHETIC_TOKEN }}'})
    for name, needs in (('missing-light', ['race-packages']), ('legacy', ['light', 'race-packages']),
                        ('extra', ['light', 'go']), ('duplicate', ['light', 'light'])):
        yield changed('race/needs/' + name, race, 'needs', needs)
    yield changed('race/missing-needs', race, 'needs', remove=True)
    for name, result, script in (
        ('legacy', '${{ needs.race-packages.result }}', 'test "$RACE_RESULT" = success'),
        ('accept-skipped', '${{ needs.race-packages.result }}', 'test "$RACE_RESULT" = skipped'),
        ('accept-cancelled', '${{ needs.race-packages.result }}', 'test "$RACE_RESULT" != failure'),
        ('constant', 'success', 'test "$RACE_RESULT" = success'),
        ('other-job', '${{ needs.go.result }}', 'test "$RACE_RESULT" = success'),
    ):
        yield changed('race/result/' + name, race, 'steps', [{
            'name': 'Require supported ops, bridge and scorer race suites to succeed',
            'env': {'RACE_RESULT': result}, 'shell': POLICY.SHELL, 'run': script,
        }])


def runner_policy_cases(base):
    """All jobs require literal self-hosted labels and retain their exact authority."""
    def changed(name, path, key, value=None, remove=False):
        workflow = copy.deepcopy(base)
        target = workflow
        for segment in path:
            target = target[segment]
        if remove:
            del target[key]
        else:
            target[key] = value
        return 'runner-policy/' + name, workflow

    trust_step = {
        'name': 'Check self-hosted runner trust policy',
        'shell': POLICY.SHELL, 'run': '/bin/bash -p scripts/check-ci-runner-policy.sh'}
    for job in base['jobs']:
        path = ['jobs', job]
        contents = 'none' if job == 'required' else 'read'
        for name, value in (
            ('write', {'contents': 'write'}),
            ('extra-write', {'contents': contents, 'actions': 'write'}),
            ('extra-read', {'contents': contents, 'checks': 'read'}),
        ):
            yield changed(job + '/permissions/' + name, path, 'permissions', value)
        yield changed(job + '/environment', path, 'environment', 'synthetic')
        for name, value in (('secret', '${{ secrets.SYNTHETIC_TOKEN }}'),
                            ('bracket-secret', "${{ secrets['SYNTHETIC_TOKEN'] }}"),
                            ('token', '${{ github.token }}')):
            yield changed(job + '/' + name, path, 'env', {'SYNTHETIC': value})
        steps = copy.deepcopy(base['jobs'][job]['steps'])
        action = next((step for step in steps if 'uses' in step), None)
        if action is None:
            steps.append({'uses': 'actions/checkout@v4'})
        else:
            action['uses'] = 'actions/checkout@v4'
        yield changed(job + '/unpinned-action', path, 'steps', steps)
        for name, runner in (
            ('ubuntu', 'ubuntu-24.04'), ('latest', 'ubuntu-latest'), ('older-ubuntu', 'ubuntu-22.04'),
            ('windows', 'windows-latest'), ('macos', 'macos-latest'),
            ('string', 'self-hosted'), ('label-list', ['ubuntu-24.04']),
            ('mixed-labels', ['self-hosted', 'Linux', 'X64', 'ubuntu-24.04']),
            ('dynamic', '${{ matrix.runner }}'), ('expression', '${{ github.ref }}'),
        ):
            yield changed(job + '/runner/' + name, path, 'runs-on', runner)
        if job == 'required':
            for name, action in (('checkout', 'actions/checkout@11d5960a326750d5838078e36cf38b85af677262'),
                                 ('setup-action', 'actions/setup-go@40f1582b2485089dde7abd97c1529aa768e1baff')):
                yield changed(job + '/' + name, path, 'steps',
                              [{'uses': action}] + copy.deepcopy(base['jobs'][job]['steps']))
            yield changed(job + '/repository-code', path, 'steps',
                          copy.deepcopy(base['jobs'][job]['steps']) + [trust_step])
            yield changed(job + '/missing-permissions', path, 'permissions', remove=True)
            yield changed(job + '/read-permission', path, 'permissions', {'contents': 'read'})
        else:
            steps = copy.deepcopy(base['jobs'][job]['steps'])
            trust_index = next(i for i, step in enumerate(steps) if step.get('name') == trust_step['name'])
            trust = steps.pop(trust_index)
            yield changed(job + '/missing-trust-step', path, 'steps', copy.deepcopy(steps))
            for name, index in (('before-checkout', 0), ('late', 2)):
                reordered = copy.deepcopy(steps)
                reordered.insert(index, trust)
                yield changed(job + '/trust-step/' + name, path, 'steps', reordered)


    path = ['jobs', 'light']
    yield changed('light/missing-permissions', path, 'permissions', remove=True)
    for name, value in (('persist-credentials', 'true'), ('token', 'synthetic')):
        yield changed('light/checkout/' + name, path + ['steps', 0, 'with'], name, value)
    yield changed('light/checkout/missing-persist-credentials', path + ['steps', 0, 'with'],
                  'persist-credentials', remove=True)
    yield changed('light/changed-action-pin', path + ['steps', 0], 'uses',
                  'actions/checkout@' + 'a' * 40)

    for index, step in enumerate(base['jobs']['light']['steps']):
        step_path = path + ['steps', index]
        if step.get('run', '').startswith('npm '):
            yield changed(f'light/ui/{index}/missing-cwd', step_path,
                          'working-directory', remove=True)
        if 'if' in step:
            yield changed(f'light/guard/{index}/implicit-success', step_path, 'if', remove=True)
            yield changed(f'light/guard/{index}/requires-decide', step_path, 'if',
                          step['if'] + " && steps.decide.outcome == 'success'")
    for directory in ('ui', '/tmp'):
        yield changed('light/trust-step/wrong-root/' + directory, path + ['steps', 1],
                      'working-directory', directory)
    workflow = copy.deepcopy(base)
    workflow['jobs']['go']['runs-on'] = '${{ matrix.runner }}'
    workflow['jobs']['go']['strategy'] = {
        'fail-fast': 'false',
        'matrix': {'include': [{'runner': ['self-hosted', 'homelab-selfhosted']}]}}
    yield 'runner-policy/go/matrix/include', workflow

    checkout = ['jobs', 'light', 'steps', 0, 'with']
    for key, value in (('fetch-depth', '1'), ('ref', 'refs/pull/1/merge')):
        yield changed('light/checkout/missing-' + key, checkout, key, remove=True)
        yield changed('light/checkout/changed-' + key, checkout, key, value)


def bounded_steps(base):
    light_runs = {'npm --prefix "$PWD" ci --no-audit --no-fund',
                  'npm --prefix "$PWD" test -- --run', 'npm --prefix "$PWD" run build'}
    light_names = {
        'Install pinned secret scanner', 'Scan submitted commit range',
        'Check repository public hygiene', 'Install pinned test parser',
        'Validate Hermes template structure and synthetic artifacts',
    }
    yield 'light', [step for step in base['jobs']['light']['steps']
                    if step.get('name') in light_names or step.get('run') in light_runs
                    or step.get('id') in ('scanner_go', 'event_reserve', 'event_checkout')]
    yield 'go', [step for step in base['jobs']['go']['steps']
                 if step.get('run', '').startswith(('umask 022\n', 'umask 077\n'))]


def checkout_and_timeout_cases(base):
    light = base['jobs']['light']['steps']
    checkouts = [i for i, step in enumerate(light)
                 if step.get('uses', '').startswith('actions/checkout@')]
    if len(checkouts) == 2:
        head, event = checkouts
        event_path = light[event]['with']['path']
        candidate = copy.deepcopy(base)
        steps = candidate['jobs']['light']['steps']
        steps[event]['with']['ref'] = steps[head]['with'].pop('ref')
        yield 'checkout/swap-refs', candidate
        for index, other_path in ((head, event_path), (event, None)):
            candidate = copy.deepcopy(base)
            options = candidate['jobs']['light']['steps'][index]['with']
            if other_path is None:
                del options['path']
            else:
                options['path'] = other_path
            yield f'checkout/{index}/wrong-path', candidate
        for key, value in (('fetch-depth', '0'), ('persist-credentials', 'true'),
                           ('ref', light[head]['with']['ref'])):
            candidate = copy.deepcopy(base)
            candidate['jobs']['light']['steps'][event]['with'][key] = value
            yield f'checkout/event/{key}', candidate
        reserve = next(i for i, step in enumerate(light) if step.get('id') == 'event_reserve')
        candidate = copy.deepcopy(base)
        del candidate['jobs']['light']['steps'][reserve]
        yield 'checkout/reservation/missing', candidate
        candidate = copy.deepcopy(base)
        steps = candidate['jobs']['light']['steps']
        steps[reserve], steps[event] = steps[event], steps[reserve]
        yield 'checkout/reservation/after-fetch', candidate
        for index, label, guard in (
                (reserve, 'reservation-cancelled', "always() && steps.submitted_checkout.outcome == 'success'"),
                (event, 'event-cancelled', "always() && steps.event_reserve.outcome == 'success'"),
                (event, 'without-reservation-success', '${{ !cancelled() }}')):
            candidate = copy.deepcopy(base)
            candidate['jobs']['light']['steps'][index]['if'] = guard
            yield f'checkout/{label}', candidate
        candidate = copy.deepcopy(base)
        script = candidate['jobs']['light']['steps'][reserve]['run']
        candidate['jobs']['light']['steps'][reserve]['run'] = script.replace('mkdir --', 'mkdir -p --')
        yield 'checkout/reservation/reuse-directory', candidate

    for index, step in enumerate(light):
        cwd = step.get('working-directory')
        if cwd:
            candidate = copy.deepcopy(base)
            target = candidate['jobs']['light']['steps'][index]
            if cwd.endswith('/ui'):
                target['working-directory'] = 'ui'
            else:
                del target['working-directory']
            yield f'checkout/{index}/use-head', candidate
        if step.get('id') == 'ui_node':
            candidate = copy.deepcopy(base)
            candidate['jobs']['light']['steps'][index]['with']['cache-dependency-path'] = 'ui/package-lock.json'
            yield 'checkout/ui-cache-use-head', candidate
        if 'npm_config_cache' in step.get('env', {}):
            candidate = copy.deepcopy(base)
            del candidate['jobs']['light']['steps'][index]['env']
            yield f'checkout/{index}/unbound-npm-cache', candidate
            candidate = copy.deepcopy(base)
            candidate['jobs']['light']['steps'][index]['env']['npm_config_cache'] = 'head-cache'
            yield f'checkout/{index}/wrong-npm-cache', candidate
        run = step.get('run', '')
        if run.startswith('npm --prefix "$PWD" '):
            for label, prefix in (('missing', ''), ('wrong', '--prefix ../.. ')):
                candidate = copy.deepcopy(base)
                candidate['jobs']['light']['steps'][index]['run'] = run.replace('--prefix "$PWD" ', prefix, 1)
                yield f'checkout/{index}/{label}-npm-prefix', candidate
        if step.get('id') == 'decide' or step.get('name') in (
                'Scan submitted commit range', 'Check pull request commit identity'):
            candidate = copy.deepcopy(base)
            candidate['jobs']['light']['steps'][index]['working-directory'] = 'event-tree'
            yield f'checkout/{index}/use-event', candidate

    for job, steps in bounded_steps(base):
        for step in steps:
            index = base['jobs'][job]['steps'].index(step)
            candidate = copy.deepcopy(base)
            candidate['jobs'][job]['steps'][index].pop('timeout-minutes', None)
            yield f'step-timeout/{job}/{index}/missing', candidate


def cases(base):
    def changed(name, path, key, value=None, remove=False):
        workflow = copy.deepcopy(base)
        target = workflow
        for segment in path:
            target = target[segment]
        if remove:
            del target[key]
        else:
            target[key] = value
        return name, yaml(workflow)

    jobs = base['jobs']
    for name, workflow in speedup_cases(base):
        yield name, yaml(workflow)
    for name, workflow in runner_policy_cases(base):
        yield name, yaml(workflow)
    for name, workflow in checkout_and_timeout_cases(base):
        yield name, yaml(workflow)
    for index, step in enumerate(jobs['light']['steps']):
        if step.get('name') in ('Scan submitted commit range', 'Check pull request commit identity'):
            for name, script in history_script_mutations(step['run']):
                yield changed(f'history/{index}/{name}', ['jobs', 'light', 'steps', index],
                              'run', script)
    # Keep the existing scope-decision mutant inventory stable. History guards
    # have their own native counterexamples in test_history_ranges.py.
    decide = next(i for i, step in enumerate(jobs['light']['steps']) if step.get('id') == 'decide')
    for mutations in (scope_script_mutations, history_guard_mutations):
        for name, script in mutations(jobs['light']['steps'][decide]['run']):
            yield changed('scope/' + name, ['jobs', 'light', 'steps', decide], 'run', script)
    yield changed('scope/always-false', ['jobs', 'light', 'steps', decide], 'run',
                  'printf "full=false\\n" >> "$GITHUB_OUTPUT"')
    for key, value in (('outputs', {'full': 'false'}), ('outputs', {}),
                       ('runs-on', 'ubuntu-latest'), ('runs-on', 'ubuntu-24.04')):
        yield changed('scope/' + key + '/' + str(value), ['jobs', 'light'], key, value)
    aggregate = jobs['required']['steps'][0]['run']
    for name, before, after in (
        ('light-optional', '[ "$LIGHT_RESULT" = success ] || fail', ':'),
        ('full-optional', 'case "$FULL" in true|false) ;; *) fail ;; esac', ':'),
        ('light-skipped', '[ "$LIGHT_RESULT" = success ] || fail',
         '[ "$LIGHT_RESULT" = success ] || [ "$LIGHT_RESULT" = skipped ] || fail'),
        ('heavy-unconditional-skip', '[ "$FULL" = false ] && ', ''),
    ):
        assert before in aggregate, 'missing aggregate mutation anchor: ' + name
        yield changed('aggregate/' + name, ['jobs', 'required', 'steps', 0],
                      'run', aggregate.replace(before, after, 1))
    for key in jobs['required']['steps'][0]['env']:
        yield changed('aggregate/missing-env/' + key, ['jobs', 'required', 'steps', 0, 'env'], key, remove=True)
        yield changed('aggregate/constant-env/' + key, ['jobs', 'required', 'steps', 0, 'env'], key, 'success')
    for job in ('go', 'race', 'python-contracts'):
        guard = jobs[job]['if']
        for name, condition in (('missing', ''), ('true-only', " && needs.light.outputs.full == 'true'")):
            yield changed('scope/heavy-guard/' + job + '/' + name, ['jobs', job], 'if',
                          guard.replace(" && needs.light.outputs.full != 'false'", condition))
    for event in ('push', 'pull_request'):
        for key in ('paths', 'paths-ignore'):
            value = dict(base['on'][event] or {}, **{key: ['docs/**']})
            yield changed('trigger/' + event + '/' + key, ['on'], event, value)
    yield changed('trigger/schedule', ['on'], 'schedule', [{'cron': '0 0 * * *'}])
    for name, script in openssh_script_mutations(jobs['go']['steps'][3]['run']):
        yield changed('openssh/' + name, ['jobs', 'go', 'steps', 3], 'run', script)
    for job, fields in jobs.items():
        for index, step in enumerate(fields['steps']):
            if 'run' not in step:
                continue
            path = ['jobs', job, 'steps', index]
            for variant, script in enumerate(PRIVILEGED_SCRIPTS + INDIRECT_PRIVILEGED_SCRIPTS):
                yield changed(f'no-sudo/{job}/{index}/{variant}', path, 'run', script)
        restored = copy.deepcopy(fields['steps'])
        restored.append({'name': 'Install OpenSSH test dependency',
                         'shell': POLICY.SHELL, 'run': OLD_OPENSSH_SCRIPT})
        yield changed('no-sudo/old-step/' + job, ['jobs', job], 'steps', restored)
    yield changed('no-sudo/restore-old-go-step', ['jobs', 'go', 'steps'], 3,
                  {'name': 'Install OpenSSH test dependency',
                   'shell': POLICY.SHELL, 'run': OLD_OPENSSH_SCRIPT})
    # Reject coverage claims for unexecuted packages in every display surface,
    # including job names and step names.
    retired_names = (
        'Go race detector (store and session runtime)',
        'Go race detector (StOrE   AnD  SeSsIoN runtime)',
        'Go race detector (STOREANDSESSION runtime)',
        'Supported packages plus store and session runtime race coverage',
    )
    name_locations = [(job, ['jobs', job], 'name') for job in jobs]
    for job, fields in jobs.items():
        name_locations.extend((f'{job}/step/{i}', ['jobs', job, 'steps', i], 'name')
                              for i in range(len(fields['steps'])))
    for location, path, key in name_locations:
        for index, name in enumerate(retired_names):
            yield changed(f'race/retired-name/{location}/{index}', path, key, name)
    # Drop every guard and each admission clause in every worker, including all
    # new WP-9 jobs. These pass through check_path on temporary YAML bytes.
    clauses = (
        'always()',
        "contains(format(',{0},', vars.CI_TRUSTED_ACTORS), format(',{0},', github.actor))",
        "contains(format(',{0},', vars.CI_TRUSTED_ACTORS), format(',{0},', github.triggering_actor))",
        "github.event_name == 'pull_request'",
        'github.event.pull_request.head.repo.full_name == github.event.pull_request.base.repo.full_name',
        'github.event.pull_request.base.repo.full_name == github.repository',
        "github.event.pull_request.author_association == 'OWNER'",
        "github.event_name == 'push'", "github.ref == 'refs/heads/main'",
        "github.event_name == 'workflow_dispatch'",
    )
    for job, fields in jobs.items():
        yield changed('guard/missing/' + job, ['jobs', job], 'if', remove=True)
        if job == 'required':
            continue
        for index, clause in enumerate(clauses):
            assert clause in fields['if']
            yield changed('guard/clause/{}/{}'.format(job, index), ['jobs', job],
                          'if', fields['if'].replace(clause, 'true'))
    # Every ordered pair, including self/cycles and the new aggregate.
    for job, fields in jobs.items():
        for other in jobs:
            if fields.get('needs') == other:
                continue
            yield changed('needs/{}/{}'.format(job, other), ['jobs', job], 'needs', other)
        yield changed('timeout/missing/' + job, ['jobs', job], 'timeout-minutes', remove=True)
        limits = ('0', '-1', '999999', '${{ 0 }}')
        if job == 'python-contracts':
            limits += ('10', '14', '26')
        if job == 'race':
            limits += ('15', '24', '25', '29', '41', '1.5', 'true', '${{ 35 }}', None)
        for limit in limits:
            yield changed('timeout/{}/{}'.format(job, limit), ['jobs', job], 'timeout-minutes', limit)
        for key, value in (
            ('continue-on-error', 'true'), ('container', 'synthetic'),
            ('services', {'synthetic': {'image': 'synthetic'}}),
            ('defaults', {'run': {'shell': 'bash -n {0}'}}),
            ('defaults', {'run': {'working-directory': '/tmp'}}),
            ('strategy', {'fail-fast': 'true', 'matrix': {'scope': ['synthetic']}}),
            ('strategy', {'fail-fast': 'false', 'matrix': {'scope': []}}),
            ('if', "always() && needs.go.result == 'skipped'"),
            ('if', "needs.race.result == 'success'"),
        ):
            yield changed('job/{}/{}/{}'.format(job, key, value), ['jobs', job], key, value)
        # Missing/renamed required steps and false-green command replacements.
        for index, step in enumerate(fields['steps']):
            path = ['jobs', job, 'steps', index]
            for key, value in (('if', 'false'), ('if', 'always()'), ('continue-on-error', 'true'),
                               ('timeout-minutes', '0'), ('timeout-minutes', '999999'),
                               ('working-directory', '/tmp'), ('shell', 'bash -n {0}')):
                if step.get(key) != value:
                    yield changed('step/{}/{}/{}/{}'.format(job, index, key, value), path, key, value)
            for key in ('run', 'uses'):
                if key not in step:
                    continue
                values = ('true', 'exit 0', step[key] + '\ntrue') if key == 'run' else (
                    '${{ github.workflow }}', './synthetic', 'actions/checkout@${{ github.sha }}')
                for value in values:
                    yield changed('command/{}/{}/{}/{}'.format(job, index, key, value), path, key, value)
            remaining = copy.deepcopy(fields['steps'])
            del remaining[index]
            yield changed('delete-step/{}/{}'.format(job, index), ['jobs', job], 'steps', remaining)
        for index in range(len(fields['steps']) - 1):
            reordered = copy.deepcopy(fields['steps'])
            reordered[index], reordered[index + 1] = reordered[index + 1], reordered[index]
            yield changed('reorder-step/{}/{}'.format(job, index), ['jobs', job], 'steps', reordered)

    # Default-deny at every level; keys include additional interpreter/build
    # overrides beyond the report's startup variables. Quoted keys fail parsing.
    keys = ('SHELLOPTS', 'BASHOPTS', 'BASH_ENV', 'ENV', 'PS4', 'PROMPT_COMMAND',
            'IFS', 'PATH', 'LD_PRELOAD', 'LD_LIBRARY_PATH', 'PYTHONPATH',
            'PYTHONINSPECT', 'PYTHONSTARTUP', 'NODE_OPTIONS', 'GOFLAGS',
            'GITHUB_ENV', 'GITHUB_PATH', 'SYNTHETIC')
    locations = [('workflow', [])]
    for job, fields in jobs.items():
        locations.append((job, ['jobs', job]))
        locations.extend(('{}/{}'.format(job, i), ['jobs', job, 'steps', i])
                         for i in range(len(fields['steps'])))
    for location, path in locations:
        target = base
        for segment in path:
            target = target[segment]
        for key in keys:
            for spelling in (key, key.lower(), key.title(), "'" + key + "'", '"' + key + '"'):
                env = dict(target.get('env', {}))
                env[spelling] = 'noexec' if key == 'SHELLOPTS' else 'synthetic'
                yield changed('env/{}/{}'.format(location, spelling), path, 'env', env)

    for key, value in (('defaults', {'run': {'shell': 'bash -n {0}'}}),
                       ('concurrency', {'group': 'synthetic', 'cancel-in-progress': 'true'})):
        yield changed('workflow/' + key, [], key, value)
    for runner in ('self-hosted', 'homelab-selfhosted', ['ubuntu-24.04'],
                   ['self-hosted', 'ubuntu-24.04'], '${{ matrix.runner }}',
                   {'group': 'synthetic', 'labels': 'ubuntu-24.04'}, 'Ubuntu-24.04'):
        yield changed('aggregate/runner/' + str(runner), ['jobs', 'required'], 'runs-on', runner)
    required = ['jobs', 'required']
    needs = jobs['required']['needs']
    for job in needs:
        yield changed('aggregate/missing/' + job, required, 'needs', [j for j in needs if j != job])
    yield changed('aggregate/duplicate-needs', required, 'needs', needs + [needs[0]])
    for key, value in (('env', {'SYNTHETIC': 'value'}), ('with', {'synthetic': 'value'}),
                       ('permissions', {'contents': 'read'}), ('name', 'Go build, vet and test')):
        yield changed('aggregate/' + key, required, key, value)
    yield changed('race/disabled', ['jobs', 'race'], 'if', jobs['race']['if'].replace('always()', 'false'))
    race_steps = jobs['race']['steps']
    race_command = race_steps[-1]['run']
    timeout_flag = next(arg for arg in race_command.split() if arg.startswith('-timeout='))
    for timeout in ('10m', '19m', '31m', '0', '-1m', '24h', '${{ 25 }}', None):
        replacement = '' if timeout is None else ' -timeout=' + timeout
        label = 'missing' if timeout is None else timeout
        yield changed('race/test-timeout/' + label,
                      ['jobs', 'race', 'steps', len(race_steps) - 1],
                      'run', race_command.replace(' ' + timeout_flag, replacement))
    for package in ('./internal/opsmcp', './cmd/homelab-ops-mcp', './internal/responsesbridge',
                    './cmd/responses-bridge', './internal/evalscore', './cmd/homelab-eval-score'):
        yield changed('race/missing-package/' + package, ['jobs', 'race', 'steps', len(race_steps) - 1],
                      'run', race_steps[-1]['run'].replace(package + ' ', ''))
    for include in ([], [{'scope': 'supported ops, bridge and scorer'}]):
        yield changed('race/legacy-matrix/' + str(bool(include)), ['jobs', 'race'], 'strategy',
                      {'fail-fast': 'false', 'matrix': {'include': include}})
    yield changed('race/legacy-packages-job', ['jobs'], 'race-packages', copy.deepcopy(jobs['race']))
    yield changed('new-job-not-in-needs', ['jobs'], 'unexpected', copy.deepcopy(jobs['go']))
    yield changed('missing-required', ['jobs'], 'required', remove=True)
    for timeout in ('20', '9', '0', None):
        yield changed('python-contracts/timeout/' + str(timeout), ['jobs', 'python-contracts'],
                      'timeout-minutes', timeout, remove=timeout is None)
    for suffix in (' || true', ' &\nwait', '\nexit 0'):
        yield changed('python-contracts/masked-status/' + repr(suffix),
                      ['jobs', 'python-contracts', 'steps', 3], 'run',
                      jobs['python-contracts']['steps'][3]['run'].strip() + suffix)
    yield changed('policy/conditional-true', ['jobs', 'go', 'steps', 1], 'if', 'true')
    yield changed('policy/unprotected-parent-bash', ['jobs', 'go', 'steps', 1],
                  'run', 'bash scripts/check-ci-runner-policy.sh')
    text = yaml(base)
    # YAML folded scripts have different semantics from literal shell blocks.
    yield 'yaml/folded-scripts', text.replace('run: |', 'run: >')


def python_contract_mutations(source):
    """Mutate the executable launcher, not just its pinned workflow invocation."""
    import ast
    tree = ast.parse(source)
    partition = next(node for node in tree.body if isinstance(node, ast.Assign)
                     and any(isinstance(t, ast.Name) and t.id == 'CI_SHARDS' for t in node.targets))
    groups = ast.literal_eval(partition.value)
    lines = source.splitlines(keepends=True)
    for name, changed in (('drop-shard', groups[:-1]),
                          ('duplicate-module', groups + (groups[0],)),
                          ('empty-shard', ((),) + groups[1:])):
        yield name, ''.join(lines[:partition.lineno - 1]) + 'CI_SHARDS = ' + repr(changed) + '\n' + ''.join(lines[partition.end_lineno:])
    edits = (
        ('drop-exit-status-check', "return int(leaked or any(result['exit_code'] != 0 for result in ordered))", 'return 0'),
        ('ignore-crash', 'status = process.poll()', 'status = process.poll()\n                if status is not None and status < 0: status = 0'),
        ('unbounded-parallelism', 'MAX_PROCESSES = 6', 'MAX_PROCESSES = 1000000'),
        ('drop-slot-check', 'if slots > available:', 'if False:'),
        ('drop-pool-budget', "HOMELAB_CI_SHARD='1'", "HOMELAB_CI_SHARD='0'"),
        ('drop-profiles', "('profiles', 'profiles'), ", ''),
        ('drop-provisioning', "('provisioning', 'provisioning'),", ''),
        ('drop-recovery', ", ('recovery', 'contracts')", ''),
        ('drop-offline-a', "('a', 'b')", "('b',)"),
        ('drop-offline-b', "('a', 'b')", "('a',)"),
        ('drop-runtime-inventory-check', '    validate_partition(ROOT)\n', ''),
        ('drop-temp-isolation', 'TMPDIR=str(directory)', "TMPDIR='/tmp'"),
        ('remove-subreaper', '        subreaper = set_subreaper()', '        subreaper = None'),
        ('kill-only-process-group', '            signal_child(pid, started, signal.SIGTERM)',
         '            os.killpg(pid, signal.SIGTERM)'),
        ('swallow-interrupted-spawn', '                    except InterruptedError:\n                        raise\n', ''),
        ('drop-post-exit-descendant-sweep', '                leaked = stop_children(active)', '                leaked = False'),
        ('skip-nested-inventory', "directory.rglob('test*.py')", "directory.glob('test*.py')"),
        ('skip-one-suite-inventory', '    for suite, names in inventories.items():',
         "    for suite, names in inventories.items():\n        if suite == 'profiles': continue"),
        ('drop-executed-inventory', 'if result.executed != selected:', 'if False:'),
        ('drop-watchdog', 'if time.monotonic() - start >= TASK_TIMEOUT_SECONDS:', 'if False:'),
        ('signal-non-direct-child', '            signal.pidfd_send_signal(fd, signum)',
         '            signal.pidfd_send_signal(fd, signum)\n        else:\n            signal.pidfd_send_signal(fd, signum)'),
        ('skip-child-verification', 'if process_record(pid) == (os.getpid(), started):', 'if True:'),
        ('skip-start-time-verification', 'if process_record(pid) == (os.getpid(), started):',
         'if process_record(pid)[0] == os.getpid():'),
        ('skip-ppid-verification', 'if process_record(pid) == (os.getpid(), started):',
         'if process_record(pid)[1] == started:'),
        ('drop-loop-until-echild', 'if not remaining and no_children:', 'if not remaining:'),
        ('no-cleanup-deadline', 'if time.monotonic() >= deadline:', 'if False:'),
        ('no-cleanup-pass-limit', 'for _ in range(MAX_CLEANUP_PASSES):', 'while True:'),
    )
    for name, before, after in edits:
        assert before in source, 'missing contract mutation anchor: ' + name
        changed = source.replace(before, after, 1)
        compile(changed, 'synthetic-contract-runner', 'exec')
        yield name, changed
    selection = next(node for node in tree.body if isinstance(node, ast.FunctionDef)
                     and node.name == 'direct_children')
    legacy_join = '''def direct_children():
    records = {}
    for path in Path('/proc').iterdir():
        if path.name.isdecimal():
            try:
                records[int(path.name)] = process_record(int(path.name))
            except (FileNotFoundError, ProcessLookupError):
                pass
    children = {}
    for pid, (parent, started) in records.items():
        children.setdefault(parent, []).append((pid, started))
    found = {}
    pending = [os.getpid()]
    while pending:
        for pid, started in children.get(pending.pop(), ()):
            if pid not in found:
                found[pid] = started
                pending.append(pid)
    return found
'''
    changed = ''.join(lines[:selection.lineno - 1]) + legacy_join + ''.join(lines[selection.end_lineno:])
    compile(changed, 'synthetic-contract-runner', 'exec')
    yield 'restore-proc-join', changed


def python_contract_behavior_results():
    """Prove containment rejection without consulting the policy hash pin."""
    probes = {
        'signal-non-direct-child': 'signalling_rechecks_start_time_and_direct_parent_with_real_pidfds',
        'skip-child-verification': 'signalling_rechecks_start_time_and_direct_parent_with_real_pidfds',
        'skip-start-time-verification': 'signalling_rechecks_start_time_and_direct_parent_with_real_pidfds',
        'skip-ppid-verification': 'signalling_rechecks_start_time_and_direct_parent_with_real_pidfds',
        'drop-loop-until-echild': 'cleanup_requires_echild_even_if_child_listing_is_empty',
        'no-cleanup-deadline': 'cleanup_deadline_fails_closed_instead_of_waiting_forever',
        'no-cleanup-pass-limit': 'cleanup_pass_limit_fails_closed',
        'restore-proc-join': 'stale_ancestor_record_never_signals_a_bystander',
    }
    source = (ROOT / 'scripts/run-python-contracts.py').read_text()
    mutants = dict(python_contract_mutations(source))
    results = []
    with tempfile.TemporaryDirectory() as tmp:
        root = Path(tmp)
        path = root / 'scripts/run-python-contracts.py'
        path.parent.mkdir()
        # Only these native tests are selected; the other empty module files
        # preserve the launcher's exact inventory preflight in the scratch root.
        for suite in ('ci', 'profiles', 'provisioning', 'contracts'):
            for module in (ROOT / 'tests' / suite).rglob('test*.py'):
                destination = root / module.relative_to(ROOT)
                destination.parent.mkdir(parents=True, exist_ok=True)
                destination.touch()
        shutil.copyfile(ROOT / 'tests/ci/test_python_contracts.py', root / 'tests/ci/test_python_contracts.py')
        for name, probe in probes.items():
            command = [sys.executable, '-B', '-m', 'unittest',
                       'test_python_contracts.NativeContainment.test_' + probe, '-v']
            # Each probe must pass on the actual source before its mutant fails;
            # missing imports or a broken fixture cannot count as a rejection.
            path.write_text(source)
            control = subprocess.run(command, cwd=root / 'tests/ci', capture_output=True,
                                     text=True, timeout=30)
            if control.returncode != 0:
                raise AssertionError('native positive control failed: ' + name + '\n' + control.stdout + control.stderr)
            path.write_text(mutants[name])
            start = time.monotonic()
            process = subprocess.run(command, cwd=root / 'tests/ci', capture_output=True,
                                     text=True, timeout=30)
            output = process.stdout + process.stderr
            results.append({'case': 'python-contracts/native/' + name,
                            'rejected': process.returncode == 1 and 'Ran 1 test' in output
                                        and 'FAILED (' in output,
                            'control_exit': control.returncode, 'mutant_exit': process.returncode,
                            'seconds': time.monotonic() - start, 'command': command, 'output': output})
    return results


def python_contract_results():
    source = (ROOT / 'scripts/run-python-contracts.py').read_text()
    POLICY.check_python_contracts(ROOT)
    results = []
    with tempfile.TemporaryDirectory() as tmp:
        root = Path(tmp)
        path = root / 'scripts/run-python-contracts.py'
        path.parent.mkdir()
        for suite in ('ci', 'profiles', 'provisioning', 'contracts'):
            directory = root / 'tests' / suite
            directory.mkdir(parents=True)
            for module in (ROOT / 'tests' / suite).rglob('test*.py'):
                destination = directory / module.relative_to(ROOT / 'tests' / suite)
                destination.parent.mkdir(parents=True, exist_ok=True)
                destination.touch()
        path.write_text(source)
        POLICY.check_python_contracts(root)
        for name, changed in python_contract_mutations(source):
            path.write_text(changed)
            try:
                POLICY.check_python_contracts(root)
            except POLICY.PolicyError:
                rejected = True
            else:
                rejected = False
            results.append({'case': 'python-contracts/helper/' + name, 'rejected': rejected})
        path.write_text(source)
        for suite in ('ci', 'profiles', 'provisioning', 'contracts'):
            directory = root / 'tests' / suite
            for name in ('test_new_unassigned.py', 'testunassigned.py', 'nested/test_unassigned.py'):
                added = directory / name
                added.parent.mkdir(exist_ok=True)
                added.touch()
                try:
                    POLICY.check_python_contracts(root)
                except POLICY.PolicyError:
                    rejected = True
                else:
                    rejected = False
                results.append({'case': 'python-contracts/unassigned-module/' + suite + '/' + name,
                                'rejected': rejected})
                added.unlink()
            removed = next(directory.glob('test*.py'))
            removed.unlink()
            try:
                POLICY.check_python_contracts(root)
            except POLICY.PolicyError:
                rejected = True
            else:
                rejected = False
            results.append({'case': 'python-contracts/missing-module/' + suite, 'rejected': rejected})
            removed.touch()
    return results


def backup_reaper_mutations(source):
    """Mutate only the emergency oracle, independently of the launcher/pin."""
    edits = (
        ('skip-ppid', 'if self.child_record(pid) == (os.getpid(), started):',
         'if self.child_record(pid)[1] == started:', 'backup_rechecks_parent_after_pidfd_open'),
        ('skip-start-time', 'if self.child_record(pid) == (os.getpid(), started):',
         'if self.child_record(pid)[0] == os.getpid():', 'backup_rechecks_start_time_after_pidfd_open'),
        ('drop-subreaper', '        self.assertEqual(self.libc.prctl(36, 1, 0, 0, 0), 0)',
         '        pass', 'backup_stale_direct_record_never_signals_bystander'),
        ('ignore-subreaper-failure', '        self.assertEqual(self.libc.prctl(36, 1, 0, 0, 0), 0)',
         '        self.libc.prctl(36, 1, 0, 0, 0)', 'backup_subreaper_failure_prevents_spawn'),
        ('drop-echild', 'if not children and no_children:', 'if not children:',
         'backup_requires_echild_after_empty_list'),
        ('drop-deadline', 'if time.monotonic() >= deadline:', 'if False:',
         'backup_deadline_fails_closed'),
        ('drop-pass-limit', 'for _ in range(self.cleanup_passes):', 'while True:',
         'backup_pass_limit_fails_closed'),
    )
    for name, before, after, probe in edits:
        assert before in source, 'missing backup mutation anchor: ' + name
        changed = source.replace(before, after, 1)
        compile(changed, 'synthetic-backup-reaper', 'exec')
        yield name, changed, probe
    import ast
    tree = ast.parse(source)
    cls = next(node for node in tree.body if isinstance(node, ast.ClassDef)
               and node.name == 'NativeContainment')
    cleanup = next(node for node in cls.body if isinstance(node, ast.FunctionDef)
                   and node.name == 'contain_red_probe')
    # Deliberately unsafe negative control, run ONLY in the native probe's
    # scratch helper. Its injected bystander belongs to the outer probe.
    legacy = '''    def contain_red_probe(self):
        deadline = time.monotonic() + 10
        while time.monotonic() < deadline:
            pending, descendants = [os.getpid()], []
            while pending:
                parent = pending.pop()
                try:
                    children = Path(f'/proc/{parent}/task/{parent}/children').read_text().split()
                except FileNotFoundError:
                    continue
                descendants.extend(map(int, children))
                pending.extend(map(int, children))
            for pid in reversed(descendants):
                try:
                    os.kill(pid, signal.SIGKILL)
                except ProcessLookupError:
                    pass
            try:
                pid, _ = os.waitpid(-1, os.WNOHANG)
            except ChildProcessError:
                return
            if pid == 0:
                time.sleep(.01)
        raise TimeoutError('backup cleanup incomplete')
'''
    lines = source.splitlines(keepends=True)
    changed = ''.join(lines[:cleanup.lineno - 1]) + legacy + ''.join(lines[cleanup.end_lineno:])
    compile(changed, 'synthetic-backup-reaper', 'exec')
    yield 'restore-numeric-recursion', changed, 'backup_stale_intermediate_record_never_signals_bystander'


def backup_reaper_behavior_results():
    source = (ROOT / 'tests/ci/test_python_contracts.py').read_text()
    results = []
    with tempfile.TemporaryDirectory() as tmp:
        # No production launcher is even present: containment must stand alone.
        directory = Path(tmp) / 'tests/ci'
        directory.mkdir(parents=True)
        path = directory / 'test_python_contracts.py'
        for name, changed, probe in backup_reaper_mutations(source):
            command = [sys.executable, '-B', '-m', 'unittest',
                       'test_python_contracts.NativeContainment.test_' + probe, '-v']
            path.write_text(source)
            control = subprocess.run(command, cwd=directory, capture_output=True, text=True, timeout=30)
            if control.returncode != 0:
                raise AssertionError('backup positive control failed: ' + name + '\n' + control.stdout + control.stderr)
            path.write_text(changed)
            start = time.monotonic()
            process = subprocess.run(command, cwd=directory, capture_output=True, text=True, timeout=30)
            output = process.stdout + process.stderr
            results.append({'case': 'python-contracts/backup/' + name,
                            'rejected': process.returncode == 1 and 'Ran 1 test' in output
                                        and 'FAILED (' in output,
                            'control_exit': control.returncode, 'mutant_exit': process.returncode,
                            'seconds': time.monotonic() - start, 'command': command, 'output': output})
    return results


def run():
    source = (ROOT / '.github/workflows/ci.yml').read_text()
    base = parse(source)
    assert all(fields['runs-on'] == ['self-hosted', 'Linux', 'X64']
               for fields in base['jobs'].values()), 'baseline must route every job to self-hosted'
    POLICY.check(base)
    POLICY.check(parse(yaml(base)))
    results = (python_contract_results() + python_contract_behavior_results()
               + backup_reaper_behavior_results())
    with tempfile.TemporaryDirectory() as tmp:
        path = Path(tmp) / 'workflow.yml'
        for name, text in cases(base):
            if parseable_equal(text, base):
                raise AssertionError('ineffective mutation: ' + name)
            path.write_text(text)
            try:
                POLICY.check_path(path)
            except POLICY.PolicyError:
                rejected = True
            else:
                rejected = False
            results.append({'case': name, 'rejected': rejected})
    return results


def parseable_equal(text, base):
    try:
        candidate = parse(text)
    except POLICY.PolicyError:
        return False
    # Scalar style matters even when parsed strings compare equal.
    return candidate == base and 'run: >' not in text


if __name__ == '__main__':
    results = run()
    survivors = [r['case'] for r in results if not r['rejected']]
    report = {'total': len(results), 'rejected': len(results) - len(survivors),
              'survivors': survivors, 'cases': results}
    if len(sys.argv) == 2:
        Path(sys.argv[1]).write_text(json.dumps(report, indent=2) + '\n')
    print(json.dumps({k: v for k, v in report.items() if k != 'cases'}))
    sys.exit(bool(survivors))
