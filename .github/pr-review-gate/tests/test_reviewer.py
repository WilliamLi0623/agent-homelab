"""Contract tests for the fail-closed review adapter."""

import asyncio
import importlib
import json
import sys
import types
from pathlib import Path
from types import SimpleNamespace

import pytest

from pr_review_gate import reviewer


HEAD = "a" * 40
BASE = "b" * 40
URL = "https://github.com/example/project/pull/7"


@pytest.mark.parametrize("url", [URL, URL + "/", "https://github.com/example/repo.name/pull/123"])
def test_accepts_canonical_github_pr_urls(url):
    assert reviewer._valid_pr_url(url)


@pytest.mark.parametrize("url", [
    "https://evil.example/example/project/pull/7",
    "https://github.com.evil.example/example/project/pull/7",
    "https://github.com@evil.example/example/project/pull/7",
    "https://github.com:443/example/project/pull/7",
    URL + "?view=files",
    URL + "#discussion",
    "https://github.com/example/project/pull/0",
    "https://github.com/example/project/pull/-1",
    "https://github.com/example/project/pull/7/extra",
    "https://github.com/example%2Fproject/pull/7",
    "http://github.com/example/project/pull/7",
])
def test_rejects_noncanonical_or_unsafe_pr_urls(url):
    assert not reviewer._valid_pr_url(url)


class FakeProvider:
    def __init__(self, *, final_head=HEAD, patch="@@ -1 +1 @@\n-old\n+new", status="modified"):
        self.pr = SimpleNamespace(head=SimpleNamespace(sha=HEAD), base=SimpleNamespace(sha=BASE), changed_files=1)
        self.pr_num = 7
        self.file = SimpleNamespace(filename="app.py", status=status, patch=patch, additions=1, deletions=1)
        self.repo_obj = SimpleNamespace(get_pull=lambda _number: SimpleNamespace(
            head=SimpleNamespace(sha=final_head), base=SimpleNamespace(sha=BASE)))

    def get_pr_head_sha(self):
        return self.pr.head.sha

    def get_files(self):
        return [self.file]

    def get_diff_files(self):
        return [self.file]

    def get_filtered_diff_file_names(self):
        return []


def _install_fake_upstream(monkeypatch, provider, *, finish="stop", chunks_failed=0,
                           security_text="No security concerns.", concurrent_calls=1,
                           compressed_diff=False):
    class FakeReviewer:
        def __init__(self, _url):
            self.git_provider = provider
            self.remaining_files_list = []
            self.partial_files_list = []
            self.review_failed_chunk_count = chunks_failed
            self.review_chunk_count = 1
            self.patches_diff = "## File: 'app.py'\n@@ -1 +1 @@\n-old\n+new"
            self.prediction = "review: valid"
            self._structured_review_data = None
            self.ai_handler = SimpleNamespace(chat_completion=self._completion)

        async def _completion(self, *args, **kwargs):
            provider.active_calls = getattr(provider, "active_calls", 0) + 1
            provider.max_active_calls = max(getattr(provider, "max_active_calls", 0), provider.active_calls)
            try:
                await asyncio.sleep(0.01)
                return "review: valid", finish
            finally:
                provider.active_calls -= 1

        async def run(self):
            importlib.import_module("pr_agent.tools.pr_reviewer").get_pr_diff()
            await asyncio.gather(*(self.ai_handler.chat_completion() for _ in range(concurrent_calls)))
            self._structured_review_data = {"review": "valid"}

    class FakePRReview:
        @staticmethod
        def model_validate(_data):
            return SimpleNamespace(review=SimpleNamespace(
                merge_recommendation="no_concerns_found", risk_level="low",
                key_issues_to_review=[], security_concerns=security_text))

    modules = {
        "pr_agent": types.ModuleType("pr_agent"),
        "pr_agent.tools": types.ModuleType("pr_agent.tools"),
        "pr_agent.tools.pr_reviewer": types.ModuleType("pr_agent.tools.pr_reviewer"),
        "pr_agent.algo": types.ModuleType("pr_agent.algo"),
        "pr_agent.algo.output_models": types.ModuleType("pr_agent.algo.output_models"),
        "pr_agent.config_loader": types.ModuleType("pr_agent.config_loader"),
    }
    modules["pr_agent.tools.pr_reviewer"].PRReviewer = FakeReviewer
    modules["pr_agent.tools.pr_reviewer"].get_pr_diff = lambda *_args, **_kwargs: SimpleNamespace(
        file_dict={} if compressed_diff else None)
    modules["pr_agent.algo.output_models"].PRReview = FakePRReview
    modules["pr_agent.config_loader"].get_settings = lambda: SimpleNamespace(set=lambda *_args: None)
    for name, module in modules.items():
        monkeypatch.setitem(sys.modules, name, module)
    monkeypatch.setattr(reviewer, "_configure", lambda *_args: None)
    monkeypatch.setenv("GITHUB_TOKEN", "test-token")


def test_complete_review_is_written(monkeypatch, tmp_path):
    _install_fake_upstream(monkeypatch, FakeProvider())
    output = tmp_path / "review.json"
    result = reviewer.run_role(URL, "correctness", HEAD, BASE, "model", "https://example.test/v1", "key", output)
    assert result["status"] == "complete"
    assert result["coverage"] == {"complete": True, "reasons": []}
    assert len(result["input_digest"]) == 64
    assert result["review"]["security_concerns"] == []
    assert json.loads(output.read_text()) == result


def test_sha_drift_cannot_approve(monkeypatch, tmp_path):
    _install_fake_upstream(monkeypatch, FakeProvider(final_head="c" * 40))
    result = reviewer.run_role(URL, "security", HEAD, BASE, "model", "https://example.test/v1", "key", tmp_path / "out.json")
    assert result["status"] == "incomplete"
    assert "sha_changed_during_review" in result["coverage"]["reasons"]


def test_missing_patch_cannot_approve(monkeypatch, tmp_path):
    _install_fake_upstream(monkeypatch, FakeProvider(patch=None))
    result = reviewer.run_role(URL, "quality", HEAD, BASE, "model", "https://example.test/v1", "key", tmp_path / "out.json")
    assert "missing_file_patch" in result["coverage"]["reasons"]
    assert result["status"] == "incomplete"


def test_truncated_model_output_cannot_approve(monkeypatch, tmp_path):
    _install_fake_upstream(monkeypatch, FakeProvider(), finish="length")
    result = reviewer.run_role(URL, "quality", HEAD, BASE, "model", "https://example.test/v1", "key", tmp_path / "out.json")
    assert "model_finish_unverified" in result["coverage"]["reasons"]


def test_deleted_file_cannot_approve(monkeypatch, tmp_path):
    _install_fake_upstream(monkeypatch, FakeProvider(status="removed"))
    result = reviewer.run_role(URL, "quality", HEAD, BASE, "model", "https://example.test/v1", "key", tmp_path / "out.json")
    assert "deleted_file_content_not_reviewed" in result["coverage"]["reasons"]


def test_single_call_compressed_deletions_need_manual_review(monkeypatch, tmp_path):
    provider = FakeProvider()
    _install_fake_upstream(monkeypatch, provider)
    fake_reviewer = SimpleNamespace(
        git_provider=provider, remaining_files_list=[], partial_files_list=[],
        review_failed_chunk_count=0, review_chunk_count=1,
        patches_diff="compressed", prediction="valid",
    )
    manifest = reviewer._file_manifest(provider.get_files())
    reasons = reviewer._coverage_reasons(fake_reviewer, provider.get_files(), manifest, ["stop"], 1,
                                         compressed_diff=True)
    assert "compressed_deletions_unverified" in reasons


def test_single_call_compression_is_detected_end_to_end(monkeypatch, tmp_path):
    provider = FakeProvider()
    _install_fake_upstream(monkeypatch, provider, compressed_diff=True)
    result = reviewer.run_role(URL, "correctness", HEAD, BASE, "model", "https://example.test/v1", "key", tmp_path / "out.json")
    assert result["status"] == "incomplete"
    assert result["coverage"]["reasons"] == ["compressed_deletions_unverified"]


def test_blank_security_assessment_is_invalid(monkeypatch, tmp_path):
    _install_fake_upstream(monkeypatch, FakeProvider(), security_text="")
    result = reviewer.run_role(URL, "security", HEAD, BASE, "model", "https://example.test/v1", "key", tmp_path / "out.json")
    assert "review_schema_invalid" in result["coverage"]["reasons"]
    assert result["status"] == "incomplete"


def test_chunk_calls_are_serialized_within_role(monkeypatch, tmp_path):
    provider = FakeProvider()
    _install_fake_upstream(monkeypatch, provider, concurrent_calls=3)
    result = reviewer.run_role(URL, "correctness", HEAD, BASE, "model", "https://example.test/v1", "key", tmp_path / "out.json")
    assert result["status"] == "complete"
    assert provider.max_active_calls == 1


def test_missing_credentials_error_is_sanitized(monkeypatch, tmp_path):
    monkeypatch.delenv("GITHUB_TOKEN", raising=False)
    output = tmp_path / "review.json"
    result = reviewer.run_role(URL, "correctness", HEAD, BASE, "model", "https://example.test/v1", "secret", output)
    assert result["status"] == "error"
    assert "secret" not in output.read_text()
