"""Resolve a trusted workflow event to one current PR and open its check."""

from __future__ import annotations

from urllib.parse import quote

CHECK_NAME = "ai-review/gate"


def check_target(client, repo_path: str, pr: dict, base_repo_id: int) -> str | None:
    """Use a base-repository commit for checks on fork PRs."""
    head_sha = pr.get("head", {}).get("sha")
    if pr.get("head", {}).get("repo", {}).get("id") == base_repo_id:
        return head_sha
    merge_sha = pr.get("merge_commit_sha")
    if not merge_sha:
        return None
    commit = client.get(f"{repo_path}/commits/{quote(merge_sha)}")
    parents = [item.get("sha") for item in commit.get("parents", [])]
    if len(parents) != 2 or parents != [pr["base"]["sha"], head_sha]:
        return None
    return merge_sha


def _pr_matches(pr: dict, *, repo_id: int, branch: str, sha: str, base_branch: str) -> bool:
    return (
        pr.get("state") == "open"
        and pr.get("base", {}).get("ref") == base_branch
        and pr.get("head", {}).get("repo", {}).get("id") == repo_id
        and pr.get("head", {}).get("ref") == branch
        and pr.get("head", {}).get("sha") == sha
    )


def prepare(
    client,
    *,
    owner: str,
    repo: str,
    event: dict,
    event_name: str,
    run_id: int,
    run_attempt: int,
    base_branch: str = "main",
    manual_pr_number: int | None = None,
) -> dict:
    """Return a trusted preparation envelope, or ``status=skipped``.

    ``event_name`` comes from GitHub's trusted workflow context. For
    workflow_run, never resolve by its pull_requests array: it may be empty
    or ambiguous for forks.
    """
    if not owner or not repo or not int(run_id) or not int(run_attempt):
        raise ValueError("Repository and workflow run identity are required")
    repository = client.get(f"/repos/{quote(owner)}/{quote(repo)}")
    if repository.get("full_name", "").lower() != f"{owner}/{repo}".lower():
        raise ValueError("Repository identity mismatch")
    if repository.get("default_branch") != base_branch:
        raise ValueError("Configured base is not the repository default branch")
    repo_path = f"/repos/{quote(owner)}/{quote(repo)}"
    if manual_pr_number is not None:
        if event_name != "workflow_dispatch":
            raise ValueError("Manual PR number requires workflow_dispatch")
        number = int(manual_pr_number)
        if number < 1:
            raise ValueError("Invalid PR number")
        pr = client.get(f"{repo_path}/pulls/{number}")
        if pr.get("state") != "open" or pr.get("base", {}).get("ref") != base_branch:
            return {"status": "skipped", "reason": "PR is not open against default branch"}
    elif event_name == "pull_request_target":
        if repository.get("private") is not True:
            raise ValueError("Direct PR target mode requires a private repository")
        if event.get("action") not in {"opened", "synchronize", "reopened", "ready_for_review"}:
            return {"status": "skipped", "reason": "Unsupported PR action"}
        if event.get("repository", {}).get("id") != repository.get("id"):
            raise ValueError("PR event repository mismatch")
        source = event.get("pull_request") or {}
        number = source.get("number")
        if not isinstance(number, int) or isinstance(number, bool) or number < 1:
            raise ValueError("PR event has no valid number")
        if source.get("base", {}).get("repo", {}).get("id") != repository["id"]:
            raise ValueError("PR event base repository mismatch")
        pr = client.get(f"{repo_path}/pulls/{number}")
        if pr.get("base", {}).get("repo", {}).get("id") != repository["id"]:
            raise ValueError("Fetched PR base repository mismatch")
        if source.get("number") != pr.get("number") or not _pr_matches(
            pr,
            repo_id=source.get("head", {}).get("repo", {}).get("id"),
            branch=source.get("head", {}).get("ref"),
            sha=source.get("head", {}).get("sha"),
            base_branch=base_branch,
        ) or source.get("base", {}).get("ref") != base_branch or source.get("base", {}).get("sha") != pr.get("base", {}).get("sha"):
            return {"status": "skipped", "reason": "PR changed since event or target differs"}
    else:
        if event_name != "workflow_run":
            raise ValueError("Unsupported GitHub event for prepare")
        run = event.get("workflow_run") or {}
        if run.get("event") != "pull_request" or run.get("conclusion") != "success":
            return {"status": "skipped", "reason": "Notifier did not succeed for a PR"}
        if run.get("name") != "PR Review Notify":
            raise ValueError("Unexpected source workflow")
        workflow_path = run.get("path")
        if workflow_path:
            path_without_ref = workflow_path.split("@", 1)[0]
            if path_without_ref not in (
                ".github/workflows/pr-review-notify.yml",
                f"{owner}/{repo}/.github/workflows/pr-review-notify.yml",
            ):
                raise ValueError("Unexpected source workflow path")
        if run.get("id") != int(run_id) or run.get("run_attempt") != int(run_attempt):
            raise ValueError("Source workflow run identity mismatch")
        if run.get("repository", {}).get("id") != repository.get("id"):
            raise ValueError("Notifier repository mismatch")
        branch = run.get("head_branch")
        sha = run.get("head_sha")
        source_id = run.get("head_repository", {}).get("id")
        if not (branch and sha and source_id):
            return {"status": "skipped", "reason": "Notifier lacks PR head identity"}
        candidates = [
            item for item in client.pages(f"{repo_path}/pulls?state=open")
            if _pr_matches(item, repo_id=source_id, branch=branch, sha=sha, base_branch=base_branch)
        ]
        if len(candidates) != 1:
            return {"status": "skipped", "reason": f"Expected one matching PR; found {len(candidates)}"}
        pr = client.get(f"{repo_path}/pulls/{candidates[0]['number']}")
        if not _pr_matches(pr, repo_id=source_id, branch=branch, sha=sha, base_branch=base_branch):
            return {"status": "skipped", "reason": "PR changed while resolving notification"}
    if pr.get("draft"):
        return {"status": "skipped", "reason": "Draft PR", "pr_number": pr["number"]}
    head_sha = pr["head"]["sha"]
    base_sha = pr["base"]["sha"]
    check_sha = check_target(client, repo_path, pr, repository["id"])
    if not check_sha:
        return {"status": "skipped", "reason": "PR merge commit unavailable or stale", "pr_number": pr["number"]}
    external_id = f"{run_id}/{run_attempt}"
    check = client.post(f"{repo_path}/check-runs", {
        "name": CHECK_NAME,
        "head_sha": check_sha,
        "status": "in_progress",
        "external_id": external_id,
        "output": {"title": "AI review running", "summary": f"Reviewing PR #{pr['number']} at {head_sha[:12]}."},
    })
    return {
        "status": "ready",
        "owner": owner,
        "repo": repo,
        "repo_id": repository["id"],
        "pr_number": pr["number"],
        "head_sha": head_sha,
        "check_head_sha": check_sha,
        "base_sha": base_sha,
        "head_repo_id": pr["head"]["repo"]["id"],
        "head_ref": pr["head"]["ref"],
        "base_branch": base_branch,
        "check_run_id": check["id"],
        "external_id": external_id,
    }
