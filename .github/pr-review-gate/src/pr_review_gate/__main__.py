"""Workflow entry point. This code runs only from the trusted base revision."""

from __future__ import annotations

import argparse
import asyncio
import json
import os
from pathlib import Path
import sys

from .coordinator import run_roles
from .github import GitHubClient
from .prepare import prepare
from .publisher import publish


def _read_object(path: Path) -> dict:
    value = json.loads(path.read_text(encoding="utf-8"))
    if not isinstance(value, dict):
        raise ValueError("Expected a JSON object")
    return value


def _write_object(path: Path, value: dict) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    temp = path.with_suffix(path.suffix + ".tmp")
    temp.write_text(json.dumps(value, ensure_ascii=False, sort_keys=True) + "\n", encoding="utf-8")
    temp.replace(path)


def _parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(prog="pr-review-gate")
    sub = parser.add_subparsers(dest="command", required=True)
    first = sub.add_parser("prepare", help="resolve PR and open a pending GitHub check")
    first.add_argument("--repo", required=True, help="owner/repo")
    first.add_argument("--workflow-run-id", type=int, required=True)
    first.add_argument("--workflow-run-attempt", type=int, required=True)
    first.add_argument("--pr-number", type=int)
    first.add_argument("--output", required=True, type=Path)

    second = sub.add_parser("review", help="run three isolated review roles")
    second.add_argument("--prepared", required=True, type=Path)
    second.add_argument("--model", required=True)
    second.add_argument("--api-base", required=True)
    second.add_argument("--profile", default="observe")
    second.add_argument("--output", required=True, type=Path)

    third = sub.add_parser("publish", help="submit a formal review and conclude its check")
    third.add_argument("--prepared", required=True, type=Path)
    third.add_argument("--review", required=True, type=Path)
    return parser


def main(argv: list[str] | None = None) -> int:
    args = _parser().parse_args(argv)
    try:
        if args.command == "prepare":
            owner, repo = args.repo.split("/", 1)
            event_path = Path(os.environ["GITHUB_EVENT_PATH"])
            event = _read_object(event_path)
            client = GitHubClient(os.environ["GH_APP_TOKEN"])
            prepared = prepare(
                client,
                owner=owner,
                repo=repo,
                event=event,
                event_name=os.environ["GITHUB_EVENT_NAME"],
                run_id=args.workflow_run_id,
                run_attempt=args.workflow_run_attempt,
                manual_pr_number=args.pr_number,
            )
            _write_object(args.output, prepared)
            return 0

        if args.command == "review":
            prepared = _read_object(args.prepared)
            if prepared.get("status") != "ready":
                raise ValueError("No reviewable PR was prepared")
            pr_url = (
                f"https://github.com/{prepared['owner']}/{prepared['repo']}"
                f"/pull/{prepared['pr_number']}"
            )
            envelope = asyncio.run(run_roles(
                pr_url,
                prepared["head_sha"],
                prepared["base_sha"],
                args.model,
                args.api_base,
                args.profile,
                args.output.parent / "roles",
            ))
            _write_object(args.output, envelope)
            return 0 if envelope["decision"] in {"APPROVE", "REQUEST_CHANGES", "MANUAL", "OBSERVE"} else 1

        prepared = _read_object(args.prepared)
        try:
            envelope = _read_object(args.review)
        except (OSError, ValueError, json.JSONDecodeError):
            envelope = {}
        client = GitHubClient(os.environ["GH_APP_TOKEN"])
        app_login = os.environ["GH_APP_LOGIN"]
        outcome = publish(client, envelope, prepared, app_login=app_login)
        # A successfully published blocker is still an expected workflow outcome;
        # the per-commit GitHub check is what enforces the merge policy.
        return 0 if outcome["status"] not in {"invalid", "stale"} else 1
    except Exception:
        # Never print exception text: upstream clients may include credential or PR data.
        print(f"pr-review-gate {args.command} failed; inspect trusted workflow diagnostics", file=sys.stderr)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
