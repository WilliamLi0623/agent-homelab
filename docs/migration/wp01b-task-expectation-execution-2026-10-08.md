# WP-01B approved task-expectation execution

Owner accepted the operation-specific expectation direction in this conversation
on 2026-10-08, recorded on board 1567261. Source base is
f09b6d6fadd36624c7cddc85489d62e0b9b88b54; own branch is
agent/wp01b-t6-integration-20261007, draft PR #16.

1. RED: real source-template clone recovery and migration/expectation guards.
2. Add migration 18 without changing any schema-17 SQL. Expectations are versioned,
   immutable, retained by operation, and linked to session/epoch/generation,
   issuance revision and operation VMID. Store opens and handoffs write the
   expectation atomically. S1 settlement validates explicit stopped task metadata
   against that expectation, retaining the correlated record in the ledger.
3. Separate read-only PrepareMutation from SubmitPreparedMutation. The preparation
   freezes the precise request, PVE node, token principal (never secret), source
   template or move endpoints/volume keys and config digests. No network I/O inside
   Store's immediate transaction. Submit uses the exact prepared leaf once.
4. Manager prepares before opening/handoff, and checks the persisted expectation
   against that prepared plan before submitting. Recovery reads persisted facts,
   never derives expectations from current config or replays an operation.
5. Migration-17 fixtures explicitly stay on schema 17 to test historical behavior;
   migration-18 tests cover the new guards, upgrade preservation/rollback, immutable
   expectations, stale/CAS/foreign-write, wrong task fields and failed atomic handoff.
   Legacy open operations receive no guessed expectations and remain unresolved.
6. Run required build/vet/full tests, hygiene/diff/signature checks, independent
   Gemini exact-SHA review and fresh ordinary Linux CI. Owner requested on
   2026-10-08 that the expensive race CI be deferred. Restore both race jobs before
   V3 final acceptance; skipped jobs do not count as race validation. Update the canonical board with
   verified facts. Installed-PVE verification, trusted account mapping/R5-A2-f,
   owner final acceptance and deployment remain separate gates.

No PR merge, schema-17 edits, live PVE mutation, product credential use, deletion
or history rewrite is authorized by this implementation task.
