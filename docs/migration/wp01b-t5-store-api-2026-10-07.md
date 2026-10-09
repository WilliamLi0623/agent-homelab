# T5 store integration contract, 2026-10-07

Source at isolated branch `agent/wp01b-t5-cutover-20261007`, base
`c0e389b5a95562ea5f4af3781f19bc8319dadca8`. Exact commit is supplied by the PR.

The integration registers migration 17 and routes every Manager mutation
through issuance APIs. Schema17 SQL is unchanged. The original other writer's
dirty files are preserved. Exact-SHA independent review and Linux CI remain
acceptance gates; local test results alone do not close them.

- `SettleReplacementInput.TargetWorkspaceVolumeID` is optional, admitted only
  with successful move/attach settling to destroy_requested and a valid pool
  volume. It is written atomically with settlement, phase and revision.
  `HandoffReplacementIssuance` supports the same settlement field.
- `ReplacementTuple` includes TargetWorkspaceVolumeID in its snapshot/CAS.
- `CompleteSessionRuntimeReplacement` finalizes already COMPLETE closed
  replacement evidence: exact succeeded config/move/destroy VMIDs, matching
  attach if present, no quarantine, exact source binding. It archives source,
  rebinds CREATING/create and moves Session workspace atomically with revision
  CAS. It no longer transitions an unproven INTENT to COMPLETE. Recovery after
  destroy settlement may finalize without sending another mutation.
- Direct `AdvanceSessionRuntimeReplacement` is refused. Runtime phase changes
  must use settlement or atomic handoff. A missing/ambiguous request remains
  open and must not be retried or promoted from status/readback.
- Supported public Session, epoch and binding INSERTs now explicitly start
  revision 1 with foreign_write 0; linking a binding advances epoch revision.

Runtime records issuance before every submission and UPID before polling,
retains cancellation ambiguity, and sends no mutations in Reconcile. S0 applies
only to definitive leaf responses; exact complete UPID observations supply S1.
Clone/config/start and replacement successor handoffs are atomic. Explicit
requests can claim never-sent successors; an existing open issuance cannot be
replayed. Successful start/stop/destroy tails require readback before completion;
destroy additionally requires the discarded workspace to be absent. Bootstrap
runs only after start settlement has cleared the open issuance.

The one-shot Proxmox adapter isolates each of clone/config/start/stop/destroy/
move/attach into one leaf mutation and retains transport protections from the
base. It does not perform implicit config, attach, retries or polling.

T7 allocation reads append-only unresolved network holds before remote probes,
and handles the exact held-VMID trigger conflict when a hold arrives during a
probe. Exact sequence releases cannot clear a different hold; inventory does
not depend on source checkpoints.

Verification covers task persistence before polling, cancelled receipts,
ambiguous restart recovery, never-sent config/attach continuation, config gates,
bootstrap ordering, rejected stop, retained discard volumes, tail lineage/CAS,
quarantined deletion rollback and both allocation hold races. Full repository
Windows tests, build/vet, diff and hygiene checks are required before commit.
CI and independent review must target the resulting immutable SHA.

T6 shared admission, lifecycle leases, trusted identity authority and sender
revocation wiring remain unfinished. E5 stays disabled. No live Proxmox action,
authenticated product account use, merge or owner acceptance is implied.
