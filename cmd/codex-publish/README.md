# codex-publish

`codex-publish` is an **operator-only** CLI on the Controller host that verifies sealed task custody and publishes approved task branches to GitHub. Worker pods never receive GitHub credentials or access to this binary.

## Guarantees

- **Dry-run by default (`--confirm=false`)**: reads Controller SQLite state, verifies task `SUCCEEDED` and attempt `COMPLETED`, validates the sealed execution input, checks `git_refs`, runs `controllercustody.Store.Read` + `ReadDiff`, verifies the result commit inside custody `repo.git`, and emits JSON without touching GitHub or remote git.
- **Explicit publication (`--confirm`)**: pushes `<commit_sha>:refs/heads/<branch>` from verified custody `repo.git` over HTTPS (`http.followRedirects=false`, ephemeral `GIT_CONFIG_COUNT` header, never persisted to git config or CLI args) and opens (optionally `--draft`) or reuses a PR via `publication.Publisher`.
- **Reconciliation (`--confirm --reconcile`)**: checks or creates the PR for an already-pushed branch without invoking `git push`.
- **PR base branch**: defaults to the branch the task started from. When the task's `base_ref` is a commit ID there is no such branch, so every mode, including the dry-run, stops before any network access until `--base-branch <branch>` is given.

## Example

```bash
# 1. Inspect and verify locally (dry-run, no network)
codex-publish \
  --db /var/lib/codex-controller/controller.sqlite \
  --execution-config /etc/codex-controller/execution.json \
  --task task-0123456789abcdef

# 2. Explicitly push from custody and open/reuse PR
codex-publish \
  --db /var/lib/codex-controller/controller.sqlite \
  --execution-config /etc/codex-controller/execution.json \
  --task task-0123456789abcdef \
  --github-token-file /etc/codex-controller/github-publish.token \
  --confirm
```
