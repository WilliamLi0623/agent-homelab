import contextlib
import importlib.util
import io
import json
import sqlite3
import tempfile
import unittest
from pathlib import Path
from unittest import mock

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


def _task(task_id: str, state: str, idem: str = "") -> dict:
    return {
        "id": task_id,
        "repository": "owner/repo",
        "base_ref": "main",
        "objective": f"objective of {idem}",
        "state": state,
        "idempotency_key": idem,
    }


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

    def _run(self, root, mcp, sent, **kwargs):
        kwargs.setdefault("send_fn", lambda msg: sent.append(msg) or True)
        kwargs.setdefault("auto_bootstrap", False)
        return bridge.run_once(
            mcp_client=mcp,
            kanban_db=root / "kanban.db",
            state_file=root / "state.json",
            webcodex_url="https://webcodex.example.invalid",
            kanban_url="https://hermes.example.invalid/kanban?profile=default",
            **kwargs,
        )

    def test_one_failing_task_does_not_lose_other_tasks(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            init_db(root / "kanban.db")
            for name in ("a", "b", "c"):
                insert_card(root / "kanban.db", f"card-{name}", idem=f"k-{name}")
            sent = []
            broken = {"t-b"}

            class PartlyBrokenMCP(FakeMCP):
                def list_task_attempts(self, task_id):
                    if task_id in broken:
                        raise bridge.BridgeError("attempts unavailable")
                    return super().list_task_attempts(task_id)

            mcp = PartlyBrokenMCP([_task(f"t-{n}", "SUCCEEDED", f"k-{n}") for n in ("a", "b", "c")], {})
            rep1 = self._run(root, mcp, sent)
            rep2 = self._run(root, mcp, sent)
            self.assertEqual(rep1["notified"], ["t-a", "t-c"])
            self.assertEqual([e["task_id"] for e in rep1["errors"]], ["t-b"])
            self.assertEqual(rep2["notified"], [])
            self.assertEqual([e["task_id"] for e in rep2["errors"]], ["t-b"])
            saved = json.loads((root / "state.json").read_text(encoding="utf-8"))
            self.assertEqual(saved["notified_states"], {"t-a": "SUCCEEDED", "t-c": "SUCCEEDED"})
            self.assertEqual(saved["kanban_synced"], {"t-a": "SUCCEEDED", "t-c": "SUCCEEDED"})

            broken.clear()
            rep3 = self._run(root, mcp, sent)
            self.assertEqual(rep3["notified"], ["t-b"])
            self.assertEqual(rep3["errors"], [])
            self.assertEqual(len(sent), 3)

    def test_state_is_saved_before_the_next_task_is_processed(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            init_db(root / "kanban.db")
            sent = []

            class KilledMCP(FakeMCP):
                def list_task_attempts(self, task_id):
                    if task_id == "t-b":
                        raise KeyboardInterrupt
                    return []

            mcp = KilledMCP([_task("t-a", "SUCCEEDED", "k-a"), _task("t-b", "SUCCEEDED", "k-b")], {})
            with self.assertRaises(KeyboardInterrupt):
                self._run(root, mcp, sent)
            saved = json.loads((root / "state.json").read_text(encoding="utf-8"))
            self.assertEqual(saved["notified_states"], {"t-a": "SUCCEEDED"})

    def test_sync_is_saved_before_the_message_is_sent(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            init_db(root / "kanban.db")
            insert_card(root / "kanban.db", "card-a", idem="k-a")
            mcp = FakeMCP([_task("t-a", "SUCCEEDED", "k-a")], {})

            def raising_send(_msg):
                raise ValueError("unknown url type: https://telegram.example.invalid/botsecret-marker")

            rep = self._run(root, mcp, [], send_fn=raising_send)
            self.assertEqual(rep["notify_failures"], ["t-a"])
            self.assertNotIn("secret-marker", json.dumps(rep))
            saved = json.loads((root / "state.json").read_text(encoding="utf-8"))
            self.assertEqual(saved["kanban_synced"], {"t-a": "SUCCEEDED"})
            self.assertEqual(saved["notified_states"], {})

    def test_state_write_failure_stops_the_tick(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            init_db(root / "kanban.db")
            sent = []
            mcp = FakeMCP([_task(f"t-{n}", "SUCCEEDED", f"k-{n}") for n in ("a", "b")], {})
            with mock.patch.object(bridge.os, "replace", side_effect=OSError("disk full")):
                with self.assertRaises(bridge.StateSaveError):
                    self._run(root, mcp, sent)
            self.assertEqual(sent, [])

    def test_retry_card_refusal_is_reported_once_and_does_not_abort(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            init_db(root / "kanban.db")
            insert_card(root / "kanban.db", "card-a", idem="k-a")
            sent = []
            mcp = FakeMCP(
                [_task("t-a", "CANCELLED", "k-a"), _task("t-b", "SUCCEEDED", "k-b")],
                {"t-a": [{"id": "a-1", "model_profile": "worker", "state": "CREATED"}]},
            )
            rep1 = self._run(root, mcp, sent)
            rep2 = self._run(root, mcp, sent)
            self.assertEqual(rep1["notified"], ["t-a", "t-b"])
            self.assertEqual(rep1["retry_cards_created"], [])
            self.assertEqual([e["task_id"] for e in rep1["errors"]], ["t-a"])
            self.assertIn("non-terminal state", rep1["errors"][0]["error"])
            self.assertEqual(rep2["notified"], [])
            self.assertEqual(rep2["errors"], [])
            self.assertEqual(len(sent), 2)

    def test_main_exits_non_zero_when_a_task_failed(self):
        with tempfile.TemporaryDirectory() as tmp:
            state = Path(tmp) / "state.json"
            state.write_text('{"version": 1}', encoding="utf-8")

            class BrokenMCP(FakeMCP):
                def initialize(self):
                    pass

                def list_task_attempts(self, task_id):
                    raise bridge.BridgeError("attempts unavailable")

            mcp = BrokenMCP([_task("t-a", "SUCCEEDED", "k-a")], {})
            argv = ["--state-file", str(state), "--kanban-db", str(Path(tmp) / "kanban.db"), "--no-telegram"]
            stdout, stderr = io.StringIO(), io.StringIO()
            with mock.patch.object(bridge, "MCPClient", lambda *a, **k: mcp), mock.patch.dict(
                bridge.os.environ, {"CODEX_MCP_GATEWAY_TOKEN": "test-value"}
            ), contextlib.redirect_stdout(stdout), contextlib.redirect_stderr(stderr):
                self.assertEqual(bridge.main(argv), 1)
            self.assertIn("errors=1", stdout.getvalue())
            self.assertIn("t-a", stderr.getvalue())

    def test_resync_does_not_select_own_retry_card(self):
        for link in ("body", "comment"):
            with self.subTest(link=link), tempfile.TemporaryDirectory() as tmp:
                db = Path(tmp) / "kanban.db"
                init_db(db)
                insert_card(db, "card-1", body="ref t-1" if link == "body" else "")
                if link == "comment":
                    conn = sqlite3.connect(str(db))
                    conn.execute(
                        "INSERT INTO task_comments (task_id, author, body, created_at) VALUES ('card-1', 'user', 'ref t-1', 1)"
                    )
                    conn.commit()
                    conn.close()
                task = _task("t-1", "FAILED", "k-1")
                attempts = [{"id": "a-1", "model_profile": "worker", "state": "EXECUTION_FAILED"}]
                results = [
                    bridge.sync_kanban_card(db, task, attempts, "FAILED", "https://webcodex.example.invalid", 2)
                    for _ in range(2)
                ]
                self.assertEqual([r["card_id"] for r in results], ["card-1", "card-1"])
                self.assertEqual(results[0]["retry_card_id"], results[1]["retry_card_id"])
                conn = sqlite3.connect(str(db))
                status = conn.execute("SELECT status FROM tasks WHERE id = ?", (results[0]["retry_card_id"],)).fetchone()[0]
                # The retry card's own later task still finds it through the idempotency key.
                linked = bridge.find_linked_kanban_card(conn, _task("t-2", "FAILED", "k-1-retry-1"))
                conn.close()
                self.assertEqual(status, "todo")
                self.assertEqual(linked, results[0]["retry_card_id"])

    def test_second_failure_after_new_attempt_is_reported(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            init_db(root / "kanban.db")
            insert_card(root / "kanban.db", "card-1", idem="k-1")
            sent = []
            first = {"id": "a-1", "model_profile": "worker", "state": "EXECUTION_FAILED"}
            second = {"id": "a-2", "model_profile": "worker", "state": "EXECUTION_FAILED"}
            for state, attempts in (
                ("FAILED", [first]),
                ("RUNNING", [first, dict(second, state="RUNNING")]),
                ("FAILED", [first, second]),
                ("FAILED", [first, second]),
            ):
                self._run(root, FakeMCP([_task("t-1", state, "k-1")], {"t-1": attempts}), sent)
            self.assertEqual(len(sent), 2)
            self.assertIn("a-2", sent[1])
            conn = sqlite3.connect(str(root / "kanban.db"))
            comments = [r[0] for r in conn.execute("SELECT body FROM task_comments WHERE author='homelab-bridge' ORDER BY id")]
            cards = conn.execute("SELECT count(*) FROM tasks").fetchone()[0]
            conn.close()
            self.assertEqual(len(comments), 2)
            self.assertIn("a-2", comments[1])
            self.assertEqual(cards, 2)

    def test_retry_card_of_an_earlier_attempt_does_not_hide_the_manual_hint(self):
        first = {"id": "a-1", "model_profile": "worker", "state": "EXECUTION_FAILED"}
        # An attempt that never left CREATED makes the retry card helper refuse.
        second = {"id": "a-2", "model_profile": "worker", "state": "CREATED"}
        for seen_active in (True, False):
            with self.subTest(seen_active=seen_active), tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                init_db(root / "kanban.db")
                insert_card(root / "kanban.db", "card-1", idem="k-1")
                sent = []
                failed = FakeMCP([_task("t-1", "FAILED", "k-1")], {"t-1": [first]})
                cancelled = FakeMCP([_task("t-1", "CANCELLED", "k-1")], {"t-1": [first, second]})
                old_card = self._run(root, failed, sent)["retry_cards_created"][0]
                if seen_active:
                    self._run(root, FakeMCP([_task("t-1", "RUNNING", "k-1")], {}), sent)
                    saved = json.loads((root / "state.json").read_text(encoding="utf-8"))
                    self.assertEqual(saved["retry_cards"], {})
                rep = self._run(root, cancelled, sent, send_fn=lambda _msg: False)
                self.assertEqual(rep["notify_failures"], ["t-1"])
                self.assertIn("retry card refused", rep["errors"][0]["error"])
                self._run(root, cancelled, sent)
                self.assertEqual(len(sent), 2)
                self.assertIn(old_card, sent[0])
                self.assertIn("a-2", sent[1])
                self.assertIn("homelab-create-retry-card.py", sent[1])

    def test_retry_card_of_an_earlier_attempt_is_not_shown_as_the_new_one(self):
        first = {"id": "a-1", "model_profile": "worker", "state": "EXECUTION_FAILED"}
        second = {"id": "a-2", "model_profile": "worker", "state": "EXECUTION_FAILED"}
        running = FakeMCP([_task("t-1", "RUNNING", "k-1")], {})
        for state, seen_active, first_send in (
            ("FAILED", True, True),
            ("CANCELLED", False, True),
            ("FAILED", True, False),
        ):
            with self.subTest(state=state, first_send=first_send), tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                init_db(root / "kanban.db")
                insert_card(root / "kanban.db", "card-1", idem="k-1")
                sent = []
                old_card = self._run(root, FakeMCP([_task("t-1", "FAILED", "k-1")], {"t-1": [first]}), sent)[
                    "retry_cards_created"
                ][0]
                conn = sqlite3.connect(str(root / "kanban.db"))
                # The objective is free text and must not vouch for the card.
                conn.execute(
                    "UPDATE tasks SET status = 'done', body = body || '- prior_attempt_id: `a-2`' WHERE id = ?",
                    (old_card,),
                )
                conn.commit()
                conn.close()
                if seen_active:
                    self._run(root, running, sent)
                again = FakeMCP([_task("t-1", state, "k-1")], {"t-1": [first, second]})
                rep = self._run(root, again, sent, send_fn=lambda msg: sent.append(msg) or first_send)
                self.assertEqual(rep["retry_cards_created"], [])
                self.assertEqual([e["task_id"] for e in rep["errors"]], ["t-1"])
                self.assertIn(old_card, rep["errors"][0]["error"])
                self.assertIn("a-2", sent[1])
                self.assertNotIn("已建重试卡", sent[1])
                self.assertIn(f"<code>{old_card}</code> (done) 占用", sent[1])
                saved = json.loads((root / "state.json").read_text(encoding="utf-8"))
                self.assertEqual(saved["retry_cards"], {})
                rep = self._run(root, again, sent)
                self.assertEqual(rep["errors"], [])
                self.assertEqual(len(sent), 2 if first_send else 3)
                if not first_send:
                    # The holder is not kept in the state file; the hint says the helper may refuse.
                    self.assertNotIn("已建重试卡", sent[2])
                    self.assertIn("重试键已被占用", sent[2])

    def test_retry_card_of_the_current_attempt_survives_a_failed_send(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            init_db(root / "kanban.db")
            insert_card(root / "kanban.db", "card-1", idem="k-1")
            attempts = {"t-1": [{"id": "a-1", "model_profile": "worker", "state": "EXECUTION_FAILED"}]}
            mcp = FakeMCP([_task("t-1", "FAILED", "k-1")], attempts)
            sent = []
            rep = self._run(root, mcp, sent, send_fn=lambda _msg: False)
            self.assertEqual(rep["notify_failures"], ["t-1"])
            self.assertEqual(len(rep["retry_cards_created"]), 1)
            saved = json.loads((root / "state.json").read_text(encoding="utf-8"))
            self.assertEqual(saved["retry_cards"], {"t-1": rep["retry_cards_created"][0]})
            self.assertEqual(self._run(root, mcp, sent)["notified"], ["t-1"])
            self.assertEqual(len(sent), 1)
            self.assertNotIn("homelab-create-retry-card.py", sent[0])

    def test_dry_run_changes_neither_state_nor_kanban_and_sends_nothing(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            init_db(root / "kanban.db")
            insert_card(root / "kanban.db", "card-2", idem="k-2")
            recorded = {"t-1": "FAILED"}
            old = {"version": 1, "notified_states": recorded, "kanban_synced": recorded, "retry_cards": {"t-1": "retry-x"}}
            (root / "state.json").write_text(json.dumps(old), encoding="utf-8")
            files = [root / "state.json", root / "kanban.db"]
            before = [f.read_bytes() for f in files]
            failed = {"t-2": [{"id": "a-1", "model_profile": "worker", "state": "EXECUTION_FAILED"}]}
            active, settled = _task("t-1", "RUNNING", "k-1"), _task("t-2", "FAILED", "k-2")
            sent = []
            for tasks in ([active], [settled], [active, settled]):
                with self.subTest(tasks=[t["id"] for t in tasks]):
                    rep = self._run(root, FakeMCP(tasks, failed), sent, dry_run=True)
                    self.assertEqual(rep["notified"], ["t-2"] if settled in tasks else [])
                    self.assertEqual(rep["errors"], [])
                    self.assertEqual([f.read_bytes() for f in files], before)
            self.assertEqual(sent, [])

    def test_known_limit_same_outcome_of_an_unseen_attempt_is_not_reported(self):
        """Pins a limit, not a wish: list_tasks has no field that changes with an attempt."""
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            init_db(root / "kanban.db")
            insert_card(root / "kanban.db", "card-1", idem="k-1")
            sent = []
            attempts = [{"id": "a-1", "model_profile": "worker", "state": "EXECUTION_FAILED"}]
            mcp = FakeMCP([_task("t-1", "FAILED", "k-1")], {"t-1": attempts})
            self._run(root, mcp, sent)
            # Attempt a-2 starts and fails between two polls: the listing is unchanged.
            attempts.append({"id": "a-2", "model_profile": "worker", "state": "EXECUTION_FAILED"})
            with mock.patch.object(mcp, "list_task_attempts", wraps=mcp.list_task_attempts) as listed:
                rep = self._run(root, mcp, sent)
            self.assertEqual((rep["notified"], rep["kanban_synced"], rep["errors"]), ([], [], []))
            self.assertEqual(len(sent), 1)
            # A settled task costs no request of its own on each poll.
            listed.assert_not_called()
            # A different outcome is visible in the listing and is reported.
            attempts.append({"id": "a-3", "model_profile": "worker", "state": "COMPLETED"})
            mcp.tasks = [_task("t-1", "SUCCEEDED", "k-1")]
            self.assertEqual(self._run(root, mcp, sent)["notified"], ["t-1"])
            self.assertIn("a-3", sent[1])

    def test_old_format_state_suppresses_all_historical_entries(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            init_db(root / "kanban.db")
            states = ["SUCCEEDED", "FAILED", "CANCELLED", "UNKNOWN"]
            recorded = {f"t-{i}": states[i % 4] for i in range(60)}
            tasks, attempts = [], {}
            for i, (tid, state) in enumerate(recorded.items()):
                insert_card(root / "kanban.db", f"card-{i}", status="review", idem=f"k-{i}")
                # The Controller reports FAILED for a task whose attempt is UNKNOWN.
                tasks.append(_task(tid, "FAILED" if state == "UNKNOWN" else state, f"k-{i}"))
                attempts[tid] = [
                    {"id": f"a-{i}-1", "state": "EXECUTION_FAILED"},
                    {"id": f"a-{i}-2", "state": "UNKNOWN" if state == "UNKNOWN" else "COMPLETED"},
                ]
            old = {"version": 1, "notified_states": recorded, "kanban_synced": dict(recorded), "retry_cards": {"t-1": "retry-x"}}
            (root / "state.json").write_text(json.dumps(old, indent=2, sort_keys=True) + "\n", encoding="utf-8")
            sent = []
            for tick_tasks in (
                tasks,
                # An unreadable state, or a task missing from one listing, is not proof of a new attempt.
                [dict(t, state="") for t in tasks[:20]] + [dict(t, state="SOMETHING_NEW") for t in tasks[20:40]],
                tasks,
            ):
                rep = self._run(root, FakeMCP(tick_tasks, attempts), sent, auto_bootstrap=True)
                self.assertFalse(rep["bootstrapped"])
                self.assertEqual((rep["notified"], rep["kanban_synced"], rep["errors"]), ([], [], []))
            self.assertEqual(sent, [])
            self.assertEqual(json.loads((root / "state.json").read_text(encoding="utf-8")), old)
            conn = sqlite3.connect(str(root / "kanban.db"))
            self.assertEqual(conn.execute("SELECT count(*) FROM task_comments").fetchone()[0], 0)
            self.assertEqual(conn.execute("SELECT count(*) FROM tasks WHERE status != 'review'").fetchone()[0], 0)
            conn.close()


if __name__ == "__main__":
    unittest.main()
