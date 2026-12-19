import importlib.util
import json
import sqlite3
import tempfile
import unittest
from pathlib import Path

BRIDGE_PATH = Path(__file__).resolve().parents[2] / "tools" / "ops" / "homelab-kanban-bridge.py"
SPEC = importlib.util.spec_from_file_location("homelab_kanban_bridge", str(BRIDGE_PATH))
bridge = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(bridge)

SCHEMA = """
CREATE TABLE tasks (
    id TEXT PRIMARY KEY,
    title TEXT NOT NULL,
    body TEXT,
    assignee TEXT,
    status TEXT NOT NULL,
    priority INTEGER DEFAULT 0,
    created_by TEXT,
    created_at INTEGER NOT NULL,
    workspace_kind TEXT NOT NULL DEFAULT 'scratch',
    claim_lock TEXT,
    claim_expires INTEGER,
    idempotency_key TEXT,
    max_retries INTEGER,
    block_kind TEXT
);
CREATE TABLE task_links (
    parent_id TEXT NOT NULL,
    child_id TEXT NOT NULL,
    PRIMARY KEY (parent_id, child_id)
);
CREATE TABLE task_comments (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    task_id TEXT NOT NULL,
    author TEXT NOT NULL,
    body TEXT NOT NULL,
    created_at INTEGER NOT NULL
);
CREATE TABLE task_events (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    task_id TEXT NOT NULL,
    run_id INTEGER,
    kind TEXT NOT NULL,
    payload TEXT,
    created_at INTEGER NOT NULL
);
"""


class FakeMCP:
    def __init__(self, tasks, attempts_by_task):
        self.tasks = tasks
        self.attempts_by_task = attempts_by_task

    def list_tasks(self):
        return self.tasks

    def list_task_attempts(self, task_id):
        return self.attempts_by_task.get(task_id, [])


def init_db(db_path: Path) -> None:
    conn = sqlite3.connect(str(db_path))
    conn.executescript(SCHEMA)
    conn.commit()
    conn.close()


def insert_card(db_path: Path, card_id: str, status: str = "running", body: str = "", idem: str | None = None) -> None:
    conn = sqlite3.connect(str(db_path))
    conn.execute(
        "INSERT INTO tasks (id, title, body, status, created_at, idempotency_key) VALUES (?, ?, ?, ?, ?, ?)",
        (card_id, f"card {card_id}", body, status, 1000, idem),
    )
    conn.commit()
    conn.close()


class HomelabKanbanBridgeTests(unittest.TestCase):
    def test_bootstrap_seeds_silently_without_notify_or_kanban_write(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            db = root / "kanban.db"
            state = root / "state.json"
            init_db(db)
            insert_card(db, "card-1", status="review", idem="k-1")
            sent = []
            mcp = FakeMCP(
                [{"id": "t-1", "repository": "o/r", "base_ref": "main", "objective": "old", "state": "SUCCEEDED", "idempotency_key": "k-1"}],
                {},
            )
            rep = bridge.run_once(
                mcp_client=mcp,
                kanban_db=db,
                state_file=state,
                webcodex_url="https://webcodex.example.invalid",
                kanban_url="https://hermes.example.invalid/kanban?profile=default",
                send_fn=lambda msg: sent.append(msg) or True,
            )
            self.assertTrue(rep["bootstrapped"])
            self.assertEqual(sent, [])
            self.assertEqual(rep["kanban_synced"], [])
            saved = json.loads(state.read_text(encoding="utf-8"))
            self.assertEqual(saved["notified_states"]["t-1"], "SUCCEEDED")

    def test_succeeded_syncs_card_notifies_escaped_html_and_is_idempotent(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            db = root / "kanban.db"
            state = root / "state.json"
            init_db(db)
            insert_card(db, "card-ok", status="running", body="ref t-ok", idem="k-ok")
            sent = []
            mcp = FakeMCP(
                [{"id": "t-ok", "repository": "o/r", "base_ref": "main", "objective": "<script>&\"test\"", "state": "SUCCEEDED", "idempotency_key": "k-ok"}],
                {"t-ok": [{"id": "a-1", "model_profile": "worker", "state": "COMPLETED"}]},
            )
            rep1 = bridge.run_once(
                mcp_client=mcp,
                kanban_db=db,
                state_file=state,
                webcodex_url="https://webcodex.example.invalid",
                kanban_url="https://hermes.example.invalid/kanban?profile=default",
                send_fn=lambda msg: sent.append(msg) or True,
                auto_bootstrap=False,
            )
            rep2 = bridge.run_once(
                mcp_client=mcp,
                kanban_db=db,
                state_file=state,
                webcodex_url="https://webcodex.example.invalid",
                kanban_url="https://hermes.example.invalid/kanban?profile=default",
                send_fn=lambda msg: sent.append(msg) or True,
                auto_bootstrap=False,
            )
            self.assertEqual(rep1["notified"], ["t-ok"])
            self.assertEqual(rep2["notified"], [])
            self.assertEqual(len(sent), 1)
            self.assertIn("&lt;script&gt;&amp;&quot;test&quot;", sent[0])
            self.assertIn("https://webcodex.example.invalid/#task=t-ok", sent[0])
            self.assertIn("codex-publish --task t-ok --confirm --draft", sent[0])
            conn = sqlite3.connect(str(db))
            status = conn.execute("SELECT status FROM tasks WHERE id='card-ok'").fetchone()[0]
            comments = conn.execute("SELECT body FROM task_comments WHERE task_id='card-ok'").fetchall()
            conn.close()
            self.assertEqual(status, "review")
            self.assertEqual(len(comments), 1)
            self.assertIn("[homelab-bridge task=t-ok state=SUCCEEDED]", comments[0][0])

    def test_failed_creates_linked_retry_and_escalates_over_budget(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            db = root / "kanban.db"
            state = root / "state.json"
            init_db(db)
            insert_card(db, "card-f1", status="running", idem="k-1")
            insert_card(db, "card-f2", status="running", idem="k-2-retry-2")
            sent = []
            mcp = FakeMCP(
                [
                    {"id": "t-f1", "repository": "o/r", "base_ref": "main", "objective": "fix bug", "state": "FAILED", "idempotency_key": "k-1"},
                    {"id": "t-f2", "repository": "o/r", "base_ref": "main", "objective": "fix bug 2", "state": "FAILED", "idempotency_key": "k-2-retry-2"},
                ],
                {
                    "t-f1": [{"id": "a-1", "model_profile": "worker", "state": "FAILED", "failure_code": "validation_failed", "failure_detail": "boom"}],
                    "t-f2": [{"id": "a-2", "model_profile": "worker", "state": "FAILED", "failure_code": "execution_failed", "failure_detail": "boom2"}],
                },
            )
            rep = bridge.run_once(
                mcp_client=mcp,
                kanban_db=db,
                state_file=state,
                webcodex_url="https://webcodex.example.invalid",
                kanban_url="https://hermes.example.invalid/kanban?profile=default",
                send_fn=lambda msg: sent.append(msg) or True,
                max_retries=2,
                auto_bootstrap=False,
            )
            self.assertEqual(len(rep["retry_cards_created"]), 2)
            conn = sqlite3.connect(str(db))
            p1 = conn.execute("SELECT status, block_kind FROM tasks WHERE id='card-f1'").fetchone()
            c1 = conn.execute("SELECT status, idempotency_key, body FROM tasks WHERE idempotency_key='k-1-retry-1'").fetchone()
            c2 = conn.execute("SELECT status, idempotency_key FROM tasks WHERE idempotency_key='k-2-retry-3'").fetchone()
            link_cnt = conn.execute("SELECT count(*) FROM task_links WHERE parent_id='card-f1'").fetchone()[0]
            ev_payload = conn.execute("SELECT payload FROM task_events WHERE kind='retry_card_created' AND task_id=(SELECT id FROM tasks WHERE idempotency_key='k-1-retry-1')").fetchone()[0]
            conn.close()
            self.assertEqual(p1, ("blocked", "transient"))
            self.assertEqual(c1[:2], ("todo", "k-1-retry-1"))
            self.assertIn("prior_card_id: `card-f1`", c1[2])
            self.assertEqual(c2, ("triage", "k-2-retry-3"))
            self.assertEqual(link_cnt, 0)
            self.assertEqual(json.loads(ev_payload)["parent_card_id"], "card-f1")

    def test_unknown_blocks_without_creating_retry_card(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            db = root / "kanban.db"
            state = root / "state.json"
            init_db(db)
            insert_card(db, "card-u", status="running", idem="k-u")
            sent = []
            mcp = FakeMCP(
                [{"id": "t-u", "repository": "o/r", "base_ref": "main", "objective": "unclear", "state": "FAILED", "idempotency_key": "k-u"}],
                {"t-u": [{"id": "a-u", "model_profile": "worker", "state": "UNKNOWN", "failure_code": "outcome_unknown"}]},
            )
            rep = bridge.run_once(
                mcp_client=mcp,
                kanban_db=db,
                state_file=state,
                webcodex_url="https://webcodex.example.invalid",
                kanban_url="https://hermes.example.invalid/kanban?profile=default",
                send_fn=lambda msg: sent.append(msg) or True,
                auto_bootstrap=False,
            )
            self.assertEqual(rep["retry_cards_created"], [])
            self.assertEqual(len(sent), 1)
            self.assertIn("禁止盲目重放", sent[0])
            conn = sqlite3.connect(str(db))
            total_cards = conn.execute("SELECT count(*) FROM tasks").fetchone()[0]
            row = conn.execute("SELECT status, block_kind FROM tasks WHERE id='card-u'").fetchone()
            conn.close()
            self.assertEqual(total_cards, 1)
            self.assertEqual(row, ("blocked", "needs_input"))

    def test_telegram_failure_retries_on_next_tick_and_non_kanban_task_works(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            db = root / "kanban.db"
            state = root / "state.json"
            init_db(db)
            outcomes = [False, True]
            sent = []
            mcp = FakeMCP(
                [{"id": "t-direct", "repository": "o/r", "base_ref": "main", "objective": "direct", "state": "SUCCEEDED", "idempotency_key": "k-d"}],
                {"t-direct": [{"id": "a-d", "model_profile": "worker", "state": "COMPLETED"}]},
            )

            def flaky_send(msg):
                sent.append(msg)
                return outcomes.pop(0)

            rep1 = bridge.run_once(
                mcp_client=mcp,
                kanban_db=db,
                state_file=state,
                webcodex_url="https://webcodex.example.invalid",
                kanban_url="https://hermes.example.invalid/kanban?profile=default",
                send_fn=flaky_send,
                auto_bootstrap=False,
            )
            rep2 = bridge.run_once(
                mcp_client=mcp,
                kanban_db=db,
                state_file=state,
                webcodex_url="https://webcodex.example.invalid",
                kanban_url="https://hermes.example.invalid/kanban?profile=default",
                send_fn=flaky_send,
                auto_bootstrap=False,
            )
            self.assertEqual(rep1["notify_failures"], ["t-direct"])
            self.assertEqual(rep2["notified"], ["t-direct"])
            self.assertEqual(len(sent), 2)
            conn = sqlite3.connect(str(db))
            self.assertEqual(conn.execute("SELECT count(*) FROM tasks").fetchone()[0], 0)
            conn.close()


if __name__ == "__main__":
    unittest.main()
