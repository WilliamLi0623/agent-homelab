#!/usr/bin/env python3
"""P28-T2 bounded native Linux App Server handshake probe.

Spawns the installed Codex CLI App Server over stdio inside a fresh,
credential-free temporary CODEX_HOME (and an isolated HOME) and observes
only:
  1. `initialize` + `initialized` handshake (stdio held open),
  2. unauthenticated `account/read` shape (expect logged-out, no values kept),
  3. unauthenticated `thread/list` shape, followed through bounded pages
     (no thread is started or resumed).

Isolation guard: the probe invokes the native CLI binary directly, never a
profile wrapper that overrides CODEX_HOME. The `initialize` result's
reported codexHome must equal the temporary home; any mismatch aborts the
probe (child killed and reaped) with a nonzero exit.

Strictness (fail-closed): a reply carrying an `error` member is never
accepted as success; success requires a result object with every expected
field present (`account` explicitly null for logged-out,
`requiresOpenaiAuth` a boolean, thread `data` an array with a terminal
cursor). A nonterminal thread cursor is followed for at most MAX_PAGES
pages; exceeding the bound fails. A clean result additionally requires
child exit 0 with no forced kill — reaping a failed/hung child is reported
but does not pass.

No login, device-code flow, thread/start, model turn, credential copy, or
network mutation is performed. The child is always reaped; both temporary
homes are always removed. Stdout is a single JSON evidence object with
booleans, counts, exit codes, and timings only -- never account identifiers.
"""

import argparse
import json
import os
import queue
import shutil
import subprocess
import sys
import tempfile
import threading
import time

KEEP_ENV_KEYS = {"PATH", "TZ", "TERM", "LANG", "LC_ALL", "LC_CTYPE"}

# The native binary behind this host's profile wrappers. The wrappers force
# HOME and CODEX_HOME to a product profile home, so they must not be used
# for credential-free probes.
DEFAULT_EXECUTABLE = "/opt/agent-tools/bin/codex"

MAX_PAGES = 10


def scrubbed_env(codex_home: str, home: str) -> dict:
    env = {k: v for k, v in os.environ.items() if k in KEEP_ENV_KEYS}
    env["CODEX_HOME"] = codex_home
    env["HOME"] = home
    return env


def send(proc: subprocess.Popen, message: dict) -> None:
    proc.stdin.write((json.dumps(message) + "\n").encode())
    proc.stdin.flush()


def reader_loop(proc: subprocess.Popen, out: queue.Queue) -> None:
    try:
        for line in proc.stdout:
            out.put(line.decode("utf-8", "replace"))
    except Exception as exc:  # noqa: BLE001 - evidence only
        out.put(json.dumps({"probe_reader_error": str(type(exc).__name__)}))
    finally:
        out.put(None)


def is_terminal_cursor(value) -> bool:
    return value is None or value == ""


def error_evidence(error) -> dict:
    """Fixed-vocabulary evidence for a rejected error envelope.

    Only a validated integer code is retained; any other code shape yields
    a fixed classification so arbitrary server values never reach stdout.
    """
    evidence = {"rpc_error": "error-envelope"}
    if isinstance(error, dict):
        code = error.get("code")
        if type(code) is int:
            evidence["rpc_error_code"] = code
    return evidence


class Session:
    def __init__(self, proc: subprocess.Popen, timeout: float):
        self.proc = proc
        self.timeout = timeout
        self.lines: queue.Queue = queue.Queue()
        self.notifications: list = []
        reader = threading.Thread(
            target=reader_loop, args=(proc, self.lines), daemon=True
        )
        reader.start()

    def call(self, call_id: int, method: str, params: dict):
        """Send one call; return (ok, result_or_error_code).

        ok is True only for an unambiguous success envelope: a reply with
        the matching id, no error member, and a result object.
        """
        send(self.proc, {
            "jsonrpc": "2.0", "id": call_id, "method": method, "params": params,
        })
        deadline = time.monotonic() + self.timeout
        while time.monotonic() < deadline:
            try:
                line = self.lines.get(timeout=max(0.1, deadline - time.monotonic()))
            except queue.Empty:
                break
            if line is None:
                break
            try:
                message = json.loads(line)
            except json.JSONDecodeError:
                continue
            if not isinstance(message, dict):
                continue
            reply_id = message.get("id")
            # bool is an int subclass in Python: exclude it explicitly so a
            # boolean id can never match an integer request id.
            if type(reply_id) is not int or reply_id != call_id:
                if "method" in message and "id" not in message:
                    method_name = message.get("method")
                    if isinstance(method_name, str):
                        self.notifications.append(method_name)
                continue
            # Any error member, including an explicit null, rejects the
            # envelope: success needs result alone.
            if "error" in message:
                return False, error_evidence(message["error"])
            result = message.get("result")
            if isinstance(result, dict):
                return True, result
            return False, {"malformed": "result-not-object"}
        return False, {"malformed": "no-reply"}


def shape_of(value) -> str:
    if value is None:
        return "null"
    if isinstance(value, dict):
        return "object"
    if isinstance(value, list):
        return "array"
    return type(value).__name__


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--executable", default=DEFAULT_EXECUTABLE)
    parser.add_argument("--timeout", type=float, default=25.0)
    args = parser.parse_args()

    evidence: dict = {
        "executable": args.executable,
        "initialize_ok": False,
        "codex_home_isolated": False,
        "account_outcome": "unknown",
        "thread_list_outcome": "unknown",
        "child_exit": None,
        "child_killed": False,
        "child_reaped": False,
        "temp_home_removed": False,
    }

    codex_home = tempfile.mkdtemp(prefix="p28-appserver-")
    fake_home = tempfile.mkdtemp(prefix="p28-probe-home-")
    proc = None
    start = time.monotonic()
    try:
        proc = subprocess.Popen(
            [args.executable, "app-server", "--listen", "stdio://"],
            stdin=subprocess.PIPE,
            stdout=subprocess.PIPE,
            stderr=subprocess.DEVNULL,
            env=scrubbed_env(codex_home, fake_home),
        )
        session = Session(proc, args.timeout)

        init_ok, init_result = session.call(1, "initialize", {"clientInfo": {
            "name": "p28-linux-probe",
            "title": "P28 Linux feasibility probe",
            "version": "0.1.0",
        }})
        if not init_ok:
            evidence["initialize_error"] = init_result
        elif init_result.get("codexHome") != codex_home:
            # Fail closed: the server is not running in our credential-free
            # home (e.g. a profile wrapper overrode CODEX_HOME). Never
            # proceed against an unowned home.
            evidence["initialize_error"] = "codex-home-mismatch"
            evidence["codex_home_matches_temp"] = False
        else:
            evidence["codex_home_isolated"] = True
            send(proc, {"jsonrpc": "2.0", "method": "initialized", "params": {}})
            evidence["initialize_ok"] = True

            account_ok, account_result = session.call(
                2, "account/read", {"refreshToken": False})
            if not account_ok:
                evidence["account_outcome"] = "rpc-error"
                if isinstance(account_result, dict):
                    evidence.update(account_result)
            elif "account" not in account_result or "requiresOpenaiAuth" not in account_result:
                # A missing field is not an explicit null: malformed, never
                # logged-out evidence.
                evidence["account_outcome"] = "malformed-result"
                evidence["account_shape"] = shape_of(account_result.get("account"))
            elif not isinstance(account_result["requiresOpenaiAuth"], bool):
                evidence["account_outcome"] = "malformed-result"
            else:
                account = account_result["account"]
                evidence["account_shape"] = shape_of(account)
                evidence["requires_auth_shape"] = "bool"
                # Only the null-vs-present distinction is evidence; values
                # are never recorded.
                if account is None:
                    evidence["account_outcome"] = "logged-out-null"
                elif isinstance(account, dict):
                    evidence["account_outcome"] = "account-present"
                else:
                    evidence["account_outcome"] = "malformed-result"

            total_threads = 0
            cursor = None
            pages = 0
            call_id = 3
            while True:
                pages += 1
                list_ok, list_result = session.call(
                    call_id, "thread/list",
                    {"limit": 100, "cursor": cursor})
                call_id += 1
                if not list_ok:
                    evidence["thread_list_outcome"] = "rpc-error"
                    if isinstance(list_result, dict):
                        evidence.update(list_result)
                    break
                data = list_result.get("data")
                if not isinstance(data, list) or "nextCursor" not in list_result:
                    evidence["thread_list_outcome"] = "malformed-result"
                    break
                total_threads += len(data)
                cursor = list_result["nextCursor"]
                if is_terminal_cursor(cursor):
                    evidence["thread_list_outcome"] = "complete"
                    evidence["thread_data_shape"] = "array"
                    evidence["thread_count"] = total_threads
                    evidence["thread_pages"] = pages
                    break
                if not isinstance(cursor, str) or pages >= MAX_PAGES:
                    # An incomplete observation cannot establish the home's
                    # thread contents.
                    evidence["thread_list_outcome"] = "incomplete"
                    evidence["thread_pages"] = pages
                    break
    finally:
        if proc is not None:
            try:
                if proc.stdin:
                    proc.stdin.close()
            except BrokenPipeError:
                pass
            try:
                evidence["child_exit"] = proc.wait(timeout=10)
                evidence["child_reaped"] = True
            except subprocess.TimeoutExpired:
                proc.kill()
                evidence["child_exit"] = proc.wait(timeout=10)
                evidence["child_reaped"] = True
                evidence["child_killed"] = True
        evidence["elapsed_seconds"] = round(time.monotonic() - start, 2)
        shutil.rmtree(codex_home, ignore_errors=True)
        shutil.rmtree(fake_home, ignore_errors=True)
        evidence["temp_home_removed"] = (
            not os.path.exists(codex_home) and not os.path.exists(fake_home)
        )

    print(json.dumps(evidence, indent=2, sort_keys=True))
    ok = (
        evidence["initialize_ok"]
        and evidence["codex_home_isolated"]
        and evidence["account_outcome"] == "logged-out-null"
        and evidence["thread_list_outcome"] == "complete"
        and evidence.get("thread_count") == 0
        and evidence["child_reaped"]
        and not evidence["child_killed"]
        and evidence["child_exit"] == 0
        and evidence["temp_home_removed"]
    )
    return 0 if ok else 1


if __name__ == "__main__":
    sys.exit(main())
