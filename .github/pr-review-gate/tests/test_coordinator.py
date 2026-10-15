import asyncio
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

from pr_review_gate.coordinator import run_roles
from test_policy import BASE, HEAD, result


class CoordinatorTests(unittest.IsolatedAsyncioTestCase):
    async def test_concurrent_roles_and_single_digest(self):
        active = 0
        peak = 0

        async def fake_run_one(role, *args):
            nonlocal active, peak
            active += 1
            peak = max(peak, active)
            await asyncio.sleep(0.01)
            active -= 1
            return result(role)

        with tempfile.TemporaryDirectory() as tmp, patch("pr_review_gate.coordinator._run_one", fake_run_one):
            envelope = await run_roles("https://github.com/example/repo/pull/1", HEAD, BASE, "model", "https://api.example/v1", "strict", tmp)
        self.assertEqual(peak, 3)
        self.assertEqual(envelope["decision"], "APPROVE")
        self.assertEqual(envelope["schema_version"], 1)
        self.assertEqual(envelope["profile"], "strict")
        self.assertEqual(envelope["proposed_decision"], "APPROVE")
        self.assertEqual(envelope["input_digest"], result("quality")["input_digest"])

    async def test_process_error_blocks_approval(self):
        async def fake_run_one(role, *args):
            return {"status": "error"} if role == "security" else result(role)

        with tempfile.TemporaryDirectory() as tmp, patch("pr_review_gate.coordinator._run_one", fake_run_one):
            envelope = await run_roles("url", HEAD, BASE, "model", "api", "permissive", Path(tmp))
        self.assertEqual(envelope["decision"], "MANUAL")
        self.assertIsNone(envelope["input_digest"])

    async def test_observe_reports_blocking_proposal_without_formal_decision(self):
        issue = {"title": "Secret exposure", "body": "Secret appears in log", "file": "app.py", "line": 10}

        async def fake_run_one(role, *args):
            if role == "security":
                return result(role, recommendation="changes_required", risk="high", issues=[issue])
            return result(role)

        with tempfile.TemporaryDirectory() as tmp, patch("pr_review_gate.coordinator._run_one", fake_run_one):
            envelope = await run_roles("url", HEAD, BASE, "model", "api", "observe", tmp)
        self.assertEqual(envelope["decision"], "OBSERVE")
        self.assertEqual(envelope["proposed_decision"], "REQUEST_CHANGES")
        self.assertIn("Proposed REQUEST_CHANGES", envelope["summary"])

    async def test_timeout_validation(self):
        with tempfile.TemporaryDirectory() as tmp:
            with self.assertRaises(ValueError):
                await run_roles("url", HEAD, BASE, "model", "api", "strict", tmp, timeout=0)


if __name__ == "__main__":
    unittest.main()
