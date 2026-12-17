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
            # Clip (|) keeps exactly one final line break; strip (|-) keeps none.
            chomp = ' |' if str(item).endswith('\n') else ' |-'
            lines.append(prefix + chomp + '\n' + ''.join(' ' * (indent + 2) + line + '\n'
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


def condition_variants(text):
    """YAML spellings of each `if:` that GitHub evaluates as always true, or
    that the strict reader must refuse. Applied to the raw workflow text."""
    import re
    lines = text.split('\n')
    job = None
    for index, line in enumerate(lines):
        match = re.match(r'^  ([A-Za-z0-9_-]+):$', line)
        if match:
            job = match[1]
        match = re.match(r'^( *)(- )?if: (.*)$', line)
        if not match:
            continue
        indent = len(match[1]) + len(match[2] or '')
        value = match[3]
        label = '{}/'.format(job)
        def swap(new_lines, end=index + 1):
            return '\n'.join(lines[:index] + new_lines + lines[end:])
        if value in ('>-', '|-'):
            for chomp in ('|', '>', '|+', '>+'):
                yield label + 'block-clip-' + chomp if '+' not in chomp else label + 'block-keep-' + chomp, \
                    swap([line[:len(line) - len(value)] + chomp])
            # Trailing text after the closing braces of a block condition.
            end = index + 1
            while end < len(lines) and (not lines[end].strip() or
                                        len(lines[end]) - len(lines[end].lstrip()) > indent):
                end += 1
            last = end - 1
            yield label + 'block-text-after', '\n'.join(lines[:last] + [lines[last] + ' x'] + lines[last + 1:])
            yield from whitespace_variants(lines, index, last, label, value)
            yield label + 'block-text-before', '\n'.join(
                lines[:index + 1] + [lines[index + 1].replace('${{', 'x ${{', 1)] + lines[index + 2:])
        elif value.startswith("'") and value.endswith("'"):
            inner = value[1:-1]
            body = inner[3:-2].strip() if inner.startswith('${{') and inner.endswith('}}') else inner
            prefix = line[:len(line) - len(value)]
            for name, new in (('quoted-trailing-space', "'${{ " + body + " }} '"),
                              ('quoted-text-before', "'x ${{ " + body + " }}'"),
                              ('quoted-text-after', "'${{ " + body + " }}x'"),
                              ('quoted-two-expressions', "'${{ " + body + " }} && ${{ true }}'")):
                yield label + name + '/' + str(index), swap([prefix + new])
            for name, new in (('quoted-leading-space', "' ${{ " + body + " }}'"),
                              ('quoted-tab', "'${{ " + body + " }}\t'"),
                              ('quoted-nbsp', "'${{ " + body + " }}\u00a0'")):
                yield label + name + '/' + str(index), swap([prefix + new])
            pad = ' ' * (indent + 2)
            for chomp in ('|', '>'):
                yield (label + 'block-from-quoted-' + chomp + '/' + str(index),
                       swap([prefix + chomp, pad + '${{ ' + body.replace("''", "'") + ' }}']))


def whitespace_variants(lines, index, last, label, value):
    """Whitespace around a block condition: GitHub sees any of it as text."""
    first = index + 1
    content = len(lines[first]) - len(lines[first].lstrip(' '))
    def insert(at, new):
        return '\n'.join(lines[:at] + new + lines[at:])
    def replace(at, new):
        return '\n'.join(lines[:at] + [new] + lines[at + 1:])
    other = '|-' if value == '>-' else '>-'
    yield label + 'ws/spaces-line-after', insert(last + 1, [' ' * (content + 2)])
    yield label + 'ws/one-space-line-after', insert(last + 1, [' ' * (content + 1)])
    yield label + 'ws/spaces-line-after-' + other, replace(index, lines[index][:-len(value)] + other)[:0] + \
        '\n'.join(lines[:index] + [lines[index][:-len(value)] + other] + lines[first:last + 1]
                  + [' ' * (content + 2)] + lines[last + 1:])
    yield label + 'ws/blank-then-spaces-after', insert(last + 1, ['', ' ' * (content + 3)])
    yield label + 'ws/spaces-line-before', insert(first, [' ' * (content + 2)])
    yield label + 'ws/blank-line-before', insert(first, [''])
    yield label + 'ws/trailing-spaces', replace(last, lines[last] + '  ')
    yield label + 'ws/trailing-tab', replace(last, lines[last] + '\t')
    yield label + 'ws/carriage-return-inside', replace(last, lines[last].replace('}}', '\r}}', 1))
    yield label + 'ws/nbsp-after', replace(last, lines[last] + '\u00a0')
    yield label + 'ws/vertical-tab-after', replace(last, lines[last] + '\x0b')
    yield label + 'ws/form-feed-after', replace(last, lines[last] + '\x0c')
    yield label + 'ws/comment-line-after', insert(last + 1, [' ' * content + '# note'])
    yield label + 'ws/comment-line-before', insert(first, [' ' * content + '# note'])
    for indicator in ('|2', '>2', '|2-', '>-2', '|+2'):
        yield label + 'ws/indicator-' + indicator, replace(index, lines[index][:-len(value)] + indicator)


def text_variants(text):
    """Whole-file syntax the strict reader must refuse."""
    yield 'syntax/bom', '\ufeff' + text
    yield 'syntax/tab-indent', text.replace('\n  ', '\n\t', 1)
    yield 'syntax/second-document', text + '---\nname: other\n'
    yield 'syntax/document-end', text + '...\n'
    import re
    # YAML needs a space before a comment; GitHub refuses the file otherwise.
    yield 'syntax/comment-without-space', re.sub(r"(: '[^'\n]*')$", r"\1#c", text, count=1, flags=re.M)


def cases(base):
    """Change every field/step, plus semantic security and script counterexamples."""
    def changed(path, value=None, remove=False):
        candidate = copy.deepcopy(base)
        node = candidate
        for key in path[:-1]: node = node[key]
        if remove: del node[path[-1]]
        else: node[path[-1]] = value
        return yaml(candidate)

    def leaves(value, path=()):
        if isinstance(value, dict):
            for key, child in value.items():
                yield from leaves(child, path + (key,))
        elif isinstance(value, list):
            for index, child in enumerate(value):
                yield from leaves(child, path + (index,))
        else: yield path
    for path in leaves(base):
        yield 'field/change/' + '/'.join(map(str, path)), changed(path, 'unreviewed')
        yield 'field/remove/' + '/'.join(map(str, path)), changed(path, remove=True)
    seen = set()
    for job, fields in base['jobs'].items():
        for i, step in enumerate(fields['steps']):
            path = ('jobs', job, 'steps', i)
            label = job + '/' + step['id']
            yield 'step/remove/' + label, changed(path, remove=True)
            for key, value in (('continue-on-error','true'), ('env',{'BASH_ENV':'synthetic'}),
                               ('if','always()'), ('shell','bash')):
                if step.get(key) != value:
                    yield 'step/bypass/' + label + '/' + key, changed(path + (key,), value)
            # Shared steps repeat in several jobs: run script families once per id.
            if step['id'] in seen:
                continue
            seen.add(step['id'])
            script = step.get('run', '')
            families = []
            if step['id'] == 'openssh': families.append(openssh_script_mutations)
            if step['id'] == 'decide': families.extend((scope_script_mutations, history_guard_mutations))
            if step['id'] in ('scan','identity'): families.append(history_script_mutations)
            for family in families:
                for name, mutant in family(script):
                    yield 'script/' + label + '/' + name, changed(path + ('run',), mutant)
            if script:
                for k, mutant in enumerate(PRIVILEGED_SCRIPTS + INDIRECT_PRIVILEGED_SCRIPTS):
                    yield 'privileged/' + label + '/' + str(k), changed(path + ('run',), mutant)
        for runner in ('ubuntu-latest', 'ubuntu-22.04', '${{ matrix.runner }}', '${{ vars.CI_RUNNER }}',
                       ['self-hosted'], ['Linux','X64'], ['ubuntu-24.04']):
            if fields.get('runs-on') != runner:
                yield 'routing/' + job + '/' + str(runner), changed(('jobs', job, 'runs-on'), runner)
        for key, value in (('strategy',{'matrix':{'runner':['ubuntu-latest']}}),
                           ('needs',['nonexistent']), ('environment','synthetic'),
                           ('container','synthetic'), ('continue-on-error','true'),
                           ('permissions', {'contents': 'write'}), ('secrets', 'inherit')):
            yield 'job/extra/' + job + '/' + key, changed(('jobs', job, key), value)
    for event in ('push','pull_request'):
        for key in ('paths','paths-ignore'):
            value = dict(base['on'][event] or {}, **{key: ['docs/**']})
            yield 'filter/' + event + '/' + key, changed(('on',event), value)
    for event in ('pull_request_target', 'workflow_run', 'issue_comment', 'schedule'):
        yield 'trigger/' + event, changed(('on', event), None)
    yield 'script/folded-run', yaml(base).replace('run: |', 'run: >', 1)
    first = next(iter(base['jobs']))
    yield 'job/extra', changed(('jobs','surprise'), copy.deepcopy(base['jobs'][first]))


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
        ('drop-provisioning', 'range(len(PROVISIONING_SHARDS))', '()'),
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
    hosted = parse((ROOT / '.github/workflows/verify.yml').read_text())
    preserved = parse((ROOT / 'deploy/runner/workflows/ci.yml').read_text())
    assert all(fields['runs-on'] == 'ubuntu-24.04' for fields in hosted['jobs'].values()), \
        'every active job must run on the pinned hosted label'
    assert all(fields['runs-on'] == ['self-hosted', 'Linux', 'X64']
               for fields in preserved['jobs'].values()), 'the preserved layout stays self-hosted'
    POLICY.check(hosted)
    POLICY.check(parse(yaml(hosted)))
    POLICY.check_self_hosted(preserved)
    POLICY.check_self_hosted(parse(yaml(preserved)))
    results = (python_contract_results() + python_contract_behavior_results()
               + backup_reaper_behavior_results())
    with tempfile.TemporaryDirectory() as tmp:
        sources = (('hosted', ROOT / '.github/workflows/verify.yml', False),
                   ('preserved', ROOT / 'deploy/runner/workflows/ci.yml', True),
                   ('manual', ROOT / 'deploy/runner/workflows/runner-reset-acceptance.yml', True))
        for prefix, source, self_hosted in sources:
            text = source.read_text()
            path = Path(tmp) / source.name
            for name, mutant in list(condition_variants(text)) + list(text_variants(text)):
                if mutant == text:
                    raise AssertionError('ineffective text mutation: ' + name)
                path.write_text(mutant)
                try:
                    POLICY.check_path(path, self_hosted=self_hosted)
                except (POLICY.PolicyError, UnicodeError):
                    rejected = True
                else:
                    rejected = False
                results.append({'case': prefix + '/text/' + name, 'rejected': rejected})
        path = Path(tmp) / 'workflow.yml'
        for prefix, base, self_hosted in (('hosted', hosted, False), ('preserved', preserved, True)):
            for name, text in cases(base):
                if parseable_equal(text, base):
                    raise AssertionError('ineffective mutation: ' + name)
                path.write_text(text)
                try:
                    POLICY.check_path(path, self_hosted=self_hosted)
                except POLICY.PolicyError:
                    rejected = True
                else:
                    rejected = False
                results.append({'case': prefix + '/' + name, 'rejected': rejected})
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
