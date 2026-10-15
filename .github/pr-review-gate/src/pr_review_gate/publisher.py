"""Publish a completed gate decision with a GitHub App installation token."""

from __future__ import annotations

from urllib.parse import quote

from .policy import evaluate_roles
from .prepare import check_target

REVIEW_MARKER = "<!-- pr-review-gate:v1 -->"


def _finding_lines(envelope: dict) -> list[str]:
    lines = []
    for role_name in ("correctness", "security", "quality"):
        review = envelope["roles"][role_name].get("review") or {}
        for issue in review.get("key_issues_to_review", []):
            if not isinstance(issue, dict):
                continue
            title = str(issue.get("title") or "Issue").strip()
            body = str(issue.get("body") or "").strip()
            location = str(issue.get("file") or "").strip()
            if issue.get("line") is not None and location:
                location += f":{issue['line']}"
            lines.append(f"- **{role_name}: {title}**" + (f" (`{location}`)" if location else "") + (f" — {body}" if body else ""))
    return lines


def _review_body(envelope: dict, summary: str) -> str:
    lines = [summary]
    if envelope["decision"] == "REQUEST_CHANGES":
        lines.extend(_finding_lines(envelope))
    return ("\n\n".join(lines) + f"\n\n{REVIEW_MARKER}")[:60000]


def _current(pr: dict, prepared: dict) -> bool:
    return (
        pr.get("state") == "open"
        and not pr.get("draft")
        and pr.get("head", {}).get("sha") == prepared.get("head_sha")
        and pr.get("base", {}).get("sha") == prepared.get("base_sha")
        and pr.get("base", {}).get("ref") == prepared.get("base_branch")
        and pr.get("head", {}).get("repo", {}).get("id") == prepared.get("head_repo_id")
        and pr.get("head", {}).get("ref") == prepared.get("head_ref")
        and (
            prepared.get("head_repo_id") == prepared.get("repo_id")
            or pr.get("merge_commit_sha") == prepared.get("check_head_sha")
        )
    )


def _valid_result(envelope: dict, prepared: dict) -> bool:
    if not isinstance(envelope, dict) or envelope.get("schema_version") != 1:
        return False
    if envelope.get("head_sha") != prepared.get("head_sha") or envelope.get("base_sha") != prepared.get("base_sha"):
        return False
    if not envelope.get("input_digest") or not isinstance(envelope.get("summary"), str):
        return False
    roles = envelope.get("roles")
    if not isinstance(roles, dict) or set(roles) != {"correctness", "security", "quality"}:
        return False
    return all(
        isinstance(role, dict)
        and role.get("schema_version") == 1
        and role.get("role") == name
        and role.get("status") == "complete"
        and role.get("head_sha") == prepared.get("head_sha")
        and role.get("base_sha") == prepared.get("base_sha")
        and role.get("input_digest") == envelope.get("input_digest")
        and isinstance(role.get("coverage"), dict)
        and role["coverage"].get("complete") is True
        and role["coverage"].get("reasons") == []
        for name, role in roles.items()
    )


def _finish(client, repo_path: str, check_id: int, conclusion: str, title: str, summary: str):
    return client.patch(f"{repo_path}/check-runs/{check_id}", {
        "status": "completed",
        "conclusion": conclusion,
        "output": {"title": title[:255], "summary": summary[:60000] or title},
    })


def publish(
    client,
    envelope: dict,
    prepared: dict,
    *,
    app_login: str,
) -> dict:
    """Submit one formal review, then finish the matching check.

    The caller must construct ``client`` with a GitHub App installation token.
    A failed review API call leaves the check in progress; caller should fail
    the job and retry or explicitly conclude it as failure.
    """
    if prepared.get("status") != "ready" or not prepared.get("check_run_id"):
        raise ValueError("No prepared check to publish")
    if not app_login or not app_login.endswith("[bot]"):
        raise ValueError("Expected GitHub App bot login is required")
    owner = prepared["owner"]
    repo = prepared["repo"]
    repo_path = f"/repos/{quote(owner)}/{quote(repo)}"
    check_id = prepared["check_run_id"]
    pr_path = f"{repo_path}/pulls/{prepared['pr_number']}"
    pr = client.get(pr_path)
    if not _current(pr, prepared) or check_target(client, repo_path, pr, prepared["repo_id"]) != prepared.get("check_head_sha"):
        _finish(client, repo_path, check_id, "action_required", "Review is stale", "PR head, base, draft state, or branch changed. Rerun review.")
        return {"status": "stale", "conclusion": "action_required"}
    decision = envelope.get("decision") if isinstance(envelope, dict) else None
    if decision not in {"APPROVE", "REQUEST_CHANGES", "MANUAL", "OBSERVE"} or not _valid_result(envelope, prepared):
        _finish(client, repo_path, check_id, "failure", "Review failed validation", "The review result is invalid or incomplete.")
        return {"status": "invalid", "conclusion": "failure"}
    try:
        expected_decision, _, expected_digest = evaluate_roles(
            envelope["roles"], envelope["profile"], prepared["head_sha"], prepared["base_sha"]
        )
        proposed_profile = "strict" if envelope["profile"] == "observe" else envelope["profile"]
        expected_proposed, _, proposed_digest = evaluate_roles(
            envelope["roles"], proposed_profile, prepared["head_sha"], prepared["base_sha"]
        )
    except (KeyError, ValueError):
        expected_decision, expected_digest, expected_proposed, proposed_digest = None, None, None, None
    if (
        decision != expected_decision
        or envelope["input_digest"] != expected_digest
        or envelope.get("proposed_decision") != expected_proposed
        or envelope["input_digest"] != proposed_digest
    ):
        _finish(client, repo_path, check_id, "failure", "Review policy mismatch", "The published decision does not match the validated role results and selected profile.")
        return {"status": "invalid", "conclusion": "failure"}
    summary = envelope["summary"].strip() or "AI review completed."
    if decision == "OBSERVE":
        proposed = envelope["proposed_decision"]
        conclusion = {"APPROVE": "success", "REQUEST_CHANGES": "failure", "MANUAL": "action_required"}[proposed]
        check_summary = summary
        if proposed == "REQUEST_CHANGES":
            check_summary = "\n\n".join([summary, *_finding_lines(envelope)])
        _finish(client, repo_path, check_id, conclusion, f"AI review observation: {proposed.lower()}", check_summary)
        return {"status": "observe", "proposed_decision": proposed, "conclusion": conclusion}
    if decision == "MANUAL":
        _finish(client, repo_path, check_id, "action_required", "AI review: manual", summary)
        return {"status": "manual", "conclusion": "action_required"}
    app_reviews = [
        review for review in client.pages(f"{pr_path}/reviews")
        if review.get("user", {}).get("login", "").lower() == app_login.lower()
        and review.get("commit_id") == prepared["head_sha"]
        and REVIEW_MARKER in (review.get("body") or "")
    ]
    latest = max(app_reviews, key=lambda item: item.get("id", 0), default=None)
    expected_state = "APPROVED" if decision == "APPROVE" else "CHANGES_REQUESTED"
    deduplicated = latest is not None and latest.get("state") == expected_state
    if deduplicated:
        review = latest
    else:
        try:
            review = client.post(f"{pr_path}/reviews", {
                "commit_id": prepared["head_sha"],
                "event": decision,
                "body": _review_body(envelope, summary),
            })
        except Exception:
            _finish(client, repo_path, check_id, "failure", "Could not publish review", "GitHub rejected the formal review. Retry this workflow.")
            raise
    # A second race check narrows the gap between review submission and check
    # completion. GitHub's review API has no atomic compare-and-swap on head.
    current_pr = client.get(pr_path)
    if not _current(current_pr, prepared) or check_target(client, repo_path, current_pr, prepared["repo_id"]) != prepared.get("check_head_sha"):
        _finish(client, repo_path, check_id, "action_required", "Review is stale", "PR changed during publication. Rerun review.")
        return {"status": "stale", "conclusion": "action_required", "review_id": review.get("id")}
    conclusion = "success" if decision == "APPROVE" else "failure"
    _finish(client, repo_path, check_id, conclusion, f"AI review: {decision.lower()}", summary)
    return {"status": "deduplicated" if deduplicated else "published", "conclusion": conclusion, "review_id": review.get("id")}
