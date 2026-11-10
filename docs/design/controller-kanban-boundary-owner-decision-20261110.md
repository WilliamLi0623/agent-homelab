# Owner decision of 2026-11-10 on the boundary between Hermes Kanban and the Controller (D40)

Status: DECISION RECORD, documentation only. It records one owner decision and
what the orchestrator derives from it. It deploys nothing, connects nothing,
accepts nothing and closes no gate or acceptance cell; A01/C-01 stays **OPEN**.
"Not covered" is as binding as "Covered". Board decision: **D40**. It settles
the scheduling boundary that
[D39](controller-revival-owner-decisions-20261110.md) left open and replaces
the execution half of D38.

## How the decision was reached

After D39 the owner asked, quoted in the original: "能不能：保留Kanban作为各个任务状态的记录和控制，但是让Hermes透过controller操作增删LXC（而非自行手动运行指令），对比两种优劣（以及列出Hermes直接操作host会有什么问题）"
(keep Kanban as the record and control of each task's state, but have Hermes
create and remove LXC workers through the Controller instead of running the
commands itself; compare the two and list the problems of Hermes operating the
host directly).

The orchestrator answered from the repository's source and documents, without
a new live probe, and recommended the owner's proposal in a task-level form
with four conditions. The owner replied "同意" (agreed). The recommendation as
agreed is the "Covered" column below.

## The decision

| Point | Covered | Not covered |
| --- | --- | --- |
| Division of work | Hermes Kanban keeps what is to be done, its priority, its record and its control. The Controller (LXC210) executes: it alone clones, starts, runs and releases workers, deterministically, from its own state machine and observation loop. | A date, a go-live, or any live step. Who verifies a live acceptance of the restored Controller (still open from D39). |
| Interface | Task level only, through the existing MCP gateway (`cmd/mcp-gateway`, the tools of `internal/mcp`): one Kanban card corresponds to one Controller task, and Hermes creates, dispatches, cancels, retries and reads tasks. | A new Controller interface that only creates and removes workers while runs still go through `homelab-run-agent`. The orchestrator advised against it (new code, two execution chains mixed) and it is not adopted. Where the gateway runs and how the Hermes guest reaches it. |
| Condition 1, authority | Execution state is authoritative in the Controller. A card stores the Controller's task identifier and mirrors its state. The idempotency key of a submission is the card's attempt identifier. | The mapping in detail (cancel, retry, a card with several attempts, a task that outlives its card). That is a design to be written and reviewed. |
| Condition 2, least privilege | The scope of the Proxmox token the Controller uses is checked first. If it is wider than the worker range and template need, it is replaced by a restricted token and a resource pool. | Minting, replacing or revoking any token: the owner alone does that, under an exact confirmation each time. The scope has not been read yet. |
| Condition 3, repair before connection | Hermes is connected to the Controller only after the revival slices R1 to R5 have passed the ordinary gate and the legacy `UNKNOWN` rows have been settled. | Any shortcut around the gate of D39. |
| Condition 4, the D38 worker path | `homelab-ops-mcp`, `homelab-run-agent`, the worker tools, the enrollment helper and the W12 documents are frozen and preserved. Nothing is deleted. Their custody and enrollment design is available to slice R4. | Deleting or archiving that code, its tests or its records. Revoking the restricted token minted for it (owner decision, below). |

## What follows

- **Credentials.** On this path the Hermes guest holds one credential for
  execution, the request credential of the gateway. It holds no Proxmox token,
  no Kubernetes credential and no worker SSH key. The rule that the platform,
  not a prompt, limits what an agent can touch now rests on two things: the
  gateway's named principal with its tool allowlist, and the scope of the
  Controller's own Proxmox token (condition 2). Neither is verified on the
  deployed system.
- **One executor for the worker range.** The Controller's capacity code and
  the D38 worker path both create guests in the worker range 3000-3899 from a
  template in 3900-3902 (`internal/capacity/proxmox.go`, `AGENTS.md`). Two
  executors on one range would each see the other's guests as foreign. With
  the D38 path frozen, the range belongs to the Controller alone.
- **Template 3900 is not rebuilt for now.** The W12 plan replaces the occupant
  of 3900, which the owner has reported to be a legacy base template. Which
  template the deployed Controller clones is deployment configuration that
  the orchestrator has not read. Until the revival lane has identified it,
  no step of the [rebuild plan](../provisioning/template-3900-rebuild-plan.md)
  is prepared or run.
- **Starting point for the integration.** The Hermes-as-client design that
  D38 superseded is kept in
  [the integration notes](../integrations/hermes.md) (gateway principal,
  server-side tool allowlist, the guest reaching the gateway port only). It
  is the base of the mapping design, not an approved design: it predates
  request authentication (slice R2) and Kanban.
- **Until Hermes is connected** nothing but the revival lane's own tests
  submits tasks to the Controller, and Hermes submits nothing to either path.
  This changes no installed configuration: the Hermes profiles in the
  repository are templates and no worker path has been in service.
- **Documents that still describe D38's worker path as the selected design**
  (`README.md`, `docs/architecture.md`, `docs/integrations/hermes.md`,
  `deploy/hermes/`, `cmd/homelab-ops-mcp/README.md`; a search result, not a
  complete audit) are corrected together with the reviewed mapping design.
  The four W12 documents an operator would act on carry an on-hold notice
  from this commit on.

## W12 items checked against the decision

W12 is the live path of the D38 worker scheme. The orchestrator went through
the re-sequenced plan and the owner queue of the 2026-11-10 checkpoint and the
[gates register](../runbooks/w12-gates-and-open-items.md). "On hold" means
that no owner step is prepared or requested and that the item, its evidence
and its open cells are kept as they are; it is not a closure, and every W12
cell keeps its recorded state.

| Item | After D40 | Reason or condition |
| --- | --- | --- |
| Next owner sheet: preflight-only pass, firewall window (A33), read-only L1 unknowns, helper installation (A05), A31 observation | On hold | Each collects evidence for a cell of the D38 worker path only. |
| L0 and L0b pin sheet, R0 (S0-R) verifier acceptance, S1, S2, S0-L (L1b to L5), S3-a to S3-g | On hold | Stages of the D38 worker path. |
| Template 3900 rebuild (L2) and its command file | On hold, and not to be run | See "Template 3900" above. |
| Enrollment helper, live subcommands (G2, G3) | On hold | No worker is enrolled over SSH on the Controller path. |
| Restricted Proxmox identity and token of 2026-11-07 (L1) | Owner decision needed, not urgent | Hermes no longer receives it. Whether its role fits the Controller's calls is unchecked (condition 2). If it is not reused, revoking it is cleaner than renewing it at expiry; either is an owner action. |
| Offline ACL checker and the read-only ACL runbook (#158, #159) | Reusable | They can check the Controller's token once the owner exports its ACL read-only. |
| W10 reproducible builds (D15) | Reusable, no gate depends on it now | No longer needed to install worker tools; usable to build the restored Controller's binaries with provenance. |
| Result custody design (W12 design, section 4.6) | Reusable | Input to slice R4. |
| Read-only `observe` design | On hold | Part of the enrollment helper. |
| Verifier naming | Still needed, changed | A verifier for the live acceptance of the restored Controller (owner queue). The W12 per-stage naming is on hold. |
| Hermes deployment gates (profiles still templates, resolver allowlists, hook, cron and plugin paths not probed) | Still needed | They hold for any path. The stakes are lower when the guest holds only a gateway credential. |
| Kanban hold and launch proof (D9, stage S2) | Still needed, in a new form | Becomes part of the card-to-task mapping: one task per card attempt, no second submission after an unknown outcome. |
| Worker network containment (D16) | Open, to be restated | The W12 residual was accepted for W12 only. What contains a Controller worker's network has not been examined. |
| Records and reviewed fixes already written: #164 (A05 partial receipt), #165 (empty rule set), the bridge identity and preflight-only candidate, the A33 partial receipt | To be finished and merged as records | Preserving the path includes a true record of its last live runs and tools that match the host. No further live run follows from them. |

New work that the decision adds: delivery and gate of R1 to R5; settlement of
the 18 legacy `UNKNOWN` rows from the platform's own records; the read of the
Controller's token scope, template and Kubernetes state; the card-to-task
mapping design; the correction of the documents listed above.

## Open

1. **Verifier** for the live acceptance of the restored Controller (owner).
2. **The restricted token of 2026-11-07:** reuse, keep or revoke (owner).
3. **Other clients.** Before the freeze the task UI could create Controller
   tasks. The orchestrator reads "Kanban keeps the record of each task" as:
   in service, every task has a card and enters through Hermes. The owner has
   not said this in those words.
4. **Worker network containment** on the Controller path.
5. **Shared capacity** (from D39): the lane, the reviews and the
   orchestrator's jobs share the implementation guest's disk, which was 97%
   used at 16:08Z on 2026-11-10.
