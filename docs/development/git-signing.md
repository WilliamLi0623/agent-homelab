# Development commit signing

This page describes the existing deployment, not public bootstrap instructions.
For source builds without private profiles, use the
[contributor guide](../../CONTRIBUTING.md) and [bootstrap notes](bootstrap.md).

The pre-commit, post-commit and pre-push signing hooks, `homelab-git-push` and
`homelab-verify-github-commit` below are **DEPLOYMENT-LOCAL** dependencies. Their
source and installers are not supplied by this repository; they are not
installable public commands. The repository's hygiene/identity scripts do not
install these hooks. Do not invent replacements or copy private host configuration.

Each new contributor must arrange per-owner signing enrollment: their own
owner-approved signer and verified GitHub noreply author/committer identity,
with private keys retained in their own authorized custody. This does not
authorize replacing the existing deployment's signer, disabling hooks/signing,
copying private keys or rewriting retained history. Missing enrollment leaves
commit delivery pending; source checks require no signing credentials.

In the existing deployment, all four development CLIs run as the configured
`<user>` administrator. Its global Git settings
enable GPG signing with the owner's registered public signing key and verified
GitHub noreply identity. Its GitHub SSH authentication key is separate from the
GPG signing key. Private keys stay in private guest configuration; do not export
them, place them in source, or copy credentials between CLI profiles.

Pre-commit rejects disabled signing, an unexpected key, or an unexpected identity.
Post-commit verifies the resulting local signature. Pre-push checks new outgoing
commits against the expected signer and identity. Existing historical commits are
not rewritten or re-signed. Do not bypass these checks or add repository overrides.

The following is a deployment-local workflow reference, not a public setup or
publication instruction. Git is a standard external tool; the two helpers are
the **DEPLOYMENT-LOCAL** dependencies named above. Publication remains an owner gate.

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
object. The deployment setup was historically tested with an empty signed object,
without moving a project branch. Negative tests rejected signing-disabled commits
and an unsigned push.

Unrestricted sudo remains the owner's development policy. An administrator can
deliberately change configuration; these gates enforce the normal agent workflow,
not protection against an administrator intentionally bypassing it. Production
credentials, publication approval, history-rewrite rules and project acceptance
remain governed by [AGENTS.md](../../AGENTS.md) and the
[canonical board](../CURRENT_STATE.md). This is not a recommendation to grant
sudo to contributors. Separate profile homes under the same Unix UID do not
isolate Unix authority; signing hooks do not create that boundary.
