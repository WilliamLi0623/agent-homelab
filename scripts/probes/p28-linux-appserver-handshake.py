#!/usr/bin/env python3
"""P28-T2 bounded native Linux App Server handshake probe.

Spawns the installed Codex CLI App Server over stdio inside a fresh,
credential-free temporary CODEX_HOME (and an isolated HOME) and observes
only:
  1. `initialize` + `initialized` handshake (stdio held open),
  2. unauthenticated `account/read` shape (expect logged-out, no values kept),
  3. unauthenticated `thread/list` shape (no thread is started or resumed).

Isolation guard: the probe invokes the native CLI binary directly, never a
profile wrapper that overrides CODEX_HOME. The `initialize` result's
reported codexHome must equal the temporary home; any mismatch aborts the
probe (child killed and reaped) with a nonzero exit.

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


def wait_for_id(lines: queue.Queue, want_id: int, timeout: float):
    deadline = time.monotonic() + timeout
    notifications = []
    while time.monotonic() < deadline:
        try:
            line = lines.get(timeout=max(0.1, deadline - time.monotonic()))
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
        if message.get("id") == want_id:
            return message, notifications
        if "method" in message and "id" not in message:
            method = message.get("method")
            if isinstance(method, str):
                notifications.append(method)
    return None, notifications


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
        lines: queue.Queue = queue.Queue()
        reader = threading.Thread(target=reader_loop, args=(proc, lines), daemon=True)
        reader.start()

        send(proc, {
            "jsonrpc": "2.0", "id": 1, "method": "initialize",
            "params": {"clientInfo": {
                "name": "p28-linux-probe",
                "title": "P28 Linux feasibility probe",
                "version": "0.1.0",
            }},
        })
        init_reply, _ = wait_for_id(lines, 1, args.timeout)
        result = init_reply.get("result") if isinstance(init_reply, dict) else None
        if not isinstance(result, dict):
            evidence["initialize_error"] = "no-success-result"
        elif result.get("codexHome") != codex_home:
            # Fail closed: the server is not running in our credential-free
            # home (e.g. a profile wrapper overrode CODEX_HOME). Never
            # proceed against an unowned home.
            evidence["initialize_error"] = "codex-home-mismatch"
            evidence["codex_home_matches_temp"] = False
        else:
            evidence["codex_home_isolated"] = True
            send(proc, {"jsonrpc": "2.0", "method": "initialized", "params": {}})
            evidence["initialize_ok"] = True

            send(proc, {
                "jsonrpc": "2.0", "id": 2, "method": "account/read",
                "params": {"refreshToken": False},
            })
            account_reply, _ = wait_for_id(lines, 2, args.timeout)
            if account_reply is None:
                evidence["account_outcome"] = "no-response"
            elif "error" in account_reply and isinstance(account_reply["error"], dict):
                evidence["account_outcome"] = "rpc-error"
                evidence["account_error_code"] = account_reply["error"].get("code")
            elif isinstance(account_reply.get("result"), dict):
                result = account_reply["result"]
                account = result.get("account")
                evidence["account_shape"] = shape_of(account)
                evidence["requires_auth_shape"] = shape_of(result.get("requiresOpenaiAuth"))
                # Only the null-vs-present distinction is evidence; values
                # are never recorded.
                evidence["account_outcome"] = (
                    "logged-out-null" if account is None else "account-present"
                )
            else:
                evidence["account_outcome"] = "malformed-result"

            send(proc, {
                "jsonrpc": "2.0", "id": 3, "method": "thread/list",
                "params": {"limit": 5, "cursor": None},
            })
            list_reply, _ = wait_for_id(lines, 3, args.timeout)
            if list_reply is None:
                evidence["thread_list_outcome"] = "no-response"
            elif "error" in list_reply and isinstance(list_reply["error"], dict):
                evidence["thread_list_outcome"] = "rpc-error"
                evidence["thread_list_error_code"] = list_reply["error"].get("code")
            elif isinstance(list_reply.get("result"), dict):
                result = list_reply["result"]
                data = result.get("data")
                evidence["thread_list_outcome"] = "result-object"
                evidence["thread_data_shape"] = shape_of(data)
                if isinstance(data, list):
                    evidence["thread_count"] = len(data)
            else:
                evidence["thread_list_outcome"] = "malformed-result"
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
        and evidence["thread_list_outcome"] == "result-object"
        and evidence.get("thread_count") == 0
        and evidence["child_reaped"]
        and evidence["temp_home_removed"]
    )
    return 0 if ok else 1


if __name__ == "__main__":
    sys.exit(main())
