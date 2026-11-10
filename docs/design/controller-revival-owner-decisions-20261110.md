# Owner decisions of 2026-11-10 on the legacy Controller (freeze lifted, host access of the implementation guest, reviewer coordination files)

Status: DECISION RECORD, documentation only. It records three replies of the
owner and the orchestrator's choice where the owner delegated one. It deploys
nothing, accepts nothing and closes no gate or acceptance cell; A01/C-01 stays
**OPEN**. Each row covers only what it states; "Not covered" is as binding as
"Covered". Board decision: **D39**, which amends D38.

## Background, as read by the orchestrator

On 2026-11-10 the owner started an interactive Codex CLI session on
`<impl-guest>` and instructed it to restore the legacy Controller to full
operation, put it into service and keep testing. The orchestrator had not
dispatched that work and it was not on the board. The owner then asked the
orchestrator to find out what the session had done and to assess whether the
Controller should be restored. The orchestrator read the session's log, its
reports and the affected hosts, read-only, between 07:45Z and 08:10Z. What
follows is what those reads showed, not a trace of everything the session did.

- **Nothing was deployed.** The Controller service on LXC210 was the same
  process that has run since 2026-10-04: same main process, no restart, the
  same binary digest as before the session. The D38 freeze had stopped
  submissions to it; it had never stopped the process, whose health endpoint
  answers.
- **Legacy database (read by the session, not by the orchestrator):** schema
  version 16, 29 tasks, the latest from 2026-09-23, and rows left in
  `UNKNOWN`: 10 execution handles, 5 capacity records, 3 release records.
- **Source candidate, uncommitted, on `<impl-guest>` only:** a staged tree
  `573283a` on base `f7a636a` (a board commit; its source equals `main` at
  `74ae5a3`), 106 files. The session divides the work into slices: R1 the
  forwarding of the worker opt-in to the Kubernetes job, R2 request
  authentication on the Controller's routes and no-redirect HTTP clients, R3
  migration 20 with durable intents for create, cancel, message and release,
  R4 custody of the result's Git objects and per-attempt worker
  authentication, R5 cancellation of running work and failure settlement.
  A codex-b review of R1 to R3 on that tree ended **CHANGES_REQUESTED**: one
  P1 (a completed legacy release did not fence a later create or message for
  the same attempt) and a failed mandatory gate (migration 20 broke six
  existing API receipt tests). The session reports that it has since fixed
  the P1; that state has not been reviewed. R4 is partly designed and in
  progress, R5 has not started. The session's own handoff says that live
  acceptance is not established.
- **Effects outside its job directory**, all reported to the owner:
  - at the session's request the owner authorized the key of the agent user
    on `<impl-guest>` for root on the host; the session then worked on the
    host and, through it, inside LXC210 and the orchestrator's guest;
  - it read the environment of the running Controller process and used the
    Proxmox and Kubernetes credentials found there for read-only calls,
    including a read of the model provider's secret and a listing of that
    provider's models. No value was printed in its log;
  - inside LXC210 it made a private copy of the database and of the running
    binary, with an intent log. The service was not touched;
  - on the orchestrator's guest it edited the codex-b review entry point
    behind `homelab-codex-batch` (reasoning effort `medium` to `high` in the
    command, the prompt and the receipt) and appended one lane to the review
    lane registry, each with an intent line and a copy of the previous file
    kept outside the repository. It then ran one codex-b review through that
    entry point.

The orchestrator recommended keeping the freeze, revoking the host access and
left the third item open. The owner decided otherwise on the first two.

## The three replies

The orchestrator put three numbered items to the owner. The owner answered by
number in one message. The replies are quoted in the original and paraphrased.

| # | Item as put to the owner | Reply | Covered | Not covered |
| --- | --- | --- | --- | --- |
| 1 | Is the freeze of the legacy Controller lifted? | "解除冻结" (lift the freeze) | The part of D38 that froze the legacy Controller is lifted. The revival work is an authorized lane, and its result may be put into service on LXC210. Together with the owner's instruction to the session itself, that session is the lane's implementer and the one runtime operator of the Controller guest. | Destroying or re-creating LXC210, or discarding its database: both stay forbidden. Any replay of a legacy `UNKNOWN` row. The merge gate for the source (below). How a restored Controller and Hermes Kanban divide scheduling: the owner did not say, see "Open". |
| 2 | Should `<impl-guest>` keep root access to the host? | "不撤销" (do not revoke) | The authorization of that guest's agent key for root on the host stays. | Any other credential. The statement in `AGENTS.md` that the implementation guest holds no GitHub credentials, which is unchanged. Use of the access by jobs the orchestrator dispatches (below). |
| 3 | Keep or revert the edits to the codex-b entry point and the lane registry? | "你进行决定" (you decide) | Delegation to the orchestrator; the choice is below. | Later edits to those files. |

## What follows from reply 1

- **The rules for live changes are not lifted with the freeze.** Every
  mutation on the Controller guest follows "Live infrastructure changes" in
  `AGENTS.md`: exact target identity and state, durable intent first, one
  submission, read-back, and an unknown outcome reconciled before anything
  else. The orchestrator performs no live step on LXC210.
- **The 18 legacy `UNKNOWN` rows** are settled only by reading the platform's
  own records, never by a new binary's start-up reconciliation guessing or
  repeating an operation. The session reports an offline test in which a
  migration from schema 16 to 20 leaves them unchanged; an offline test is
  not evidence about the live start-up.
- **Source reaches `main` through the ordinary gate.** The lane delivers a
  patch on an exact base. The orchestrator imports it as signed commits;
  a non-author session and codex-b review the exact commit; CI succeeds on
  the exact head. A review of an uncommitted tree informs the lane and is not
  that gate. Slices are delivered in order, R1 to R3 first.
- **One writer.** The lane's write surface is the Controller's own code
  and what the R1 to R3 snapshot already changes beside it: `cmd/controller`,
  `cmd/task-ui-bff`, `internal/api`, `internal/capacity`,
  `internal/controllerauth`, `internal/executor/k3s`, `internal/jsonstrict`,
  `internal/mcp`, `internal/orchestrator`, `internal/safehttp`,
  `internal/store` and its own records under `docs/migration/`. No lane of
  the orchestrator writes there while it is active. No open pull request
  touches these paths (read on 2026-11-10).
- **Still stating the freeze, to be corrected with the lane's first pull
  request, not before:** the fail-closed refusal for `cmd/controller` and
  `cmd/agentd` (N02) and the documents that say the Controller is frozen or
  accepts no new tasks (`README.md`, `docs/architecture.md`,
  `docs/security.md`, `docs/operations.md`, `docs/release-checklist.md`; the
  list is a search result, not a complete audit). Until a restored build is
  in service they describe the deployed state correctly.

## What follows from reply 2

`<impl-guest>` is no longer a guest without privileged access: any process of
its agent user that is not sandboxed can reach root on the host. The jobs the
orchestrator dispatches there run in a workspace-write sandbox without
network and cannot use the key; that is a property of how they are started,
not of the guest. Review prompts and task files sent there stay sanitized as
before.

## Reviewer coordination files (item 3, orchestrator's choice under delegation)

Both edits are **kept**.

- **Entry point at `high`:** `AGENTS.md` and
  `docs/development/codex-reviewer-profiles.md` name `gpt-6.1-sol` at `high`
  for codex-b through `homelab-codex-batch`. The installed entry point still
  ran `medium`, a leftover of D14. The edit brings the installed file in line
  with the written policy; it changes no account, model or fallback. The
  orchestrator compared the file with the retained previous copy: the four
  changed lines are the effort in the command, the prompt, the receipt and the
  description, and nothing else.
- **Registry lane:** the edit only appends one review-only lane for the R1 to
  R3 snapshot. No existing lane changed.
- **Later changes are outside this record.** Reply 3 delegates the choice on
  the edits already made and nothing after them. From now on these two files
  are changed by the orchestrator, or by another agent only under a separate
  assignment that names the change. The revival lane has no standing
  permission to edit them.

## Open

1. **Scheduling boundary.** D38 gives scheduling to Hermes Kanban and the
   worker path to `homelab-ops-mcp` and `homelab-run-agent`. A restored
   Controller schedules its own work through its Kubernetes executor. When
   this record was written the owner had not said whether the two run side
   by side, on which workloads, or whether one is to replace the other.
   **Decided later on 2026-11-10 (D40,
   [record](controller-kanban-boundary-owner-decision-20261110.md)):** Kanban
   keeps the record and control of tasks, and the Controller executes them at
   task level.
2. **Verifier.** No verifier is named for a live acceptance of the restored
   Controller.
3. **Shared capacity.** The lane shares the implementation guest's disk (90%
   used on 2026-11-10) and the codex-b quota with the orchestrator's work.
