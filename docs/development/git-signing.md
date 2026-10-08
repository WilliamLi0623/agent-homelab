# Development commit signing

All four development CLIs run as the dev administrator. Its global Git settings
enable GPG signing with the owner's registered public signing key and verified
GitHub noreply identity. Its GitHub SSH authentication key is separate from the
GPG signing key. Private keys stay in private guest configuration; do not export
them, place them in source, or copy credentials between CLI profiles.

Pre-commit rejects disabled signing, an unexpected key, or an unexpected identity.
Post-commit verifies the resulting local signature. Pre-push checks new outgoing
commits against the expected signer and identity. Existing historical commits are
not rewritten or re-signed. Do not bypass these checks or add repository overrides.

```sh
git commit -m "describe the change"
git verify-commit HEAD
# Only after the push itself is authorized:
homelab-git-push origin HEAD
homelab-verify-github-commit "$(git rev-parse HEAD)"
```

`homelab-git-push` accepts the same arguments as `git push` when run from the
current repository. It requires the configured pre-push hook, checks each outgoing
commit locally, then asks GitHub for its Verified result after a successful push.
If GitHub verification fails, transport may already have published the commits;
the command reports failure and does not automatically retry or rewrite history.
A dry run does not establish publication or server verification.

Local GPG validity and GitHub Verified are separate checks. An unpublished commit
can be signed locally; its GitHub label can only be confirmed once GitHub has that
object. The setup was tested with an empty signed object, without moving a project
branch. Negative tests rejected signing-disabled commits and an unsigned push.

Unrestricted sudo remains the owner's development policy. An administrator can
deliberately change configuration; these gates enforce the normal agent workflow,
not protection against an administrator intentionally bypassing it. Production
credentials, publication approval, history-rewrite rules and project acceptance
remain governed by AGENTS.md and the canonical board.
