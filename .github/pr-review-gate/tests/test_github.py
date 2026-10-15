from copy import deepcopy

import pytest

from pr_review_gate.prepare import prepare
from pr_review_gate.publisher import publish


HEAD = "a" * 40
BASE = "b" * 40
MERGE = "c" * 40


def pr(number=7, *, draft=False, head=HEAD, source_repo_id=11):
    return {
        "number": number,
        "state": "open",
        "draft": draft,
        "head": {"sha": head, "ref": "fix", "repo": {"id": source_repo_id}},
        "base": {"sha": BASE, "ref": "main", "repo": {"id": 11}},
        "merge_commit_sha": MERGE,
    }


def event():
    return {"workflow_run": {
        "name": "PR Review Notify", "id": 12, "run_attempt": 1,
        "event": "pull_request", "conclusion": "success",
        "repository": {"id": 11}, "head_repository": {"id": 11},
        "head_branch": "fix", "head_sha": HEAD,
        "pull_requests": [{"number": 999}],  # must be ignored
    }}


def direct_event(*, fork=False, draft=False):
    item = pr(source_repo_id=22 if fork else 11, draft=draft)
    item["base"]["repo"] = {"id": 11}
    return {"action": "opened", "repository": {"id": 11}, "pull_request": item}


class FakeGitHub:
    def __init__(self, pulls=None):
        self.repository = {"id": 11, "full_name": "owner/repo", "default_branch": "main", "private": True}
        self.pulls = pulls if pulls is not None else [pr()]
        self.reviews = []
        self.calls = []

    def get(self, path):
        self.calls.append(("get", path))
        if path == "/repos/owner/repo":
            return deepcopy(self.repository)
        if path == f"/repos/owner/repo/commits/{MERGE}":
            return {"parents": [{"sha": BASE}, {"sha": HEAD}]}
        if "/pulls/" in path:
            number = int(path.split("/pulls/")[1].split("/")[0])
            return deepcopy(next(p for p in self.pulls if p["number"] == number))
        raise AssertionError(path)

    def pages(self, path):
        self.calls.append(("pages", path))
        return deepcopy(self.reviews if path.endswith("/reviews") else self.pulls)

    def post(self, path, body):
        self.calls.append(("post", path, deepcopy(body)))
        if path.endswith("/check-runs"):
            return {"id": 81}
        if path.endswith("/reviews"):
            result = {"id": 100 + len(self.reviews), "state": "APPROVED" if body["event"] == "APPROVE" else "CHANGES_REQUESTED", "commit_id": body["commit_id"], "body": body["body"], "user": {"login": "gate[bot]"}}
            self.reviews.append(result)
            return deepcopy(result)
        raise AssertionError(path)

    def patch(self, path, body):
        self.calls.append(("patch", path, deepcopy(body)))
        return {"id": 81}


def prepared(client=None):
    return prepare(client or FakeGitHub(), owner="owner", repo="repo", event=event(), event_name="workflow_run", run_id=12, run_attempt=1)


def envelope(prep, decision="APPROVE"):
    roles = {}
    for name in ("correctness", "security", "quality"):
        roles[name] = {"schema_version": 1, "role": name, "status": "complete", "head_sha": HEAD, "base_sha": BASE, "input_digest": "digest", "coverage": {"complete": True, "reasons": []}, "review": {"merge_recommendation": "no_concerns_found", "risk_level": "low", "key_issues_to_review": [], "security_concerns": []}}
    if decision == "REQUEST_CHANGES":
        roles["security"]["review"]["merge_recommendation"] = "changes_required"
        roles["security"]["review"]["key_issues_to_review"] = [{"title": "Secret exposed", "body": "Remove it", "file": "config.py", "line": 3}]
    return {"schema_version": 1, "head_sha": prep["head_sha"], "base_sha": prep["base_sha"], "input_digest": "digest", "profile": "strict", "decision": decision, "proposed_decision": decision, "summary": "Reviewed three roles.", "roles": roles}


def test_prepare_ignores_workflow_run_pull_requests_and_binds_check():
    client = FakeGitHub()
    result = prepared(client)
    assert result["status"] == "ready"
    assert result["pr_number"] == 7
    assert result["external_id"] == "12/1"
    assert ("post", "/repos/owner/repo/check-runs", {"name": "ai-review/gate", "head_sha": HEAD, "status": "in_progress", "external_id": "12/1", "output": {"title": "AI review running", "summary": f"Reviewing PR #7 at {HEAD[:12]}."}}) in client.calls


def test_prepare_skips_ambiguous_or_draft_pr():
    client = FakeGitHub([pr(7), pr(8)])
    assert prepare(client, owner="owner", repo="repo", event=event(), event_name="workflow_run", run_id=12, run_attempt=1)["status"] == "skipped"
    assert not any(call[0] == "post" for call in client.calls)
    client = FakeGitHub([pr(draft=True)])
    assert prepare(client, owner="owner", repo="repo", event=event(), event_name="workflow_run", run_id=12, run_attempt=1)["reason"] == "Draft PR"


def test_prepare_rejects_untrusted_source_run_and_supports_manual():
    client = FakeGitHub()
    payload = event()
    payload["workflow_run"]["name"] = "Other Workflow"
    with pytest.raises(ValueError):
        prepare(client, owner="owner", repo="repo", event=payload, event_name="workflow_run", run_id=12, run_attempt=1)
    result = prepare(client, owner="owner", repo="repo", event={}, event_name="workflow_dispatch", run_id=99, run_attempt=2, manual_pr_number=7)
    assert result["external_id"] == "99/2"


def test_direct_private_fork_event_refetches_pr_and_binds_merge_check():
    client = FakeGitHub([pr(source_repo_id=22)])
    result = prepare(client, owner="owner", repo="repo", event=direct_event(fork=True), event_name="pull_request_target", run_id=101, run_attempt=2)
    assert result["status"] == "ready"
    assert result["pr_number"] == 7
    assert result["head_sha"] == HEAD
    assert result["check_head_sha"] == MERGE
    assert result["external_id"] == "101/2"


def test_direct_event_rejects_spoofed_identity_stale_head_and_draft():
    client = FakeGitHub([pr(source_repo_id=22)])
    payload = direct_event(fork=True)
    payload["repository"]["id"] = 999
    with pytest.raises(ValueError):
        prepare(client, owner="owner", repo="repo", event=payload, event_name="pull_request_target", run_id=101, run_attempt=1)
    payload = direct_event(fork=True)
    payload["pull_request"]["head"]["sha"] = "e" * 40
    assert prepare(client, owner="owner", repo="repo", event=payload, event_name="pull_request_target", run_id=101, run_attempt=1)["status"] == "skipped"
    assert not any(call[0] == "post" for call in client.calls)
    draft_client = FakeGitHub([pr(draft=True)])
    assert prepare(draft_client, owner="owner", repo="repo", event=direct_event(draft=True), event_name="pull_request_target", run_id=101, run_attempt=1)["reason"] == "Draft PR"
    client.repository["private"] = False
    with pytest.raises(ValueError):
        prepare(client, owner="owner", repo="repo", event=direct_event(fork=True), event_name="pull_request_target", run_id=101, run_attempt=1)


def test_fork_check_uses_verified_merge_commit_and_fails_closed_without_it():
    client = FakeGitHub([pr(source_repo_id=22)])
    payload = event()
    payload["workflow_run"]["head_repository"]["id"] = 22
    result = prepare(client, owner="owner", repo="repo", event=payload, event_name="workflow_run", run_id=12, run_attempt=1)
    assert result["head_sha"] == HEAD
    assert result["check_head_sha"] == MERGE
    assert next(call[2] for call in client.calls if call[0] == "post")["head_sha"] == MERGE
    client = FakeGitHub([pr(source_repo_id=22)])
    client.pulls[0]["merge_commit_sha"] = None
    result = prepare(client, owner="owner", repo="repo", event=payload, event_name="workflow_run", run_id=12, run_attempt=1)
    assert result["status"] == "skipped"
    assert not any(call[0] == "post" for call in client.calls)


def test_publish_approves_then_deduplicates_only_latest_app_review():
    client = FakeGitHub()
    prep = prepared(client)
    result = envelope(prep)
    assert publish(client, result, prep, app_login="gate[bot]")["status"] == "published"
    assert publish(client, result, prep, app_login="gate[bot]")["status"] == "deduplicated"
    assert len(client.reviews) == 1
    assert client.reviews[0]["commit_id"] == HEAD
    result = envelope(prep, "REQUEST_CHANGES")
    assert publish(client, result, prep, app_login="gate[bot]")["status"] == "published"
    result = envelope(prep)
    assert publish(client, result, prep, app_login="gate[bot]")["status"] == "published"
    assert len(client.reviews) == 3


def test_publish_stale_and_partial_results_fail_closed():
    client = FakeGitHub()
    prep = prepared(client)
    client.pulls[0]["head"]["sha"] = "c" * 40
    assert publish(client, envelope(prep), prep, app_login="gate[bot]")["conclusion"] == "action_required"
    assert client.reviews == []
    client.pulls[0]["head"]["sha"] = HEAD
    invalid = envelope(prep)
    invalid["roles"]["security"]["coverage"]["complete"] = False
    assert publish(client, invalid, prep, app_login="gate[bot]")["conclusion"] == "failure"
    assert client.reviews == []


def test_publish_fork_merge_commit_change_blocks_approval():
    client = FakeGitHub([pr(source_repo_id=22)])
    payload = event()
    payload["workflow_run"]["head_repository"]["id"] = 22
    prep = prepare(client, owner="owner", repo="repo", event=payload, event_name="workflow_run", run_id=12, run_attempt=1)
    client.pulls[0]["merge_commit_sha"] = "d" * 40
    assert publish(client, envelope(prep), prep, app_login="gate[bot]")["conclusion"] == "action_required"
    assert client.reviews == []


def test_publish_includes_findings_in_request_changes():
    client = FakeGitHub()
    prep = prepared(client)
    result = envelope(prep, "REQUEST_CHANGES")
    assert publish(client, result, prep, app_login="gate[bot]")["conclusion"] == "failure"
    assert "Secret exposed" in client.reviews[0]["body"]
    assert "config.py:3" in client.reviews[0]["body"]


def test_publish_recomputes_policy_and_rejects_forged_approval():
    client = FakeGitHub()
    prep = prepared(client)
    result = envelope(prep, "REQUEST_CHANGES")
    result["decision"] = "APPROVE"
    assert publish(client, result, prep, app_login="gate[bot]")["conclusion"] == "failure"
    assert client.reviews == []


def test_observe_blocking_finding_fails_check_without_formal_review():
    client = FakeGitHub()
    prep = prepared(client)
    result = envelope(prep, "REQUEST_CHANGES")
    result["roles"]["security"]["review"]["risk_level"] = "high"
    result.update(profile="observe", decision="OBSERVE", proposed_decision="REQUEST_CHANGES", summary="Observation only. Proposed REQUEST_CHANGES: concrete security issue.")
    published = publish(client, result, prep, app_login="gate[bot]")
    assert published == {"status": "observe", "proposed_decision": "REQUEST_CHANGES", "conclusion": "failure"}
    assert client.reviews == []
    check = [call[2] for call in client.calls if call[0] == "patch"][-1]
    assert check["conclusion"] == "failure"
    assert "Secret exposed" in check["output"]["summary"]
    assert "config.py:3" in check["output"]["summary"]


def test_observe_clean_succeeds_and_manual_blocks_without_review():
    client = FakeGitHub()
    prep = prepared(client)
    clean = envelope(prep)
    clean.update(profile="observe", decision="OBSERVE", proposed_decision="APPROVE", summary="Observation only. Proposed APPROVE.")
    assert publish(client, clean, prep, app_login="gate[bot]")["conclusion"] == "success"
    manual = envelope(prep)
    manual["roles"]["security"]["review"]["risk_level"] = "high"
    manual.update(profile="observe", decision="OBSERVE", proposed_decision="MANUAL", summary="Observation only. Proposed MANUAL: high risk.")
    assert publish(client, manual, prep, app_login="gate[bot]")["conclusion"] == "action_required"
    assert client.reviews == []


def test_observe_rejects_forged_proposed_verdict():
    client = FakeGitHub()
    prep = prepared(client)
    result = envelope(prep, "REQUEST_CHANGES")
    result.update(profile="observe", decision="OBSERVE", proposed_decision="APPROVE")
    assert publish(client, result, prep, app_login="gate[bot]")["conclusion"] == "failure"
    assert client.reviews == []
