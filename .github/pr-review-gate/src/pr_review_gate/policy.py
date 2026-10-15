"""Deterministic policy for a three-role pull request review."""

from __future__ import annotations

from typing import Any, Mapping


ROLES = ("correctness", "security", "quality")
PROFILES = ("observe", "strict", "balanced", "permissive")
RECOMMENDATIONS = ("no_concerns_found", "needs_review", "changes_required")
RISKS = ("low", "medium", "high")


def _issue_is_concrete(issue: Any) -> bool:
    if not isinstance(issue, dict):
        return False
    return (
        isinstance(issue.get("title"), str)
        and bool(issue["title"].strip())
        and isinstance(issue.get("body"), str)
        and bool(issue["body"].strip())
        and isinstance(issue.get("file"), str)
        and bool(issue["file"].strip())
        and isinstance(issue.get("line"), int)
        and not isinstance(issue["line"], bool)
        and issue["line"] > 0
    )


def _validate_role(
    role: str, result: Any, head_sha: str, base_sha: str
) -> tuple[str | None, str | None]:
    if not isinstance(result, dict):
        return "missing role result", None
    if result.get("schema_version") != 1 or result.get("role") != role:
        return "invalid result schema or role", None
    if result.get("head_sha") != head_sha or result.get("base_sha") != base_sha:
        return "reviewed commit does not match", None
    if result.get("status") != "complete":
        return "review did not complete", None
    coverage = result.get("coverage")
    if not isinstance(coverage, dict) or coverage.get("complete") is not True:
        return "review coverage is incomplete", None
    if coverage.get("reasons") != []:
        return "review coverage has unresolved reasons", None
    digest = result.get("input_digest")
    if not isinstance(digest, str) or not digest:
        return "missing input digest", None
    review = result.get("review")
    if not isinstance(review, dict):
        return "missing review", None
    if review.get("merge_recommendation") not in RECOMMENDATIONS:
        return "unknown recommendation", None
    if review.get("risk_level") not in RISKS:
        return "unknown risk", None
    issues = review.get("key_issues_to_review")
    security_concerns = review.get("security_concerns")
    if not isinstance(issues, list) or not isinstance(security_concerns, list):
        return "missing findings", None
    if any(not _issue_is_concrete(issue) for issue in issues):
        return "invalid issue location or description", None
    if any(not isinstance(item, str) or not item.strip() for item in security_concerns):
        return "invalid security concern", None
    return None, digest


def evaluate_roles(
    results: Mapping[str, Any], profile: str, head_sha: str, base_sha: str
) -> tuple[str, str, str | None]:
    """Return (decision, summary, common digest); fail closed on uncertainty."""
    if profile not in PROFILES:
        raise ValueError(f"unknown profile: {profile}")
    if not head_sha or not base_sha or set(results) != set(ROLES):
        return "MANUAL", "Review requires all three roles and immutable commit IDs.", None

    digests: set[str] = set()
    for role in ROLES:
        error, digest = _validate_role(role, results[role], head_sha, base_sha)
        if error:
            return "MANUAL", f"Review requires human attention: {role}: {error}.", None
        assert digest is not None
        digests.add(digest)
    if len(digests) != 1:
        return "MANUAL", "Review roles received different input snapshots.", None
    digest = digests.pop()
    reviews = {role: results[role]["review"] for role in ROLES}
    blocking = [
        role for role in ROLES
        if reviews[role]["merge_recommendation"] == "changes_required"
    ]
    if any(not reviews[role]["key_issues_to_review"] for role in blocking):
        return "MANUAL", "A required change has no concrete finding.", digest
    if profile == "observe":
        proposed, reason, _ = evaluate_roles(results, "strict", head_sha, base_sha)
        return "OBSERVE", f"Observation only. Proposed {proposed}: {reason}", digest
    if blocking:
        names = ", ".join(blocking)
        return "REQUEST_CHANGES", f"Concrete changes requested by: {names}.", digest
    if any(reviews[role]["risk_level"] == "high" for role in ROLES):
        return "MANUAL", "High-risk review requires human attention.", digest
    if any(reviews[role]["security_concerns"] for role in ROLES):
        return "MANUAL", "Security concerns require human attention.", digest

    security = reviews["security"]
    if security["merge_recommendation"] != "no_concerns_found" or security["key_issues_to_review"]:
        return "MANUAL", "Security review requires human attention.", digest

    if profile in ("strict", "balanced"):
        if any(
            reviews[role]["merge_recommendation"] != "no_concerns_found"
            or reviews[role]["key_issues_to_review"]
            for role in ROLES
        ):
            return "MANUAL", "Review findings require human attention.", digest
        if profile == "strict" and any(reviews[role]["risk_level"] != "low" for role in ROLES):
            return "MANUAL", "Strict profile requires low risk in every role.", digest
    else:
        if any(
            reviews[role]["merge_recommendation"] not in ("no_concerns_found", "needs_review")
            for role in ("correctness", "quality")
        ):
            return "MANUAL", "Review recommendation requires human attention.", digest
    return "APPROVE", "All required role reviews satisfy the selected approval policy.", digest
