# S0-R: owner decision on the enroll-helper merge gate — 2026-11-04

**This page records an owner decision. It does not record verifier acceptance.**
The independent verifier role (a reviewer session designated by the owner on
2026-11-03) assessed S0-R three times against the design's contract and the
[rehearsal record](s0r-rehearsal-20261102.md). Every pass returned `REJECT`;
the gaps narrowed each time. No live helper effect has run.

## Decision

On 2026-11-04 the owner chose to accept the residual S0-R risk **for the single
purpose of merging the G2/G3 enroll-helper source** (draft PR #154) and to carry
every unresolved cell below into later stages. The decision has these limits:

- It authorizes the source merge only. The helper has no rehearsal mode; merging
  it enables no live path.
- It closes no gate. S0-R remains **not accepted by the verifier**. A later
  owner risk acceptance for a stage is a different thing from verifier
  acceptance, and neither is implied for any carried cell: each cell keeps its
  original criterion.
- It grants nothing for S0-L, S3, a token, the template, firewall enablement or
  any other live step; each keeps its own exact owner confirmation.
- Evidence stays private; this page lists categories only.

## Findings addressed since the first pass

Fixed in source or settled by rehearsal within their measured scope (see the
rehearsal record for the exact scope of each): stock-image account collisions
(F1, F2), per-effect bundle destination (F4), the `ssh.service.requires`
dependency in the template checker (F7), the launcher refusal matrix and
environment checks, synthetic-trust `check-config`, client-generation refusal
with exit 78 through sudo, MCP `initialize` and the `tools/list` name-set digest,
worker `exec` credential-confinement checks, and basic credential and non-secret
readbacks. "Settled within measured scope" does not close the broader leak and
metadata cells, a rebuilt or installed template, or verified package-index
provenance for the same-release Git used in the rehearsal.

The verifier also found a real defect in the G2/G3 candidate: the helper parsed
guest results in formats the shipped worker tool does not print, so effects would
have been held. The helper now consumes the real text formats, with a drift test
against the Go sources; the repair was reviewed by two independent reviewers
before this decision. That review is on the candidate commits, not part of this
page's documentation review; its claims are checked on the exact integrated
candidate under B01 before the merge.

## Cells carried forward, rehearsal-level (A and B families)

Each row keeps the verifier's criterion. "Destination" is where the evidence
will be collected; it is not a waiver.

| Cell | Truthful reason it is open | Destination |
| --- | --- | --- |
| A02 isolation and candidate image | No fresh no-pool/no-worker-tags/no-helper-effects attestation; stock image plus manual sanitation is not a pinned candidate template | Re-attest at the next rehearsal; candidate image at L2 rebuild |
| A03 pins and custody | No complete build/installed/helper/policy/runtime pin sheet; W10/W11 readiness or a named accepted residual is not established; no root-only evidence custody receipt | L0/L0b pin sheet and custody receipt; W10/W11 status decided separately |
| A04 provenance | Exact confirmations, original durable intents and per-case windows and readbacks are not in the public record | Private intent logs reviewed by the verifier at the next acceptance request |
| A05 candidate `observe` refusal | The pinned candidate has never been run read-only on a rehearsal guest; needs the helper at its pinned path on the host | Owner-run read-only primitive (S0-L) |
| A06 installed hashes and FH on every path | Only digest prefixes and selected path walks were recorded | L0b with full digests; S0-L |
| A21 live launcher race | Library and guest-run file tests exist; no live replacement through sudo | S0-L launcher check |
| A24 and A26 leak surfaces | No separate sudo-log, ops journal-file or audit-file result; no worker-specific full trace recipe | S0-L trace recipe |
| A31 `pvesh` task semantics and typed E1 shapes | No real `pvesh` submission or task behavior; no complete typed net0/pending equality, exactly-one enabled group rule or typed options. The proven inline, no-task net0 case (A30) is preserved and no task is to be invented | A separately authorized synthetic primitive (S0-L); this does not need the restricted token |
| A32 expected installed owners | Partial coverage only | S0-L/S3 receipts |
| A33 named firewall group enforced | Only direct per-guest rules were measured | Synthetic named-group primitive in a firewall window (S0-L); production policy is C02 |
| A34 positive guest delayed-reap | The guest-run test proves orphan adoption and the supported deadline case (`not-exhausted`), which stay recorded separately; it does not show the real tool delaying a successful `ok` until it has reaped its own delayed escaped descendant, with the two consecutive ECHILD observations | A new test may implement the probe, but closing the cell requires a receipt from running the real guest tool; source or fake-wait success alone is insufficient (S0-L or an authorized rehearsal) |
| A37 listener binding on the pinned image | A positive stock-image observation exists; the worker tool emits no listener field by design; pinned-image and loaded-policy acceptance remain | E4/I7 evidence design, S3 |
| A45 secret-readback matrix | Credential-log marker, digest and length absence, private type/owner/link/read-only comparisons and the independent credential-owner case are not all recorded; outputs must stay match, mismatch or refusal only, never a secret length or digest | S0-L evidence shape and tests; actual receipts at S3 |
| A46 other per-kind readbacks | Neither the explicit P1, P2 and P3 no-write comparisons nor the full expected-metadata inventory per kind (type, owner, group, mode, link count, size and the non-secret digests) is recorded. The already supported non-secret digest equality and unchanged mtime/ctime observations stay; no secret length or digest is to be requested | S0-L/S3 receipts for both obligations |
| B01 exact candidate, reviews and CI | The final integrated candidate and base, exact non-author reviews and applicable CI are established by the PR itself, not by S0-R | The helper PR |
| B08 typed E1/SSH readbacks and successor guards | Fake-executable tests pass; real PVE shapes and task behavior are the A31 cell, and SSH success formats were repaired | A31 follow-up |
| B10 listener and secret-metadata evidence | No accepted candidate-compatible private evidence contract exists for listener ownership or secret metadata | Reviewed contract and tests (S0-L); actual I7 and metadata at C08 |
| B11 composition and objective policy | The candidate covers the original-effect chain; the later objective-commit and collection policy is not specified | G3 follow-up, S3 |
| B12 complete acceptance | Designated-verifier acceptance of the complete set is not given; a pin sheet does not provide it | Remains open; owner or verifier decision per stage |

## Later-deployment cells (C family), retained as-is

None of these is a prerequisite of the source merge. Each keeps its original
criterion and every owner confirmation.

| Cell | Scope | Destination |
| --- | --- | --- |
| C01 | Restricted token and ACLs: private ACL exports, privileges, expiry, privsep, password/group/pool restrictions and task visibility under the owner-named credential | S0-L L1 (token creation and use are owner-only) |
| C02 | Actual worker firewall: installed group and rules, ops-source allow and other-source deny, approved egress | L1b/E4 |
| C03 | Control guest: account uniqueness, installed hashes, FH, sudo and issuer census, journal generation, custody durability and space | L3 |
| C04 | Standard template: owner-gated build and backup, actual W10 artifacts, verified same-release packages, sanitation, host-key absence at boot | L2 |
| C05 | Real trust inputs: CA and SAN, identity and three-way bindings, secure owner invocation, one restricted GET with zero mutations and equality with the administrator's census | L4 |
| C06 | Writers stopped and full empty baseline; installed Hermes, resolver and allowlists with the protected profile; same-card/attempt sticky hold and authorized unblock | L5/S1/S2 |
| C07 | Installed policy digest equals the reviewed candidate; minted or absent slot binding; one create with original clone and boot receipts and a retained hold | S3 creation |
| C08 | Every actual effect's records; private secret metadata; listener-to-MainPID, binary, argv, loaded-policy and Match binding; isolation | S3 enrollment/E4/I7 |
| C09 | Four real strict-SSH and server-denial probes, actual P1/P2/P3 with base, branch and objective, authorized unblock and one start with the installed budgets | E5/preparation/start |
| C10 | A terminal, exhausted run; independent durable custody; one collect; import with the worker unreachable; no destroy; empty UNKNOWN set; storage, quota, restart and power-loss acceptance | Later recovery stages |

## Consequences for the helper merge

- The merge gate is the repository's normal one: green CI, a CLEAN merge state
  and the reviews on the exact commits. Verifier acceptance of S0-R is not
  claimed by the merge.
- Before any live use of the helper, each cell above is closed or separately
  accepted by the owner for that stage, and the stage-specific confirmations in
  the operator runbook still apply.
- The owner may re-open S0-R at any time; the cells above are the re-test list.
