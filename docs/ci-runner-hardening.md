# Self-hosted CI runner prerequisites

The owner selected self-hosted CI on 2026-10-16 (WP1S, audit A01/C-01).
The workflow's worker gates and offline policy tests are source controls only.
**Runner isolation, repository settings and actual GitHub execution are NOT
verified by this change. A01/C-01 operational closure remains open.**

## Worker admission

Set the repository Actions variable `CI_TRUSTED_ACTORS` to a comma-separated
list of explicitly trusted GitHub logins, with no spaces, quotes or wildcards.
For example, `synthetic-owner,synthetic-second` is synthetic documentation data.
Unset or empty admits nobody, including pushes and manual runs. Delimiter-bound
membership avoids substring matches; GitHub login matching is case-insensitive.
Both `github.actor` and `github.triggering_actor` must be allowlisted, including
reruns. An allowed rerun initiator cannot authorize an originally untrusted run.

For `pull_request`, the head repository must equal the base repository, the base
must equal `github.repository`, and the PR's `author_association` must be `OWNER`.
A same-repository member/collaborator PR fails admission. An allowlisted owner
triggering a fork PR also fails admission. Branch names do not grant PR trust.
Pushes are limited to `main` by the trigger and job condition. Allowlisted manual
runs can select a revision; review that revision before dispatching it.

Every code checkout uses `persist-credentials: false`. Workflow/job permissions
are limited to `contents: read`. No explicit secrets or token expressions are
admitted. Checkout still needs its short-lived read token; these settings do not
make the runner credential-free or remove its ambient filesystem/network access.
Build/test/package-install commands retain their existing behavior, including
public dependency downloads. Network isolation must be enforced outside the job.

The shared checker accepts a narrow YAML subset with `on` as a string key.
It enumerates the complete job inventory and finite matrix runner choices and
compares guards as tokens, preserving quoted string contents. Unknown jobs,
triggers, conditions, expressions, permissions and action inputs fail closed.
Only the three existing pinned checkout/setup actions are admitted. Local actions,
composites, reusable workflows, containers and services are refused; none is an
unscanned exception. Adding such a path requires explicit policy review and tests.
All workflow YAML files are inventoried; a second workflow is refused. The shell
regression harness invokes the same Python tests rather than a weaker fork-only
policy. Unsupported YAML syntax is rejected, not interpreted optimistically.

## Owner checklist: not performed or verified here

- [ ] Use an ephemeral/just-in-time runner per job, or prove a clean snapshot
  reset before each job, including after failure, cancellation and lost contact.
  Clear workspaces, tool/dependency caches, credentials and background processes.
  Deregistration alone does not restore an already contaminated guest.
- [ ] Use a dedicated unprivileged guest/account with no tailnet, private network
  route, infrastructure/provider credentials, SSH agent, host filesystem mounts,
  other-guest mounts, container socket or reusable developer profile. Enforce
  egress restrictions externally; allow only required public dependency/Actions
  endpoints. Verify denied private-network and metadata-service reachability.
- [ ] Resolve the inherited `sudo apt-get` OpenSSH dependency steps when preparing
  the runner image. They are preserved in this bounded change and do not prove an
  unprivileged execution environment. Provision OpenSSH in the clean image and
  have the CI owner review replacing installation with a presence check before
  claiming unprivileged acceptance; do not grant arbitrary passwordless sudo.
- [ ] Restrict the runner group to this repository. Confirm actual group access,
  runner identity and labels in an authorized run; YAML is not evidence of these
  settings. Do not register self-hosted runners with GitHub-hosted label names.
- [ ] Configure approval for **all outside collaborators** and disable fork PR
  workflow execution in repository/organization Actions settings. Where the
  account plan cannot enforce a requested setting, leave that gate open.
- [ ] Protect the default branch, workflow/policy/test files and required-check
  configuration from unreviewed changes. A PR can modify its own workflow and
  checker before either runs: repository-local tests cannot serve as an external
  pre-scheduling security boundary. Apply an owner-controlled workflow admission
  control, or keep PR execution disabled until isolated-runner acceptance exists.
- [ ] Configure and verify `CI_TRUSTED_ACTORS`, including an empty-value negative
  and removal/revocation behavior. Keep runner registration credentials outside
  the repository and outside the job environment.
- [ ] Verify fork, same-repository untrusted actor, non-OWNER, empty-variable,
  untrusted-rerun, main-push and manual-run outcomes using synthetic changes.
  Record actual runner labels and required-check conclusions for the exact SHA.
  A skipped/cancelled/missing check is never acceptance evidence.

## Label migration order

The checked-in worker selector remains `[self-hosted, Linux, X64]` so this patch
does not require an unregistered label. The checker also admits the intended
`[self-hosted, homelab-selfhosted]` selector; no deployed label is inferred.

1. Prepare and verify the isolated replacement runners and repository-restricted
   group while retaining the current selector. If isolation is not ready, keep
   the allowlist empty and PR execution disabled.
2. Register `homelab-selfhosted` on those runners, retaining their existing labels.
   Verify matching capacity and isolation before changing workflow routing.
3. In a reviewed follow-up, change every worker selector to
   `[self-hosted, homelab-selfhosted]`, rerun the policy tests and verify an
   authorized exact-SHA job reaches the intended runner.
4. Only after successful routing read-back, retire legacy/shadow labels and
   obsolete registrations through the owner's infrastructure workflow. Never
   remove a label still selected by an active workflow. For recovery, retain the
   old labels until the new route is proven; do not silently weaken admission.

## Aggregate decision still required

WP1S simultaneously requires an always-running aggregate that fails rejected PRs
and forbids every self-hosted job from running for those PRs, while excluding
GitHub-hosted CI. These requirements cannot all hold for the same job. The owner
must select a status-only hosted exception or explicitly authorize a separately
isolated self-hosted status-runner exception. No exception is inferred here.

Until that decision is made, the existing required-check names and race deferral
are preserved. Rejected workers still skip, so this is **not complete fail-closed
required-check enforcement**. The current race result script requires literal
`success`, but the deferred race aggregate does not execute; its skip is not a
passing race result. B18/C-09, race scope and frozen Go tests remain WP-9 work.
The final aggregate, its negative-result tests and end-to-end A01/C-01 acceptance
must remain open rather than claiming that worker gates alone close them.
