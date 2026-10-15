"""Run isolated reviewer processes concurrently and apply the local policy."""

from __future__ import annotations

import asyncio
import json
import os
from pathlib import Path
import sys
from typing import Any

from .policy import PROFILES, ROLES, evaluate_roles


async def _run_one(
    role: str,
    pr_url: str,
    expected_head: str,
    expected_base: str,
    model: str,
    api_base: str,
    output_dir: Path,
    timeout: float,
) -> dict[str, Any]:
    output = output_dir / f"{role}.json"
    output.unlink(missing_ok=True)
    args = [
        sys.executable, "-m", "pr_review_gate.reviewer",
        "--pr-url", pr_url,
        "--role", role,
        "--expected-head", expected_head,
        "--expected-base", expected_base,
        "--model", model,
        "--api-base", api_base,
        "--output", str(output),
    ]
    try:
        proc = await asyncio.create_subprocess_exec(
            *args,
            env=os.environ.copy(),
            stdout=asyncio.subprocess.DEVNULL,
            stderr=asyncio.subprocess.DEVNULL,
        )
        try:
            await asyncio.wait_for(proc.communicate(), timeout)
        except asyncio.TimeoutError:
            proc.kill()
            await proc.communicate()
            return {"status": "error", "reason": "reviewer timed out"}
        if proc.returncode != 0:
            # Do not return stderr: a dependency could print the API key.
            return {"status": "error", "reason": f"reviewer exited {proc.returncode}"}
        if not output.is_file() or output.stat().st_size > 2_000_000:
            return {"status": "error", "reason": "reviewer output missing or oversized"}
        value = json.loads(output.read_text(encoding="utf-8"))
        if not isinstance(value, dict):
            return {"status": "error", "reason": "reviewer output is not an object"}
        return value
    except (OSError, ValueError, json.JSONDecodeError):
        return {"status": "error", "reason": "reviewer could not return valid JSON"}


async def run_roles(
    pr_url: str,
    expected_head: str,
    expected_base: str,
    model: str,
    api_base: str,
    profile: str,
    output_dir: str | Path,
    timeout: float = 600,
) -> dict[str, Any]:
    """Review one immutable PR snapshot with three independent role processes."""
    if timeout <= 0:
        raise ValueError("timeout must be positive")
    if profile not in PROFILES:
        raise ValueError(f"unknown profile: {profile}")
    destination = Path(output_dir)
    destination.mkdir(parents=True, exist_ok=True)
    values = await asyncio.gather(*(
        _run_one(role, pr_url, expected_head, expected_base, model, api_base, destination, timeout)
        for role in ROLES
    ))
    results = dict(zip(ROLES, values))
    decision, summary, digest = evaluate_roles(results, profile, expected_head, expected_base)
    proposed_decision = (
        evaluate_roles(results, "strict", expected_head, expected_base)[0]
        if profile == "observe" else decision
    )
    return {
        "schema_version": 1,
        "head_sha": expected_head,
        "base_sha": expected_base,
        "input_digest": digest,
        "profile": profile,
        "roles": results,
        "decision": decision,
        "proposed_decision": proposed_decision,
        "summary": summary,
    }
