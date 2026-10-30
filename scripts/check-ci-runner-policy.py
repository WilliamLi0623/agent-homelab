#!/usr/bin/env python3
"""Fail-closed reader for the two reviewed workflows' block YAML subset.

No third-party YAML package is guaranteed on the self-hosted CI runner. This is
intentionally NOT a general YAML parser: two-space block mappings/sequences,
plain keys, single-line scalars, simple flow lists and block scalars only.
Quoted keys, escapes, flow mappings, tags, anchors, aliases, merge keys,
duplicate keys and multiline plain/quoted scalars are rejected, even if guarded.
Read the whole document so unsupported syntax cannot hide a job or trigger.
"""

import hashlib
import os
import re
import stat
import sys
from pathlib import Path


class PolicyError(ValueError):
    pass


class Scalar(str):
    def __new__(cls, value, plain=False, style=None):
        result = super().__new__(cls, value)
        result.plain = plain
        result.style = style
        return result


KEY = re.compile(r"([A-Za-z_][A-Za-z0-9_-]*):(?: +(.*))?$")


class BlockYAML:
    def __init__(self, text):
        text = text.replace("\r\n", "\n")
        # YAML also recognizes non-ASCII line breaks. Reject them everywhere,
        # including comments and shell blocks, before deciding what is opaque.
        if any(c != "\n" and (ord(c) < 32 or ord(c) > 126) for c in text):
            raise PolicyError("unsupported YAML: use printable ASCII, spaces and LF/CRLF lines")
        self.lines = text.split("\n")
        self.pos = 0

    def fail(self, message):
        raise PolicyError("line {}: unsupported YAML: {}".format(self.pos + 1, message))

    def peek(self):
        while self.pos < len(self.lines):
            line = self.lines[self.pos]
            if not line.strip() or line.lstrip(" ").startswith("#"):
                self.pos += 1
                continue
            return len(line) - len(line.lstrip(" ")), line.lstrip(" ")
        return None

    def scalar(self, text):
        text = text.strip()
        if not text:
            self.fail("empty scalar or list item")
        if text[0] in "\"'":
            # Deliberately no double-quoted escapes (including Unicode escapes).
            pattern = r'"([^"\\]*)"' if text[0] == '"' else r"'((?:[^']|'')*)'"
            match = re.fullmatch(pattern + r" *(?:#.*)?", text)
            if not match:
                self.fail("quoted scalars must be single-line without escapes")
            return Scalar(match[1].replace("''", "'") if text[0] == "'" else match[1])
        if text.startswith("["):
            # Only flat lists of single-line scalars; reject nested flow syntax.
            match = re.fullmatch(r"\[(.*)\] *(?:#.*)?", text)
            if not match:
                self.fail("flow list must fit on one line")
            body = match[1]
            if not body.strip():
                return []
            items = []
            token = r''' *("[^"\\]*"|'(?:[^']|'')*'|[^\s\[\]{},'"#][^\[\]{},'"#]*?) *(,|$)'''
            while body:
                item = re.match(token, body)
                if not item:
                    self.fail("only flat scalar flow lists are supported")
                items.append(self.scalar(item[1]))
                body = body[item.end():]
                if item[2] and not body.strip():
                    self.fail("empty flow list item")
            return items
        text = re.split(r" +#", text, maxsplit=1)[0].rstrip()
        if not text or text[0] in "[{]}&*!|>%@`#?,:" or text.startswith("- "):
            self.fail("flow mappings, tags, anchors and aliases are not supported")
        if re.search(r":(?: |$)", text):
            self.fail("unexpected mapping in a scalar")
        return Scalar(text, plain=True)

    def value(self, text, indent):
        text = text.strip()
        if not text or text.startswith("#"):
            following = self.peek()
            if following and following[0] > indent:
                return self.block(indent + 2)
            return None
        if re.fullmatch(r"[>|][+-]? *(?:#.*)?", text):
            # Preserve block contents as text; the guard matcher permits only
            # whitespace between expression tokens, for both | and > styles.
            # Never scan shell block contents for YAML keys or strip comments.
            content = []
            content_indent = None
            while self.pos < len(self.lines):
                line = self.lines[self.pos]
                if line.strip():
                    width = len(line) - len(line.lstrip(" "))
                    if width <= indent:
                        break
                    if content_indent is None:
                        content_indent = width
                    if width < content_indent:
                        self.fail("inconsistent block scalar indentation")
                    content.append(line[content_indent:])
                else:
                    content.append("")
                self.pos += 1
            return Scalar("\n".join(content), style=text[0])
        return self.scalar(text)

    def mapping(self, indent, first=None):
        result = {}
        while True:
            if first is not None:
                text, first = first, None
            else:
                row = self.peek()
                if row is None or row[0] < indent:
                    break
                if row[0] != indent:
                    self.fail("expected two-space mapping indentation")
                text = row[1]
                self.pos += 1
            match = KEY.fullmatch(text)
            if not match:
                self.fail("expected an unquoted block mapping key")
            key, value = match[1], match[2] or ""
            if key in result:
                self.fail("duplicate mapping key")
            result[key] = self.value(value, indent)
        return result

    def block(self, indent=0):
        row = self.peek()
        if row is None or row[0] != indent:
            self.fail("expected two-space block indentation")
        if not row[1].startswith("- "):
            return self.mapping(indent)
        result = []
        while True:
            row = self.peek()
            if row is None or row[0] < indent:
                break
            if row[0] != indent or not row[1].startswith("- "):
                self.fail("expected a block sequence item")
            self.pos += 1
            text = row[1][2:]
            if KEY.fullmatch(text):
                result.append(self.mapping(indent + 2, first=text))
            else:
                result.append(self.value(text, indent))
        return result


# Expressions are compared as tokens, preserving whitespace inside quoted strings.
# This is an allowlist of reviewed syntax, not an Actions expression interpreter.
TRUST_GUARD = """contains(format(',{0},', vars.CI_TRUSTED_ACTORS), format(',{0},', github.actor)) &&
contains(format(',{0},', vars.CI_TRUSTED_ACTORS), format(',{0},', github.triggering_actor)) &&
((github.event_name == 'pull_request' &&
github.event.pull_request.head.repo.full_name == github.event.pull_request.base.repo.full_name &&
github.event.pull_request.base.repo.full_name == github.repository &&
github.event.pull_request.author_association == 'OWNER') ||
(github.event_name == 'push' && github.ref == 'refs/heads/main') ||
github.event_name == 'workflow_dispatch')"""
ACTIVE_GUARD = "always() && (" + TRUST_GUARD + ")"
HEAVY_GUARD = ACTIVE_GUARD + " && needs.scope.outputs.full != 'false'"
MANUAL_NAME = "Runner reset acceptance"
MANUAL_FILE = "runner-reset-acceptance.yml"
WORKFLOW_NAMES = {"ci.yml": "CI", MANUAL_FILE: MANUAL_NAME}
MANUAL_GUARD = (ACTIVE_GUARD + " && github.event_name == 'workflow_dispatch' && "
                "github.ref == format('refs/heads/{0}', github.event.repository.default_branch)")
MANUAL_INPUTS = {
    "phase": {
        "description": "Acceptance phase (hold admission until reset before second)",
        "required": "true", "type": "choice",
        "options": ["first", "second", "failed-first", "cancel-first"],
    },
    "markers": {
        "description": "For second only, copy the exact comma list from the first job summary",
        "required": "false", "type": "string", "default": "",
    },
}
# Pin the normalized literal script independently of the file being checked.
# Blacklisting spellings alone cannot reject indirect shell expansion or a
# replacement probe that hides reset failures. Script changes require review
# and an explicit update to this digest; never derive it from workflow input.
MANUAL_SCRIPT_SHA256 = "9aa439c19df61183c4cecbaf6cfadc12aec76435788e570a136f77181447109e"
ROOT_KEYS = {"name", "on", "permissions", "concurrency", "jobs"}
JOB_KEYS = {"name", "needs", "if", "runs-on", "permissions", "env", "defaults",
            "steps", "timeout-minutes", "strategy"}
# Names, matrix labels and steps are exact contracts tied to the executed scope.
# No case/spacing variant of the retired Store/Session claim is allowed: adding
# that scope requires a supported-platform decision and a new reviewed contract.
JOB_NAMES = {
    "scope": "CI scope decision",
    "go": "Go build, vet and test",
    "ui": "UI test and build",
    "secrets": "Secret scan and public hygiene",
    "race-packages": "Go race detector packages (${{ matrix.scope }})",
    "race": "Go race detector (ops, bridge and scorer packages)",
    'profiles': 'Hermes profile structure',
    'python-contracts': 'Python and offline provisioning contracts',
    'umask': 'Supported Go packages (umask ${{ matrix.umask }})',
}
WORKERS = set(JOB_NAMES)
HEAVY = frozenset({"go", "race-packages", "race", "python-contracts", "umask"})
SCOPE_OUTPUTS = {"full": "${{ steps.decide.outputs.full }}"}
RUNNERS = (["self-hosted", "Linux", "X64"], ["self-hosted", "homelab-selfhosted"])


# These are reviewed execution contracts, independent of the workflow at runtime.
# Pin required commands, order, action inputs and environment VALUES as well as
# keys: deleting a test or changing its scope must not leave a green policy check.
SHELL = '/bin/bash --noprofile --norc -p -e -o pipefail {0}'
HISTORY_REFS_SCRIPT = r'''# Remember graft overrides before clearing every inherited Git setting.
inherited_grafts=${GIT_GRAFT_FILE+x}
while IFS= read -r v; do
  case "$v" in GIT_*) unset "$v" ;; esac
done < <(compgen -e)
export GIT_NO_REPLACE_OBJECTS=1
[ "$inherited_grafts" != x ] || exit 1
toplevel=$(git rev-parse --show-toplevel && printf x) || exit 1
toplevel=${toplevel%x}
cwd_p=$(pwd -P && printf x) || exit 1
cwd_p=${cwd_p%x}
ws_p=$(cd -- "${GITHUB_WORKSPACE:-$PWD}" 2>/dev/null && pwd -P && printf x) || exit 1
ws_p=${ws_p%x}
[ "$toplevel" = "$cwd_p" ] && [ "$toplevel" = "$ws_p" ] || exit 1
grafts=$(git rev-parse --git-path info/grafts) || exit 1
[ -n "$grafts" ] && [ ! -e "$grafts" ] && [ ! -L "$grafts" ] || exit 1
shallow=$(git rev-parse --is-shallow-repository) || exit 1
[ "$shallow" = false ] || exit 1
# Resolve exact refs before peeling commits; revision DWIM can fall back to tags.
commit_id() {
  local oid
  oid=$(git show-ref --verify --hash -- "$1") || return 1
  git rev-parse --verify --end-of-options "$oid^{commit}"
}
plain_branch() {
  case "$1" in
    ''|-*|refs/*|HEAD|@) return 1 ;;
  esac
  git check-ref-format "refs/heads/$1"
}
'''
REVIEWED_STEPS = {'go': [{'uses': 'actions/checkout@11d5960a326750d5838078e36cf38b85af677262',
         'with': {'persist-credentials': 'false'}},
        {'uses': 'actions/setup-go@40f1582b2485089dde7abd97c1529aa768e1baff',
         'with': {'go-version': '1.24.11', 'cache': 'true'}},
        {'name': 'Check OpenSSH test dependencies',
         'shell': '/bin/bash --noprofile --norc -p -e -o pipefail {0}',
         'run': 'case "${GITHUB_WORKSPACE:-}" in\n'
                "  *$'\\n'*|*$'\\r'*)\n"
                "    printf 'Cannot check OpenSSH dependencies: GITHUB_WORKSPACE contains a newline or carriage return.\\n' >&2\n"
                '    exit 1\n'
                '    ;;\n'
                '  /*) ;;\n'
                '  *)\n'
                "    printf 'Cannot check OpenSSH dependencies: GITHUB_WORKSPACE must name an absolute directory.\\n' >&2\n"
                '    exit 1\n'
                '    ;;\n'
                'esac\n'
                '# Suppress the output delimiter; the sentinel preserves path bytes in Bash.\n'
                '# Append it only on resolver success so printf cannot mask a readlink failure.\n'
                'if ! workspace=$(/usr/bin/readlink -e -n -- "$GITHUB_WORKSPACE" && printf x); then\n'
                "  printf 'Cannot check OpenSSH dependencies: GITHUB_WORKSPACE could not be resolved.\\n' >&2\n"
                '  exit 1\n'
                'fi\n'
                'workspace=${workspace%x}\n'
                'case "$workspace" in\n'
                "  *$'\\n'*|*$'\\r'*)\n"
                "    printf 'Cannot check OpenSSH dependencies: resolved GITHUB_WORKSPACE contains a newline or carriage return.\\n' >&2\n"
                '    exit 1\n'
                '    ;;\n'
                'esac\n'
                'if [ ! -d "$workspace" ]; then\n'
                "  printf 'Cannot check OpenSSH dependencies: GITHUB_WORKSPACE must resolve to an existing directory.\\n' >&2\n"
                '  exit 1\n'
                'fi\n'
                'for tool in ssh ssh-keygen; do\n'
                '  if ! resolved=$(/usr/bin/readlink -e -n -- "/usr/bin/$tool" && printf x); then\n'
                '    printf \'Missing test dependency: /usr/bin/%s could not be resolved; runner image must provide openssh-client.\\n\' "$tool" >&2\n'
                '    exit 1\n'
                '  fi\n'
                '  resolved=${resolved%x}\n'
                '  case "$resolved" in\n'
                "    *$'\\n'*|*$'\\r'*)\n"
                '      printf \'Invalid test dependency: /usr/bin/%s resolves to a path containing a newline or carriage return; runner image must provide openssh-client.\\n\' "$tool" >&2\n'
                '      exit 1\n'
                '      ;;\n'
                '  esac\n'
                '  if [ ! -f "$resolved" ] || [ ! -x "$resolved" ]; then\n'
                '    printf \'Missing or non-executable test dependency: /usr/bin/%s must resolve to an executable regular file; runner image must provide openssh-client.\\n\' "$tool" >&2\n'
                '    exit 1\n'
                '  fi\n'
                '  case "$resolved" in\n'
                '    "$workspace"|"${workspace%/}/"*)\n'
                '      printf \'Invalid test dependency: /usr/bin/%s resolves inside GITHUB_WORKSPACE; runner image must provide openssh-client outside the workspace.\\n\' "$tool" >&2\n'
                '      exit 1\n'
                '      ;;\n'
                '    /*) ;;\n'
                '    *)\n'
                '      printf \'Invalid test dependency: /usr/bin/%s must resolve to an absolute path.\\n\' "$tool" >&2\n'
                '      exit 1\n'
                '      ;;\n'
                '  esac\n'
                'done'},
        {'shell': '/bin/bash --noprofile --norc -p -e -o pipefail {0}', 'run': 'go build ./...'},
        {'shell': '/bin/bash --noprofile --norc -p -e -o pipefail {0}', 'run': 'go vet ./...'},
        {'shell': '/bin/bash --noprofile --norc -p -e -o pipefail {0}',
         'run': 'umask 022\ngo test ./... -count=1'}],
 'race-packages': [{'uses': 'actions/checkout@11d5960a326750d5838078e36cf38b85af677262',
  'with': {'persist-credentials': 'false'}},
 {'name': 'Check self-hosted runner trust policy',
  'run': '/bin/bash -p scripts/check-ci-runner-policy.sh',
  'shell': '/bin/bash --noprofile --norc -p -e -o pipefail {0}'},
 {'uses': 'actions/setup-go@40f1582b2485089dde7abd97c1529aa768e1baff',
  'with': {'cache': 'true', 'go-version': '1.24.11'}},
 {'name': 'Run bounded ops, bridge and scorer race suite',
  'run': 'go test -race ./internal/opsmcp ./cmd/homelab-ops-mcp ./internal/responsesbridge '
         './cmd/responses-bridge ./internal/evalscore ./cmd/homelab-eval-score -count=1 '
         '-timeout=25m',
  'shell': '/bin/bash --noprofile --norc -p -e -o pipefail {0}'}],
 'race': [{'name': 'Require supported ops, bridge and scorer race suites to succeed',
           'env': {'RACE_RESULT': '${{ needs.race-packages.result }}'},
           'shell': '/bin/bash --noprofile --norc -p -e -o pipefail {0}',
           'run': 'test "$RACE_RESULT" = success'}],
 'ui': [{'uses': 'actions/checkout@11d5960a326750d5838078e36cf38b85af677262',
         'with': {'persist-credentials': 'false'}},
        {'uses': 'actions/setup-node@49933ea5288caeca8642d1e84afbd3f7d6820020',
         'with': {'node-version': '22',
                  'cache': 'npm',
                  'cache-dependency-path': 'ui/package-lock.json'}},
        {'shell': '/bin/bash --noprofile --norc -p -e -o pipefail {0}',
         'run': 'npm ci --no-audit --no-fund'},
        {'shell': '/bin/bash --noprofile --norc -p -e -o pipefail {0}', 'run': 'npm test -- --run'},
        {'shell': '/bin/bash --noprofile --norc -p -e -o pipefail {0}', 'run': 'npm run build'}],
 'secrets': [{'uses': 'actions/checkout@11d5960a326750d5838078e36cf38b85af677262',
              'with': {'ref': '${{ github.event.pull_request.head.sha || github.sha }}',
                       'fetch-depth': '0',
                       'persist-credentials': 'false'}},
             {'name': 'Check self-hosted runner trust policy',
              'shell': '/bin/bash --noprofile --norc -p -e -o pipefail {0}',
              'run': '/bin/bash -p scripts/check-ci-runner-policy.sh'},
             {'uses': 'actions/setup-go@40f1582b2485089dde7abd97c1529aa768e1baff',
              'with': {'go-version': '1.24.11', 'cache': 'false'}},
             {'name': 'Install pinned secret scanner',
              'shell': '/bin/bash --noprofile --norc -p -e -o pipefail {0}',
              'run': 'go install github.com/zricethezav/gitleaks/v8@v8.30.1'},
             {'name': 'Scan submitted commit range',
              'env': {'EVENT_NAME': '${{ github.event_name }}',
                      'PUSH_BEFORE': '${{ github.event.before }}',
                      'BASE_REF': '${{ github.base_ref }}'},
              'shell': '/bin/bash --noprofile --norc -p -e -o pipefail {0}',
              'run': HISTORY_REFS_SCRIPT + r'''head_id=$(commit_id HEAD) || exit 1
case "$EVENT_NAME" in
  pull_request)
    plain_branch "$BASE_REF" || exit 1
    base_id=$(commit_id "refs/remotes/origin/$BASE_REF") || exit 1
    range="$base_id..$head_id"
    ;;
  push)
    if [[ "$PUSH_BEFORE" == 0000000000000000000000000000000000000000 ]]; then
      # A first push has no predecessor: scan the branch's entire history.
      range="$head_id"
    else
      [[ "$PUSH_BEFORE" =~ ^[0-9a-f]{40}$ ]] || exit 1
      base_id=$(git rev-parse --verify --end-of-options "$PUSH_BEFORE^{commit}") || exit 1
      # A missing object must not fall back to a tag named like its full ID.
      [ "$base_id" = "$PUSH_BEFORE" ] || exit 1
      range="$base_id..$head_id"
    fi
    ;;
  workflow_dispatch)
    # Manual runs audit all history reachable from the selected revision.
    range="$head_id"
    ;;
  *) exit 1 ;;
esac
gitleaks git --redact --no-banner --log-opts="$range" --gitleaks-ignore-path=.github/workflows/.gitleaksignore .'''},
             {'name': 'Check repository public hygiene',
              'shell': '/bin/bash --noprofile --norc -p -e -o pipefail {0}',
              'run': 'bash scripts/check-public-hygiene.sh'},
             {'name': 'Check pull request commit identity',
              'if': "github.event_name == 'pull_request'",
              'env': {'BASE_REF': '${{ github.base_ref }}'},
              'shell': '/bin/bash --noprofile --norc -p -e -o pipefail {0}',
              'run': HISTORY_REFS_SCRIPT + r'''plain_branch "$BASE_REF" || exit 1
base_id=$(commit_id "refs/remotes/origin/$BASE_REF") || exit 1
head_id=$(commit_id HEAD) || exit 1
range="$base_id..$head_id"
bash scripts/check-commit-identity.sh "$range"'''}]}
REVIEWED_STEPS.update({'profiles': [{'uses': 'actions/checkout@11d5960a326750d5838078e36cf38b85af677262',
               'with': {'persist-credentials': 'false'}},
              {'name': 'Check self-hosted runner trust policy',
               'run': '/bin/bash -p scripts/check-ci-runner-policy.sh',
               'shell': '/bin/bash --noprofile --norc -p -e -o pipefail {0}'},
              {'name': 'Install pinned test parser',
               'run': 'python3 -m venv "$RUNNER_TEMP/wp9-python"\n'
                      '"$RUNNER_TEMP/wp9-python/bin/python" -m pip install '
                      '--disable-pip-version-check -r tests/requirements.txt',
               'shell': '/bin/bash --noprofile --norc -p -e -o pipefail {0}'},
              {'name': 'Validate Hermes template structure and synthetic artifacts',
               'run': '"$RUNNER_TEMP/wp9-python/bin/python" tests/profiles/validate_templates.py',
               'shell': '/bin/bash --noprofile --norc -p -e -o pipefail {0}'}],
 'python-contracts': [{'uses': 'actions/checkout@11d5960a326750d5838078e36cf38b85af677262',
                       'with': {'persist-credentials': 'false'}},
                      {'name': 'Check self-hosted runner trust policy',
                       'run': '/bin/bash -p scripts/check-ci-runner-policy.sh',
                       'shell': '/bin/bash --noprofile --norc -p -e -o pipefail {0}'},
                      {'name': 'Install pinned test parser',
                       'run': 'python3 -m venv "$RUNNER_TEMP/wp9-python"\n'
                              '"$RUNNER_TEMP/wp9-python/bin/python" -m pip install '
                              '--disable-pip-version-check -r tests/requirements.txt',
                       'shell': '/bin/bash --noprofile --norc -p -e -o pipefail {0}'},
                      {'name': 'Test ci contracts',
                       'run': '"$RUNNER_TEMP/wp9-python/bin/python" -m unittest discover -s '
                              'tests/ci',
                       'shell': '/bin/bash --noprofile --norc -p -e -o pipefail {0}'},
                      {'name': 'Test profiles contracts',
                       'run': '"$RUNNER_TEMP/wp9-python/bin/python" -m unittest discover -s '
                              'tests/profiles',
                       'shell': '/bin/bash --noprofile --norc -p -e -o pipefail {0}'},
                      {'name': 'Test provisioning contracts',
                       'run': '"$RUNNER_TEMP/wp9-python/bin/python" -m unittest discover -s '
                              'tests/provisioning',
                       'shell': '/bin/bash --noprofile --norc -p -e -o pipefail {0}'},
                      {'name': 'Test recovery contracts',
                       'run': '"$RUNNER_TEMP/wp9-python/bin/python" -m unittest discover -s '
                              'tests/contracts',
                       'shell': '/bin/bash --noprofile --norc -p -e -o pipefail {0}'},
                      {'name': 'Offline synthetic site a',
                       'run': '"$RUNNER_TEMP/wp9-python/bin/python" '
                              'tools/provisioning/preflight.py --offline --manifest '
                              'tests/provisioning/fixtures/site-a.json --artifact-dir '
                              'tests/provisioning/fixtures/artifacts-a',
                       'shell': '/bin/bash --noprofile --norc -p -e -o pipefail {0}'},
                      {'name': 'Offline synthetic site b',
                       'run': '"$RUNNER_TEMP/wp9-python/bin/python" '
                              'tools/provisioning/preflight.py --offline --manifest '
                              'tests/provisioning/fixtures/site-b.json --artifact-dir '
                              'tests/provisioning/fixtures/artifacts-b',
                       'shell': '/bin/bash --noprofile --norc -p -e -o pipefail {0}'}],
 'umask': [{'uses': 'actions/checkout@11d5960a326750d5838078e36cf38b85af677262',
            'with': {'persist-credentials': 'false'}},
           {'name': 'Check self-hosted runner trust policy',
            'run': '/bin/bash -p scripts/check-ci-runner-policy.sh',
            'shell': '/bin/bash --noprofile --norc -p -e -o pipefail {0}'},
           {'uses': 'actions/setup-go@40f1582b2485089dde7abd97c1529aa768e1baff',
            'with': {'cache': 'true', 'go-version': '1.24.11'}},
           {'name': 'Test supported packages under selected umask',
            'run': "umask '${{ matrix.umask }}'\n"
                   'go test ./internal/opsmcp ./cmd/homelab-ops-mcp ./internal/responsesbridge '
                   './cmd/responses-bridge ./internal/evalscore ./cmd/homelab-eval-score -count=1 '
                   '-timeout=10m',
            'shell': '/bin/bash --noprofile --norc -p -e -o pipefail {0}'}]})
SCOPE_SCRIPT = r'''# Remember graft overrides before clearing every inherited Git setting.
inherited_grafts=${GIT_GRAFT_FILE+x}
while IFS= read -r v; do
  case "$v" in GIT_*) unset "$v" ;; esac
done < <(compgen -e)
export GIT_NO_REPLACE_OBJECTS=1
[ "$inherited_grafts" != x ] || exit 1
toplevel=$(git rev-parse --show-toplevel && printf x) || exit 1
toplevel=${toplevel%x}
cwd_p=$(pwd -P && printf x) || exit 1
cwd_p=${cwd_p%x}
ws_p=$(cd -- "${GITHUB_WORKSPACE:-$PWD}" 2>/dev/null && pwd -P && printf x) || exit 1
ws_p=${ws_p%x}
[ "$toplevel" = "$cwd_p" ] && [ "$toplevel" = "$ws_p" ] || exit 1
grafts=$(git rev-parse --git-path info/grafts) || exit 1
[ -n "$grafts" ] && [ ! -e "$grafts" ] && [ ! -L "$grafts" ] || exit 1
shallow=$(git rev-parse --is-shallow-repository) || exit 1
[ "$shallow" = false ] || exit 1
full=true
inert() {
  case "$1" in
    docs/evals/*|docs/runbooks/*|docs/provisioning/*) return 1 ;;
    docs/*|README.md|AGENTS.md|CLAUDE.md|GEMINI.md|CONTRIBUTING.md|REVIEW.md|SECURITY.md|LICENSE) return 0 ;;
    *) return 1 ;;
  esac
}
# Resolve exact refs before peeling commits; revision DWIM can fall back to tags.
commit_id() {
  local oid
  oid=$(git show-ref --verify --hash -- "$1") || return 1
  git rev-parse --verify --end-of-options "$oid^{commit}"
}
plain_branch() {
  case "$1" in
    ''|-*|refs/*|HEAD|@) return 1 ;;
  esac
  git check-ref-format "refs/heads/$1"
}
case "$EVENT_NAME" in
  pull_request)
    if plain_branch "$BASE_REF" &&
       base_ref=$(commit_id "refs/remotes/origin/$BASE_REF") &&
       head=$(commit_id HEAD) &&
       base=$(git merge-base "$base_ref" "$head"); then
      full=false; n=0
      # Wait for the producer: a failed or partial diff cannot authorize a skip.
      exec 3< <(git diff --ignore-submodules=none --no-ext-diff --no-renames --name-only -z "$base" "$head" --)
      diff_pid=$!
      while IFS= read -r -d '' p; do
        n=$((n+1)); inert "$p" || full=true
      done <&3
      exec 3<&-
      wait "$diff_pid" || full=true
      [ "$n" -gt 0 ] || full=true
    fi
    ;;
  push)
    if head=$(commit_id HEAD) &&
       parent_line=$(git rev-list --parents -n 1 "$head" --) &&
       read -r -a parents <<< "$parent_line" &&
       [ "${#parents[@]}" -eq 3 ] &&
       git merge-base --is-ancestor "${parents[1]}" "${parents[2]}" &&
       head_tree=$(git rev-parse --verify --end-of-options "$head^{tree}") &&
       parent_tree=$(git rev-parse --verify --end-of-options "${parents[2]}^{tree}") &&
       [ "$head_tree" = "$parent_tree" ]; then
      full=false
    fi
    ;;
  workflow_dispatch) full=true ;;
  *) exit 1 ;;
esac
printf 'full=%s\n' "$full" >> "$GITHUB_OUTPUT"'''
REVIEWED_STEPS["scope"] = [
    {"uses": "actions/checkout@11d5960a326750d5838078e36cf38b85af677262",
     "with": {"ref": "${{ github.event.pull_request.head.sha || github.sha }}",
              "fetch-depth": "0", "persist-credentials": "false"}},
    {"name": "Decide full or light suite", "id": "decide",
     "env": {"EVENT_NAME": "${{ github.event_name }}", "BASE_REF": "${{ github.base_ref }}"},
     "shell": SHELL, "run": SCOPE_SCRIPT},
]
TIMEOUTS = {"scope": "5", "go": "20", "ui": "15", "secrets": "15", "race-packages": "35", "race": "2",
            "profiles": "10", "python-contracts": "20", "umask": "15"}
JOB_ENVS = {job: {"GOFLAGS": "-mod=readonly"} for job in ("go", "race-packages", "umask")}
NEEDS = {job: (["scope", "race-packages"] if job == "race" else
               ["scope"] if job in HEAVY else []) for job in WORKERS}
RACE_STRATEGY = {'fail-fast': 'false',
                 'matrix': {'include': [{'scope': 'supported ops, bridge and scorer'}]}}
UMASK_STRATEGY = {'fail-fast': 'false', 'matrix': {'umask': ['077']}}
HOSTED_LABELS = frozenset({"ubuntu-latest", "ubuntu-24.04"})
REQUIRED_SCRIPT = r'''fail() {
  printf '%s\n' 'Required CI work did not satisfy the scope/result contract.' >&2
  exit 1
}
[ "$SCOPE_RESULT" = success ] || fail
case "$FULL" in true|false) ;; *) fail ;; esac
for r in "$SECRETS" "$UI" "$PROFILES"; do
  [ "$r" = success ] || fail
done
for r in "$GO" "$RACE_PACKAGES" "$RACE" "$PYTHON" "$UMASK"; do
  [ "$r" = success ] || { [ "$FULL" = false ] && [ "$r" = skipped ]; } || fail
done'''
REQUIRED_ENV = {
    'SCOPE_RESULT': '${{ needs.scope.result }}', 'FULL': '${{ needs.scope.outputs.full }}',
    'GO': '${{ needs.go.result }}', 'UI': '${{ needs.ui.result }}',
    'SECRETS': '${{ needs.secrets.result }}', 'RACE_PACKAGES': '${{ needs.race-packages.result }}',
    'RACE': '${{ needs.race.result }}', 'PROFILES': '${{ needs.profiles.result }}',
    'PYTHON': '${{ needs.python-contracts.result }}', 'UMASK': '${{ needs.umask.result }}',
}
REQUIRED_STEP = {"name": "Require all reviewed job results", "shell": SHELL,
                 "env": REQUIRED_ENV, "run": REQUIRED_SCRIPT}
UNSAFE_ENV = frozenset({"SHELLOPTS", "BASHOPTS", "BASH_ENV", "ENV", "PS4",
                        "PROMPT_COMMAND", "IFS", "LD_PRELOAD", "LD_LIBRARY_PATH"})


def needs_list(value):
    if isinstance(value, str):
        return [value]
    require(isinstance(value, list) and all(isinstance(v, str) for v in value),
            "needs must be a literal job list")
    require(len(value) == len(set(value)), "duplicate needs")
    return value


def normalized_steps(steps):
    require(isinstance(steps, list) and steps, "missing required steps")
    result = []
    for step in steps:
        require(isinstance(step, dict), "step must be a mapping")
        normalized = dict(step)
        if "run" in step:
            require(isinstance(step["run"], str), "run must be a literal script")
            # The subset reader preserves block newlines; folded run blocks have
            # different shell semantics (e.g. a comment swallowing validation).
            require(getattr(step["run"], "style", None) != ">", "folded run scripts are unsupported")
            normalized["run"] = step["run"].strip()
        result.append(normalized)
    return result


def check_required(fields, jobs):
    require(isinstance(fields, dict), "required job must be a mapping")
    require(set(fields) == {"name", "if", "needs", "runs-on", "permissions", "timeout-minutes", "steps"},
            "hosted result job must have only the status contract fields")
    require(fields["name"] == "CI required result", "required check name must remain stable")
    require(expression(fields["if"]) == expression("always()"), "required result must always run")
    require(isinstance(fields["runs-on"], str) and fields["runs-on"] in HOSTED_LABELS,
            "status-only job requires a literal allowlisted GitHub-hosted label")
    require(fields["permissions"] == {"contents": "none"}, "status-only job must have no permissions")
    require(fields["timeout-minutes"] == "2", "status-only job timeout must be two minutes")
    # Compute from the actual inventory, never just check a fixed subset.
    require(set(needs_list(fields["needs"])) == set(jobs) - {"required"},
            "required result needs must equal ALL other jobs")
    require(normalized_steps(fields["steps"]) == [REQUIRED_STEP],
            "status-only job must have exactly the pinned inline result script")


def require(condition, message):
    if not condition:
        raise PolicyError(message)


def expression(value):
    require(isinstance(value, str), "if must be an explicit expression")
    value = value.strip()
    if value.startswith("${{") and value.endswith("}}"):
        value = value[3:-2].strip()
    tokens = []
    while value:
        match = re.match(r"\s*('(?:[^']|'')*'|[A-Za-z_][A-Za-z0-9_.-]*|&&|\|\||==|!=|[(),])", value)
        require(match is not None, "unsupported expression syntax")
        tokens.append(match[1])
        value = value[match.end():].lstrip()
    return tokens


def guarded(value, job):
    return expression(value) == expression(HEAVY_GUARD if job in HEAVY else ACTIVE_GUARD)


def strings(value):
    if isinstance(value, dict):
        for child in value.values():
            yield from strings(child)
    elif isinstance(value, list):
        for child in value:
            yield from strings(child)
    elif isinstance(value, str):
        yield value


def check_run_scripts(value):
    """Reject privilege/system-package tokens even before contract comparison.

    This is deliberately conservative, including comments and quoted arguments.
    Join continuations and strip quote/escape characters to expose shell word
    concatenation. This is not a shell interpreter: exact script pins below
    remain mandatory for indirect expansion, encoding and every other change.
    No rejected script or matched value is printed.
    """
    if isinstance(value, dict):
        for key, child in value.items():
            if key == "run" and isinstance(child, str):
                joined = re.sub(r"\\\r?\n", "", child)
                unquoted = joined.translate(str.maketrans("", "", "'\"\\"))
                for script in (child, unquoted):
                    require(not re.search(r"\b(?:sudo|su|apt(?:-get)?|dpkg|snap|doas|pkexec)\b", script, re.I),
                            "run scripts forbid privilege escalation or system package installation")
            check_run_scripts(child)
    elif isinstance(value, list):
        for child in value:
            check_run_scripts(child)


def runner_choices(fields):
    """Enumerate finite axes OR include-only matrices; reject unresolved routing.

    Exclude/mixed-include/dynamic matrices are intentionally unsupported. Looking
    at just one matrix choice or classifying hosted-looking labels is unsafe.
    """
    from itertools import product
    strategy = fields.get("strategy")
    rows = [{}]
    if strategy is not None:
        require(isinstance(strategy, dict) and set(strategy) <= {"fail-fast", "matrix"},
                "unsupported strategy")
        require(strategy.get("fail-fast", "false") == "false", "matrix fail-fast must be false")
        matrix = strategy.get("matrix")
        require(isinstance(matrix, dict) and matrix, "matrix must be static and nonempty")
        if "include" in matrix:
            require(set(matrix) == {"include"}, "mixed matrix include/axes are unsupported")
            rows = matrix["include"]
            require(isinstance(rows, list) and rows and all(isinstance(row, dict) and row for row in rows),
                    "include must enumerate nonempty matrix rows")
        else:
            require("exclude" not in matrix, "matrix exclude is unsupported")
            count = 1
            for values in matrix.values():
                require(isinstance(values, list) and values, "matrix axes must be nonempty lists")
                count *= len(values)
                require(count <= 256, "matrix exceeds enumeration bound")
            rows = [dict(zip(matrix, values)) for values in product(*matrix.values())]
        require(len(rows) <= 256, "matrix exceeds enumeration bound")
        require(not any("${{" in text for text in strings(rows)), "dynamic matrix is unsupported")
    choices = []
    for row in rows:
        runner = fields.get("runs-on")
        if isinstance(runner, str) and "${{" in runner:
            match = re.fullmatch(r"\$\{\{ *matrix\.([A-Za-z_][A-Za-z0-9_-]*) *\}\}", runner)
            require(match is not None and match[1] in row, "unresolved runner expression")
            runner = row[match[1]]
        require(isinstance(runner, list) and runner in RUNNERS,
                "runner must use approved explicit self-hosted labels (including every matrix row)")
        choices.append(runner)
    return choices


def check_steps(job, fields):
    # Equality also rejects unknown step keys, conditional checks, shell changes,
    # extra environment, action substitutions and setup before policy validation.
    require(normalized_steps(fields.get("steps")) == REVIEWED_STEPS[job],
            "job {}: steps must match the reviewed execution/environment contract".format(job))
    expected_defaults = {"run": {"working-directory": "ui"}} if job == "ui" else None
    require(fields.get("defaults") == expected_defaults,
            "unreviewed inherited shell or working directory")



def check_ci(workflow):
    check_run_scripts(workflow)
    require(isinstance(workflow, dict) and not set(workflow) - ROOT_KEYS, "unsupported workflow mapping")
    require(workflow.get("permissions") == {"contents": "read"}, "workflow needs only contents: read")
    require(workflow.get("name") == "CI", "workflow name must remain CI")
    require(workflow.get("concurrency") == {
        "group": "ci-${{ github.workflow }}-${{ github.ref }}", "cancel-in-progress": "true"},
        "unreviewed cancellation grouping")
    events = workflow.get("on")
    require(events == {"push": {"branches": ["main"]}, "pull_request": None, "workflow_dispatch": None},
            "triggers must be main push, pull_request and workflow_dispatch only; no filters or chaining")
    approved_expressions = [expression(value) for value in (
        ACTIVE_GUARD, HEAVY_GUARD, "steps.decide.outputs.full",
        "needs.scope.outputs.full", "needs.scope.result", "always()", "github.workflow", "github.ref",
        "github.event_name", "github.event.before", "github.base_ref",
        "github.event.pull_request.head.sha || github.sha", "matrix.scope",
        "matrix.umask", "matrix.runner", "needs.race-packages.result",
        "needs.go.result", "needs.ui.result", "needs.secrets.result", "needs.race.result",
        "needs.profiles.result", "needs.python-contracts.result", "needs.umask.result",
    )]
    for text in strings(workflow):
        # Reject unreviewed expressions instead of trying to blacklist secret
        # spellings, context dumps, parentheses and alternate property syntax.
        for value in re.findall(r"\$\{\{(.*?)\}\}", text, flags=re.S):
            require(expression(value) in approved_expressions, "unreviewed Actions expression or credential context")
        require("${{" not in re.sub(r"\$\{\{.*?\}\}", "", text, flags=re.S), "unterminated Actions expression")
    jobs = workflow.get("jobs")
    require(isinstance(jobs, dict) and set(jobs) == WORKERS | {"required"},
            "job inventory changed: every job needs explicit policy coverage")
    check_required(jobs["required"], jobs)
    for job, fields in jobs.items():
        if job == "required":
            continue
        allowed_keys = JOB_KEYS | {"outputs"} if job == "scope" else JOB_KEYS
        require(isinstance(fields, dict) and not set(fields) - allowed_keys,
                "unsupported job mapping or fields")
        if job == "race":
            require(fields.get("permissions") == {"contents": "none"},
                    "race status job needs explicit contents: none")
        else:
            require(fields.get("permissions", {"contents": "read"}) == {"contents": "read"},
                    "job permissions must be contents: read")
        require(guarded(fields.get("if"), job),
                "job {}: missing exact trusted actor, rerun actor, same-repo OWNER and event guards".format(job))
        require(fields.get("name") == JOB_NAMES[job], "job name must match the reviewed execution scope")
        require(set(needs_list(fields.get("needs", []))) == set(NEEDS[job]),
                "job {}: unexpected dependency graph".format(job))
        require(fields.get("timeout-minutes") == TIMEOUTS[job], "unreviewed job timeout")
        require(fields.get("env", {}) == JOB_ENVS.get(job, {}), "unreviewed job environment")
        strategy = fields.get("strategy")
        if job == "race-packages":
            require(strategy == RACE_STRATEGY, "supported race scope and fail-fast contract changed")
        elif job == "umask":
            require(strategy == UMASK_STRATEGY, "only umask 077 belongs in the matrix; go tests pin umask 022")
        elif strategy is not None:
            require(isinstance(strategy, dict), "strategy must be a mapping")
            require(job == "go" and fields.get("runs-on") == "${{ matrix.runner }}",
                    "unexpected job strategy")
            require(strategy.get("fail-fast") == "false", "explicit fail-fast false required")
            matrix = strategy.get("matrix", {})
            require(isinstance(matrix, dict), "matrix must be a mapping")
            require(set(matrix) == {"runner"} or (set(matrix) == {"include"} and
                    isinstance(matrix["include"], list) and
                    all(isinstance(row, dict) and set(row) == {"runner"} for row in matrix["include"])),
                    "only a runner-only matrix may vary worker execution")
        if job == "scope":
            require(fields.get("outputs") == SCOPE_OUTPUTS, "scope outputs must match the exact contract")
            require(fields.get("permissions") == {"contents": "read"}, "scope needs explicit contents: read")
            require(fields.get("runs-on") == "ubuntu-24.04", "scope requires literal ubuntu-24.04")
        elif job == "race":
            require(fields.get("runs-on") == "ubuntu-24.04", "race status job requires literal ubuntu-24.04")
        else:
            runner_choices(fields)
        check_steps(job, fields)


def check_manual(workflow):
    check_run_scripts(workflow)
    require(isinstance(workflow, dict) and set(workflow) == {"name", "on", "permissions", "jobs"},
            "manual workflow must have only the reviewed root fields")
    require(workflow["name"] == MANUAL_NAME, "manual workflow name must remain fixed")
    require(workflow["on"] == {"workflow_dispatch": {"inputs": MANUAL_INPUTS}},
            "manual workflow requires workflow_dispatch only, with the reviewed inputs")
    require(workflow["permissions"] == {"contents": "read"},
            "manual workflow needs only contents: read")
    jobs = workflow["jobs"]
    require(isinstance(jobs, dict) and set(jobs) == {"acceptance"},
            "manual workflow must contain only the acceptance job")
    fields = jobs["acceptance"]
    require(isinstance(fields, dict) and
            set(fields) == {"if", "runs-on", "timeout-minutes", "steps"},
            "manual job must have only the reviewed execution fields")
    # Preserve CI's guard verbatim as tokens, including its same-repository PR
    # comparison. The appended clauses deny every non-manual/non-default ref.
    # No other field may use PR-head, head_ref, secret or credential contexts:
    # all remaining values are exact literals/contracts, including the script.
    require(expression(fields["if"]) == expression(MANUAL_GUARD),
            "manual job requires the exact trust, dispatch and default-branch guards")
    # The hosted status-job exception belongs to CI only. No hosted runner,
    # dynamic label or matrix is permitted for this manual probe.
    runner_choices(fields)
    timeout = fields["timeout-minutes"]
    require(isinstance(timeout, str) and re.fullmatch(r"(?:[1-9]|1[0-5])", timeout),
            "manual timeout must be a literal integer from 1 to 15 minutes")
    steps = normalized_steps(fields["steps"])
    require(len(steps) == 1 and set(steps[0]) == {"name", "shell", "env", "run"},
            "manual workflow requires exactly one inline step; actions are forbidden")
    step = steps[0]
    require(step["name"] == "Write or verify synthetic reset markers" and
            step["shell"] == SHELL and
            step["env"] == {"RESET_PHASE": "${{ inputs.phase }}", "RESET_MARKERS": "${{ inputs.markers }}"},
            "manual step must match the reviewed name, shell and input environment contract")
    require(hashlib.sha256(step["run"].encode("utf-8")).hexdigest() == MANUAL_SCRIPT_SHA256,
            "manual script must match the reviewed reset-marker contract")


def check(workflow):
    if isinstance(workflow, dict) and workflow.get("name") == MANUAL_NAME:
        check_manual(workflow)
    else:
        check_ci(workflow)


def check_requirements(path):
    # A dependency addition/version change needs the same policy review as a job.
    lines = [line.strip() for line in Path(path).read_text().splitlines()
             if line.strip() and not line.lstrip().startswith("#")]
    require(lines == ["PyYAML==6.0.3"], "test dependencies must match the exact reviewed parser pin")


def check_file(path):
    # lstat rejects links, directories and FIFOs before read_bytes can follow or
    # block on them. Do not filter the inventory by suffix or regular-file type.
    require(stat.S_ISREG(path.lstat().st_mode), "workflow must be a regular file, not a symlink")
    reader = BlockYAML(path.read_bytes().decode("utf-8"))
    workflow = reader.block()
    require(reader.peek() is None, "unsupported trailing YAML document")
    check_run_scripts(workflow)
    expected_name = WORKFLOW_NAMES.get(path.name, "CI")
    require(isinstance(workflow, dict) and workflow.get("name") == expected_name,
            "workflow filename must select its own reviewed contract")
    check(workflow)


def check_path(path):
    check_requirements(Path(__file__).resolve().parents[1] / "tests/requirements.txt")
    path = Path(path)
    check_file(path)
    if path.parent.name == "workflows":
        require(not path.parent.is_symlink(), "workflow directory symlinks are unsupported")
        require(not (path.parent.parent.name == ".github" and path.parent.parent.is_symlink()),
                "workflow parent symlinks are unsupported")
        files = {p.name: p for p in path.parent.iterdir()}
        # CI's unchanged scanner uses this existing metadata file. It is the
        # sole non-workflow exception, must be regular if present, and does not
        # permit arbitrary dotfiles, extensions or subdirectories.
        require(set(WORKFLOW_NAMES) <= set(files) <= set(WORKFLOW_NAMES) | {".gitleaksignore"},
                "unreviewed workflow file: inventory requires exactly ci.yml and " + MANUAL_FILE)
        require(all(stat.S_ISREG(p.lstat().st_mode) for p in files.values()),
                "workflow inventory entries must be regular files, not symlinks")
        # Both entry paths check both contracts. The no-argument shell wrapper
        # selects ci.yml and therefore cannot miss a mutated manual workflow.
        for name in WORKFLOW_NAMES:
            check_file(files[name])


def main():
    try:
        # The executable wrapper and CI shell use Bash -p so inherited noexec
        # and BASH_ENV cannot suppress this check before Python starts. Do not
        # print values: even a rejected environment may contain sensitive data.
        require(not (UNSAFE_ENV & set(os.environ)), "unsafe inherited environment")
        require(len(sys.argv) == 2, "expected one workflow path")
        check_path(sys.argv[1])
    except (OSError, UnicodeError, PolicyError, RecursionError) as error:
        print("FAIL: CI runner policy: {}".format(error), file=sys.stderr)
        return 1
    print("CI runner policy: OK")
    return 0


if __name__ == "__main__":
    sys.exit(main())
