# Release evidence checklist

This is an evidence checklist, not a release procedure or approval. No item is
marked complete by this document. The [public overview](../README.md) and
[canonical board](CURRENT_STATE.md) distinguish current source from unresolved
deployment acceptance. Historical reports apply only to their named revisions
and environments.

**OWNER GATES:** publication (including any push), repository visibility changes,
history changes, creation of release tags, deployment and live acceptance each
require the owner's immediate, exact authorization for that action. Review or CI
approval does not grant it. This checklist does not instruct a contributor to
perform those actions. Credential enrollment, production impact and destructive
operations remain separately gated under [AGENTS.md](../AGENTS.md).

For each item, record `PENDING`, `BLOCKED`, `PASS` or `FAIL`, the responsible role,
full candidate SHA, relevant artifact hashes, environment, exact command and
exit code where applicable, sanitized evidence location, and any untested scope.
Missing evidence stays pending; failed mandatory gates block release. Skipped,
cancelled and historical checks are not current passes.

## Candidate and publishable history

- [ ] The owner/orchestrator has identified the intended publication scope by
  explicit ref names and immutable full SHAs, including every selected tag and
  its target. A branch name alone does not identify a candidate. Proposed new
  release tags remain owner-gated; this record does not create them.
- [ ] Review uses an isolated sanitized clone containing only the explicitly
  selected publishable refs and their complete ancestry. Record the sanitized
  source, included roots, tips, tags and object inventory. A shallow export or
  imported tree cannot prove the omitted ancestry clean. Do not mirror a shared
  recovery repository or use indiscriminate all-ref selection.
- [ ] Parent topology and reachable objects have been checked against the
  approved sanitized lineage, including merge parents and tag targets. No old
  history is reconnected through a merge or tag. Recovery-only refs, `refs/old/*`,
  pre-rewrite branches and retained backup bundles stay excluded from the
  candidate clone and publication scope, and preserved in their original custody.
  Neither deletion nor rewriting is part of this review.
- [ ] A pinned secret scanner has scanned the complete selected publishable
  ancestry and selected tag metadata, plus the candidate tree and proposed
  distributable contents. An outgoing diff alone is insufficient. Record scanner
  version and verified binary digest, rules/configuration digest, exact scope and
  commands, exit codes, redaction settings and reviewed exceptions. Gitleaks is
  an external prerequisite, not bundled here; the checked-in
  [Verify workflow](../.github/workflows/verify.yml) pins v8.30.1 and uses `--redact`.
  That configuration is a reference, not evidence of this candidate's scan.
  Where a scanner does not cover ref/tag metadata, review that metadata separately.
- [ ] Scan reports and diagnostics are redacted before retention or sharing.
  Findings contain only category and location, never credential values or private
  identifiers. Scanner errors and unexplained exceptions block the gate. Retain
  the tool/rule pins and scope so an independent reviewer can reproduce the scan.
- [ ] Manual review under [SECURITY.md](../SECURITY.md) covers file content,
  filenames, paths, examples, commit messages, author/committer metadata, tagger
  metadata, ref names and release text for personal identity, credential-location
  and private-topology leakage. Use documentation placeholders, not actual
  hosts, addresses, tunnel IDs or account emails. The
  [public hygiene checker](../scripts/check-public-hygiene.sh) is a partial
  tracked-tree guard, not a history audit or comprehensive secret detector.
- [ ] The [commit identity guard](../scripts/check-commit-identity.sh) has checked
  the explicit intended outgoing commit scope, including roots when applicable;
  author and committer identities are approved GitHub noreply identities. Local
  signature evidence is recorded separately from server-side GitHub Verified
  evidence under the [signing policy](development/git-signing.md). Tag metadata
  needs its own review. Missing history or unavailable server verification remains
  unverified; no re-signing or rewrite is implied.

## Independent review and executable evidence

- [ ] A non-author reviewer has reviewed the exact frozen candidate and immutable
  range, with a recorded verdict, blocking findings and test gaps under
  [CONTRIBUTING.md](../CONTRIBUTING.md). The candidate and artifact inputs stayed
  stable; tests that write files used an exact separate scratch copy. Changed
  input requires fresh review. Unavailable deployment-local reviewer tooling or
  credentials leave this gate pending; self-review cannot replace it.
- [ ] The [source merge gate](development/bootstrap.md), applicable UI and scripts
  checks, and any task-specific tests have exact-candidate evidence with commands,
  versions, OS, exit codes and skips. Linux-only behavior has Linux evidence.
  Sandbox restrictions are recorded without claiming blocked tests passed.
- [ ] Actual CI outcomes are attached to the candidate: run identity, source SHA
  and any tested merge SHA, workflow revision, event, runner type/labels, required
  job and matrix results, logs and artifacts. Verify that all required jobs
  actually executed successfully. A workflow file, aggregate green label or old
  run is insufficient; skipped/deferred race jobs are not race acceptance.
  Public PR execution on a persistent trusted runner remains a blocker until
  runner isolation and the applicable repository settings are independently
  established. Local fixtures do not prove hosted settings or execution.

## Immutable artifacts and installation evidence

- [ ] Each proposed artifact is bound to the reviewed full source SHA, target
  OS/architecture, dependency/toolchain pins, build recipe and SHA-256 digest of
  its exact bytes, with upstream/license provenance. Include templates, profile
  configuration, dependency environment and launcher in the applicable manifest.
  Mutable names or a returned commit string are not durable artifact custody.
  Retain the reviewed artifacts immutably for verification and recovery.
- [ ] The [offline prerequisite/artifact contract](provisioning/prerequisites.md)
  and its [manifest schema](../artifacts/manifest.schema.json) have evidence for
  actual supplied bytes. Unresolved Hermes environment/launcher entries, missing
  runner artifacts or mismatches remain blocked. The
  [example manifest](../artifacts/manifest.example.json) and synthetic fixtures do
  not supply real artifacts. Offline consistency is distinct from provenance
  authenticity, dependency completeness and installation readiness.
- [ ] A second operator, independent of the author/original environment, has
  supplied evidence from a separately owner-authorized clean disposable install
  using those immutable artifacts and documented prerequisites, without inherited
  personal profiles or copied credentials. Record exact source/manifest/artifact
  identities, environment, deviations, commands, results and reproducible failures
  in sanitized form. Missing installers or deployment-local helpers are explicit
  gaps, not an invitation to reconstruct private configuration.
- [ ] Separately authorized live acceptance covers the actual Hermes launcher
  and tool restrictions, authenticated tool use, independent identities and OS
  permissions, configured limits and protected resources. For D40 execution,
  verify that Hermes acts only at task level through its authenticated MCP
  gateway principal. Verify that each card attempt binds to one Controller
  task and that Kanban mirrors the Controller's authoritative state. Verify
  that the Controller alone executes and that its pool, token and worker scope
  enforce the platform boundary. See the [D40 connection gates](design/hermes-controller-card-task-mapping.md#connection-gates-and-acceptance).
  Same-UID profile homes do not isolate Unix authority. Source tests, successful
  transport initialization and HTTP success alone cannot close these cells.
- [ ] Restart, lost-reply/UNKNOWN reconciliation, durable result custody and
  coordinated backup/restore/upgrade have exact-artifact operator evidence before
  readiness is claimed. UNKNOWN is settled from the platform's own record, never
  by repeating a mutation. Frozen Controller resources, VM101 and persistent
  Sessions are not disposable acceptance or cleanup targets.

Forced-command execution is a historical D38 acceptance criterion. The frozen
W12 [evidence and open items](runbooks/w12-gates-and-open-items.md) preserve its
recorded status. W12 live steps are on hold.

An evidence packet can be ready for owner review while publication and live
gates remain pending. This checklist records no release, visibility change,
history change, tag creation or live acceptance as completed.
