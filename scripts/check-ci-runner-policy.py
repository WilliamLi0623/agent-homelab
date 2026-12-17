#!/usr/bin/env python3
"""Fail-closed policy for the repository's GitHub Actions workflows.

CI runs only on GitHub-hosted runners (see the CI layout document). Two
layers apply:

1. Generic invariants, checked on every workflow file: hosted runner labels
   only and no self-hosted label anywhere, no pull_request_target, no secrets
   in pull_request workflows, GitHub-owned actions pinned by full commit SHA
   with a version comment, top-level contents: read, no expression
   interpolation into run scripts, persist-credentials: false on checkout,
   per-ref cancellation of superseded pull request runs, job timeouts.
2. The exact reviewed contract of ci.yml, so any workflow change also needs a
   matching, reviewed change to this file.

No third-party YAML package is required. The reader below is intentionally
NOT a general YAML parser: two-space block mappings/sequences, plain keys,
single-line scalars, simple flow lists and block scalars only. Quoted keys,
escapes, flow mappings, tags, anchors, aliases, merge keys, duplicate keys and
multiline plain/quoted scalars are rejected, even if guarded. Read the whole
document so unsupported syntax cannot hide a job or trigger.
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
            match = re.fullmatch(pattern + r"(?: +#.*| *)", text)
            if not match:
                self.fail("quoted scalars must be single-line without escapes")
            return Scalar(match[1].replace("''", "'") if text[0] == "'" else match[1])
        if text.startswith("["):
            # Only flat lists of single-line scalars; reject nested flow syntax.
            match = re.fullmatch(r"\[(.*)\](?: +#.*| *)", text)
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
        block = re.fullmatch(r"([>|])([+-]?)(?: +#.*| *)", text)
        if block:
            # Preserve block contents as text; the guard matcher permits only
            # whitespace between expression tokens, for both | and > styles.
            # Never scan shell block contents for YAML keys or strip comments.
            # Chomping follows YAML: the default (clip) keeps one final line
            # break, which GitHub sees, e.g. as text after a ${{ }} condition.
            if block[2] == "+":
                self.fail("keep chomping (|+ or >+) is not supported")
            # A line of only spaces is content when it is longer than the
            # block's indentation (YAML keeps the extra spaces), and an error
            # when it comes before the first text line and is longer than it.
            content = []
            content_indent = None
            leading = []
            while self.pos < len(self.lines):
                line = self.lines[self.pos]
                if line.strip():
                    width = len(line) - len(line.lstrip(" "))
                    if width <= indent:
                        break
                    if content_indent is None:
                        content_indent = width
                        if any(length > width for length in leading):
                            self.fail("leading all-space line longer than the block indentation")
                    if width < content_indent:
                        self.fail("inconsistent block scalar indentation")
                    content.append(line[content_indent:])
                elif content_indent is not None and len(line) > content_indent:
                    content.append(line[content_indent:])
                else:
                    if content_indent is None:
                        leading.append(len(line))
                    content.append("")
                self.pos += 1
            while content and not content[-1]:
                content.pop()
            value = "\n".join(content) + ("\n" if content and not block[2] else "")
            return Scalar(value, style=text[0])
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


def require(condition, message):
    if not condition:
        raise PolicyError(message)


def strings(value):
    if isinstance(value, dict):
        for child in value.values():
            yield from strings(child)
    elif isinstance(value, list):
        for child in value:
            yield from strings(child)
    elif isinstance(value, str):
        yield value


# ---------------------------------------------------------------------------
# Layer 1: generic invariants for every workflow file.

HOSTED_LABELS = frozenset({"ubuntu-24.04"})
ALLOWED_EVENTS = frozenset({"push", "pull_request", "workflow_dispatch"})
ALLOWED_ACTION_OWNERS = frozenset({"actions"})
ACTION_REF = re.compile(r"([A-Za-z0-9_.-]+)/[A-Za-z0-9_.-]+(?:/[A-Za-z0-9_./-]+)?@[0-9a-f]{40}")
USES_LINE = re.compile(r"^ *(?:- +)?uses: +(\S+)(.*)$")
VERSION_COMMENT = re.compile(r" +# v[0-9]+(?:\.[0-9]+)*$")
PR_CANCEL = "${{ github.event_name == 'pull_request' }}"
# Reusable workflows, inherited secrets, containers, services and
# environments widen what a job can reach; ignored failures hide results.
FORBIDDEN_JOB_KEYS = frozenset({"uses", "secrets", "container", "services",
                                "environment", "continue-on-error"})
MAX_JOB_MINUTES = 60
EXPRESSION = re.compile(r"\$\{\{(.*?)\}\}", re.S)
SECRET_EXPRESSION = re.compile(r"\bsecrets\b|\bgithub\s*\.\s*token\b|\bgithub\s*\[", re.I)
# Steps that run the repository's Go or Python test suites. The Python
# contracts also build Go binaries, so such a job must install the pinned Go
# itself (GOTOOLCHAIN=local refuses any other version) instead of relying on
# whatever the runner image preinstalls.
RUNS_REPOSITORY_TESTS = re.compile(r"\bgo\s+(?:build|vet|test|run|list)\b|run-python-contracts\.py")
PIPE_TO_SHELL = re.compile(r"\|\s*(?:sudo\s+)?(?:\S*/)?(?:ba|da|z|k)?sh\b")


def literal_minutes(value, limit):
    return (isinstance(value, str) and re.fullmatch(r"[1-9][0-9]*", value) is not None
            and int(value) <= limit)


def check_run_scripts(value):
    """Reject privilege/system-package tokens before contract comparison.

    This is deliberately conservative, including comments and quoted arguments.
    Join continuations and strip quote/escape characters to expose shell word
    concatenation. This is not a shell interpreter: the exact contract below
    remains mandatory for indirect expansion, encoding and every other change.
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


# Conditions on who opened or triggered a run would skip the checks of pull
# requests from forks and fail the required check for every outside contributor.
WHO_CONDITION = re.compile(r"\b(?:github\s*\.\s*(?:actor|triggering_actor|event\s*\.\s*sender)"
                           r"|author_association|head\s*\.\s*repo|CI_TRUSTED_ACTORS)\b")


def check_condition_template(job, value):
    """Accept a condition only as a whole: a bare expression, or one ${{ }}.

    Applied to every job and step `if` in both modes, to the scalar as YAML
    yields it (block and folded processing and chomping included; the reader
    keeps final line breaks and all-space lines as YAML does). Any whitespace
    at either end, a second expression or other text outside a single ${{ }}
    makes GitHub treat the condition as a string template whose non-empty
    result is true (actionlint if-cond). This is decided on the whole value,
    not by listing spellings.
    """
    if value is None:
        return
    require(isinstance(value, str) and value and value == value.strip(),
            "job {}: a condition must not be empty or have whitespace around it, "
            "and must have no text around a ${{{{ }}}}".format(job))
    if "${{" in value or "}}" in value:
        inner = value[3:-2]
        require(value.startswith("${{") and value.endswith("}}")
                and "${{" not in inner and "}}" not in inner,
                "job {}: a condition with ${{{{ }}}} must have no text around it".format(job))


def check_conditions(workflow):
    jobs = workflow.get("jobs") if isinstance(workflow, dict) else None
    for name, job in (jobs.items() if isinstance(jobs, dict) else ()):
        if isinstance(job, dict):
            check_condition_template(name, job.get("if"))
            for step in job.get("steps") or ():
                if isinstance(step, dict):
                    check_condition_template(name, step.get("if"))


def check_condition(job, value):
    require(not (isinstance(value, str) and WHO_CONDITION.search(value)),
            "job {}: conditions must not depend on who opened or triggered the run".format(job))
    check_condition_template(job, value)


def check_step(job, step):
    require(isinstance(step, dict), "job {}: step must be a mapping".format(job))
    check_condition(job, step.get("if"))
    require("continue-on-error" not in step, "job {}: steps must not ignore failures".format(job))
    if "timeout-minutes" in step:
        require(literal_minutes(step["timeout-minutes"], MAX_JOB_MINUTES),
                "job {}: step timeout must be a literal number of minutes".format(job))
    if "uses" in step:
        uses = step["uses"]
        match = ACTION_REF.fullmatch(uses) if isinstance(uses, str) else None
        require(match is not None and match[1] in ALLOWED_ACTION_OWNERS,
                "job {}: actions must be GitHub-owned and pinned by full commit SHA".format(job))
        if uses.startswith("actions/checkout@"):
            options = step.get("with")
            require(isinstance(options, dict) and options.get("persist-credentials") == "false",
                    "job {}: checkout must set persist-credentials: false".format(job))
    if "run" in step:
        script = step["run"]
        # Event data, refs and matrix values reach scripts only through env.
        require(isinstance(script, str) and "${{" not in script,
                "job {}: run scripts must read expression values from env, never interpolate them".format(job))
        joined = re.sub(r"\\\r?\n", "", script)
        # Go's default 10-minute test timeout is too short on small runners.
        for line in joined.splitlines():
            if re.search(r"\bgo\s+test\b", line):
                require(re.search(r"\s-timeout[= ]\S", line) is not None,
                        "job {}: every go test command needs an explicit -timeout".format(job))
        for text in (joined, joined.translate(str.maketrans("", "", "'\"\\"))):
            require(not PIPE_TO_SHELL.search(text),
                    "job {}: run scripts must not pipe downloaded content into a shell".format(job))


def check_pinned_go(job, steps):
    setup = False
    for step in steps:
        if isinstance(step.get("uses"), str) and step["uses"].startswith("actions/setup-go@"):
            options = step.get("with")
            setup = isinstance(options, dict) and options.get("go-version") == GO_VERSION
        if isinstance(step.get("run"), str) and RUNS_REPOSITORY_TESTS.search(step["run"]):
            require(setup, "job {}: a job that runs repository tests needs actions/setup-go with "
                           "go-version {} before them".format(job, GO_VERSION))


def check_invariants(workflow, text):
    require(isinstance(workflow, dict), "workflow must be a mapping")
    # Not even a comment, label or expression may name a self-hosted runner.
    require("self-hosted" not in text.lower(), "workflows must not name a self-hosted runner")
    events = workflow.get("on")
    require(isinstance(events, dict) and events and set(events) <= ALLOWED_EVENTS,
            "triggers are limited to push, pull_request and workflow_dispatch")
    require(workflow.get("permissions") == {"contents": "read"},
            "top-level permissions must be exactly contents: read")
    if "pull_request" in events:
        concurrency = workflow.get("concurrency")
        require(isinstance(concurrency, dict) and concurrency.get("cancel-in-progress") == PR_CANCEL
                and "github.ref" in str(concurrency.get("group", "")),
                "pull request runs need a per-ref concurrency group that cancels superseded runs")
        for value in strings(workflow):
            for body in EXPRESSION.findall(value):
                require(not SECRET_EXPRESSION.search(body),
                        "workflows triggered by pull_request must not reference secrets or the token")
    jobs = workflow.get("jobs")
    require(isinstance(jobs, dict) and jobs, "workflow needs at least one job")
    for name, job in jobs.items():
        require(isinstance(job, dict), "job {}: must be a mapping".format(name))
        check_condition(name, job.get("if"))
        require(not FORBIDDEN_JOB_KEYS & set(job),
                "job {}: reusable workflows, secrets, containers, services, environments "
                "and ignored failures are not allowed".format(name))
        require(job.get("permissions", {"contents": "read"}) == {"contents": "read"},
                "job {}: permissions may not exceed contents: read".format(name))
        runner = job.get("runs-on")
        require(isinstance(runner, str) and runner in HOSTED_LABELS,
                "job {}: runs-on must be a literal pinned GitHub-hosted label".format(name))
        require(literal_minutes(job.get("timeout-minutes"), MAX_JOB_MINUTES),
                "job {}: timeout-minutes must be a literal from 1 to {}".format(name, MAX_JOB_MINUTES))
        steps = job.get("steps")
        require(isinstance(steps, list) and steps, "job {}: steps are required".format(name))
        for step in steps:
            check_step(name, step)
        check_pinned_go(name, steps)
    # Version comments are not part of the parsed data; read the raw lines.
    for number, line in enumerate(text.replace("\r\n", "\n").split("\n"), 1):
        match = USES_LINE.match(line)
        if match:
            require(VERSION_COMMENT.search(match[2]) is not None,
                    "line {}: pinned actions need a version comment such as '# v4.4.0'".format(number))


# ---------------------------------------------------------------------------
# Layer 2: the exact reviewed contract of ci.yml.

RUNNER = "ubuntu-24.04"
CHECKOUT = "actions/checkout@11d5960a326750d5838078e36cf38b85af677262"
SETUP_GO = "actions/setup-go@40f1582b2485089dde7abd97c1529aa768e1baff"
SETUP_NODE = "actions/setup-node@49933ea5288caeca8642d1e84afbd3f7d6820020"
GO_VERSION = "1.27.5"
NODE_VERSION = "22.23.3"
SHELL = '/bin/bash --noprofile --norc -p -e -o pipefail {0}'
SUBMITTED_REF = '${{ github.event.pull_request.head.sha || github.sha }}'
HEAVY_IF = "needs.change-scope.outputs.full != 'false'"
GO_TEST_SHARDS = ["1", "2", "3", "4"]
RACE_SHARDS = ["1", "2", "3"]
PYTHON_GROUPS = ["1", "2", "3", "4", "5", "6"]


def after(step):
    # Independent checks keep running after an unrelated failure, but never
    # after cancellation, and never without their own prerequisite.
    return "!cancelled() && steps.{}.outcome == 'success'".format(step)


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
    docs/*|README.md|README.zh-CN.md|README.zh-TW.md|README.ja.md|README.ko.md|AGENTS.md|CLAUDE.md|GEMINI.md|CONTRIBUTING.md|REVIEW.md|SECURITY.md|LICENSE) return 0 ;;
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

OPENSSH_SCRIPT = r'''case "${GITHUB_WORKSPACE:-}" in
  *$'\n'*|*$'\r'*)
    printf 'Cannot check OpenSSH dependencies: GITHUB_WORKSPACE contains a newline or carriage return.\n' >&2
    exit 1
    ;;
  /*) ;;
  *)
    printf 'Cannot check OpenSSH dependencies: GITHUB_WORKSPACE must name an absolute directory.\n' >&2
    exit 1
    ;;
esac
# Suppress the output delimiter; the sentinel preserves path bytes in Bash.
# Append it only on resolver success so printf cannot mask a readlink failure.
if ! workspace=$(/usr/bin/readlink -e -n -- "$GITHUB_WORKSPACE" && printf x); then
  printf 'Cannot check OpenSSH dependencies: GITHUB_WORKSPACE could not be resolved.\n' >&2
  exit 1
fi
workspace=${workspace%x}
case "$workspace" in
  *$'\n'*|*$'\r'*)
    printf 'Cannot check OpenSSH dependencies: resolved GITHUB_WORKSPACE contains a newline or carriage return.\n' >&2
    exit 1
    ;;
esac
if [ ! -d "$workspace" ]; then
  printf 'Cannot check OpenSSH dependencies: GITHUB_WORKSPACE must resolve to an existing directory.\n' >&2
  exit 1
fi
for tool in ssh ssh-keygen; do
  if ! resolved=$(/usr/bin/readlink -e -n -- "/usr/bin/$tool" && printf x); then
    printf 'Missing test dependency: /usr/bin/%s could not be resolved; runner image must provide openssh-client.\n' "$tool" >&2
    exit 1
  fi
  resolved=${resolved%x}
  case "$resolved" in
    *$'\n'*|*$'\r'*)
      printf 'Invalid test dependency: /usr/bin/%s resolves to a path containing a newline or carriage return; runner image must provide openssh-client.\n' "$tool" >&2
      exit 1
      ;;
  esac
  if [ ! -f "$resolved" ] || [ ! -x "$resolved" ]; then
    printf 'Missing or non-executable test dependency: /usr/bin/%s must resolve to an executable regular file; runner image must provide openssh-client.\n' "$tool" >&2
    exit 1
  fi
  case "$resolved" in
    "$workspace"|"${workspace%/}/"*)
      printf 'Invalid test dependency: /usr/bin/%s resolves inside GITHUB_WORKSPACE; runner image must provide openssh-client outside the workspace.\n' "$tool" >&2
      exit 1
      ;;
    /*) ;;
    *)
      printf 'Invalid test dependency: /usr/bin/%s must resolve to an absolute path.\n' "$tool" >&2
      exit 1
      ;;
  esac
done'''


GITLEAKS_SCRIPT = r'''# Download the pinned release and verify it before extracting anything.
version=8.30.1
sha256=551f6fc83ea457d62a0d98237cbad105af8d557003051f41f3e7ca7b3f2470eb
dir=$RUNNER_TEMP/gitleaks
mkdir -p -- "$dir"
curl --fail --silent --show-error --location --proto '=https' --tlsv1.2 --retry 3 \
  --output "$dir/gitleaks.tar.gz" \
  "https://github.com/gitleaks/gitleaks/releases/download/v$version/gitleaks_${version}_linux_x64.tar.gz"
printf '%s  %s\n' "$sha256" "$dir/gitleaks.tar.gz" | sha256sum --check --strict -
tar -xzf "$dir/gitleaks.tar.gz" -C "$dir" gitleaks
[ "$("$dir/gitleaks" version)" = "$version" ]
printf '%s\n' "$dir" >> "$GITHUB_PATH"'''

SCAN_SCRIPT = HISTORY_REFS_SCRIPT + r'''head_id=$(commit_id HEAD) || exit 1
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
gitleaks git --redact --no-banner --log-opts="$range" --gitleaks-ignore-path=.github/workflows/.gitleaksignore .'''

IDENTITY_SCRIPT = HISTORY_REFS_SCRIPT + r'''plain_branch "$BASE_REF" || exit 1
base_id=$(commit_id "refs/remotes/origin/$BASE_REF") || exit 1
head_id=$(commit_id HEAD) || exit 1
range="$base_id..$head_id"
bash scripts/check-commit-identity.sh "$range"'''

PARSER_SCRIPT = '''python3 -m venv "$RUNNER_TEMP/wp9-python"
"$RUNNER_TEMP/wp9-python/bin/python" -m pip install --disable-pip-version-check --only-binary=:all: --require-hashes -r tests/requirements.txt'''

GO_TEST_SCRIPT = r'''umask 022
# Measured package groups. Shards 1-2 split internal/store and cmd/homelab-run-agent
# with complementary top-level test patterns; the last shard runs every package not
# listed here, so a new package is always tested; a listed package must still exist.
groups=(
  'internal/store cmd/homelab-run-agent'
  'internal/store cmd/homelab-run-agent'
  'internal/orchestrator internal/sessionruntime'
)
pattern='.'
case "$SHARD" in
  1) pattern='^.*[A-Ma-m0-4_]$' ;;
  2) pattern='^.*[^A-Ma-m0-4_]$' ;;
  3|4) ;;
  *) exit 1 ;;
esac
module=$(go list -m)
mapfile -t packages < <(go list ./...)
[ "${#packages[@]}" -gt 0 ] || exit 1
listed=' '
for group in "${groups[@]}"; do
  for relative in $group; do
    printf '%s\n' "${packages[@]}" | grep -qxF -- "$module/$relative" || exit 1
    case "$listed" in
      *" $module/$relative "*) ;;
      *) listed+="$module/$relative " ;;
    esac
  done
done
selected=()
if [ "$SHARD" -le "${#groups[@]}" ]; then
  for relative in ${groups[SHARD - 1]}; do
    selected+=("$module/$relative")
  done
else
  for package in "${packages[@]}"; do
    case "$listed" in
      *" $package "*) ;;
      *) selected+=("$package") ;;
    esac
  done
fi
[ "${#selected[@]}" -gt 0 ] || exit 1
go test -vet=off -p 4 -run "$pattern" -count=1 -timeout=25m "${selected[@]}"'''

RACE_SCRIPT = r'''case "$SHARD" in
  1) packages=(./internal/opsmcp); pattern='^.*([A-Pa-p0-4_]|[A-Ma-m]s)$' ;;
  2) packages=(./internal/opsmcp); pattern='^.*([^A-Pa-p0-4_s]|[^A-Ma-m]s)$' ;;
  3) packages=(./cmd/homelab-ops-mcp ./internal/responsesbridge ./cmd/responses-bridge ./internal/evalscore ./cmd/homelab-eval-score); pattern='.' ;;
  *) exit 1 ;;
esac
go test -vet=off -race -run "$pattern" "${packages[@]}" -count=1 -timeout=30m'''

UMASK_PACKAGES = ('./internal/opsmcp ./cmd/homelab-ops-mcp ./internal/responsesbridge '
                  './cmd/responses-bridge ./internal/evalscore ./cmd/homelab-eval-score')

RESULT_SCRIPT = r'''failed=0
check() {
  local name=$1 value=$2 optional=$3
  case "$value" in
    success) return ;;
    skipped) if [ "$optional" = yes ]; then return; fi ;;
  esac
  case "$value" in
    failure) printf '%s: failed\n' "$name" >&2 ;;
    cancelled) printf '%s: cancelled\n' "$name" >&2 ;;
    skipped|'') printf '%s: not started or prerequisite unavailable\n' "$name" >&2 ;;
    *) printf '%s: invalid result\n' "$name" >&2 ;;
  esac
  failed=1
}
for name in CHANGE_SCOPE TREE_HYGIENE WEB_UI; do
  check "$name" "${!name}" no
done
# Only an explicit docs-only decision from a successful scope job lets the
# heavy jobs be skipped; anything else requires all of them to succeed.
optional=no
case "$CHANGE_SCOPE:$FULL" in
  success:true) ;;
  success:false) optional=yes ;;
  *) printf 'FULL: no valid scope decision\n' >&2; failed=1 ;;
esac
for name in GO_BUILD GO_UNIT GO_RACE OFFLINE_CONTRACTS; do
  check "$name" "${!name}" "$optional"
done
[ "$failed" = 0 ]'''


def checkout(submitted=False):
    options = {"persist-credentials": "false"}
    if submitted:
        # History checks read the submitted head with full history; build and
        # test jobs use the default event merge checkout.
        options.update({"ref": SUBMITTED_REF, "fetch-depth": "0"})
    return {"uses": CHECKOUT, "id": "checkout", "timeout-minutes": "5", "with": options}


def policy():
    return {"name": "Verify workflow policy", "id": "policy", "timeout-minutes": "3",
            "shell": SHELL, "run": "/bin/bash -p scripts/check-ci-runner-policy.sh"}


def setup_go():
    return {"uses": SETUP_GO, "id": "go_setup", "timeout-minutes": "5",
            "with": {"go-version": GO_VERSION, "check-latest": "false", "cache": "true",
                     "cache-dependency-path": "go.sum"}}


def openssh():
    return {"name": "Verify system OpenSSH", "id": "openssh", "timeout-minutes": "1",
            "if": after("go_setup"), "shell": SHELL, "run": OPENSSH_SCRIPT}


def parser():
    return {"name": "Install YAML parser", "id": "parser", "timeout-minutes": "3",
            "if": after("policy"), "shell": SHELL, "run": PARSER_SCRIPT}


def heavy(name, timeout, steps, **extra):
    job = {"name": name, "needs": "change-scope", "if": HEAVY_IF, "runs-on": RUNNER,
           "timeout-minutes": timeout, "steps": steps}
    job.update(extra)
    return job


JOB_IDS = ("change-scope", "tree-hygiene", "web-ui", "go-build", "go-unit", "go-race", "offline-contracts")
CI_WORKFLOW = {
    "name": "Verify",
    "on": {"push": {"branches": ["main"]}, "pull_request": None, "workflow_dispatch": None},
    "permissions": {"contents": "read"},
    "concurrency": {
        "group": "${{ github.workflow }}-${{ github.event_name == 'pull_request' && github.ref || github.run_id }}",
        "cancel-in-progress": PR_CANCEL},
    "env": {"GOFLAGS": "-mod=readonly", "GOTOOLCHAIN": "local"},
    "jobs": {
        "change-scope": {
            "name": "Change Scope", "runs-on": RUNNER, "timeout-minutes": "12",
            "outputs": {"full": "${{ steps.decide.outputs.full }}"},
            "steps": [
                checkout(submitted=True), policy(),
                {"name": "Classify change scope", "id": "decide", "timeout-minutes": "3",
                 "env": {"EVENT_NAME": "${{ github.event_name }}", "BASE_REF": "${{ github.base_ref }}"},
                 "shell": SHELL, "run": SCOPE_SCRIPT}]},
        "tree-hygiene": {
            "name": "Tree & Commit Hygiene", "runs-on": RUNNER, "timeout-minutes": "25",
            "steps": [
                checkout(submitted=True), policy(),
                {"name": "Install gitleaks", "id": "scanner", "timeout-minutes": "3",
                 "if": after("policy"), "shell": SHELL, "run": GITLEAKS_SCRIPT},
                {"name": "Scan commit range for secrets", "id": "scan", "timeout-minutes": "5",
                 "if": after("scanner"),
                 "env": {"EVENT_NAME": "${{ github.event_name }}",
                         "PUSH_BEFORE": "${{ github.event.before }}",
                         "BASE_REF": "${{ github.base_ref }}"},
                 "shell": SHELL, "run": SCAN_SCRIPT},
                {"name": "Check public tree hygiene", "id": "hygiene", "timeout-minutes": "3",
                 "if": after("policy"), "shell": SHELL, "run": "bash scripts/check-public-hygiene.sh"},
                {"name": "Check commit identity", "id": "identity", "timeout-minutes": "3",
                 "if": after("policy") + " && github.event_name == 'pull_request'",
                 "env": {"BASE_REF": "${{ github.base_ref }}"},
                 "shell": SHELL, "run": IDENTITY_SCRIPT}]},
        "web-ui": {
            "name": "Web UI & Templates", "runs-on": RUNNER, "timeout-minutes": "35",
            "steps": [
                checkout(), policy(), parser(),
                {"name": "Validate Hermes templates", "id": "profile",
                 "timeout-minutes": "2", "if": after("parser"), "shell": SHELL,
                 "run": '"$RUNNER_TEMP/wp9-python/bin/python" tests/profiles/validate_templates.py'},
                {"uses": SETUP_NODE, "id": "node", "timeout-minutes": "5", "if": after("policy"),
                 "with": {"node-version": NODE_VERSION, "check-latest": "false", "cache": "npm",
                          "cache-dependency-path": "ui/package-lock.json"}},
                {"name": "Install UI dependencies", "id": "ui_dependencies", "timeout-minutes": "5",
                 "if": after("node"), "working-directory": "ui", "shell": SHELL,
                 "run": "npm ci --no-audit --no-fund"},
                {"name": "Run UI tests", "id": "ui_test", "timeout-minutes": "5",
                 "if": after("ui_dependencies"), "working-directory": "ui", "shell": SHELL,
                 "run": "npm test -- --run"},
                {"name": "Build UI bundle", "id": "ui_build", "timeout-minutes": "5",
                 "if": after("ui_dependencies"), "working-directory": "ui", "shell": SHELL,
                 "run": "npm run build"}]},
        "go-build": heavy("Go Build & Vet", "45", [
            checkout(), policy(), setup_go(), openssh(),
            {"name": "Compile Go packages", "id": "go_build", "timeout-minutes": "8", "if": after("openssh"),
             "shell": SHELL, "run": "go build ./..."},
            {"name": "Vet Go packages", "id": "go_vet", "timeout-minutes": "8", "if": after("openssh"),
             "shell": SHELL, "run": "go vet ./..."},
            {"name": "Run strict-umask package tests", "id": "go_umask", "timeout-minutes": "12",
             "if": after("openssh"), "shell": SHELL,
             "run": "umask 077\ngo test " + UMASK_PACKAGES + " -count=1 -timeout=10m"}]),
        "go-unit": heavy("Go Unit Suite (${{ matrix.shard }}/4)", "45", [
            checkout(), policy(), setup_go(), openssh(),
            {"name": "Run Go unit shard", "id": "go_test", "timeout-minutes": "30",
             "if": after("openssh"), "env": {"SHARD": "${{ matrix.shard }}"}, "shell": SHELL,
             "run": GO_TEST_SCRIPT}],
            strategy={"fail-fast": "false", "matrix": {"shard": GO_TEST_SHARDS}}),
        "go-race": heavy("Go Race Suite (${{ matrix.shard }}/3)", "50", [
            checkout(), policy(), setup_go(), openssh(),
            {"name": "Run Go race shard", "id": "race", "timeout-minutes": "35",
             "if": after("openssh"), "env": {"SHARD": "${{ matrix.shard }}"}, "shell": SHELL,
             "run": RACE_SCRIPT}],
            strategy={"fail-fast": "false", "matrix": {"shard": RACE_SHARDS}}),
        "offline-contracts": heavy("Offline Contracts (${{ matrix.group }}/6)", "60", [
            checkout(), policy(), setup_go(), parser(),
            {"name": "Run offline contract group", "id": "python_contracts", "timeout-minutes": "40",
             "if": after("parser"), "env": {"GROUP": "${{ matrix.group }}"}, "shell": SHELL,
             "run": '"$RUNNER_TEMP/wp9-python/bin/python" scripts/run-python-contracts.py --group "$GROUP"'}],
            strategy={"fail-fast": "false", "matrix": {"group": PYTHON_GROUPS}}),
        "merge-gate": {
            # The single required status check. It never needs a checkout.
            "name": "Merge Gate", "needs": list(JOB_IDS), "if": "always()",
            "runs-on": RUNNER, "timeout-minutes": "5",
            "steps": [{"name": "Verify all required jobs", "id": "result", "timeout-minutes": "1",
                       "shell": SHELL,
                       "env": {"CHANGE_SCOPE": "${{ needs.change-scope.result }}",
                               "FULL": "${{ needs.change-scope.outputs.full }}",
                               "TREE_HYGIENE": "${{ needs.tree-hygiene.result }}",
                               "WEB_UI": "${{ needs.web-ui.result }}",
                               "GO_BUILD": "${{ needs.go-build.result }}",
                               "GO_UNIT": "${{ needs.go-unit.result }}",
                               "GO_RACE": "${{ needs.go-race.result }}",
                               "OFFLINE_CONTRACTS": "${{ needs.offline-contracts.result }}"},
                       "run": RESULT_SCRIPT}]},
    },
}

UNSAFE_ENV = frozenset({"SHELLOPTS", "BASHOPTS", "BASH_ENV", "ENV", "PS4",
                        "PROMPT_COMMAND", "IFS", "LD_PRELOAD", "LD_LIBRARY_PATH"})


def normalized(workflow):
    """Copy the parsed workflow with literal run scripts stripped of edge whitespace."""
    if isinstance(workflow, dict):
        result = {}
        for key, value in workflow.items():
            if key == "run" and isinstance(value, str):
                # The reader preserves block newlines; folded run blocks have
                # different shell semantics (a comment can swallow validation).
                require(getattr(value, "style", None) != ">", "folded run scripts are unsupported")
                result[key] = value.strip()
            else:
                result[key] = normalized(value)
        return result
    if isinstance(workflow, list):
        return [normalized(value) for value in workflow]
    return workflow


def check(workflow, text=None):
    """Check one parsed CI workflow against both layers.

    Without the raw text, comments cannot be inspected: the self-hosted label
    rule then covers every key and value, and version comments are skipped.
    check_file always supplies the text.
    """
    check_run_scripts(workflow)
    if text is None:
        names = []
        def collect(value):
            if isinstance(value, dict):
                for key, child in value.items():
                    names.append(str(key))
                    collect(child)
            elif isinstance(value, list):
                for child in value:
                    collect(child)
            else:
                names.append(str(value))
        collect(workflow)
        require("self-hosted" not in "\n".join(names).lower(),
                "workflows must not name a self-hosted runner")
        check_invariants(workflow, "")
    else:
        check_invariants(workflow, text)
    # Exact equality covers expressions as well as commands; no submitted
    # expression, environment value, new step or job can escape this pin.
    require(normalized(workflow) == normalized(CI_WORKFLOW),
            "verify.yml must match the reviewed workflow contract in scripts/check-ci-runner-policy.py")


# Test dependency inventory: one exact, hash-pinned line.
REQUIREMENTS = ("PyYAML==6.0.3"
                " --hash=sha256:ba1cc08a7ccde2d2ec775841541641e4548226580ab850948cbfda66a1befcdc"
                " --hash=sha256:0f29edc409a6392443abf94b9cf89ce99889a1dd5376d94316ae5145dfedd5d6"
                " --hash=sha256:c458b6d084f9b935061bc36216e8a69a7e293a2f1e68bf956dcd9e6cbcd143f5"
                " --hash=sha256:d76623373421df22fb4cf8817020cbb7ef15c725b9d5e45f17e189bfc384190f")


def check_requirements(path):
    # A dependency addition/version change needs the same policy review as a job.
    lines = [line.strip() for line in Path(path).read_text().splitlines()
             if line.strip() and not line.lstrip().startswith("#")]
    require(lines == [REQUIREMENTS], "test dependencies must match the exact reviewed, hash-pinned parser")


def parse_file(path):
    # lstat rejects links, directories and FIFOs before read_bytes can follow or
    # block on them. Do not filter the inventory by suffix or regular-file type.
    require(stat.S_ISREG(path.lstat().st_mode), "workflow must be a regular file, not a symlink")
    text = path.read_bytes().decode("utf-8")
    reader = BlockYAML(text)
    workflow = reader.block()
    require(reader.peek() is None, "unsupported trailing YAML document")
    return workflow, text


def check_file(path):
    workflow, text = parse_file(path)
    check(workflow, text)


# Hash pins the complete launcher: selection, grouping, concurrency,
# environment, waiting and failure propagation need the same review as ci.yml.
PYTHON_CONTRACTS_SHA256 = 'd6a8b7336e4d91e32d836cfd6183a491a538ec2af4542716c4310fa14b1d2793'


def check_python_contracts(root):
    import ast
    from collections import Counter
    path = root / 'scripts/run-python-contracts.py'
    require(stat.S_ISREG(path.lstat().st_mode), 'contract runner must be a regular file')
    source = path.read_bytes()
    require(hashlib.sha256(source).hexdigest() == PYTHON_CONTRACTS_SHA256,
            'contract runner must match the reviewed execution contract')
    # Parse literal data only; never execute submitted helper code in the checker.
    literals = {node.targets[0].id: ast.literal_eval(node.value)
                for node in ast.parse(source).body if isinstance(node, ast.Assign)
                and isinstance(node.targets[0], ast.Name)
                and node.targets[0].id in ('CI_SHARDS', 'PROVISIONING_SHARDS', 'SUITE_MODULES', 'CI_GROUPS')}
    groups = literals['CI_SHARDS']
    prov_groups = literals['PROVISIONING_SHARDS']
    inventories = {'ci': tuple(name for group in groups for name in group),
                   'provisioning': tuple(name for group in prov_groups for name in group),
                   **literals['SUITE_MODULES']}
    require(set(inventories) == {'ci', 'profiles', 'provisioning', 'contracts'},
            'contract suite inventory is incomplete')
    require(bool(groups) and all(groups), 'CI partition must contain nonempty shards')
    require(bool(prov_groups) and all(prov_groups), 'provisioning partition must contain nonempty shards')
    for suite, names in inventories.items():
        modules = [name.replace('.', '/') + '.py' for name in names]
        directory = root / 'tests' / suite
        discovered = {str(p.relative_to(directory)) for p in directory.rglob('test*.py')}
        require(bool(discovered) and all(count == 1 for count in Counter(modules).values())
                and set(modules) == discovered,
                f'{suite} inventory must cover every test module exactly once')
    # The workflow matrix names exactly the runner's hosted task groups.
    require([str(i + 1) for i in range(len(literals['CI_GROUPS']))] == PYTHON_GROUPS,
            'workflow contract groups must match the contract runner groups')


WORKFLOW_FILE = "verify.yml"
# The scanner's exact-fingerprint ignore list is the only non-workflow entry.
WORKFLOW_METADATA = ".gitleaksignore"

# Mode for .github/workflows. It is "hosted" in this repository and must stay
# so: a public repository must never route a job to a self-hosted runner. Only
# a PRIVATE repository that enables deploy/runner/workflows changes this one
# reviewed line to "self-hosted" (see the README beside those workflows).
ACTIVE_WORKFLOW_MODE = "hosted"

# Preserved self-hosted workflows, checked against the contracts they ran under.
SELF_HOSTED_DIRECTORY = ("deploy", "runner", "workflows")
SELF_HOSTED_FILES = {"ci.yml": "CI", "runner-reset-acceptance.yml": "Runner reset acceptance"}
SELF_HOSTED_README = "README.md"


def self_hosted_contracts():
    import types
    path = Path(__file__).resolve().parent / "check-ci-runner-policy-self-hosted.py"
    require(stat.S_ISREG(path.lstat().st_mode), "self-hosted contract module must be a regular file")
    # Compile directly: an import would write bytecode into the checkout.
    module = types.ModuleType("ci_policy_self_hosted")
    exec(compile(path.read_bytes(), str(path), "exec"), module.__dict__)
    module.PolicyError = PolicyError
    return module


def check_self_hosted(workflow, name="ci.yml"):
    """Check one parsed preserved workflow; its filename selects the contract."""
    require(isinstance(workflow, dict) and workflow.get("name") == SELF_HOSTED_FILES.get(name, "CI"),
            "workflow filename must select its own reviewed contract")
    # The preserved contracts compare conditions as tokens, which ignores a
    # final line break; check the raw scalars first.
    check_conditions(workflow)
    self_hosted_contracts().check(workflow)


def check_self_hosted_file(path):
    workflow, _ = parse_file(path)
    check_self_hosted(workflow, path.name)


def check_directory(directory, required, optional, check_one):
    require(not directory.is_symlink(), "workflow directory symlinks are unsupported")
    files = {p.name: p for p in directory.iterdir()}
    require(set(required) <= set(files) <= set(required) | set(optional),
            "unreviewed workflow file: the inventory is exactly " + ", ".join(sorted(required)))
    require(all(stat.S_ISREG(p.lstat().st_mode) for p in files.values()),
            "workflow inventory entries must be regular files, not symlinks")
    for name in sorted(required):
        check_one(files[name])


def check_path(path, self_hosted=False):
    root = Path(__file__).resolve().parents[1]
    check_requirements(root / "tests/requirements.txt")
    check_python_contracts(root)
    path = Path(path)
    in_github = path.parent.name == "workflows" and path.parent.parent.name == ".github"
    if in_github:
        require(not path.parent.parent.is_symlink(), "workflow parent symlinks are unsupported")
        self_hosted = self_hosted or ACTIVE_WORKFLOW_MODE == "self-hosted"
    if self_hosted:
        check_self_hosted_file(path)
        if path.parent.name == "workflows":
            optional = {WORKFLOW_METADATA} if in_github else {SELF_HOSTED_README}
            check_directory(path.parent, SELF_HOSTED_FILES, optional, check_self_hosted_file)
        return
    check_file(path)
    if in_github:
        check_directory(path.parent, {WORKFLOW_FILE}, {WORKFLOW_METADATA}, check_file)
        # The preserved self-hosted files travel with the hosted workflow.
        preserved = path.parent.parent.parent.joinpath(*SELF_HOSTED_DIRECTORY)
        if preserved.exists() or preserved.is_symlink():
            check_directory(preserved, SELF_HOSTED_FILES, {SELF_HOSTED_README}, check_self_hosted_file)


def main():
    try:
        # The executable wrapper and CI shell use Bash -p so inherited noexec
        # and BASH_ENV cannot suppress this check before Python starts. Do not
        # print values: even a rejected environment may contain sensitive data.
        require(not (UNSAFE_ENV & set(os.environ)), "unsafe inherited environment")
        arguments = sys.argv[1:]
        self_hosted = arguments[:1] == ["--self-hosted"]
        arguments = arguments[1:] if self_hosted else arguments
        require(len(arguments) == 1, "expected [--self-hosted] and one workflow path")
        check_path(arguments[0], self_hosted)
    except (OSError, UnicodeError, PolicyError, RecursionError) as error:
        print("FAIL: CI runner policy: {}".format(error), file=sys.stderr)
        return 1
    print("CI runner policy: OK")
    return 0


if __name__ == "__main__":
    sys.exit(main())
