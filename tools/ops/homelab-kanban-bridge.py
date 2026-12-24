#!/usr/bin/env python3
"""Bridge Agent Homelab Controller terminal states to Hermes Kanban and Telegram.

Reads Controller tasks via the private TLS MCP Gateway (read-only tools
``list_tasks`` and ``list_task_attempts``), back-syncs settled states into the
linked Hermes Kanban card, spawns D40 linked retry cards for settled
``FAILED`` / ``CANCELLED`` tasks (never for ``UNKNOWN``), and sends escaped
HTML Telegram notifications via the Bot API.
"""

from __future__ import annotations

import argparse
import contextlib
import html
import importlib.util
import json
import os
import sqlite3
import ssl
import sys
import tempfile
import time
import urllib.error
import urllib.request
from pathlib import Path
from typing import Any, Callable

try:
    import fcntl
except ImportError:  # pragma: no cover - Windows unit test hosts
    fcntl = None  # type: ignore[assignment]

TERMINAL_TASK_STATES = {"SUCCEEDED", "FAILED", "CANCELLED", "UNKNOWN"}
# The Controller moves a settled task back to one of these only for a new attempt.
ACTIVE_TASK_STATES = {
    "PLANNED",
    "WAITING_FOR_CAPACITY",
    "QUEUED",
    "DISPATCHED",
    "RUNNING",
    "VALIDATING",
    "PUBLISHING",
}
DEFAULT_MCP_URL = "https://192.0.2.10:8090/mcp"
DEFAULT_CA_FILE = ""
DEFAULT_ENV_FILE = ""
DEFAULT_KANBAN_DB = "/home/hermes/.hermes/kanban.db"
DEFAULT_STATE_FILE = "/home/hermes/.hermes/state/homelab-kanban-bridge-state.json"
DEFAULT_WEBCODEX_URL = "https://webcodex.example.invalid"
DEFAULT_KANBAN_URL = "https://hermes.example.invalid/kanban?profile=default"
DEFAULT_TELEGRAM_API_BASE = "https://telegram.example.invalid"
TELEGRAM_MAX_LEN = 3500


class BridgeError(RuntimeError):
    """Raised when configuration, MCP access, or persistence invariants fail."""


class StateSaveError(BridgeError):
    """Raised when the state file cannot be written; later sends could not be recorded."""


def load_env_file(path: Path) -> dict[str, str]:
    values: dict[str, str] = {}
    if not path.exists():
        return values
    for raw_line in path.read_text(encoding="utf-8").splitlines():
        line = raw_line.strip()
        if not line or line.startswith("#") or "=" not in line:
            continue
        key, val = line.split("=", 1)
        key = key.strip()
        val = val.strip()
        if len(val) >= 2 and val[0] == val[-1] and val[0] in ("'", '"'):
            val = val[1:-1]
        if key:
            values[key] = val
    return values


def _parse_chat_ids(raw: str) -> list[str]:
    return [part.strip() for part in raw.split(",") if part.strip()]


def _short(text: str, limit: int = 160) -> str:
    collapsed = " ".join(str(text or "").split())
    if len(collapsed) <= limit:
        return collapsed
    return collapsed[: limit - 3].rstrip() + "..."


def _default_state() -> dict[str, Any]:
    return {
        "version": 1,
        "notified_states": {},
        "kanban_synced": {},
        "retry_cards": {},
    }


def load_state(path: Path) -> tuple[dict[str, Any], bool]:
    if not path.exists():
        return _default_state(), False
    raw = json.loads(path.read_text(encoding="utf-8"))
    if not isinstance(raw, dict):
        raise BridgeError("bridge state file must contain a JSON object")
    state = _default_state()
    for key in ("notified_states", "kanban_synced", "retry_cards"):
        val = raw.get(key)
        if isinstance(val, dict):
            state[key] = {str(k): str(v) for k, v in val.items()}
    return state, True


def save_state(path: Path, state: dict[str, Any]) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    payload = json.dumps(state, indent=2, sort_keys=True) + "\n"
    fd, tmp_name = tempfile.mkstemp(prefix=".bridge-state-", dir=str(path.parent))
    try:
        os.chmod(tmp_name, 0o600)
        with os.fdopen(fd, "w", encoding="utf-8") as handle:
            handle.write(payload)
            handle.flush()
            os.fsync(handle.fileno())
        os.replace(tmp_name, path)
    except Exception:
        with contextlib.suppress(OSError):
            os.unlink(tmp_name)
        raise


def _checkpoint_state(path: Path, state: dict[str, Any]) -> None:
    try:
        save_state(path, state)
    except Exception as exc:
        raise StateSaveError(f"cannot save bridge state: {exc}") from exc


def _describe_error(exc: Exception) -> str:
    # Other exception texts may quote a request URL, which can contain the bot token.
    if isinstance(exc, (BridgeError, sqlite3.Error, OSError)):
        return f"{type(exc).__name__}: {_short(str(exc), 300)}"
    return type(exc).__name__


@contextlib.contextmanager
def file_lock(lock_path: Path):
    if fcntl is None:
        yield True
        return
    lock_path.parent.mkdir(parents=True, exist_ok=True)
    fd = os.open(str(lock_path), os.O_CREAT | os.O_RDWR, 0o600)
    acquired = False
    try:
        try:
            fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
            acquired = True
        except BlockingIOError:
            acquired = False
        yield acquired
    finally:
        if acquired:
            with contextlib.suppress(OSError):
                fcntl.flock(fd, fcntl.LOCK_UN)
        os.close(fd)


class MCPClient:
    """Minimal stdlib MCP client supporting JSON and SSE responses over TLS."""

    def __init__(self, url: str, token: str, ca_file: str, timeout: int = 30) -> None:
        self.url = url
        self.token = token
        self.timeout = timeout
        self.ctx = ssl.create_default_context(cafile=ca_file) if ca_file else ssl.create_default_context()
        self.session_id: str | None = None
        self._req_id = 0

    def _post(self, method: str, params: dict[str, Any] | None = None, notify: bool = False) -> Any:
        body: dict[str, Any] = {"jsonrpc": "2.0", "method": method}
        if not notify:
            self._req_id += 1
            body["id"] = self._req_id
        if params is not None:
            body["params"] = params
        headers = {
            "Content-Type": "application/json",
            "Accept": "application/json, text/event-stream",
            "Authorization": f"Bearer {self.token}",
        }
        if self.session_id:
            headers["Mcp-Session-Id"] = self.session_id
        req = urllib.request.Request(
            self.url,
            data=json.dumps(body).encode("utf-8"),
            headers=headers,
            method="POST",
        )
        with urllib.request.urlopen(req, context=self.ctx, timeout=self.timeout) as resp:
            sid = resp.headers.get("Mcp-Session-Id")
            if sid:
                self.session_id = sid
            raw = resp.read().decode("utf-8")
        if notify or not raw.strip():
            return None
        stripped = raw.lstrip()
        if stripped.startswith("event:") or stripped.startswith("data:"):
            for line in raw.splitlines():
                if line.startswith("data:"):
                    payload = line[5:].strip()
                    if payload:
                        return json.loads(payload)
        return json.loads(raw)

    def initialize(self) -> None:
        self._post(
            "initialize",
            {
                "protocolVersion": "2025-03-26",
                "capabilities": {},
                "clientInfo": {"name": "homelab-kanban-bridge", "version": "1.0"},
            },
        )
        self._post("notifications/initialized", notify=True)

    def call_tool(self, name: str, arguments: dict[str, Any]) -> Any:
        res = self._post("tools/call", {"name": name, "arguments": arguments})
        if not isinstance(res, dict):
            raise BridgeError(f"unexpected MCP response for {name}")
        if "error" in res:
            raise BridgeError(f"MCP error in {name}: {res['error']}")
        result = res.get("result", {})
        if result.get("isError"):
            raise BridgeError(f"MCP tool {name} returned error")
        for item in result.get("content", []):
            if item.get("type") == "text":
                return json.loads(item["text"])
        return result

    def list_tasks(self) -> list[dict[str, Any]]:
        data = self.call_tool("list_tasks", {})
        tasks = data.get("tasks", []) if isinstance(data, dict) else []
        return [t for t in tasks if isinstance(t, dict)]

    def list_task_attempts(self, task_id: str) -> list[dict[str, Any]]:
        data = self.call_tool("list_task_attempts", {"task_id": task_id})
        attempts = data.get("attempts", []) if isinstance(data, dict) else []
        return [a for a in attempts if isinstance(a, dict)]


def _load_retry_module(retry_tool: str | None = None):
    candidates: list[Path] = []
    if retry_tool:
        candidates.append(Path(retry_tool))
    here = Path(__file__).resolve().parent
    candidates.append(here / "homelab-create-retry-card.py")
    candidates.append(here / "hermes-failure-retry-card.py")
    for path in candidates:
        if path.exists():
            spec = importlib.util.spec_from_file_location("homelab_retry_card_mod", str(path))
            if spec and spec.loader:
                module = importlib.util.module_from_spec(spec)
                spec.loader.exec_module(module)
                return module
    raise BridgeError("retry card helper script not found")


def _detect_unknown_state(task: dict[str, Any], attempts: list[dict[str, Any]]) -> str:
    state = str(task.get("state", "")).strip().upper()
    if state == "UNKNOWN":
        return "UNKNOWN"
    for att in attempts:
        if str(att.get("state", "")).strip().upper() == "UNKNOWN":
            return "UNKNOWN"
        for field in ("failure_code", "failure_detail", "error_code", "outcome", "failure_class", "error_summary"):
            val = att.get(field)
            if isinstance(val, str) and "unknown" in val.lower():
                return "UNKNOWN"
    return state


def find_linked_kanban_card(conn: sqlite3.Connection, task: dict[str, Any]) -> str | None:
    task_id = str(task.get("id", "")).strip()
    idem = str(task.get("idempotency_key", "")).strip()
    if idem:
        row = conn.execute(
            """
            SELECT id FROM tasks
            WHERE idempotency_key = ? AND status != 'archived'
            ORDER BY created_at DESC LIMIT 1
            """,
            (idem,),
        ).fetchone()
        if row is not None:
            return str(row[0])
    if task_id:
        like_pat = f"%{task_id}%"
        # A retry card names the failed task as its prior task; it is not that task's own card.
        prior_ref = f"prior_task_id: `{task_id}`"
        row = conn.execute(
            """
            SELECT id FROM tasks
            WHERE status != 'archived' AND body LIKE ?
              AND NOT (COALESCE(created_by, '') = 'hermes-retry-loop' AND instr(body, ?) > 0)
            ORDER BY created_at DESC LIMIT 1
            """,
            (like_pat, prior_ref),
        ).fetchone()
        if row is not None:
            return str(row[0])
        row = conn.execute(
            """
            SELECT t.id FROM task_comments c
            JOIN tasks t ON t.id = c.task_id
            WHERE t.status != 'archived' AND c.body LIKE ?
              AND NOT (COALESCE(t.created_by, '') = 'hermes-retry-loop' AND instr(COALESCE(t.body, ''), ?) > 0)
            ORDER BY t.created_at DESC LIMIT 1
            """,
            (like_pat, prior_ref),
        ).fetchone()
        if row is not None:
            return str(row[0])
    return None


def _names_prior_attempt(card_body: str, attempt_id: str) -> bool:
    # Only the first match counts: the objective further down is free text.
    prefix = "- prior_attempt_id: "
    for line in card_body.splitlines():
        if line.startswith(prefix):
            return line == f"{prefix}`{attempt_id}`"
    return False


def _build_kanban_comment(
    task: dict[str, Any],
    effective_state: str,
    latest_attempt: dict[str, Any],
    webcodex_url: str,
    marker: str,
) -> str:
    task_id = str(task.get("id", "")).strip()
    attempt_id = str(latest_attempt.get("id", "")).strip() or "none"
    profile = str(latest_attempt.get("model_profile", "")).strip() or "unknown"
    attempt_state = str(latest_attempt.get("state", "")).strip() or "unknown"
    failure_code = str(latest_attempt.get("failure_code", "")).strip()
    failure_detail = _short(str(latest_attempt.get("failure_detail", "")), 400)
    review_url = f"{webcodex_url.rstrip('/')}/#task={task_id}"
    lines = [
        marker,
        f"Controller settled: `{effective_state}`",
        f"- task_id: `{task_id}`",
        f"- attempt_id: `{attempt_id}` (`{profile}`, `{attempt_state}`)",
        f"- webcodex: {review_url}",
    ]
    if failure_code or failure_detail:
        lines.append(f"- failure: `{failure_code or 'unspecified'}` {failure_detail}".rstrip())
    if effective_state == "SUCCEEDED":
        lines.append(f"- next_step: review diff, then run `codex-publish --task {task_id} --confirm --draft` on Controller host")
    elif effective_state == "UNKNOWN":
        lines.append("- next_step: D40 hold — DO NOT replay blindly; reconcile Controller release/outcome first")
    else:
        lines.append("- next_step: review failure reason; a linked D40 retry card is created unless this task already has one")
    return "\n".join(lines)


def sync_kanban_card(
    kanban_db: Path,
    task: dict[str, Any],
    attempts: list[dict[str, Any]],
    effective_state: str,
    webcodex_url: str,
    max_retries: int,
    retry_tool: str | None = None,
    dry_run: bool = False,
) -> dict[str, Any]:
    result: dict[str, Any] = {
        "card_id": None,
        "updated": False,
        "comment_added": False,
        "retry_card_id": None,
        "retry_status": None,
        "retry_error": None,
        "retry_key_holder": None,
    }
    if not kanban_db.exists():
        return result

    task_id = str(task.get("id", "")).strip()
    latest_attempt = attempts[-1] if attempts else {}
    attempt_ref = f"- attempt_id: `{str(latest_attempt.get('id', '')).strip() or 'none'}`"
    marker = f"[homelab-bridge task={task_id} state={effective_state}]"
    now = int(time.time())

    if effective_state == "SUCCEEDED":
        target_status, block_kind = "review", None
    elif effective_state == "UNKNOWN":
        target_status, block_kind = "blocked", "needs_input"
    else:
        target_status, block_kind = "blocked", "transient"

    conn = sqlite3.connect(str(kanban_db), timeout=10.0)
    try:
        conn.isolation_level = None
        if dry_run:
            card_id = find_linked_kanban_card(conn, task)
            result["card_id"] = card_id
            return result

        conn.execute("BEGIN IMMEDIATE")
        card_id = find_linked_kanban_card(conn, task)
        if not card_id:
            conn.execute("ROLLBACK")
            return result
        result["card_id"] = card_id

        existing = conn.execute(
            "SELECT 1 FROM task_comments WHERE task_id = ? AND body LIKE ? AND instr(body, ?) > 0 LIMIT 1",
            (card_id, f"%{marker}%", attempt_ref),
        ).fetchone()
        if existing is None:
            comment = _build_kanban_comment(task, effective_state, latest_attempt, webcodex_url, marker)
            conn.execute(
                "INSERT INTO task_comments (task_id, author, body, created_at) VALUES (?, 'homelab-bridge', ?, ?)",
                (card_id, comment, now),
            )
            result["comment_added"] = True

        conn.execute(
            """
            UPDATE tasks
            SET status = ?, block_kind = ?, claim_lock = NULL, claim_expires = NULL
            WHERE id = ?
            """,
            (target_status, block_kind, card_id),
        )
        event_payload = json.dumps(
            {
                "source": "homelab-bridge",
                "controller_task_id": task_id,
                "controller_state": effective_state,
                "status": target_status,
                "block_kind": block_kind,
            },
            sort_keys=True,
        )
        conn.execute(
            "INSERT INTO task_events (task_id, kind, payload, created_at) VALUES (?, 'homelab_sync', ?, ?)",
            (card_id, event_payload, now),
        )
        conn.execute("COMMIT")
        result["updated"] = True
    except Exception:
        with contextlib.suppress(sqlite3.Error):
            conn.execute("ROLLBACK")
        raise
    finally:
        conn.close()

    if effective_state in {"FAILED", "CANCELLED"} and card_id:
        retry_mod = _load_retry_module(retry_tool)
        feedback_parts = [
            str(latest_attempt.get("failure_code", "")).strip(),
            str(latest_attempt.get("failure_detail", "")).strip(),
        ]
        feedback = ": ".join(p for p in feedback_parts if p)
        try:
            card = retry_mod.build_retry_card(
                task,
                attempts,
                feedback=feedback,
                parent_card_id=card_id,
                max_retries=max_retries,
                escalate_triage=True,
            )
            retry_mod.persist_retry_card(kanban_db, card, link_parent=False)
            result["retry_card_id"] = card["card_id"]
            result["retry_status"] = card["status"]
        except retry_mod.RetryCardError as exc:
            msg = str(exc)
            if "duplicate idempotency_key" in msg:
                dup_conn = sqlite3.connect(str(kanban_db), timeout=10.0)
                try:
                    row = dup_conn.execute(
                        "SELECT id, status, body FROM tasks WHERE idempotency_key = ? LIMIT 1",
                        (card["idempotency_key"],),
                    ).fetchone()
                    if row is not None and _names_prior_attempt(str(row[2] or ""), card["prior_attempt_id"]):
                        result["retry_card_id"] = str(row[0])
                        result["retry_status"] = str(row[1])
                    elif row is not None:
                        # The retry key comes from the task, so a task gets one retry
                        # card. A card made for an earlier attempt still holds the key.
                        result["retry_key_holder"] = str(row[0])
                        result["retry_status"] = str(row[1])
                        result["retry_error"] = (
                            f"no retry card for attempt {card['prior_attempt_id']}: "
                            f"card {row[0]} ({row[1]}) of another attempt holds the retry key"
                        )
                finally:
                    dup_conn.close()
            else:
                # The card itself is synced; a refusal only means no retry card.
                result["retry_error"] = f"retry card refused: {_short(msg, 300)}"
    return result


def format_telegram_message(
    task: dict[str, Any],
    attempts: list[dict[str, Any]],
    effective_state: str,
    webcodex_url: str,
    kanban_url: str,
    sync_info: dict[str, Any],
) -> str:
    esc = html.escape
    header_map = {
        "SUCCEEDED": "✅ <b>[Homelab 任务完成]</b>",
        "FAILED": "❌ <b>[Homelab 任务失败]</b>",
        "CANCELLED": "🛑 <b>[Homelab 任务已取消]</b>",
        "UNKNOWN": "⚠️ <b>[Homelab 状态未知 — 需人工对账]</b>",
    }
    header = header_map.get(effective_state, f"ℹ️ <b>[Homelab {esc(effective_state)}]</b>")
    task_id = str(task.get("id", "")).strip()
    repo = str(task.get("repository", "")).strip()
    base_ref = str(task.get("base_ref", "")).strip() or "main"
    objective = _short(str(task.get("objective", "")), 160)
    latest_attempt = attempts[-1] if attempts else {}
    attempt_id = str(latest_attempt.get("id", "")).strip() or "none"
    profile = str(latest_attempt.get("model_profile", "")).strip() or "unknown"
    attempt_state = str(latest_attempt.get("state", "")).strip() or "unknown"
    failure_code = str(latest_attempt.get("failure_code", "")).strip()
    failure_detail = _short(str(latest_attempt.get("failure_detail", "")), 220)

    web_link = f"{webcodex_url.rstrip('/')}/#task={task_id}"
    lines = [
        header,
        f"仓库：<code>{esc(repo)} @ {esc(base_ref)}</code>",
        f"任务：<code>{esc(task_id)}</code>",
        f"执行：<code>{esc(attempt_id)}</code> · {esc(profile)} · {esc(attempt_state)}",
        f"目标：{esc(objective)}",
    ]
    if failure_code or failure_detail:
        reason = f"{failure_code}: {failure_detail}" if failure_code and failure_detail else (failure_code or failure_detail)
        lines.append(f"失败原因：{esc(reason)}")

    card_id = sync_info.get("card_id")
    if card_id:
        retry_id = sync_info.get("retry_card_id")
        retry_status = sync_info.get("retry_status") or "todo"
        card_line = f"看板卡片：<code>{esc(str(card_id))}</code>"
        if retry_id:
            card_line += f" → 已建重试卡 <code>{esc(str(retry_id))}</code> ({esc(str(retry_status))})"
        lines.append(card_line)
        lines.append(f'<a href="{esc(kanban_url, quote=True)}">打开 Hermes Kanban</a>')

    lines.append(f'<a href="{esc(web_link, quote=True)}">在 WebCodex 查看 Diff 与详情</a>')

    if effective_state == "SUCCEEDED":
        lines.append(f"下一步：<code>{esc(f'codex-publish --task {task_id} --confirm --draft')}</code>")
    elif effective_state == "UNKNOWN":
        lines.append("下一步：禁止盲目重放，请先在 Controller 对账 release/reconcile。")
    elif sync_info.get("retry_key_holder"):
        holder = f"<code>{esc(str(sync_info['retry_key_holder']))}</code> ({esc(str(sync_info.get('retry_status')))})"
        lines.append(f"下一步：本次执行未建重试卡，重试键已被其他执行的重试卡 {holder} 占用，请人工处理该卡。")
    elif not sync_info.get("retry_card_id"):
        # Also the later message after a failed send, when a key holder is no longer known.
        lines.append(
            "下一步：使用 <code>homelab-create-retry-card.py</code> 创建 D40 重试卡；"
            "若提示 duplicate idempotency_key，则重试键已被占用，请人工处理所示卡片。"
        )

    msg = "\n".join(lines)
    if len(msg) > TELEGRAM_MAX_LEN:
        msg = msg[: TELEGRAM_MAX_LEN - 3] + "..."
    return msg


def send_telegram_message(
    bot_token: str,
    chat_ids: list[str],
    text: str,
    api_base: str = DEFAULT_TELEGRAM_API_BASE,
    timeout: int = 15,
) -> bool:
    if not bot_token or not chat_ids:
        return False
    all_ok = True
    url = f"{api_base.rstrip('/')}/bot{bot_token}/sendMessage"
    for chat_id in chat_ids:
        payload = json.dumps(
            {
                "chat_id": chat_id,
                "text": text,
                "parse_mode": "HTML",
                "disable_web_page_preview": True,
            }
        ).encode("utf-8")
        req = urllib.request.Request(url, data=payload, headers={"Content-Type": "application/json"}, method="POST")
        try:
            with urllib.request.urlopen(req, timeout=timeout) as resp:
                data = json.loads(resp.read().decode("utf-8"))
                if not data.get("ok"):
                    all_ok = False
        except (urllib.error.URLError, TimeoutError, json.JSONDecodeError, OSError):
            all_ok = False
    return all_ok


def run_once(
    *,
    mcp_client: Any,
    kanban_db: Path,
    state_file: Path,
    webcodex_url: str,
    kanban_url: str,
    send_fn: Callable[[str], bool] | None,
    retry_tool: str | None = None,
    max_retries: int = 2,
    bootstrap: bool = False,
    auto_bootstrap: bool = True,
    dry_run: bool = False,
    no_telegram: bool = False,
) -> dict[str, Any]:
    report: dict[str, Any] = {
        "bootstrapped": False,
        "seen_tasks": 0,
        "terminal_tasks": 0,
        "notified": [],
        "kanban_synced": [],
        "retry_cards_created": [],
        "notify_failures": [],
        "errors": [],
    }
    state, existed = load_state(state_file)
    do_bootstrap = bootstrap or (auto_bootstrap and not existed)
    tasks = mcp_client.list_tasks()
    report["seen_tasks"] = len(tasks)

    if do_bootstrap:
        report["bootstrapped"] = True
        for task in tasks:
            tid = str(task.get("id", "")).strip()
            tstate = str(task.get("state", "")).strip().upper()
            if tid and tstate in TERMINAL_TASK_STATES:
                report["terminal_tasks"] += 1
                state["notified_states"][tid] = tstate
                state["kanban_synced"][tid] = tstate
        if not dry_run:
            save_state(state_file, state)
        return report

    for task in tasks:
        tid = str(task.get("id", "")).strip()
        raw_state = str(task.get("state", "")).strip().upper()
        if tid and raw_state in ACTIVE_TASK_STATES:
            # A new attempt is running: its outcome must be reported even if it
            # ends in the state already recorded for the previous attempt, and
            # that attempt's retry card is not the new one's.
            # Known limit: list_tasks returns nothing that changes with every
            # attempt, so an attempt that starts and ends between two polls (or
            # while the bridge is stopped) in the recorded state is not noticed.
            # Finding it would take one attempts request per settled task per poll.
            seen_before = [state[key].pop(tid, None) for key in ("notified_states", "kanban_synced", "retry_cards")]
            if any(seen_before) and not dry_run:
                _checkpoint_state(state_file, state)
            continue
        if not tid or raw_state not in TERMINAL_TASK_STATES:
            continue
        report["terminal_tasks"] += 1

        need_sync = state["kanban_synced"].get(tid) != raw_state
        need_notify = (not no_telegram) and (state["notified_states"].get(tid) != raw_state)
        if not need_sync and not need_notify:
            continue

        try:
            attempts = mcp_client.list_task_attempts(tid)
            effective_state = _detect_unknown_state(task, attempts)

            need_sync = state["kanban_synced"].get(tid) != effective_state
            need_notify = (not no_telegram) and (state["notified_states"].get(tid) != effective_state)
            if not need_sync and not need_notify:
                continue

            sync_info: dict[str, Any] = {"card_id": None, "updated": False, "retry_card_id": state["retry_cards"].get(tid)}
            if need_sync:
                sync_info = sync_kanban_card(
                    kanban_db=kanban_db,
                    task=task,
                    attempts=attempts,
                    effective_state=effective_state,
                    webcodex_url=webcodex_url,
                    max_retries=max_retries,
                    retry_tool=retry_tool,
                    dry_run=dry_run,
                )
                if not dry_run:
                    state["kanban_synced"][tid] = effective_state
                    # Replaced, not kept: a card of an earlier attempt would hide
                    # the hint to create one by hand when the message is sent later.
                    state["retry_cards"].pop(tid, None)
                    if sync_info.get("retry_card_id"):
                        state["retry_cards"][tid] = str(sync_info["retry_card_id"])
                    _checkpoint_state(state_file, state)
                if sync_info.get("retry_error"):
                    report["errors"].append({"task_id": tid, "error": str(sync_info["retry_error"])})
                if sync_info.get("updated"):
                    report["kanban_synced"].append(tid)
                if sync_info.get("retry_card_id"):
                    report["retry_cards_created"].append(str(sync_info["retry_card_id"]))

            if need_notify:
                msg = format_telegram_message(
                    task=task,
                    attempts=attempts,
                    effective_state=effective_state,
                    webcodex_url=webcodex_url,
                    kanban_url=kanban_url,
                    sync_info=sync_info,
                )
                if dry_run:
                    report["notified"].append(tid)
                    continue
                delivered = False
                try:
                    delivered = send_fn is not None and send_fn(msg)
                except Exception as exc:
                    report["errors"].append({"task_id": tid, "error": _describe_error(exc)})
                if delivered:
                    state["notified_states"][tid] = effective_state
                    report["notified"].append(tid)
                    _checkpoint_state(state_file, state)
                else:
                    report["notify_failures"].append(tid)
        except StateSaveError:
            raise
        except Exception as exc:
            # Not recorded as synced or notified, so the next tick tries this task again.
            report["errors"].append({"task_id": tid, "error": _describe_error(exc)})

    if not dry_run:
        _checkpoint_state(state_file, state)
    return report


def parse_args(argv: list[str] | None = None) -> argparse.Namespace:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--mcp-url", default=os.environ.get("HOMELAB_MCP_URL", DEFAULT_MCP_URL))
    parser.add_argument("--ca-file", default=os.environ.get("HOMELAB_MCP_CA_FILE", DEFAULT_CA_FILE))
    parser.add_argument("--env-file", default=os.environ.get("HOMELAB_ENV_FILE", DEFAULT_ENV_FILE))
    parser.add_argument("--kanban-db", default=os.environ.get("HOMELAB_KANBAN_DB", DEFAULT_KANBAN_DB))
    parser.add_argument("--state-file", default=os.environ.get("HOMELAB_BRIDGE_STATE_FILE", DEFAULT_STATE_FILE))
    parser.add_argument("--webcodex-url", default=os.environ.get("HOMELAB_WEBCODEX_URL", DEFAULT_WEBCODEX_URL))
    parser.add_argument("--kanban-url", default=os.environ.get("HOMELAB_KANBAN_URL", DEFAULT_KANBAN_URL))
    parser.add_argument("--telegram-api-base", default=os.environ.get("HOMELAB_TELEGRAM_API_BASE", DEFAULT_TELEGRAM_API_BASE))
    parser.add_argument("--retry-tool", default=os.environ.get("HOMELAB_RETRY_TOOL"))
    parser.add_argument("--max-retries", type=int, default=2)
    parser.add_argument("--bootstrap", action="store_true", help="Seed existing terminal tasks without sending notifications or modifying Kanban")
    parser.add_argument("--no-auto-bootstrap", action="store_true", help="Do not auto-bootstrap when state file does not exist")
    parser.add_argument("--no-telegram", action="store_true", help="Skip Telegram delivery (Kanban sync only)")
    parser.add_argument("--dry-run", action="store_true", help="Inspect without writing state, Kanban, or sending Telegram")
    parser.add_argument("--json", action="store_true", help="Emit JSON summary")
    return parser.parse_args(argv)


def main(argv: list[str] | None = None) -> int:
    args = parse_args(argv)
    env_vars = load_env_file(Path(args.env_file)) if args.env_file else {}
    mcp_token = os.environ.get("CODEX_MCP_GATEWAY_TOKEN") or env_vars.get("CODEX_MCP_GATEWAY_TOKEN", "")
    if not mcp_token:
        print("homelab-kanban-bridge: CODEX_MCP_GATEWAY_TOKEN is required", file=sys.stderr)
        return 2

    tg_token = os.environ.get("TELEGRAM_BOT_TOKEN") or env_vars.get("TELEGRAM_BOT_TOKEN", "")
    tg_chats = _parse_chat_ids(os.environ.get("TELEGRAM_ALLOWED_USERS") or env_vars.get("TELEGRAM_ALLOWED_USERS", ""))

    state_file = Path(args.state_file)
    with file_lock(state_file.with_suffix(state_file.suffix + ".lock")) as acquired:
        if not acquired:
            return 0
        mcp_client = MCPClient(args.mcp_url, mcp_token, args.ca_file)
        mcp_client.initialize()

        def _send(text: str) -> bool:
            return send_telegram_message(tg_token, tg_chats, text, api_base=args.telegram_api_base)

        report = run_once(
            mcp_client=mcp_client,
            kanban_db=Path(args.kanban_db),
            state_file=state_file,
            webcodex_url=args.webcodex_url,
            kanban_url=args.kanban_url,
            send_fn=None if args.no_telegram else _send,
            retry_tool=args.retry_tool,
            max_retries=args.max_retries,
            bootstrap=args.bootstrap,
            auto_bootstrap=not args.no_auto_bootstrap,
            dry_run=args.dry_run,
            no_telegram=args.no_telegram,
        )

    if args.json:
        print(json.dumps(report, ensure_ascii=False))
    else:
        print(
            f"bootstrapped={report['bootstrapped']} seen={report['seen_tasks']} "
            f"terminal={report['terminal_tasks']} notified={len(report['notified'])} "
            f"synced={len(report['kanban_synced'])} retries={len(report['retry_cards_created'])} "
            f"notify_failures={len(report['notify_failures'])} errors={len(report['errors'])}"
        )
    for item in report["errors"]:
        print(f"homelab-kanban-bridge: task {item['task_id']}: {item['error']}", file=sys.stderr)
    return 1 if report["notify_failures"] or report["errors"] else 0


if __name__ == "__main__":
    raise SystemExit(main())
