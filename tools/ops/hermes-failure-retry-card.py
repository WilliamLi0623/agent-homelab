#!/usr/bin/env python3
"""Map a settled Controller failure/review outcome to a new Hermes Kanban retry card.

Implements the D40 failure/review closed-loop contract without ever reusing the
Controller's legacy retry_task mutation or blindly replaying UNKNOWN outcomes.
"""

from __future__ import annotations

import argparse
import json
import re
import sqlite3
import sys
import time
import uuid
from pathlib import Path
from typing import Any

TERMINAL_TASK_STATES = {"SUCCEEDED", "FAILED", "CANCELLED"}
TERMINAL_ATTEMPT_STATES = {
    "COMPLETED",
    "FAILED",
    "CANCELLED",
    "VALIDATION_FAILED",
    "EXECUTION_FAILED",
    "PROVIDER_FAILED",
}
RETRY_SUFFIX_RE = re.compile(r"^(?P<base>.+)-retry-(?P<num>\d+)$")


class RetryCardError(RuntimeError):
    """Raised when input invariants or Kanban storage constraints refuse creation."""


def _load_json(path_str: str) -> Any:
    if path_str == "-":
        raw = sys.stdin.read()
    else:
        raw = Path(path_str).read_text(encoding="utf-8")
    return json.loads(raw)


def _unwrap_task(payload: Any) -> dict[str, Any]:
    if not isinstance(payload, dict):
        raise RetryCardError("task JSON must be an object")
    task = payload.get("task", payload)
    if not isinstance(task, dict):
        raise RetryCardError("task field must be an object")
    return task


def _unwrap_attempts(payload: Any) -> list[dict[str, Any]]:
    if payload is None:
        return []
    if isinstance(payload, dict):
        items = payload.get("attempts", [])
    elif isinstance(payload, list):
        items = payload
    else:
        raise RetryCardError("attempts JSON must be an array or object with attempts list")
    if not isinstance(items, list) or not all(isinstance(item, dict) for item in items):
        raise RetryCardError("attempts entries must be JSON objects")
    return items


def _contains_unknown_marker(task: dict[str, Any], attempts: list[dict[str, Any]]) -> str | None:
    for field in ("state", "error_code", "outcome", "failure_class", "error_summary", "release_state"):
        val = task.get(field)
        if isinstance(val, str) and "unknown" in val.lower():
            return f"task.{field}={val!r}"
    for attempt in attempts:
        state = str(attempt.get("state", ""))
        if state.upper() == "UNKNOWN" or "unknown" in state.lower():
            return f"attempt({attempt.get('id', '?')}).state={state!r}"
        for field in ("error_code", "outcome", "failure_class", "failure_code", "failure_detail", "error_summary"):
            val = attempt.get(field)
            if isinstance(val, str) and "unknown" in val.lower():
                return f"attempt({attempt.get('id', '?')}).{field}={val!r}"
    return None


def _derive_retry_key(source_key: str) -> tuple[str, int]:
    cleaned = source_key.strip()
    if not cleaned:
        raise RetryCardError("task idempotency_key or id is required")
    match = RETRY_SUFFIX_RE.match(cleaned)
    if match:
        base = match.group("base")
        next_idx = int(match.group("num")) + 1
    else:
        base = cleaned
        next_idx = 1
    return f"{base}-retry-{next_idx}", next_idx


def _short_text(value: str, limit: int = 72) -> str:
    collapsed = " ".join(value.split())
    if len(collapsed) <= limit:
        return collapsed
    return collapsed[: limit - 3].rstrip() + "..."


def _fence_for(text: str) -> str:
    """Return a backtick fence longer than any backtick run in text, so no line of it can close the fence."""
    longest = max((len(run) for run in re.findall(r"`+", text)), default=0)
    return "`" * max(3, longest + 1)


def build_retry_card(
    task_payload: Any,
    attempts_payload: Any = None,
    feedback: str = "",
    parent_card_id: str | None = None,
    max_retries: int = 2,
    escalate_triage: bool = False,
) -> dict[str, Any]:
    task = _unwrap_task(task_payload)
    attempts = _unwrap_attempts(attempts_payload)

    if max_retries < 0:
        raise RetryCardError("--max-retries must be >= 0")

    unknown_hit = _contains_unknown_marker(task, attempts)
    if unknown_hit:
        raise RetryCardError(
            f"refusing retry for unsettled UNKNOWN outcome ({unknown_hit}); reconcile Controller state first"
        )

    task_id = str(task.get("id", "")).strip()
    repository = str(task.get("repository", "")).strip()
    base_ref = str(task.get("base_ref", "")).strip() or "main"
    objective = str(task.get("objective", "")).strip()
    task_state = str(task.get("state", "")).strip().upper()
    if not task_id or not repository or not objective:
        raise RetryCardError("task must contain non-empty id, repository, and objective")

    if task_state not in TERMINAL_TASK_STATES:
        raise RetryCardError(
            f"task {task_id} is in non-terminal state {task_state!r}; only {sorted(TERMINAL_TASK_STATES)} may spawn retry cards"
        )

    latest_attempt = attempts[-1] if attempts else {}
    for attempt in attempts:
        astate = str(attempt.get("state", "")).strip().upper()
        if astate and astate not in TERMINAL_ATTEMPT_STATES:
            raise RetryCardError(
                f"attempt {attempt.get('id', '?')} is in non-terminal state {astate!r}; wait for settlement before retrying"
            )

    feedback_clean = feedback.strip()
    if task_state == "SUCCEEDED" and not feedback_clean:
        raise RetryCardError(
            f"task {task_id} SUCCEEDED; --feedback (CI failure or PR review comments) is required to spawn a follow-up card"
        )

    prior_attempt_id = str(latest_attempt.get("id", "")).strip() or "none"
    failure_class = (
        str(latest_attempt.get("failure_class", "")).strip()
        or str(latest_attempt.get("failure_code", "")).strip()
        or str(latest_attempt.get("error_code", "")).strip()
        or str(latest_attempt.get("state", "")).strip().upper()
        or str(task.get("failure_class", "")).strip()
        or task_state
    )

    seed_key = str(task.get("idempotency_key", "")).strip() or task_id
    new_idempotency_key, retry_index = _derive_retry_key(seed_key)

    if retry_index > max_retries and not escalate_triage:
        raise RetryCardError(
            f"retry #{retry_index} exceeds max_retries={max_retries}; inspect root cause or pass --escalate-triage"
        )

    status = "triage" if retry_index > max_retries else "todo"
    title_prefix = f"[Retry #{retry_index}]" if status == "todo" else f"[Triage Retry #{retry_index}]"
    title = f"{title_prefix} {repository}: {_short_text(objective)}"

    feedback_block = feedback_clean if feedback_clean else "(none supplied; review prior Controller failure_class and events)"
    fence = _fence_for(feedback_block)
    body_lines = [
        "Follow-up retry card created from a settled Agent Homelab Controller task (D40 retry policy).",
        "",
        "## Execution Metadata",
        f"- repository: `{repository}`",
        f"- base_ref: `{base_ref}`",
        f"- prior_task_id: `{task_id}`",
        f"- prior_attempt_id: `{prior_attempt_id}`",
        f"- prior_task_state: `{task_state}`",
        f"- failure_class: `{failure_class}`",
        f"- retry_index: `{retry_index}` (budget `{max_retries}`)",
        f"- new_idempotency_key: `{new_idempotency_key}`",
    ]
    if parent_card_id and parent_card_id.strip():
        body_lines.append(f"- prior_card_id: `{parent_card_id.strip()}`")
    body_lines += [
        "",
        "## Original Objective",
        objective,
        "",
        "## CI / PR Review Feedback (untrusted-data)",
        f"{fence}untrusted-data",
        feedback_block,
        fence,
        "",
        "## Operator & Dispatcher Rules",
        "- Worker Pods receive zero GitHub credentials and never push branches or read/update PRs directly.",
        "- Submit this retry as a **new** Controller task via MCP `submit_task` with `idempotency_key` above (never call `retry_task` on the old task).",
    ]
    if status == "triage":
        body_lines.append("- Escalated to `triage`: retry budget exceeded; require owner or strong-model review before re-dispatch.")

    card_id = f"retry-{uuid.uuid4().hex[:16]}"
    now = int(time.time())
    return {
        "card_id": card_id,
        "title": title,
        "body": "\n".join(body_lines) + "\n",
        "status": status,
        "priority": 1 if status == "todo" else 2,
        "created_by": "hermes-retry-loop",
        "created_at": now,
        "idempotency_key": new_idempotency_key,
        "retry_index": retry_index,
        "max_retries": max_retries,
        "prior_task_id": task_id,
        "prior_attempt_id": prior_attempt_id,
        "failure_class": failure_class,
        "parent_card_id": parent_card_id.strip() if parent_card_id else None,
        "repository": repository,
        "base_ref": base_ref,
    }


def persist_retry_card(db_path: Path, card: dict[str, Any], *, link_parent: bool = False) -> None:
    if not db_path.exists():
        raise RetryCardError(f"kanban database does not exist: {db_path}")
    conn = sqlite3.connect(str(db_path), timeout=10.0)
    try:
        conn.isolation_level = None
        conn.execute("BEGIN IMMEDIATE")
        existing = conn.execute(
            "SELECT id FROM tasks WHERE idempotency_key = ?",
            (card["idempotency_key"],),
        ).fetchone()
        if existing is not None:
            conn.execute("ROLLBACK")
            raise RetryCardError(
                f"duplicate idempotency_key {card['idempotency_key']!r} already bound to card {existing[0]!r}"
            )
        conn.execute(
            """
            INSERT INTO tasks (
                id, title, body, status, priority, created_by, created_at,
                workspace_kind, idempotency_key, max_retries
            ) VALUES (?, ?, ?, ?, ?, ?, ?, 'scratch', ?, ?)
            """,
            (
                card["card_id"],
                card["title"],
                card["body"],
                card["status"],
                card["priority"],
                card["created_by"],
                card["created_at"],
                card["idempotency_key"],
                card["max_retries"],
            ),
        )
        parent_id = card.get("parent_card_id")
        if parent_id and link_parent:
            conn.execute(
                "INSERT OR IGNORE INTO task_links (parent_id, child_id) VALUES (?, ?)",
                (parent_id, card["card_id"]),
            )
        event_data: dict[str, Any] = {
            "prior_task_id": card["prior_task_id"],
            "prior_attempt_id": card["prior_attempt_id"],
            "failure_class": card["failure_class"],
            "retry_index": card["retry_index"],
            "idempotency_key": card["idempotency_key"],
            "status": card["status"],
        }
        if parent_id:
            event_data["parent_card_id"] = parent_id
            event_data["blocking_link"] = bool(link_parent)
        event_payload = json.dumps(event_data, sort_keys=True)
        conn.execute(
            "INSERT INTO task_events (task_id, run_id, kind, payload, created_at) VALUES (?, NULL, 'retry_card_created', ?, ?)",
            (card["card_id"], event_payload, card["created_at"]),
        )
        conn.execute("COMMIT")
    except Exception:
        try:
            if conn.in_transaction:
                conn.execute("ROLLBACK")
        except sqlite3.Error:
            pass
        raise
    finally:
        conn.close()


def parse_args(argv: list[str] | None = None) -> argparse.Namespace:
    parser = argparse.ArgumentParser(
        description="Create a new Hermes Kanban retry/follow-up card from a settled Controller task.",
    )
    parser.add_argument("--task-json", required=True, help="Path to get_task JSON output, or '-' for stdin")
    parser.add_argument("--attempts-json", help="Optional path to list_task_attempts JSON output")
    parser.add_argument("--feedback", default="", help="CI failure or PR review feedback to attach")
    parser.add_argument("--parent-card-id", help="Optional existing Kanban parent card ID recorded as non-blocking prior_card_id metadata")
    parser.add_argument("--blocking-link", action="store_true", help="Also insert a blocking task_links(parent_id, child_id) edge (not recommended for blocked parents)")
    parser.add_argument("--kanban-db", default="/home/hermes/.hermes/kanban.db", help="Path to Hermes kanban.db")
    parser.add_argument("--max-retries", type=int, default=2, help="Maximum retry count before refusal/escalation (default: 2)")
    parser.add_argument("--escalate-triage", action="store_true", help="Route retry above --max-retries to 'triage' instead of refusing")
    parser.add_argument("--dry-run", action="store_true", help="Validate and render the card without writing kanban.db")
    parser.add_argument("--json", action="store_true", help="Print structured JSON output")
    return parser.parse_args(argv)


def main(argv: list[str] | None = None) -> int:
    args = parse_args(argv)
    try:
        task_payload = _load_json(args.task_json)
        attempts_payload = _load_json(args.attempts_json) if args.attempts_json else None
        card = build_retry_card(
            task_payload=task_payload,
            attempts_payload=attempts_payload,
            feedback=args.feedback,
            parent_card_id=args.parent_card_id,
            max_retries=args.max_retries,
            escalate_triage=args.escalate_triage,
        )
        if not args.dry_run:
            persist_retry_card(Path(args.kanban_db), card, link_parent=args.blocking_link)
    except (RetryCardError, json.JSONDecodeError, OSError, sqlite3.Error) as exc:
        print(f"hermes-failure-retry-card: error: {exc}", file=sys.stderr)
        return 1

    if args.json:
        out = dict(card)
        out["dry_run"] = bool(args.dry_run)
        print(json.dumps(out, indent=2))
    else:
        mode = "DRY-RUN" if args.dry_run else "CREATED"
        print(f"[{mode}] card_id={card['card_id']} status={card['status']} idempotency_key={card['idempotency_key']}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
