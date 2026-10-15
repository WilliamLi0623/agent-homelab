"""Small GitHub REST client used only from trusted workflow code."""

from __future__ import annotations

import json
from urllib.error import HTTPError
from urllib.parse import urlencode
from urllib.request import Request, urlopen


class GitHubError(RuntimeError):
    def __init__(self, status: int, message: str):
        super().__init__(f"GitHub API returned HTTP {status}: {message}")
        self.status = status


class GitHubClient:
    def __init__(self, token: str, *, api_url: str = "https://api.github.com", transport=None):
        if not token:
            raise ValueError("GitHub token is required")
        self._token = token
        self.api_url = api_url.rstrip("/")
        self._transport = transport or urlopen

    def request(self, method: str, path: str, body=None):
        if not path.startswith("/"):
            raise ValueError("GitHub API path must start with /")
        payload = None if body is None else json.dumps(body).encode("utf-8")
        request = Request(
            self.api_url + path,
            data=payload,
            method=method,
            headers={
                "Accept": "application/vnd.github+json",
                "Authorization": f"Bearer {self._token}",
                "X-GitHub-Api-Version": "2022-11-28",
                "Content-Type": "application/json",
                "User-Agent": "pr-review-gate",
            },
        )
        try:
            with self._transport(request, timeout=30) as response:
                raw = response.read()
        except HTTPError as exc:
            # GitHub may echo request details; avoid leaking credentials or prompts.
            raise GitHubError(exc.code, "request failed") from None
        return json.loads(raw) if raw else None

    def get(self, path: str):
        return self.request("GET", path)

    def post(self, path: str, body):
        return self.request("POST", path, body)

    def patch(self, path: str, body):
        return self.request("PATCH", path, body)

    def pages(self, path: str):
        delimiter = "&" if "?" in path else "?"
        for page in range(1, 101):
            result = self.get(f"{path}{delimiter}{urlencode({'per_page': 100, 'page': page})}")
            if not isinstance(result, list):
                raise ValueError("Expected a paginated GitHub list")
            yield from result
            if len(result) < 100:
                return
        raise ValueError("GitHub pagination exceeded 100 pages")
