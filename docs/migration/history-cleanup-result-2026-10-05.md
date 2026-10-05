# History cleanup result, 2026-10-05

TASK: GOV-SYNC local cleanup and adoption. ROLE: codex-a orchestrator/operator.
REVIEWER: codex-b, independent read-only CLI run. VERDICT: APPROVE for the isolated
local history cleanup. This document records reviewed local evidence; it does not
approve external publication or product/runtime acceptance.

## Scope and authorization

The owner explicitly confirmed two separate operations in the active chat:
the frozen isolated rewrite, then shared local adoption after verification and
independent review. Scope: published main represented by local `pub/main`, the
board and GOV-CI branches, and 29 `replay/*` branches: 32 refs, 428 commits.
Cleaned B14 residuals, restored B1 values and non-noreply personal identities;
removed signatures invalidated by the rewrite. Preserved names, raw dates,
parent edges/order, entry paths/modes/types and all bytes outside allowed rules.
Rules and original sensitive history remain outside the repository.

Excluded and preserved: root `main` at `729afde92fdf267885c140fa18aa0afaafc9fe6a`,
41 `refs/old/heads/*`, origin tracking refs, recovery bundles, all temporary
originals, unrelated files, credentials and infrastructure. No remote action.

## Verification and limits

| Check | Result | Evidence boundary |
| --- | --- | --- |
| Object graph and allowed byte transforms | PASS | 428 commits, 429 parent edges, 856 identity name/date pairs, 153,359 path/mode/type comparisons, 130,905 blob-entry comparisons |
| Rewrite output | PASS | 137 changed blob variants, 1,137 changed trees, 40 signatures removed, 72 identity fields remapped |
| Original-value/personal identity and generic hygiene checks | PASS | Zero findings in the 428-commit cleaned target scope; bounded rules do not prove absence of every possible secret |
| Full target identity guard | PASS | 428 commits; old recovery refs excluded |
| Windows Go 1.27.0 build/vet/test and hygiene | PASS | 16 distinct snapshots cover all 32 tips; `go build ./...`, `go vet ./...`, `go test ./... -count=1`; default temp path; 82 hash-recorded logs |
| Independent codex-b review | APPROVE | Read-only graph, metadata, changed bytes, rules, evidence hashes and fsck verified independently; reviewer did not rerun Go/scanner |
| Shared adoption | PASS | Exact 32 refs and 428 reachable commits read back; target worktrees clean; fsck passes; other refs/root status unchanged |
| Linux, race, hosted CI, product/runtime | NOT RUN | Prior historical records remain historical; no new acceptance claimed |

UI files at all 32 tips were unchanged by cleanup. They were not retested.

## Scanner follow-up

The offline build used cached gitleaks v8.30.1 source without downloads. Scanning
all 428 commits with the existing ignore file yielded five findings. Updating
only the SHA prefix of each of its four existing fingerprints in an external
copy left one unchanged deterministic test-token finding. No suppression added.
Publication/board/GOV-CI's 306-commit union scanned clean with that exact expected
remap. The repository file `.github/workflows/.gitleaksignore` is still unchanged;
codex-b owns its four SHA updates, with separate review before publication.

Remaining finding: `internal/api/session_runtime_operator_test.go:20`, introduced
in cleaned commit `29706e76abf66e1f2fb893bdf117624f640ef4c4` (old
`139e8dc6c2dd9a536012547d3e99f1fba4999885`). File bytes are unchanged by cleanup.
It is in replay histories, outside the three core histories. The identifier is
also referenced in other API tests, and the literal occurs in Git-ref test
fixtures. Resolve on an assigned write surface before scanning affected replay
histories in hosted CI; do not silently broaden ignore rules or rewrite again.

Separate local synthetic negative controls PASS: scanner rejects the fabricated
secret-only case and identity guard rejects the identity-only case. No real
credential was used. These do not prove hosted workflow rejection.

## Shared adoption operation

Imported verified bundle objects without fetching from a remote. Updated two
existing refs and created 30 refs in one compare-and-swap transaction. One GOV-CI
file, `tests/bootstrap/ReadinessGate.Tests.ps1`, changed from blob
`b65d2db629b172a8ac2baa2be370cb5def4e8db0` to
`6b610c95fcdf9ae7737e4215f8aa64613e3b7071`; backed up its original working bytes
and both worktree indexes, then synchronized only this file/index entry.
The board tree was identical at adoption. This later board update is a normal
documentation commit, outside the immutable reviewed rewrite map.

The first reference transaction was refused because `origin/HEAD` and its target
`origin/main` caused duplicate locking. Read-back proved no ref/file/index change.
An isolated synthetic probe reproduced the error. The corrected transaction
verified the direct reference once and preserved the symbolic alias, then passed.
No weaker source-SHA checks or automatic rollback were used.

## Adopted immutable tips

| Local ref | Sanitized SHA |
| --- | --- |
| `refs/heads/pub/main` | `06c57bf2ea68b391c9bf4b1dc4198b7bad9f0366` |
| `refs/heads/claude/repo-status-audit-da0af8` | `9bffc758e3d82dfb06e0daf8a1150c797b0541ce` |
| `refs/heads/agent/codex-b-gov-ci-20261005b` | `6dd13754ab4608c5349e43501c86ffdb04cb36f4` |
| `refs/heads/replay/agent/antigravity` | `1e628377966e21ea744010042ed070c00afc7ede` |
| `refs/heads/replay/agent/astra-r5-acceptance-20261005` | `ac3dbddbc8bfadd7cb38f562e5b6dc04410c4218` |
| `refs/heads/replay/agent/astra-recovery-evidence-20261004` | `a10e18f230ac2235e706a7903c17624f57131a45` |
| `refs/heads/replay/agent/chatgpt-automation-20261004` | `641234374d0b10a58a31dde603eb2e80ccaca268` |
| `refs/heads/replay/agent/chatgpt-protocol-20261004` | `58b28b2cf38d91a77d17b82804e5492febdbe80c` |
| `refs/heads/replay/agent/codex-b-review-20261005` | `e4a5e4505b2c9269e5f6e55b36944be826f8e340` |
| `refs/heads/replay/agent/codex-wp01a-a1-review-20261005` | `193c2f077884077debd0a00b2271435970f8a9ea` |
| `refs/heads/replay/agent/orchestrator-reconcile-20261005` | `72ece2ac131abc0afaf0034f3c958f3b21ef9fdd` |
| `refs/heads/replay/agent/sol-fake-appserver-20261004` | `d387580e66cd5092311bb6ce0e064a9506a45d1f` |
| `refs/heads/replay/agent/sol-r5-c1-c8-review-20261005` | `c59be9c326cfd7df1fefe3bc8711d5e34d7d8dce` |
| `refs/heads/replay/agent/sol-recovery-control-refresh-20261004` | `805902772e3f44f6ab3c0e57bfef0d3d632e7137` |
| `refs/heads/replay/agent/sol-ssh-fixture-20261005` | `f3b90f05eb6129cb825625b319374d40a4476c92` |
| `refs/heads/replay/agent/sol-startup-preflight-20261004` | `74eb23db7d8927eaca2cfb944c32d93456cbb05b` |
| `refs/heads/replay/agent/sol-wp01b-store-20261005` | `9aa496a83024cc8509f3c631cff61216be3b63e7` |
| `refs/heads/replay/agent/sol-wp04-fixtures-20261004` | `11f442582facb8434545ec88f30cbf470c31e412` |
| `refs/heads/replay/claude/p28-task4-live-acceptance` | `11f442582facb8434545ec88f30cbf470c31e412` |
| `refs/heads/replay/claude/pensive-vaughan-cc9291` | `3743a24d49cb5e331a683a624ab31f9acdcb8d92` |
| `refs/heads/replay/claude/project-audit-replan` | `d121a0c613cc628ad9481895123f142583b15b63` |
| `refs/heads/replay/claude/wp-00c-deployed-review-d9d361` | `87832ca76d7e7dff321b9f910f710db1d4f5be35` |
| `refs/heads/replay/claude/wp-01a-r1-p1-fixes-72fed1` | `27549b5d05a909188b62462a94559d1ab0adb16d` |
| `refs/heads/replay/claude/wp-01a-r4-design-correction-152572` | `27a3534aa37c20786ab9bab54cf740ed133a4cb7` |
| `refs/heads/replay/claude/wp01a-r5-a1-amendment-20261005` | `591b948c9effb0f13e3ba02f59478193b64118cb` |
| `refs/heads/replay/claude/wp01a-r5-a2-c6-c8-20261005` | `193c2f077884077debd0a00b2271435970f8a9ea` |
| `refs/heads/replay/claude/wp01a-r5-c1-c8-review-20261005` | `12ee31e7af18cbd5d6c55623d2046a76a4b2e4c3` |
| `refs/heads/replay/claude/wp01a-r5-cli-20261004` | `dbaae2f5794509e41a93ae38e59a3b19901a5c6d` |
| `refs/heads/replay/codex-homelab-v3` | `135f72401b120f21f78c8176696fee59944207df` |
| `refs/heads/replay/fix/p28-dhcp-settle-context-20261004` | `1a58ba1abbafabaab87c118cc6bcc48e2b556653` |
| `refs/heads/replay/gov/solhigh-reconciliation-20261005` | `bbaf54bbbe81816d3518ae84ea30e66e3af8902e` |
| `refs/heads/replay/review/p28-readiness-a02541b` | `135f72401b120f21f78c8176696fee59944207df` |

## Durable evidence

Evidence root relative to the repository:
`../codex-homelab-backup-20261005/replay-handover-20261005-codex-a/`.
It contains sensitive recovery inputs; it is outside Git and must be retained.

| Artifact | SHA-256 |
| --- | --- |
| `cleanup-approval-manifest.json` | `856a9d9987d14f33d38d8c6dc6ff3714156d75a6cc17c208a96f8a7b43d12523` |
| `cleanup-rewrite-map.json` | `4c27d1e9a6b8ffc862d72fc6df4ff6f8bdff55dac32959bf0a028a1ac4fafb92` |
| `cleanup-local-object-verification.json` | `c9075bd19ee1e052892930ceabdef75cf6ff4c926866a2b69a8eec459fda6a29` |
| `cleanup-test-evidence/test-matrix.json` | `65dc6fd4790b68ea23fc0f37020f9c80113fa04c137283e7f3f2e2b3e382a923` |
| `cleanup-independent-review-result.md` | `8a211944c04c3b5fc64894f5878db23d1ae7b72ee83154f0ba6cb5ea1c48d173` |
| `cleanup-shared-adoption-manifest.json` | `c8729429be93418bdd42d15e02f4f9c28ef50165c61f8a92a9ce06212e470a49` |
| `sanitized-32-refs.bundle` | `e3b5bfeaee35ab121914cab12d42b6370222459ed9f52fac6992eae07b16ab3e` |
| `shared-adoption-20261005/adoption-result.json` | `af0dfc1845887bdc101825937b0180c26c8eff3b7eab99f5c3eea8b37e11713d` |

Immutable historical reports may still say a later gate was pending at creation;
the adoption result above and canonical board record their completion. Scripts,
event journal, source snapshots and backup hashes are retained with the evidence.

## Publication of main and codex-homelab-v3 (16:49-16:54)

Operator codex-a; read-back by Claude (orchestrator), a different agent.

| Step | Result | Evidence (in `publication-main-v3-20261005/` under the evidence root) |
| --- | --- | --- |
| Fresh remote tips before push | both `2406b584aa8e5f4e8fa8fac43829967e6481f713` | `remote-before.txt` |
| Remote-tip backup | complete-history bundle of both tips, `git bundle verify` OK | `remote-before-main-v3.bundle`, SHA-256 `244ca73ab1f04e77199ff7c4b4e0560817024110b8be7b720c77d98d77de5136`; `bundle-verify.log` |
| Outgoing identity gate | OK, 269 commits in `06c57bf` | `identity-before-push.log` |
| Atomic push, both full-SHA leases on `2406b58` | Git exit 0, two forced updates to `06c57bf2ea68b391c9bf4b1dc4198b7bad9f0366` | codex-a's transcript; `push-intent.json` is the pre-push record and its `NOT_YET_EXECUTED` state is superseded by this result |
| Independent read-back, 16:54:57 (`git ls-remote`) | remote `main`, `codex-homelab-v3` and `HEAD` all `06c57bf` | `publication-readback.txt`, SHA-256 `6f972ba304822c123526502df290cc5a08a53e79d2787381c9c80f7c00915ccf` |
| Identity re-check after read-back | OK: `2406b58..06c57bf` 263, board `06c57bf..9abbef9` 37, GOV-CI `06c57bf..6dd1375` 23 commits | orchestrator run |

GitHub still serves `refs/pull/1/head` at `e04359c` (pre-cleanup history), and
force-pushes do not purge cached objects. Board, GOV-CI and replay refs were not pushed.

## GOV-CI fingerprint remap (16:58-17:01)

codex-b committed `45d30833c64c30bdeac5b2c7c33a466bed1b7c27` on GOV-CI: only the SHA
prefixes of the four existing fingerprints, now equal to the external
`expected-remapped.gitleaksignore` (SHA-256
`e54a0228cb0708481c06e5d6894db3fcad287bca42bec3144077271ab4aa2c30`). No suppression was
added. Orchestrator verification: offline gitleaks v8.30.1 over the 292 commits reachable
from `45d3083` found no leaks (exit 0); codex-b's control with the old ignore file gave four
redacted findings; identity OK for 24 commits after `06c57bf`; hygiene OK. The replay
test-token finding is unchanged and not reachable from this branch.

## Next gates

Board push/PR, GOV-CI push/PR/manual runs and owner GitHub cache requests are
separate gates. See the prepared bounded prompts in
[agent dispatch](agent-dispatch-2026-10-05.md) and [canonical board](../CURRENT_STATE.md).
