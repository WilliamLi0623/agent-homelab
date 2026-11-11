# Standard worker template 3900: rebuild plan (proposal)

**On hold since 2026-11-10 (board D40, [record](../design/controller-kanban-boundary-owner-decision-20261110.md)).** The owner chose the
Controller as the executor behind Hermes Kanban. This path is frozen and
preserved: nothing here is prepared, requested or run until the owner reopens
it, and every cell keeps its recorded state. In particular, 3900 is not rebuilt
while it is unknown which template the Controller clones.

**Status: plan only.** Nothing here builds, replaces or deletes a template. Each
destructive or live step needs the owner's exact confirmation at that moment
(AGENTS.md; design D4), with durable intent recorded before the submission, one
submission, a readback, and a stop on any UNKNOWN until it is reconciled from the
platform's own record. The authority is the
[W12 design](../design/w12-custody-enrollment.md) section 4.7 and the
[sanitation checker](worker-template-sanitation.md).

## Starting facts, to be re-identified before any step

The design's inventory leaves the occupant of 3900 and its provenance unverified,
and the L2 runbook requires a fresh identification. The owner has reported that
the current occupant is a privileged legacy base template on the local storage
and that a backup of it was taken earlier; those are reports, not receipts here.
Step 0 below replaces them with a fresh private identification and a verified
backup. The rehearsal record (past observations, not fresh probes) shows what the
stock image needs fixed: no host keys, no stock `ssh.service.requires` link,
collision-free accounts, same-release Git, and the package index was unsigned in
the rehearsal's host chroot.

## Inputs

The owner answered the version and egress questions on 2026-11-10
([record](../design/w12-owner-decisions-20261110.md)). No step is authorized by
that answer.

| Input | State |
| --- | --- |
| Harness versions and sources (Codex, Claude Code, OpenCode) | Owner decision: the latest stable release of each when the command file is prepared. The command file pins the exact version and the published integrity digest, the build verifies both, and the receipt records them. Read on 2026-11-10 and resolved again when the file is frozen: Codex 0.167.0, Claude Code 2.1.322, OpenCode 1.19.5 |
| tmux and Git | Ubuntu 24.04 release-pocket packages with exact versions, installed from a signature-verified index |
| `homelab-run-agent` and `homelab-worker-tools` binaries | Reproducible-build records are W10/D15 items and are still pending; the manifest entries are unresolved |
| Network egress for the build container | Owner decision: allowed for the scratch build container during steps 1 and 2. Steps 5 and 7b stay without network |
| DeepSeek harness | Reported by the owner as shelved; not in this template |

## Steps

0. **Identify and secure.** Freshly identify the current 3900 (configuration,
   storage, privileged flag, clones depending on it) into private notes. Verify
   the retained backup by restoring it into a scratch container outside the
   reserved ranges, then record the restore prerequisites (target storage,
   configuration, free capacity). Do not use an unverified backup as a safety gate.
1. **Scratch build.** Create an unprivileged container from the stock Ubuntu 24.04
   template at a scratch VMID outside the reserved ranges, with the rehearsal tag,
   no pool and no worker tags.
2. **Install from verified sources.** Install the archive signature tooling first
   so indexes are verified, then tmux and Git at the pinned versions, then the
   three harnesses and the two Go binaries from pinned, hash-checked artifacts
   into root-owned paths (`0755`, FH-1 ancestry).
3. **Accounts and directories.** The run account (`4992:4992`, shell `/bin/sh`,
   root-owned empty home) and the compiled worker directories with the modes the
   tool expects.
4. **Sanitize and check offline.** Remove SSH host keys, the stock
   `ssh.service.requires/ssh.socket` link and any `authorized_keys`; mask
   `ssh.socket` permanently and `ssh.service` until E3a; install the reviewed sshd
   policy; leave no credentials or pins. Run the sanitation checker on the
   container's root file system and the captured sshd policy.
5. **Isolated live check (no network).** Boot the scratch container and repeat the
   rehearsal primitives that matter for the template. These steps install test
   keys, credentials and pins and change the service mask, so the image is
   contaminated afterwards.
6. **Re-sanitize the exact image.** With the owner's confirmation, stop the
   container, remove every test key, credential and pin, restore the masks,
   confirm an empty run home, and run the sanitation checker again on the exact
   image that will be backed up. First-boot host-key generation is a known
   behaviour of the stock image, and keeping the template stopped does not show
   that a clone will not generate keys: the control that prevents generation (if
   one is needed) must be identified, reviewed and tested in step 7b. Do not
   infer its effectiveness from offline masks.
7. **Back up the sanitized image** and verify the backup (including a test restore
   to a scratch VMID with the recorded prerequisites).
7b. **Isolated first-boot test of the exact candidate.** With a separate owner
   authorization, boot a clone or the test restore of the exact sanitized image in
   isolation (no network) and show, before any enrollment step (E2a), that no SSH
   host key was generated, that `ssh.socket` and `ssh.service` are still masked,
   and that the sanitation checker passes on the booted clone. The test clone is
   disposable only with its own owner confirmation. Failure of this test blocks
   step 8.
8. **Replace 3900** only if steps 0, 6, 7 and 7b are verified and the owner confirms
   the exact action: confirm no clone depends on the old 3900, destroy the old
   3900, restore the sanitized backup as 3900, convert it to a template, re-run
   the offline check on the final template. Each is one submission with durable
   intent first and a readback.
9. **Record** the L2 receipt, the artifact digests and the manifest entry
   `worker-template-standard`. The ACL checker binding for `/vms/3900` is by VMID
   and needs no change, but fresh provenance and dependent pins still do.

## Rollback and uncertain outcomes

Before step 8's destroy the old 3900 is untouched. After a failure, the first
action is to establish the actual state from the platform record: confirmed
absence, a partially completed restore or conversion, or UNKNOWN. UNKNOWN stops
everything and is reconciled before any next mutation. Restoring the old image is
a separately confirmed recovery action taken once the target state is
established, not an automatic response to a failure. The scratch container is
disposable only with its own owner confirmation.

## What stays open

Pinned sshd and systemd acceptance, the reproducible-build records, the
worker-tools and run-agent artifact entries, the C04 evidence (verified
same-release packages and sanitation at the boot boundary) and every owner
confirmation above.
