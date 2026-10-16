#!/usr/bin/env python3
"""Fail-closed reader for the block YAML subset used by ci.yml.

No third-party YAML package is guaranteed on the self-hosted CI runner. This is
intentionally NOT a general YAML parser: two-space block mappings/sequences,
plain keys, single-line scalars, simple flow lists and block scalars only.
Quoted keys, escapes, flow mappings, tags, anchors, aliases, merge keys,
duplicate keys and multiline plain/quoted scalars are rejected, even if guarded.
Read the whole document so unsupported syntax cannot hide a job or trigger.
"""

import re
import sys
from pathlib import Path


class PolicyError(ValueError):
    pass


class Scalar(str):
    def __new__(cls, value, plain=False):
        result = super().__new__(cls, value)
        result.plain = plain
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
            return Scalar("\n".join(content))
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
DEFERRED_GUARD = "false && (" + TRUST_GUARD + ")"
ACTIONS = {
    "actions/checkout@11d5960a326750d5838078e36cf38b85af677262",
    "actions/setup-go@40f1582b2485089dde7abd97c1529aa768e1baff",
    "actions/setup-node@49933ea5288caeca8642d1e84afbd3f7d6820020",
}
ROOT_KEYS = {"name", "on", "permissions", "concurrency", "jobs"}
JOB_KEYS = {"name", "needs", "if", "runs-on", "permissions", "env", "defaults",
            "steps", "timeout-minutes", "strategy"}
STEP_KEYS = {"name", "uses", "with", "run", "shell", "env", "if"}
JOB_NAMES = {
    "go": "Go build, vet and test",
    "ui": "UI test and build",
    "secrets": "Secret scan and public hygiene",
    "race-packages": "Go race detector packages (${{ matrix.scope }})",
    "race": "Go race detector (store and session runtime)",
}
WORKERS = set(JOB_NAMES)
RUNNERS = (["self-hosted", "Linux", "X64"], ["self-hosted", "homelab-selfhosted"])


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
        match = re.match(r"\s*('(?:[^']|'')*'|[A-Za-z_][A-Za-z0-9_.-]*|&&|\|\||==|[(),])", value)
        require(match is not None, "unsupported expression syntax")
        tokens.append(match[1])
        value = value[match.end():].lstrip()
    return tokens


def guarded(value, deferred=False):
    return expression(value) == expression(DEFERRED_GUARD if deferred else TRUST_GUARD)


def strings(value):
    if isinstance(value, dict):
        for child in value.values():
            yield from strings(child)
    elif isinstance(value, list):
        for child in value:
            yield from strings(child)
    elif isinstance(value, str):
        yield value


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
    steps = fields.get("steps")
    require(isinstance(steps, list) and steps, "job {}: missing steps".format(job))
    checkouts = 0
    if job != "race":
        require(isinstance(steps[0], dict) and steps[0].get("uses") ==
                "actions/checkout@11d5960a326750d5838078e36cf38b85af677262",
                "checkout must be first: never validate or execute a stale workspace")
    if job == "race":
        require(fields.get("needs") == "race-packages" and steps == [{
            "name": "Require every race suite to succeed",
            "env": {"RACE_RESULT": "${{ needs.race-packages.result }}"},
            "run": 'test "$RACE_RESULT" = success',
        }], "race result must require literal success, never skipped/cancelled/missing")
    if "defaults" in fields:
        require(job == "ui" and fields["defaults"] == {"run": {"working-directory": "ui"}},
                "unreviewed inherited shell or working directory")
    if job == "secrets":
        require(sum(step.get("run") == "bash scripts/check-ci-runner-policy.sh"
                    for step in steps if isinstance(step, dict)) == 1,
                "secret scan job must invoke the shared CI policy checker exactly once")
    for step in steps:
        require(isinstance(step, dict) and set(step) <= STEP_KEYS, "unsupported step fields")
        require(("run" in step) != ("uses" in step), "step needs exactly one run or uses")
        if "if" in step:
            require(job == "secrets" and step.get("name") == "Check pull request commit identity" and
                    expression(step["if"]) == expression("github.event_name == 'pull_request'") and
                    step.get("run") == 'bash scripts/check-commit-identity.sh "origin/$BASE_REF..HEAD"',
                    "unreviewed step condition could skip a required check")
        if "run" in step:
            require(isinstance(step["run"], str) and "${{" not in step["run"],
                    "run must be literal shell; pass event data via env")
            require("with" not in step, "run cannot have action inputs")
            require(step.get("shell", "bash") == "bash", "unreviewed shell")
            continue
        action = step["uses"]
        require(isinstance(action, str) and action in ACTIONS,
                "uses must be an exact allowlisted action SHA; reusable/local/container actions are refused")
        require("if" not in step and "shell" not in step, "actions cannot be conditionally skipped")
        inputs = step.get("with", {})
        require(isinstance(inputs, dict), "action inputs must be a mapping")
        if action.startswith("actions/checkout@"):
            checkouts += 1
            require(set(inputs) <= {"persist-credentials", "ref", "fetch-depth"} and
                    inputs.get("persist-credentials") == "false", "checkout must disable persisted credentials")
            if "ref" in inputs:
                require(job == "secrets" and inputs["ref"] == "${{ github.event.pull_request.head.sha || github.sha }}",
                        "unreviewed checkout ref")
            if "fetch-depth" in inputs:
                require(job == "secrets" and inputs["fetch-depth"] == "0", "unreviewed checkout depth")
        elif action.startswith("actions/setup-go@"):
            require(set(inputs) <= {"go-version", "cache"}, "unreviewed setup-go inputs")
        else:
            require(set(inputs) <= {"node-version", "cache", "cache-dependency-path"}, "unreviewed setup-node inputs")
    require(checkouts == (0 if job == "race" else 1), "each code job requires exactly one reviewed checkout")


def check(workflow):
    require(isinstance(workflow, dict) and not set(workflow) - ROOT_KEYS, "unsupported workflow mapping")
    require(workflow.get("permissions") == {"contents": "read"}, "workflow needs only contents: read")
    events = workflow.get("on")
    require(events == {"push": {"branches": ["main"]}, "pull_request": None, "workflow_dispatch": None},
            "triggers must be main push, pull_request and workflow_dispatch only; no filters or chaining")
    approved_expressions = [expression(value) for value in (
        TRUST_GUARD, DEFERRED_GUARD, "github.workflow", "github.ref",
        "github.event_name", "github.event.before", "github.base_ref",
        "github.event.pull_request.head.sha || github.sha", "matrix.scope",
        "matrix.packages", "matrix.runner", "needs.race-packages.result",
    )]
    for text in strings(workflow):
        # Reject unreviewed expressions instead of trying to blacklist secret
        # spellings, context dumps, parentheses and alternate property syntax.
        for value in re.findall(r"\$\{\{(.*?)\}\}", text, flags=re.S):
            require(expression(value) in approved_expressions, "unreviewed Actions expression or credential context")
        require("${{" not in re.sub(r"\$\{\{.*?\}\}", "", text, flags=re.S), "unterminated Actions expression")
    jobs = workflow.get("jobs")
    require(isinstance(jobs, dict) and set(jobs) == WORKERS,
            "job inventory changed: every job needs explicit policy coverage")
    for job, fields in jobs.items():
        require(isinstance(fields, dict) and not set(fields) - JOB_KEYS, "unsupported job mapping or fields")
        require(fields.get("permissions", {"contents": "read"}) == {"contents": "read"}, "job permissions must be contents: read")
        require(guarded(fields.get("if"), deferred=job in {"race", "race-packages"}),
                "job {}: missing exact trusted actor, rerun actor, same-repo OWNER and event guards".format(job))
        require(fields.get("name") == JOB_NAMES[job], "job name changed: preserve existing check names")
        runner_choices(fields)
        check_steps(job, fields)


def check_path(path):
    path = Path(path)
    require(not path.is_symlink(), "workflow symlinks are unsupported")
    reader = BlockYAML(path.read_bytes().decode("utf-8"))
    workflow = reader.block()
    require(reader.peek() is None, "unsupported trailing YAML document")
    check(workflow)
    # A second workflow could reach the runner without passing this checker.
    if path.name == "ci.yml" and path.parent.name == "workflows":
        files = {p.name for p in path.parent.iterdir() if p.suffix.lower() in {".yml", ".yaml"}}
        require(files == {"ci.yml"}, "unreviewed workflow file: inventory must contain only ci.yml")


def main():
    try:
        require(len(sys.argv) == 2, "expected one workflow path")
        check_path(sys.argv[1])
    except (OSError, UnicodeError, PolicyError, RecursionError) as error:
        print("FAIL: CI runner policy: {}".format(error), file=sys.stderr)
        return 1
    print("CI runner policy: OK")
    return 0


if __name__ == "__main__":
    sys.exit(main())
