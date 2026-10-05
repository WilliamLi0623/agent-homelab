## Summary

<!-- What changed and why. Name the task ID from docs/CURRENT_STATE.md. -->

## Evidence

- Base / commit:
- Commands run (exact), environment, results, skips:

## Checklist

- [ ] `bash scripts/check-public-hygiene.sh` passes
- [ ] `bash scripts/check-commit-identity.sh origin/main..HEAD` passes (noreply author and committer only)
- [ ] `go vet ./...` and `go test ./... -count=1` pass (UI tests and build for UI changes)
- [ ] Linux-only behavior was run on Linux, or the gap is stated
- [ ] No credentials, key paths, private addresses, SSH aliases, tunnel IDs or personal identifiers in code, docs, commit messages or this description
- [ ] Branch is based on the published history (shares a merge base with `origin/main`)
- [ ] Non-author review recorded for substantial or security-relevant changes
- [ ] `docs/CURRENT_STATE.md` updated by the board carrier if task state changed
