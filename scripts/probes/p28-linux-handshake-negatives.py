#!/usr/bin/env python3
"""P28-T2 negative tests for the handshake probe (synthetic fixtures only).

Builds stub App Server executables that speak newline-delimited JSON-RPC
over stdio with adversarial behavior, runs
p28-linux-appserver-handshake.py against each via --executable, and asserts
the expected fail-closed probe exit code and evidence fields.

No real CLI, credential, network, or product surface is involved. Every
account/thread value here is a synthetic fixture string.
"""

import json
import os
import subprocess
import sys
import tempfile

PROBE = os.path.join(os.path.dirname(os.path.abspath(__file__)),
                     "p28-linux-appserver-handshake.py")

STUB_PREAMBLE = """\
import json, os, sys, time
BEHAVIOR = %r
def reply(mid, result=None, error=None, force_error_key=False):
    msg = {"jsonrpc": "2.0", "id": mid}
    if result is not None:
        msg["result"] = result
    if error is not None or force_error_key:
        msg["error"] = error
    sys.stdout.write(json.dumps(msg) + "\\n")
    sys.stdout.flush()
def init_result():
    if BEHAVIOR == "wrong-home":
        return {"codexHome": "/elsewhere-fixture"}
    if BEHAVIOR == "contradictory-init":
        return None
    return {"codexHome": os.environ.get("CODEX_HOME", "")}
def account_result():
    if BEHAVIOR == "missing-account":
        return {}
    if BEHAVIOR == "account-present":
        return {"account": {"fixture": True}, "requiresOpenaiAuth": False}
    return {"account": None, "requiresOpenaiAuth": False}
def list_result():
    if BEHAVIOR == "nonterminal-page":
        return {"data": [], "nextCursor": "more-fixture"}
    return {"data": [], "nextCursor": None}
def init_result_for_contradiction():
    return {"codexHome": os.environ.get("CODEX_HOME", "")}
for line in sys.stdin:
    try:
        req = json.loads(line)
    except json.JSONDecodeError:
        continue
    if not isinstance(req, dict) or "id" not in req:
        continue
    method = req.get("method")
    if method == "initialize":
        if BEHAVIOR == "contradictory-init":
            reply(req["id"], result=init_result_for_contradiction(),
                  error={"code": -32603, "message": "fixture"})
        elif BEHAVIOR == "error-null-init":
            reply(req["id"], result=init_result(), error=None,
                  force_error_key=True)
        elif BEHAVIOR == "bool-id-init":
            sys.stdout.write(json.dumps(
                {"jsonrpc": "2.0", "id": True,
                 "result": init_result()}) + "\\n")
            sys.stdout.flush()
        else:
            reply(req["id"], result=init_result())
    elif method == "account/read":
        if BEHAVIOR == "string-code":
            reply(req["id"], error={"code": "MARKER-STRING-CODE",
                                    "message": "fixture"})
        elif BEHAVIOR == "object-code":
            reply(req["id"], error={"code": {"marker": "MARKER-OBJECT-CODE"},
                                    "message": "fixture"})
        else:
            reply(req["id"], result=account_result())
    elif method == "thread/list":
        reply(req["id"], result=list_result())
    else:
        reply(req["id"], error={"code": -32601, "message": "fixture"})
"""

# Behaviors needing a preamble variant: the loop above references
# init_result_for_contradiction before its definition; define it early by
# appending instead. Simpler: keep one template and handle exit below.
STUB_TAIL = """\
if BEHAVIOR == "exit-seven":
    sys.exit(7)
if BEHAVIOR == "eof-hang":
    time.sleep(120)
"""


def write_stub(directory: str, behavior: str) -> str:
    path = os.path.join(directory, "stub-" + behavior)
    with open(path, "w", encoding="utf-8") as handle:
        handle.write("#!/usr/bin/env python3\n")
        handle.write(STUB_PREAMBLE % behavior)
        handle.write(STUB_TAIL)
    os.chmod(path, 0o700)
    return path


def run_probe(stub: str):
    completed = subprocess.run(
        [sys.executable, PROBE, "--executable", stub, "--timeout", "5"],
        capture_output=True, text=True, timeout=120,
    )
    try:
        evidence = json.loads(completed.stdout)
    except json.JSONDecodeError:
        evidence = {"unparseable_stdout": True}
    return completed.returncode, evidence, completed.stdout


CASES = [
    # (name, stub behavior, expected exit, evidence predicate)
    ("ok-control", "ok", 0,
     lambda e: e.get("thread_list_outcome") == "complete"
     and e.get("child_exit") == 0 and not e.get("child_killed")),
    ("missing-account-field", "missing-account", 1,
     lambda e: e.get("account_outcome") == "malformed-result"),
    ("contradictory-initialize", "contradictory-init", 1,
     lambda e: not e.get("initialize_ok")),
    ("exit-seven", "exit-seven", 1,
     lambda e: e.get("child_exit") == 7),
    ("eof-hang-killed", "eof-hang", 1,
     lambda e: e.get("child_killed") is True),
    ("nonterminal-page", "nonterminal-page", 1,
     lambda e: e.get("thread_list_outcome") == "incomplete"),
    ("wrong-home", "wrong-home", 1,
     lambda e: not e.get("codex_home_isolated")),
    ("account-present", "account-present", 1,
     lambda e: e.get("account_outcome") == "account-present"),
    ("error-null-envelope", "error-null-init", 1,
     lambda e: not e.get("initialize_ok")),
    ("bool-id-envelope", "bool-id-init", 1,
     lambda e: not e.get("initialize_ok")),
    ("string-error-code", "string-code", 1,
     lambda e: e.get("account_outcome") == "rpc-error"
     and "MARKER-STRING-CODE" not in json.dumps(e, sort_keys=True)),
    ("object-error-code", "object-code", 1,
     lambda e: e.get("account_outcome") == "rpc-error"
     and "MARKER-OBJECT-CODE" not in json.dumps(e, sort_keys=True)),
]


def main() -> int:
    failures = []
    with tempfile.TemporaryDirectory(prefix="p28-neg-") as workspace:
        for name, behavior, want_exit, predicate in CASES:
            stub = write_stub(workspace, behavior)
            try:
                got_exit, evidence, stdout = run_probe(stub)
            except subprocess.TimeoutExpired:
                print("FAIL %-24s probe hung" % name)
                failures.append(name)
                continue
            ok = got_exit == want_exit and predicate(evidence)
            print("%s %-24s exit=%d (want %d)" % ("PASS" if ok else "FAIL",
                                                 name, got_exit, want_exit))
            if not ok:
                failures.append(name)
                print("  evidence: %s" % json.dumps(evidence, sort_keys=True))
    if failures:
        print("FAILURES: %s" % ", ".join(failures))
        return 1
    print("All %d negative cases behaved as expected." % len(CASES))
    return 0


if __name__ == "__main__":
    sys.exit(main())
