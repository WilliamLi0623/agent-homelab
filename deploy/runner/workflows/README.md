# Preserved self-hosted runner workflows

**Do not attach a self-hosted runner to a public repository.** On a public
repository, a pull request from a fork runs the workflow file from that pull
request. Anyone can then replace `runs-on`, every condition and every command,
and run their own code on the runner. Conditions inside the workflow file,
including the trusted-actor guard in these files, do not prevent this. The
runner's own registration credential is readable by the job user, so a single
untrusted job can steal the runner's identity, and a container-based runner
shares the host's kernel. This repository's CI therefore runs only on
GitHub-hosted runners; see [the CI layout](../../../docs/ci.md).

The files here are ready to use, but only in a **private** repository (or a
private mirror) that only its owner can push to and that runs the runner from
`deploy/runner`. Nothing in `.github/workflows` refers to them. Below a short
header, each file is kept as it last ran on the self-hosted runner
(2026-12-12), with one fix in `ci.yml`: the trusted-actor condition of its first
checkout was written as a `|` block. YAML keeps that block's final line break,
and by GitHub's expression evaluation a condition with any text around
`${{ }}` is a string template whose non-empty result is true (actionlint
1.7.12 reports it as `if-cond ... always evaluated to true`), so that actor
gate did not take effect. It is now a `>-` block. The checker's YAML reader
now keeps the line break, and for both preserved files (and every workflow in
`.github/workflows/`) it refuses any job or step condition with text around
its `${{ }}`, so the old form, a `>` block or a trailing space is refused.

On 2026-12-13 `ci.yml` and its contract also moved from Go 1.24.11 to Go
1.27.5, with the hosted workflow: `golang.org/x/net` v0.55.0 (a security
update) requires `go 1.25.0` in `go.mod`, and 1.27.5 is the latest supported
Go release. A runner baseline that still holds only Go 1.24.11 in its tool
cache fails the toolchain preflight until Go 1.27.5 is installed there.

| File | What it is |
| --- | --- |
| `ci.yml` | The former CI layout: one combined `CI required result` job on `[self-hosted, Linux, X64]`, one runner acquisition per run, steps gated on `CI_TRUSTED_ACTORS` and an OWNER pull request from the same repository. It requires the exact Go toolchain in the runner's tool cache. |
| `runner-reset-acceptance.yml` | A manual (`workflow_dispatch`) probe for the snapshot reset in [the reset and egress runbook](../../../docs/runbooks/runner-reset-egress.md). The `first` phase writes synthetic markers in the job workspace and the tool cache; after the host reset, `second` proves that neither survived. `failed-first` and `cancel-first` check that markers survive failed and cancelled jobs until the reset. |

`scripts/check-ci-runner-policy.sh` checks both files on every CI run against
the contracts they ran under (`scripts/check-ci-runner-policy-self-hosted.py`),
so they cannot drift silently. To check one file by hand:

```sh
bash scripts/check-ci-runner-policy.sh --self-hosted deploy/runner/workflows/ci.yml
```

## Enabling them in a private repository

1. Make sure the repository is private and has no outside collaborators.
2. Register the runner to that repository only, never to an organization
   or to a public repository. Prefer just-in-time or ephemeral registration
   so that no long-lived registration credential stays on the runner.
3. Copy both files into that repository's `.github/workflows/`, replacing
   the hosted `verify.yml`.
4. In that repository's `scripts/check-ci-runner-policy.py`, change
   `ACTIVE_WORKFLOW_MODE = "hosted"` to `ACTIVE_WORKFLOW_MODE = "self-hosted"`.
   The workflow's own policy step then validates `.github/workflows` against
   these preserved contracts. Never make that change in a public repository;
   the policy tests of this repository require `"hosted"`.
5. Set the repository variable `CI_TRUSTED_ACTORS` to a comma-separated list
   of the logins whose pushes, pull requests and dispatches may run.
6. Keep `CI required result` as the required status check.

For `runner-reset-acceptance.yml`, hold admission until the host reset has
been read back, then dispatch `second` with the marker list printed in the
summary of the `first` job. The marker script is tested in
`tests/ci/test_workflow_policy.py` (`ResetAcceptanceTests`), which runs it
against synthetic directories.

To bring a self-hosted runner back to a public repository instead, read
"Bringing a self-hosted runner back" in [the CI layout](../../../docs/ci.md)
first. These files are not written for that case.
