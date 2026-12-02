# Current implementation and reviewer profiles

Orchestration and implementation follow the owner's 2026-11-30 decisions.
Review follows the owner's 2026-12-01 decision. The policy section of
[AGENTS.md](../../AGENTS.md#current-implementation-and-reviewer-policy) is the
routing authority. The task assignment selects the sole writer for each write
surface.

| Role | Session | Model | Reasoning effort | Service tier |
| --- | --- | --- | --- | --- |
| Orchestrator | Whole-project orchestrator | Fable 5.2 | medium | Not specified by this decision |
| Default implementer | Orchestrator-started subagent, each in its own worktree with signed commits | Claude Opus | Not specified by this decision | Not specified by this decision |
| Reviewer | Separate non-author session on `<impl-guest>` | `gpt-6-astra` | `ultra` | fast |
| Repair implementer | Separately assigned session on `<impl-guest>`, in its own worktree; patch for signed import | `gpt-6-astra` | `ultra` | fast |

Fable 5.2 may decide on the owner's behalf. Routine live operational steps that
follow an established or reviewed procedure no longer need per-step owner
confirmation: durable intent first, one submission, read-back, stop on anomaly,
never replay UNKNOWN. The owner still confirms irreversible deletions (guests,
snapshots, backups, branches and worktrees), history rewrites, visibility
changes and release tags. Credentials and tokens remain owner-only. The full
safety and task-specific deployment gates in AGENTS.md remain in force.

One approving non-author `<impl-guest>` review on the exact frozen SHA is the
review gate for both documentation and code. CI and the other acceptance gates
remain required. codex-b is no longer used for reviews, and the
`gpt-6.2-sol`/`medium` implementation-guest lane is no longer the default
implementer. Many guest sessions may run in parallel, including repair
implementers, but each surface has exactly one writer. An implementer's work
requires review by a different session that did not author it. The implementation
guest has no GitHub credentials and returns a patch for the orchestrator to
import as a signed commit.

Reviewers keep the primary tree read-only and use an exact separate scratch
copy for tests that write files. If quota, authentication or network access
prevents the authorized review, record a pending gate; do not invent approval
to close it. Configured logins alone do not establish quota recovery or installed
configuration. Never resume a thread under another account or provider.

This page records deployment-specific routing, not a prerequisite for a public
source build. See [CONTRIBUTING.md](../../CONTRIBUTING.md) for generic roles and
exact-SHA non-author review, and [bootstrap.md](bootstrap.md) for local checks
without model credentials or inherited personal profiles. These clarifications
do not change the current routing, signer, no-bypass rules or owner authority.

## Historical routing since 2026-10-08

The historical launchers/helpers below are **DEPLOYMENT-LOCAL** dependencies;
their presence does not authorize their use for current reviews:

| Name | Availability |
| --- | --- |
| `homelab-codex-batch` | Historical fixed reviewer entry; implementation/installer not supplied here. |
| `codex-a`, `codex-b` | Historical account launchers; implementation/installer not supplied here. |
| `homelab-review` | Historical interactive session helper; implementation/installer not supplied here. |

These are not installable public commands. The installed Codex CLI and tmux are
external tools, not supplied by this repository; the deployment's default-account
selection and wrapper configuration are also **DEPLOYMENT-LOCAL**. Do not copy
private homes, credentials or host configuration, invent wrapper source, or alter
accounts, sudo, hooks or permissions to reproduce this setup. Source checks do
not need these dependencies. A required authenticated review remains pending
when its authorized tooling or independently enrolled credentials are unavailable.

The historical profiles use separate credential/session homes, all running as `<user>`.

On 2026-10-08 the owner temporarily chose OpenCode Muse Spark 1.3 Contributor
at max effort for implementation and codex-b with `gpt-6.1-sol` at `high` for
independent review. The
[2026-10-19 board checkpoint](../CURRENT_STATE.md#multi-agent-coordination-record)
records reported quota recovery, `gpt-6-astra` implementation and independent
`gpt-6.1-sol` review in separate sessions. The 2026-11-18 decisions
superseded those model and effort settings and set both reviewers to
`gpt-6.2-astra` at `ultra` until the 2026-11-30 decision.

The 2026-11-18 implementation default was `gpt-6.2-sol` at `medium` on
`<impl-guest>`, returning a patch for the orchestrator to import as a signed
commit. On 2026-11-30 the reviewer model changed to `gpt-6-astra` at `ultra`
for both the non-author guest session and codex-b. Documentation needed one
guest approval; non-trivial code needed both approvals on the same frozen SHA.
The codex-b entry was `/usr/local/bin/homelab-codex-batch` with no arguments,
B-only, with no account, model or effort fallback. Quota, authentication or
network failure left that gate pending. The
[handoff decision record](handoff-decisions-20261031.md) records that earlier
B-only policy.

The owner's other 2026-11-30 decisions assigned whole-project orchestration
to Fable 5.2 at medium effort and default implementation to orchestrator-started
Claude Opus subagents in separate worktrees with signed commits. The
2026-12-01 decision retired codex-b review and the two-review requirement in
favor of the single non-author guest review above. The B-only entry and all
A-first/fallback instructions below are historical, not current routing.

---

# Historical deployment reference — inactive A-first policy

Everything below describes the earlier deployment setup and its historical
verification claims. Login, interactive and fallback examples are not public
enrollment instructions and do not authorize A-first routing today. Account
owners enroll their own independent credentials only when separately authorized;
configured profiles alone prove neither independent identities nor isolation.

Owner decision, 2026-10-08: Claude Code is the primary implementation harness.
Codex is an independent reviewer. The two account profiles are `codex-a` and
`codex-b`; use A first and B when A explicitly exhausts its usage allowance.
This authorization applies to development reviews, not production Session
identity changes or Controller-managed account routing gates.

## Login and isolation

Both commands run as the Linux `<user>` administrator. Connect through the configured
SSH alias for `<user>`, then log in **with two different ChatGPT accounts**:

```sh
codex-a login --device-auth
codex-b login --device-auth
codex-a login status
codex-b login status
```

Each launcher sets a different `CODEX_HOME`; runtime commands select their own
named config profile. Login/logout use the same private home without `--profile`,
because the installed CLI does not accept that flag for authentication commands. Each home has its own configuration, credentials, sessions and cache.
Credentials use the `file` store in the private home; do not copy, swap, commit or
log authentication files. The plain `codex` command under `<user>`
defaults to `codex-a`. Existing legacy authentication is preserved separately.

`--profile` alone does not isolate login identity: authentication is selected by
`CODEX_HOME`. The wrappers also disable shared-daemon use and preserve the
owner-authorized Full access/Danger Mode. Do not substitute `--approve-for-me`.
Two configured directories are not proof that two distinct accounts are logged
in; the owner must complete both logins and verify the account choice in the
browser. Do not publish account emails, tokens or device codes in review records.

Dev profile homes are `<home>/.codex-accounts/codex-a` and
`<home>/.codex-accounts/codex-b`, each mode 0700. This separates credentials and
sessions but is not a security boundary between processes running as `<user>`. The previous
Unix accounts and their configurations are retained as inactive rollback assets.
All four CLIs were installed by root using official installer scripts.
They run as `<user>`, a member of the sudo group with passwordless sudo for all
commands. This supersedes the temporary root-runtime setup; root and legacy
account credentials are not implicitly selected by the dev launchers.

## Claude invocation and quota fallback

From the primary dev shell, use the already-authorized fixed entry:

```sh
"<deployment-bin>/homelab-codex-batch"
```

The entry accepts no arguments. It starts a fresh review with `codex-a`. If that
attempt fails with an explicit `usage_limit_reached` error (or the CLI's explicit
usage-exhaustion message in an error event), it starts **one fresh review** with
`codex-b` of the same immutable input. Record the selected profile and attempt
results. Do not resume A's thread under B and do not swap credentials.

- A successful review does not consume B's account.
- A login failure, network error, generic HTTP 429, unknown/stale quota, test
  failure or a tool/review message merely mentioning quota is not exhaustion.
  Report those failures; do not switch accounts or silently change providers.
- If B is not logged in, report `login_required`; if both explicitly exhaust
  quota, stop with `both_accounts_quota_exhausted`. Do not loop between them.
- The entry checks HEAD, staged/working diff hashes, status and changed-file byte
  hashes before and after each attempt. A changed input invalidates the job;
  dev reviewers can write the primary tree, so read-only behavior is a task
  constraint. Hold the writer at a checkpoint during review and request a new review for
  the final candidate.
- Reviewer standalone checkouts begin as migration snapshots. Review the actual
  primary worktree identified by the entry, not whichever copy is convenient.

Reports are saved in the configured dev-run reviewer reports directory. The entry
prints `REVIEW_PROFILE` and `REVIEW_REPORT` on success. Event/error logs stay
private; the orchestrator can read the report and sanitized receipt. Exit codes:
`0` completed review, `64` login required, `71` both accounts exhausted, `75`
input changed; other failures retain their nonzero exit or `70` for a missing
report. These are runner results, not a product acceptance verdict.

For an interactive review as `<user>`:

```sh
homelab-review codex-a
homelab-review codex-b
```

These create distinct tmux sessions. Interactive sessions do not automatically
transfer to another account; on exhaustion, checkpoint the reviewed input and
start a fresh B review. Outside a review, the two named CLI commands can be used
directly in their assigned separate work directory.

## Verification boundary

Provision checks validate config parsing, permissions, independent homes,
launcher syntax and the unauthenticated error path. Deterministic tests exercise
quota-only fallback, generic failure rejection, no cross-account resume and
input stability. Real login identity, account quotas and authenticated model/tool
execution remain unverified until the owner completes both logins and real
reviews run. Product manual-handoff, isolation and E2E gates remain unchanged.

References: [official authentication documentation](https://learn.chatgpt.com/docs/auth)
and [official config/profile reference](https://learn.chatgpt.com/docs/config-file/config-reference).
