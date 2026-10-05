# History cleanup preparation, 2026-10-05

Historical preparation record. The owner-confirmed isolated rewrite, independent
review and separately confirmed shared adoption have since completed; see the
[cleanup result](history-cleanup-result-2026-10-05.md) for current evidence.
The preparation text below records the original requirements, not pending local
work. `docs/CURRENT_STATE.md` remains canonical. Rules/recovery data stay outside Git.

## Verified input snapshot

- Local tracking `origin/main` and `origin/codex-homelab-v3`:
  `2406b584aa8e5f4e8fa8fac43829967e6481f713`. Remote not queried in this step.
- Board input: `ec59d6c03dafe8509fa8527d98083b959b4ab6a9`. The final external
  approval manifest must name the committed handover update, not this input.
- GOV-CI: `4937753e5c506f0a81f53f94fab5ed12b8b49d78`, clean.
- Replay old/new anchors: `a8871037853fd2dfaab1dcdbbe3ec0ca080bf1e5` ->
  `b96f4e25620c332fe0782a6f94afedb65deca402`.
- 29 replay refs / 122 commits: stable patch IDs, full parent mapping, dates,
  noreply metadata and source trailers checked. No merges in this replay range;
  other target histories do contain merges.
- Handover union: 427 commits, 1,995 trees, 1,707 blobs; 137 blobs match the nine
  existing rules. No commit message matched these rules or the identity guard's
  non-noreply email extractor. Bounded patterns cannot prove absence of all secrets.
- 35 board-range / 23 GOV-CI-range commits have non-noreply author/committer
  metadata (ranges overlap). Current repository configuration is noreply.
- Original bundle verifies. External preservation copy:
  `../codex-homelab-backup-20261005/replay-handover-20261005-codex-a/` relative
  to repository root; 538 source/copy hash matches and Git fsck successful.

## Scope to confirm

After the board commit, freeze an external manifest with full SHA of exactly 32
logical refs: `pub/main` (published tracking tip), board, GOV-CI, 29 `replay/*`.
Record its hash and full reachable commit set. Any source drift requires a new
preview and confirmation.

After immediate owner confirmation only, use a new isolated working clone to
rewrite all history reachable from those refs. Preserve all parent edges/order,
commit count, names and dates; drop invalidated signatures. Apply B14 and restored
B1 rules to content/messages and remap non-noreply personal emails in content,
messages and identity fields. Retain allowed bot identities and documentation
examples. Exact email mappings are derived locally and kept outside the repository;
the nine topology/path rules alone are not a complete email-cleanup specification.

Use path-sensitive subnet replacements: documentation addresses in docs and valid
private-range examples in Go test fixtures. A blob shared between these path classes
needs separate mappings. Preserve paths, tree modes/types, symlinks and all other bytes.

Original helpers are unreviewed recovery inputs. A helper that writes all object IDs
to a `cat-file --batch` pipe before reading output can deadlock: interleave requests
and reads or drain concurrently. Fail closed on every subprocess/read/write error.

Excluded: old root main at `729afde`, old refs, retained backups, unrelated refs/
worktrees, remote changes, credentials and live infrastructure. Do not download
tools, delete recovery objects or use mirror/all-ref pushes under this approval.

## Verification gates

1. One-to-one full commit map and exact output reachable graph, including merges,
   parent order, root commits, identity names and dates. The final input count is
   measured after the board update; the earlier 427 count is not hard-coded.
2. Independently compute allowed transformation of every commit message/identity
   and every tree entry. No unintended added/deleted paths or mode/type changes.
   Every changed byte needs a rule explanation. Pre-cleanup patch IDs do not prove
   post-cleanup equivalence.
3. Scan all output refs' reachable blobs, paths, messages and identities for original
   values, non-noreply personal emails and publication-hygiene classes. Deliberately
   validate fixture/doc exceptions; scanning errors fail. Run the current identity
   guard against all outgoing reachable history, from a checkout containing it.
4. Git integrity, hygiene, diff checks and appropriate Go build/vet/test gates at
   exact sanitized tips. Different replay code trees need checks or explicit
   historical-failure attribution. codex-b remaps old gitleaks fingerprints and
   verifies range scans without broadening suppressions.
5. codex-b independently reviews the frozen output SHAs/maps and actual evidence.
   Bounded Web analysis and the operator's own checks cannot replace this gate.

## Separate adoption and publication

Confirm shared-ref/worktree adoption with exact old/new SHAs after local review.
Keep the isolated rewrite separate from active worktrees.

Before a separately confirmed push, read actual remote tips; create a fresh full
bundle covering those exact tips, verify it and retain its hash. Compare them with
the confirmed lease; drift stops execution. Atomically update only main and v3 with
`--force-with-lease=refs/heads/<branch>:<full-expected-sha>` for each. Do not fall
back to partial updates or weaker leases. Read back both tips afterwards.

Board push/PR, GOV-CI publication/PR and manual workflow dispatch require separate
confirmations. Before merge: successful PR and manual runs, safe identity/secret
negative controls and actual scanned ranges, including missing-before-SHA recovery.

Owner requests GitHub cache cleanup including PR #1 refs. Old clones, caches, PR refs
and backups can retain the original objects after force-push.
