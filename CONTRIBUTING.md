# Contributing

Start with [AGENTS.md](AGENTS.md), the canonical [current state](docs/CURRENT_STATE.md)
and [security policy](SECURITY.md). The [public overview](README.md) distinguishes
implemented source from open deployment gates. Hermes Kanban owns scheduling in
the selected design; the legacy Controller accepts no new tasks. Preserved
Controller code, service units and bootstrap scripts are archival, not a path for
a new installation.

You can build and test source without a private homelab, provider login, personal
CLI profile or deployment wrapper. Follow the [source bootstrap guide](docs/development/bootstrap.md)
for prerequisites and the exact merge gate. A source pass does not prove live
enforcement, authenticated tool use, account isolation or installation readiness.

## Roles and scope

| Role | Responsibility |
| --- | --- |
| Contributor / implementer | Work on one assigned scope in a worktree with one writer; implement, validate and return an exact candidate. |
| Orchestrator | Assign disjoint surfaces, resolve dependencies, verify handoffs and maintain the canonical board. |
| Independent reviewer | Review an immutable SHA or range authored by someone else; record findings without editing the candidate. |
| Verifier / runtime operator | Tie test or installation evidence to the reviewed source and artifact hashes within an explicitly authorized environment. |
| Owner | Decide architecture, credentials, signing enrollment and permissions; retain final merge, publication and live-operation gates. |

Check the board and existing worktrees before starting a branch or worktree. Use
the assigned, verified sanitized base; historical local branches and recovery
refs are not contribution bases. Do not edit another writer's surface or the
board unless assigned to it. A generic role does not change the deployment's
[current implementation and reviewer routing](docs/development/codex-reviewer-profiles.md).
If a required reviewer is unavailable, report the review gate as pending.

For behavior changes, add a failing regression test first. Format only changed
Go files you own. For documentation-only changes, review accuracy, relative
links, placeholders and command availability; no new product tests are needed
for prose. Run the merge gate and the applicable UI or scripts gates from the
repository root. Record failures and skips; a focused pass does not waive a
required check. Commit only the exact task files, never caches or test artifacts.

## Credentials, authority and signing

Local synthetic tests need no production or model credentials. Use documentation
values such as `example.invalid`, `192.0.2.0/24`, `<user>`, `<home>` and
`<repo-root>`. Keep real topology, credential locations, account emails, tokens
and device codes out of source, logs, prompts and review records. Report suspected
leaks privately by location and category under [SECURITY.md](SECURITY.md).

Where authenticated review is separately authorized, each reviewer uses their
own authorized identity and independently enrolled credentials. Do not copy an
author's authentication files, reuse a private host configuration, swap accounts
or resume another identity's thread. Separate profile homes under the same Unix
UID separate sessions and configuration; they do **not** isolate Unix authority.
An owner must establish and verify any required OS permission boundary separately.
This guide does not change sudo, accounts, credentials, hooks or permissions.

Before committing, arrange signing enrollment with the repository owner. Each
contributor needs an owner-approved signer and their own verified GitHub noreply
author/committer identity. The existing deployment retains its configured signer,
identity and no-bypass hooks; a new contributor must not substitute a key or
disable signing there. Do not copy private keys or rewrite retained commits to
satisfy enrollment. See [commit signing](docs/development/git-signing.md) for the
deployment's rules and the distinction between local verification and GitHub's
Verified label. Missing enrollment is a commit gate, not a build prerequisite.

## Review and handoff

Freeze the candidate before independent review. Supply the full base and commit
SHAs, scope, changed files, commands, exit codes, environment and known gaps. A
branch name alone is not reviewable. If uncommitted input is explicitly part of
a review, also pin the staged/working diff and file hashes; the final committed
candidate still needs review. Keep the input stable throughout review. A changed
candidate requires a new review; an earlier verdict does not follow later edits.

Reviewers inspect without editing the primary tree. Tests that write files run
in a separate scratch copy of the exact candidate. Independent review is a
different person or agent from the author, not the author rerunning checks under
another profile. Use the handoff, review and verification formats in
[AGENTS.md](AGENTS.md), including `REVIEW_TARGET`, `VERDICT`, blocking findings,
test gaps and the next action. P0/P1 findings, violated invariants and failed
mandatory gates block integration. Unavailable evidence remains pending.

Return the immutable commit and sanitized evidence to the orchestrator, with a
clean task worktree. The orchestrator verifies it and updates the board. Passing
source checks or receiving review approval grants no publication or deployment
authority; the [release checklist](docs/release-checklist.md) records the separate
evidence and owner gates.
