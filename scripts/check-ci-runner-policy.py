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


# Exact labels only: new labels require deliberate policy review. An arbitrary
# custom runner name, expression or runner group is self-hosted-capable.
HOSTED = {
    "ubuntu-latest", "ubuntu-22.04", "ubuntu-24.04",
    "windows-latest", "windows-2022", "windows-2025",
    "macos-latest", "macos-14", "macos-15",
}
EVENTS = {"push", "pull_request", "workflow_dispatch", "workflow_call"}
ROOT_KEYS = {"name", "run-name", "on", "permissions", "env", "defaults", "concurrency", "jobs"}
JOB_KEYS = {
    "name", "needs", "if", "runs-on", "permissions", "environment", "concurrency",
    "outputs", "env", "defaults", "steps", "timeout-minutes", "continue-on-error",
    "strategy", "container", "services", "uses", "with", "secrets",
}
GUARD = (
    r"github\.event_name\s*!=\s*'pull_request'\s*\|\|\s*"
    r"github\.event\.pull_request\.head\.repo\.full_name\s*==\s*github\.repository"
)


def guarded(value):
    if not isinstance(value, Scalar):
        return False
    value = value.strip()
    if value.startswith("${{") and value.endswith("}}"):
        value = value[3:-2].strip()
    return re.fullmatch(r"(?:" + GUARD + r"|(?:false\s*&&\s*)?\(\s*" + GUARD + r"\s*\))", value) is not None


def hosted(runner):
    grouped = False
    if isinstance(runner, dict):
        if "labels" not in runner or set(runner) - {"labels", "group"}:
            raise PolicyError("runs-on mapping requires labels and optional group only")
        grouped = "group" in runner
        if grouped and (not isinstance(runner["group"], Scalar) or not runner["group"]):
            raise PolicyError("runs-on group must be a nonempty scalar")
        runner = runner["labels"]
    labels = runner if isinstance(runner, list) else [runner]
    if not labels or any(not isinstance(label, Scalar) or not label for label in labels):
        raise PolicyError("runs-on requires a nonempty scalar or list of labels")
    return not grouped and all(label.plain and label in HOSTED for label in labels)


def check(workflow):
    if not isinstance(workflow, dict) or set(workflow) - ROOT_KEYS:
        raise PolicyError("unsupported workflow mapping or top-level key")
    if "on" in workflow:
        events = workflow["on"]
        if isinstance(events, dict):
            events = list(events)
        elif isinstance(events, Scalar):
            events = [events]
        if not isinstance(events, list) or not events or any(
            not isinstance(event, str) or event not in EVENTS for event in events
        ):
            raise PolicyError("unsupported trigger; only push, pull_request, workflow_dispatch and workflow_call are allowlisted (never pull_request_target or workflow_run)")
    jobs = workflow.get("jobs")
    if not isinstance(jobs, dict) or not jobs:
        raise PolicyError("no block-mapped CI jobs found")
    for job, fields in jobs.items():
        if not isinstance(fields, dict) or set(fields) - JOB_KEYS:
            raise PolicyError("job {}: unsupported job mapping or field".format(job))
        if ("runs-on" in fields) == ("uses" in fields):
            raise PolicyError("job {}: require exactly one of runs-on or reusable uses".format(job))
        if "uses" in fields:
            if not isinstance(fields["uses"], Scalar) or not fields["uses"]:
                raise PolicyError("job {}: reusable uses must be a nonempty scalar".format(job))
            needs_guard = True
        else:
            needs_guard = not hosted(fields["runs-on"])
        if needs_guard and not guarded(fields.get("if")):
            raise PolicyError("job {}: self-hosted-capable routing needs the explicit fork guard".format(job))


def main():
    try:
        reader = BlockYAML(Path(sys.argv[1]).read_bytes().decode("utf-8"))
        workflow = reader.block()
        if reader.peek() is not None:
            raise PolicyError("unsupported trailing YAML document")
        check(workflow)
    except (OSError, UnicodeError, PolicyError, RecursionError) as error:
        print("FAIL: CI runner policy: {}".format(error), file=sys.stderr)
        return 1
    print("CI runner policy: OK")
    return 0


if __name__ == "__main__":
    sys.exit(main())
