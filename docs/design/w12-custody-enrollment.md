# W12 prerequisites: production custody and host enrollment (design draft, revision 5)

**Status: draft, documentation only.** Nothing described here has been executed,
installed, minted, enrolled or authorized. Every live cell stays OPEN. A point
that only a real-systemd or real-PVE rehearsal can settle is written as an
acceptance criterion and marked OPEN; it is never asserted to work.

**Source basis.** All citations were read at `origin/main` `cbd5a07`. In the
author's checkout (which has full history), the cited Go files differ from the
first draft's basis `f7aafb2` only in their module import line. A reviewer
working from a history-free import should treat that comparison as attributed
provenance.

Revision 4 answers the third non-author review (CHANGES_REQUESTED, two P2 and
three P3 items). Section 10 lists the changes for each review round. Revision 3
already removed machinery at the reviewer's request: there are no systemd
transient units, no helper-driven reconciliation and no guest-side revocation.
Revision 4 adds two things:

- **A completion rule per command kind.** It uses subreaper exhaustion on both
  sides of `pct`, as the run-agent already does
  (`cmd/homelab-run-agent/supervisor_linux.go:16-17,107-110`).
- **A framed protocol for secret readback.**

Revision 5 is a narrow follow-up to round 4 (two P2 items and one P3). It adds
the `worktree` control kind, fixes service-only SSH activation, and adds the
per-kind readback inventory. All other text is unchanged.

**Scope.** This draft supplies the two items that the W12 procedure says are
missing before stage S3
(`docs/migration/w12-first-live-path-acceptance-procedure-2026-10-22.md:58-60`):

- **(A) Production custody.** Who holds the restricted Proxmox (PVE) token, the
  SSH trust material, the worker secrets and the retained results, and how each
  is owned, rotated, audited and recovered.
- **(B) Installation, preparation and host enrollment.** A reviewable plan with
  one runtime operator, durable intent and readback for every effect, no replay,
  rollback where one exists, and the inputs the owner must supply.

**Placeholders.** Only documentation values appear: `<hermes-guest>`,
`<rehearsal-guest>`, `<impl-guest>`, `pve-node`, `192.0.2.0/24`,
`example.invalid`, `<user>`. Other angle-bracket names are role or path
placeholders.

---

## 0. Recommendations at a glance

| # | Choice | Recommendation |
| --- | --- | --- |
| R1 | Ops secrets | Run ops as a dedicated `<ops-svc>` account. Start it only through `homelab-ops-launch`, a static Go launcher, invoked by one sudo rule that takes no arguments. The launcher reads a root-only `ops.env`, builds the final environment in memory, drops privilege and `execveat`s the verified ops binary. No secret ever appears in argv or in a shell. |
| R2 | Restricted PVE token | One privilege-separated, expiring token for a dedicated PVE user. It gets read-only `VM.Audit` on `/vms` and mutation rights only on the pool `codex-workers`, the template and the storage. |
| R3 | Worker identity | Host keypairs are minted per slot ahead of time, and only the public half is bound before `create_worker`. After create and before start, a reviewed root-only PVE helper (run only by the owner) installs the private key and the pins. Each install is one one-shot effect with append-only records. It counts as `succeeded` only on authoritative evidence that the effect is exhausted: both the host helper and the guest provisioner act as subreapers and see ECHILD, and any delegated task reports a terminal state. Any interruption, failure or missing evidence **holds** the slot; nothing is retried. |
| R4 | Host-key trust | X1's static pre-bound fingerprint pins. No host certificate authority, no trust-on-first-use. |
| R5 | Worker address (W12) | One IPv4 literal, set in the guest's `net0` so it lives in the platform's own record. |
| R6 | Custody root (W12) | A private `0700` directory on the durable rootfs of `<hermes-guest>`, disjoint from the journal, with checked free space. Use a dedicated volume before production. |
| R7 | Worker forced command | `ForceCommand` runs `homelab-worker-tools exec`. It reads the strict env-format pins and credential files and builds an exact final environment. `SetEnv`, client environment and user rc files are all rejected. |
| R8 | Create-to-start hold | The S3 card runs create, then sticky-blocks. It is unblocked only after enrollment, verification, the probe and preparation all succeed. |
| R9 | Backup | L5 is an initial **empty-worker** baseline only. Secrets are rotated, never restored, and never hashed. F5 (restore) stays BLOCKED. |
| R10 | Operator | The owner performs every PVE-root and `<hermes-guest>` mutation. The orchestrator prepares pinned command files. A named non-author agent verifies, read-only. |
| R11 | Guest root actions | All root and provisioning execution inside a worker happens **before its first harness launch**. After `start_run`, the helper starts nothing more in that guest. Only the forced-command run-agent runs there (observation, cancellation, retention), as ops drives it. Emergency containment is external to the guest (section 4.8). |
| R12 | Rehearsal | `<rehearsal-guest>` exercises only primitives, run by hand. The helper's production guards have no rehearsal mode. The first live helper effects happen on the S3 worker, which ops creates through its guarded path. |

---

## 1. Sources and status attribution

**Read at `cbd5a07`:**

- policy: `AGENTS.md`, `SECURITY.md`, `docs/security.md` (frozen legacy);
- board and migration notes: `docs/CURRENT_STATE.md`, the W12 procedure, X5 and X9;
- provisioning: `docs/provisioning/{prerequisites,reproducible-binaries,hermes-artifacts}.md`;
- Hermes deployment: `deploy/hermes/README.md`, `mcp.example.yaml` and the profiles;
- ops command: `cmd/homelab-ops-mcp/{README.md,main.go}`;
- run agent: `cmd/homelab-run-agent/{README.md,main.go,runner.go,output.go}`;
- ops library: `internal/opsmcp/{server,admission,trust,trust_linux,trust_snapshot_linux,worker_lifecycle,proxmox_http,production_custody,ssh,attempt,tools}.go`;
- custody library: `internal/resultcustody/{durable_linux,storage}.go`;
- `docs/runbooks/noncontroller-recovery.md`;
- `tests/profiles/validate_templates.py`.

**Board (attributed, not reverified).**

- The top checkpoint is dated 2026-10-31 (`docs/CURRENT_STATE.md:3`).
- It records the 2026-10-27 W11 B+C rollback (`:95-140`) and the X1–X9 merges
  (`:142-202`).
- It records that the earlier `<rehearsal-guest>` copy was deleted, that live
  Hermes was upgraded (`:38-39`), and that the W12 token remains with the owner
  (`:54-58`).

Merge and live statements are attributed evidence only.

**Hermes version drift.** The Hermes templates describe v0.21.6
(`deploy/hermes/README.md:24`), while W10B records v0.22.4
(`docs/provisioning/hermes-artifacts.md:1-10`). S1 must pin and re-verify the
Hermes that is actually installed.

---

## 2. Current state compared with the gap

Unqualified `.go` names below live in `internal/opsmcp/`; `runner.go` and
`output.go` live in `cmd/homelab-run-agent/`.

| Area | Verified current source | Gap for W12 S3 |
| --- | --- | --- |
| Trust inputs | X1 loads five regular files and one directory (`server.go:273-281`). Paths must be canonical literals (`trust.go:38-40`) with trusted ancestry and exact leaf modes (`trust_linux.go:55-62,71-109`). The custody root must be disjoint from the journal and audit (`trust.go:93-108`). X1 also accepts ancestors owned by the service account, and trusted sticky directories. | Nothing creates, owns or rotates these inputs (`deploy/hermes/README.md:277-279`). |
| PVE token | The token is an environment **value** (`server.go:207,244`). The W8 shape resolves it in every profile (`deploy/hermes/README.md:113-128`, `mcp.example.yaml:46`). | There is no minting, privilege sheet, expiry or rotation. W8 puts the token into Hermes's effective environment. This is a deployment shape; the installed process was not observed. |
| Mutation errors | Any non-2xx or redirect reply to a mutation is `ErrOutcomeUncertain` (`proxmox_http.go:165-172,232-234`). Any UNKNOWN blocks new create and start journal-wide (`attempt.go:147-156`). | A 401 or 403 becomes UNKNOWN and may leave no UPID. No source path settles it. Prevention (section 4.4, I3/I4) is the only control. |
| Worker create | Full clone of template 3900 or 3901 (`server.go:208-209`, `worker_lifecycle.go:86-90,261-263`). The config step sets tags and description only (`:294-296`); boot follows (`:338-357`). | No per-worker key, address, pins, authorized key or credential is set. What the template contains is unverified. |
| Config receipt | Accepted as either a durable `null` stored as `ack`, or the original validated `vzconfig` UPID. A lost reply stays UNKNOWN (`worker_lifecycle.go:294-325`); guest readback follows (`:328-335`). | S3 accepts either form (section 6). |
| Slot binding | A binding is required before create (`worker_lifecycle.go:145-160`). Allocation picks the lowest bound unused VMID (`server.go:519-523`). A host already pinned by a start in the retained journal is refused (`server.go:533-538`, `attempt.go:184-193`). The bundle must be nonempty (`trust.go:185-208`). | A pinned host is never reusable in this journal, though the VMID is. A stale lowest slot **blocks** allocation and must be removed or rebound to a fresh host while clients are stopped (`deploy/hermes/README.md:273-276`). |
| Destroy | Destroy requires a recorded, **settled** start on that worker (`server.go:642-643`). | A worker that is created but never started **cannot be destroyed through ops**. A failed enrollment is a retained hold (section 5.3). |
| Run-agent pins | `HOMELAB_RUN_AGENT_HOST` and `HOMELAB_RUN_AGENT_WORKER_ID` come from deployment configuration (`cmd/homelab-run-agent/README.md:36-41`, `runner.go:288-289`). Only exact credential names are propagated (`runner.go:311-328`). | There is no delivery mechanism. |
| Preparation | An existing canonical branched worktree with HEAD = base and an objective is required (`runner.go:603-638`, `output.go:19`). The objective must be nonempty UTF-8, contain no NUL and be at most 16 KiB (`cmd/homelab-run-agent/README.md:43-48`). | There is no production preparation tool (W12 `:406-411`). |
| Result custody | `DurableFilesystem` has a **1 GiB total quota** (`internal/resultcustody/durable_linux.go:22`) and reserves 64 MiB for **each attempted key**, including incomplete ones: 16 keys, with no reclamation (X5 `:34-43`). The bundle cap is 64 MiB (`internal/resultcustody/storage.go:22`). | No root is deployed. Filesystem overhead is separate from the quota. |
| SSH private copies | Kept in `os.TempDir()` (`trust_snapshot_linux.go:19-30,48-79`, `deploy/hermes/README.md:218-230`). | Where `TMPDIR` points is unverified. |
| MCP launch entry | With no arguments, serves MCP over stdio. Only `--version`, `--help` and `initialize-journal` are accepted as local commands; any other argument exits 2. Errors at serve time exit 1, and exit 78 only when the error unwraps to `ErrOutcomeUncertain`, which includes every `AdmissionError` (`cmd/homelab-ops-mcp/main.go:44-85`, `admission.go:17-33`, `server.go:388-393`). | At the cited source basis, all five templates and the validator incorrectly specified a `stdio` argument. PR-B corrects them to `args: []` with regression coverage; installed launch acceptance remains OPEN. |
| `tools/list` | Always the full `opsmcp.ToolTable()` (`cmd/homelab-ops-mcp/main.go:218-226`, `tools.go:39-90`), including destroy and the VM101 tools. | The per-profile allowlist is a **Hermes resolver** contract. It is checked separately from the raw list (section 6). |
| Runner tools | The runner profile includes `destroy_worker` (`deploy/hermes/profiles/runner/config.example.yaml:122`). | W12 S3 grants no destroy (W12 `:394`). The S3 resolver allowlist must omit it, and every protected-lane tool. |
| Template | The standard template is associated with 3900 (`docs/provisioning/prerequisites.md:111`). B-05 is history (`docs/CURRENT_STATE.md:1372-1373`). | The occupant and provenance of 3900 are unverified. A rebuild is destructive and owner-gated. |

---

## 3. Threat model and invariants

**Assets:** the PVE token, the ops SSH identity, the per-slot host private keys,
the harness credential, the journal and witness and audit, the custody root, and
the Kanban state.

**Threats:**

- **T1:** code execution as `<hermes-user>`.
- **T2:** a compromised harness.
- **T3:** impersonation of a worker, or reuse of a worker address.
- **T4:** operator error.
- **T5:** a lost reply, a crash or a power loss.
- **T6:** a leak through argv, `/proc`, audit, logs, receipts or Git.
- **T7:** expiry or revocation in the middle of an operation.
- **T8:** substitution of a file or ancestor, or a check-to-use race.

**Invariants** (`AGENTS.md:170-175`, W12 `:300-307,510-512`, and the source):

1. UNKNOWN is never permission to replay. An effect counts as settled only with
   authoritative evidence that it is exhausted (section 5.3: subreaper ECHILD on
   both sides of `pct`, plus the terminal state of any delegated task) and a
   readback that agrees. A sample of the process tree, an empty process group or
   a free lock is not that evidence. An interrupted or failed effect is never
   retried, including under a new label.
2. The platform enforces limits through token ACLs, the pool, the tags and the
   forced command. Prompts do not.
3. VMID ranges: workers 3000–3899, templates 3900–3902, key-source 3990,
   persistent Sessions 4000–4999. Live helper effects target only 3000–3899.
4. One submission and one readback per effect, including the owner's root
   effects.
5. Protected guests (the VM101 lane, the frozen Controller, `<hermes-guest>`,
   templates, key-source, Sessions) are never tool targets. Installing on
   `<hermes-guest>` and building the template are separate, exact,
   owner-confirmed changes.
6. Workers never receive Proxmox credentials (`SECURITY.md:39-41`). Hermes never
   holds an ops secret.
7. No secret appears in source, docs, cards, prompts, receipts, argv, a shell,
   unit properties or a hash (W12 `:142`).
8. No root or provisioning execution inside a worker after its first harness
   launch (R11). After that point, only the forced-command run-agent executes
   there, as ops drives it.

---

## 4. Component A: production custody

### 4.1 Custody inventory

| Item | Location | Owner / mode | Created by | Lifetime |
| --- | --- | --- | --- | --- |
| PVE token | `<ops-etc>/ops.env`, read only by the launcher | root `0600`, root ancestry | owner (L1) | expires within 90 days (4.8) |
| Ops SSH identity (Ed25519, unencrypted) | `$HOMELAB_OPS_MCP_SSH_IDENTITY_FILE` | `<ops-svc>` `0600` | owner as `<ops-svc>` (L3) | until rotated |
| known_hosts, worker hosts, login, PVE CA | `<ops-trust-dir>` | `<ops-svc>` `0600` | rendered from the public bundle (L4) | changed only with clients stopped |
| Journal, witness, audit, pins | `<ops-state-dir>` | `<ops-svc>` `0700`/`0600` | `initialize-journal` (L3) | retained |
| Custody root | `<custody-root>` | `<ops-svc>` `0700` | owner (L3) | retained; 16-key quota |
| SSH private copies | `<ops-tmp>` (`TMPDIR`) | `<ops-svc>` `0700` | ops | per process; leftovers are never reused |
| Helper, policy and store | `<enroll-root>` on the PVE host | root, root ancestry | owner (L0b, L4) | retained; private keys only via D12 |
| Harness credential (worker tier) | `<enroll-store>`, then the guest | root:`<run-account>` `0640` in the guest | owner | revoked at the provider |
| Raw private evidence | `<private-custody>` | owner | operator | retained |
| Sanitized receipts | `<evidence-surface>` | public after review | operator, verifier | retained |

### 4.2 Root file handling (FH) and payload kinds

FH applies only to inputs that **root reads** and to destinations that **root
publishes**. It follows the descriptor pattern X1 already uses
(`trust_linux.go:11-109`). It is stricter than X1: within the root boundary
there is no service-owned ancestor and no sticky-directory exception.

- **FH-1 Trusted ancestry.** The path is a canonical literal, and every
  ancestor is owned by root and not writable by group or other.
- **FH-2 Safe traversal.** The path is walked from `/` with
  `openat(O_DIRECTORY|O_NOFOLLOW|O_CLOEXEC)`. The leaf is opened with
  `O_NOFOLLOW|O_NONBLOCK|O_CLOEXEC`.
- **FH-3 One handle for check and read.** `fstat` the handle: it must be a
  regular file with `nlink == 1`, the exact owner and mode, no setuid, setgid or
  sticky bit, and a size within the bound. Read from that same handle, then
  `fstat` again: any change visible in dev, ino, size, mode, uid, gid, nlink,
  mtime or ctime refuses, without retrying the read. A same-size rewrite within
  one kernel timestamp tick is invisible to metadata if those fields stay
  unchanged; this limitation is accepted because the files are root-owned in a
  root-only trusted tree and the bytes/exec descriptor come from the original handle.
- **FH-4 Env-format parser (env files only).** UTF-8, LF line endings, no CR,
  NUL or other control bytes. Every line is `NAME=VALUE` with an exact allowlist
  of names, each appearing exactly once. Values are literal printable ASCII: no
  quotes, escapes, `$`, backquote, `export`, comments, blank lines or trailing
  space. The file is never sourced or evaluated. Errors report categories only.
- **FH-5 Private staging.** Create `.stage-<effect-id>` in the destination
  directory with `O_CREAT|O_EXCL|O_NOFOLLOW`, mode `0600`, owned by root,
  under umask `077`.
- **FH-6 Owner and mode first.** `fchown` and `fchmod` to the final owner and
  mode before publishing.
- **FH-7 Durable no-replace publication.** Write, `fsync` the file,
  `renameat2(RENAME_NOREPLACE)`, `fsync` the directory. Only the rotation of
  root configuration (4.8) may replace a file, and only while every reader is
  stopped.
- **FH-8 Revalidation.** Before each effect, recheck the target identity: the
  PVE config and the guest boot ID. After it, reopen the published file under
  FH-3. For secret content, `check <kind>` is given the expected bytes through
  the framed readback protocol (5.3) and compares them byte for byte in memory.
  It returns only a boolean. Secret content is never hashed or returned.
- **FH-9 Interrupted files.** Staging files are preserved and never rewritten.
  Removing them is a separately authorized owner action after the slot is
  retired.

**Helper store records.** These are append-only immutable events. Each event is
a new file `events/<seq>-<type>.json`, created and published under FH-5 to FH-7.
`seq` is monotonic, so an existing event is never replaced. The slot state is
the fold of its events. The JSON uses a closed schema and refuses duplicate
keys.

**Payload kinds.** Inside the guest, `homelab-worker-tools install <kind>`
installs a kind and `check <kind>` verifies it. Destinations are compiled in,
and no path argument is accepted. The only arguments permitted beyond the kind
are the validated non-secret ones listed in the 5.3 inventory. A provisioner
lock gives mutual exclusion between invocations. It is **not** completion
evidence.

| Kind | Format and validation | Destination | Owner / mode | Bound | Rules |
| --- | --- | --- | --- | --- | --- |
| `host-key` (secret) | OpenSSH armoured, unencrypted Ed25519 private key; armour and size are checked. The proof that it matches is E5 strict host-key verification. | sshd host-key path under `/etc/ssh` | root `0600` | 4 KiB | FH-1–3, 5–9 |
| `host-key-pub` | One line, `ssh-ed25519 <base64>`, canonical, with no comment. The same rules as `publicFingerprint` (`trust.go:211-285`). | same directory, `.pub` | root `0644` | 1 KiB | FH-1–3, 5–9 |
| `authorized-key` | One line, exactly `restrict ssh-ed25519 <base64>` | the root-owned `AuthorizedKeysFile` path | root `0644` | 1 KiB | FH-1–3, 5–9 |
| `run-agent-pins` | Env format. Names: `HOMELAB_RUN_AGENT_HOST` (host grammar) and `HOMELAB_RUN_AGENT_WORKER_ID`, which must equal the VMID. | `/etc/homelab-worker/pins.env` | root `0644` | 4 KiB | FH-1–9 |
| `harness-credential` (secret) | Env format. Names are only those the selected harness uses (`runner.go:320-327`). | `/etc/homelab-worker/credential.env` | root:`<run-account>` `0640` | 16 KiB | FH-1–9 |
| `sshd-activate` (control kind) | Zero-length frame. Uses **service activation only** (5.3): unmask, enable and start `ssh.service`; `ssh.socket` stays masked. | no file | n/a | 0 | root; no FH file rules |
| `worktree` (control kind, P2; run by `<run-account>`, not root) | Zero-length frame. The only non-secret argv is `--bundle-effect <id> --base <sha> --branch <ref>`, validated as in the 5.3 inventory. It refuses unless the effective uid is `<run-account>`. It creates the repository and worktree from the P1 inbox bundle. | fresh directory under `HOMELAB_RUN_AGENT_ROOTS` | `<run-account>` | 0 | rules for preparation (below) |
| `workload-bundle` | Git bundle header (v2 or v3); size; digest recorded | `/var/lib/homelab-worker/inbox/<effect-id>.bundle` (directory root `0755`) | root `0644` | 64 MiB | FH-1–3, 5–9 |
| `objective` (P3; written by `<run-account>`, not root) | UTF-8, nonempty, no NUL (`cmd/homelab-run-agent/README.md:43-48`); digest recorded | fixed policy relative path inside the P2 worktree; untracked and excluded | `<run-account>` `0600` | 16 KiB | rules for preparation (below) |

**Preparation (P2 and P3) is not a root install.** `prepare` runs as
`<run-account>`, invoked through `runuser -u <run-account> --`. It refuses
unless its effective uid is that account. Root never traverses or executes
through trees the worker can write.

As `<run-account>`, `prepare`:

- reads the root-owned inbox bundle;
- creates a fresh repository and branched worktree under
  `HOMELAB_RUN_AGENT_ROOTS`. Git runs with a fixed environment
  (`GIT_CONFIG_NOSYSTEM=1`, `GIT_CONFIG_GLOBAL=/dev/null`,
  `core.hooksPath=/dev/null`, an empty template directory, no alternates, and
  `gc.auto=0` and `maintenance.auto=false` so that git starts no detached
  background maintenance). The base must be 40 or 64 hex digits; the branch must
  match `output.go:19`;
- writes the objective (UTF-8, no NUL, at most 16 KiB) untracked and excluded,
  using `O_EXCL|O_NOFOLLOW` in the new worktree;
- reads it back as `<run-account>`.

This readback is trusted only because no harness has run in this guest yet.

### 4.3 Ops process identity and launcher (R1, D1)

**Account.** `<ops-svc>` has no shell, no sudo rights and no supplementary
groups. It owns `<ops-state-dir>`, `<ops-trust-dir>`, `<custody-root>` and
`<ops-tmp>`.

**Hermes entry** (every profile): `command: /usr/bin/sudo`,
`args: ["-n", "<launcher>"]`, `env: {}`.

**Sudo rule.** One drop-in, which allows no arguments:

```text
<hermes-user> ALL=(root) NOPASSWD: <launcher> ""
Defaults!<launcher> env_reset, !use_pty, !setenv
```

`sudo -l -U <hermes-user>` must show this one entry. The sudo log then has one
line per start, and its argv carries no secret.

**`homelab-ops-launch`.** A static Go binary (`CGO_ENABLED=0`, built by the
W10A recipe). On each start it:

1. Classifies its arguments **before any other launcher logic**, and ignores its
   inherited environment for its own logic and for the child envp. Go runtime
   variables are applied before `main` and cannot be suppressed in-process
   (for example, `GODEBUG=inittrace=1` emits pre-main diagnostics on a direct
   invocation). The sudo rule's `env_reset`/`!setenv` is the required startup
   environment boundary and must be verified in S0-R. Argument forms are:
   - no arguments: the launch path below (the only form the sudo rule permits);
   - exactly the single argument `check`, with real **and** effective uid 0:
     the check mode below, which never execs;
   - anything else, including `check` under any other uid, `check` with extra
     arguments, or any other word: refusal with a fixed category.
2. Marks every descriptor above 2 close-on-exec so none survives exec, keeping
   Go's runtime descriptors usable until then. Uses
   `close_range(CLOSE_RANGE_CLOEXEC)`, falling back to `/proc/self/fd` enumeration
   and `F_SETFD FD_CLOEXEC` only if the syscall/flag is unsupported; failure
   refuses with a fixed category. All later file opens also use close-on-exec.
   Before reading `ops.env`, sets soft and hard `RLIMIT_CORE` to 0 and
   `PR_SET_DUMPABLE` to 0, refusing on failure. Sets umask `077`, restores ignored
   signal dispositions and changes directory to `/`. Go's caught runtime
   handlers remain until exec, when the kernel resets them; the calling
   thread's signal mask is cleared immediately before exec.
3. Reads `<ops-etc>/ops.env` (compiled-in path, root:root, `0600`, at most
   64 KiB) under FH-1 to FH-4. The allowlist is the nineteen W8 names plus
   `HOMELAB_OPS_LAUNCH_{USER,BINARY,TMPDIR}`. The three launcher keys are not
   passed to ops.
4. Opens the ops binary under FH-1 to FH-3 and keeps that descriptor. It checks
   that `<ops-tmp>` is owned by `<ops-svc>`, has mode `0700` and has trusted
   ancestry.
5. Builds the environment array in memory: the nineteen values,
   `HOMELAB_OPS_MCP_VM101_MAX_RUNS=0`, and fixed `PATH`, `LANG` and `TMPDIR`.
6. Drops privilege: `setgroups([])`, `setresgid`, `setresuid`, verifies them
   with `getres*`, sets `PR_SET_NO_NEW_PRIVS`, and confirms the capability sets
   are empty.
7. Calls `execveat(binary_fd, "", ["homelab-ops-mcp"], envp, AT_EMPTY_PATH)`.
   Stdio and the exit code (1 for a configuration refusal, 78 for an admission
   or uncertain refusal) pass through `sudo` unchanged.

Before step 7, a launcher-controlled refusal produces a fixed category and a
fixed code, and never a value. This does not suppress Go runtime diagnostics,
including those emitted before `main`.

**Check mode.** The owner runs `homelab-ops-launch check` directly as root. It
performs steps 2 to 4, then prints a value-free summary: which names are
present, digests of the non-secret values, a boolean for token presence, and the
results of the launcher-key checks. It then exits. It never drops privilege,
never execs anything and never prints a value. The verifier uses this summary to
accept changes (4.8).

`sudo` runs as real uid 0, so the uid test alone does not keep `check` away from
Hermes. What does is the sudo rule's empty argument list: Hermes cannot pass
`check`. That rule stays free of arguments; `check` is never exposed through it.
S0-R accepts this boundary explicitly (section 6).

**Scope of drift detection (R2-B7).**

- Ops never receives or pins `ops.env`. It gets only the final values.
- A running ops process **cannot notice** that `ops.env` was replaced. It keeps
  its old token, limits and paths until it exits.
- FH-3 only refuses a replacement that happens during the launcher's own read.
- A valid replacement made before a later start is accepted by that start.

The contract is therefore:

- `ops.env` changes only when **zero ops processes exist** (shown by a process
  census and the sudo log) and every issuer is stopped;
- each change is accepted independently, by the owner plus the verifier
  comparing the `check` summary with the approved change sheet;
- no integrity mechanism exists across launches. Adding one would be a separate
  reviewed proposal.

Only X1 trust files are pinned while ops runs (`deploy/hermes/README.md:222-226`).

**Why this design.** An attacker with code execution as `<hermes-user>` (T1)
still reaches the raw MCP surface, which is the same as Hermes. It is bounded by
the ACLs and the source fences. What the attacker can no longer do is read the
token or the SSH identity and use them off-box. Ops settings are identical by
construction.

**Costs.** The W8 contract changes (PR-D2); the launcher is now included in the
W10A recipe and prerequisite manifest (D15), with worker tools and the helper
still pending. If D1 is rejected, keep W8 and record the T1 and T6 residual risk.

### 4.4 Restricted PVE token (R2, D2)

**Identity.** A dedicated user `<token-owner>@pve` with no password login, and
one token `<token-name>` created with `privsep=1` and an `expire` date. The
user's ACLs equal the token's ACLs. Receipts name it only by the alias
`PVE-TOKEN-A`.

**Candidate privilege sheet.** Every entry must be proven on the pinned PVE
version with I3 (`pveum user token permissions`) and `pvesh usage -v`. Never add
a privilege to make a probe pass, and never run a mutation outside ops.

| Path (propagate) | Candidate privileges | Source call |
| --- | --- | --- |
| `/vms` | `VM.Audit` | census (`proxmox_http.go:271-288`) |
| `/pool/codex-workers` | `VM.Allocate`, `VM.Config.Options`, `VM.PowerMgmt`, `VM.Audit`. `Pool.Allocate` only if I3 proves it is needed, plus owner sign-off. | `worker_lifecycle.go:263,295,350`, `proxmox_http.go:421,666` |
| `/vms/<standard-template>` | `VM.Clone`, `VM.Audit` | clone source |
| `/storage/<worker-storage>` | `Datastore.AllocateSpace` | full clone |
| bridge or SDN path, if required | `SDN.Use` (to verify) | `net0` |

**Never granted:** `Permissions.Modify`, `VM.Config.{Disk,Network,CPU,Memory,HWType}`,
`VM.Console`, `VM.Monitor`, `VM.Snapshot*` and `Datastore.Allocate`. `Sys.*` is
granted only as far as I3 proves necessary to read the token's own tasks.
Protected resources are visible at audit level at most. `MAX_LARGE=0`.

A GET request and a permission sheet cannot guarantee that a future mutation
avoids UNKNOWN (section 9).

**Delivery.** The owner mints the token on the PVE console with `umask 077`,
into a root-only transient file. The owner moves that file to `<hermes-guest>`,
writes `ops.env` with FH-5 to FH-7 without echoing the value, then removes the
transient file and reads back that it is absent.

### 4.5 SSH trust bundle

- **Ops identity:** generated as `<ops-svc>` with `ssh-keygen -t ed25519 -N '' -C ''`.
  Only the public half leaves the guest.
- **Host keys:** one pair per slot generation, created by `mint`.
- **Render output:** `render` emits the worker-hosts JSON (`vmid`, `host`,
  `public_key`), the known_hosts file (`host type base64`), and `SSH_HOSTS`
  (the worker hosts plus the VM101 identity). Copy them while ops is stopped,
  then run `check-config` (PR-C).
- **Login:** `<run-account>`.
- **CA:** the issuer of the certificate the API actually serves. Its SAN must
  match the base URL host; checked by I6, still OPEN.

### 4.6 Result custody root (R6, D6)

- **W12:** a directory on the rootfs of `<hermes-guest>`, disjoint from
  `<ops-state-dir>`, with at least 2 GiB free at I8. The 1 GiB total quota does
  not cover filesystem overhead, so this margin is a recommendation and its
  sufficiency is unverified.
- **Production:** a dedicated volume inside the coordinated backup boundary,
  plus an archival procedure (D10).
- **Verifier:** under owner authorization, the receipt and bundle are copied
  read-only and imported with the worker unreachable (W12 `:429-438`).

### 4.7 Worker template and worker launcher (R7)

**Template.** Built under W10 as `worker-template-standard`. It contains:

- pinned run-agent, tmux, git and harness;
- `<run-account>`, with shell `/bin/sh` and a root-owned empty home (the
  run-agent sets a per-run `HOME`, `runner.go:292-300`);
- `homelab-worker-tools`, a static Go binary, owned by root, mode `0755`, under
  FH-1 ancestry;
- the static run-agent `STATE`, `ROOTS` and `TMUX` values;
- **no host keys, no authorized keys and no credentials**. `ssh.service` is
  masked until E3a, and `ssh.socket` is masked permanently, so the template
  never uses socket activation.

**sshd policy.** Each keyword must be confirmed in the pinned `sshd -T` output
(W12 I7):

- no `AcceptEnv`; `PermitUserEnvironment no`; `PermitUserRC no`; no
  `/etc/ssh/sshrc`;
- `Match User <run-account>` with `ForceCommand <worker-tools> exec`;
- `AuthenticationMethods publickey`, with every other method off;
- a single root-owned `AuthorizedKeysFile`; `AuthorizedKeysCommand`,
  `AuthorizedPrincipals*` and `TrustedUserCAKeys` set to `none`;
- `PermitTTY no`, `DisableForwarding yes`, `PermitTunnel no`,
  `ExposeAuthInfo no`, `StrictModes yes`.

**`homelab-worker-tools exec`** runs as `<run-account>`:

1. Reads the pins and credential files under FH-1 to FH-4.
2. Builds the final environment in memory. It holds exactly `PATH`, `LANG`, the
   three static values, the two pins, the selected credential names and the
   original `SSH_ORIGINAL_COMMAND`. Nothing else is inherited.
3. Calls `execveat` on the verified run-agent descriptor.

`ForceCommand` and separate homes do not prove isolation; W12 I7 and I9 remain
required.

### 4.8 Rotation and emergency containment (R2-B4)

**Immediate and always allowed, never waiting for quiescence or destroy**
(`SECURITY.md:52-61`):

- **Revoke the PVE token** on PVE. In-flight mutations may become UNKNOWN; that
  is accepted.
- **Stop every ops issuer** on `<hermes-guest>`: the gateway, the dispatcher and
  every ops process.
- **Revoke the harness credential** at the provider.

**Containment of a live worker is not a helper function.** If the ops identity
or the worker itself is suspected compromised, containment happens **outside
the guest**. The two mechanisms are a PVE firewall change on that guest (drop
all inbound SSH) and a PVE guest stop. Both keep R11 and invariant 8 intact.

Both are worker mutations outside ops. Their contract is **OPEN** and needs a
separately reviewed, owner-approved emergency procedure covering:

- the exact effect and its original identity;
- one submission each;
- readback: the firewall rules and guest status;
- **existing sessions**. A firewall change may leave established connections
  alone, so a guest stop is the only effect that ends sessions;
- the consequence that any in-flight run on that worker becomes UNKNOWN by
  design and is never replayed.

A baseline control becomes available **only after L1b is executed and verified**
and E1b/E1c attach it to the worker: the `homelab-worker` firewall group, which
allows SSH only from the ops source address. Nothing is installed today.
Whether PVE actually enforces that group on the worker is checked at E4 and is
OPEN.

For W12, the owner must explicitly accept the residual of having no worker
containment procedure (D16), or W12 stays blocked.

**Routine rotation happens at quiescence:**

| Credential | Trigger | Procedure | Readback |
| --- | --- | --- | --- |
| PVE token | 14 days before expiry, or a privilege change | 1. Zero ops processes and every issuer stopped. 2. No UNKNOWN and no open lifecycle task. Whether a new token can read the old token's tasks is unverified. 3. Mint the new token. 4. Replace `ops.env` with FH-5/6 staging plus `rename`, with no reader running. 5. Run `check`, `check-config` and one census read; the change is accepted by the owner and the verifier. 6. Revoke the old token. | I3/I4; zero old-token log lines after revocation |
| Ops SSH identity | scheduled | Takes effect for new slots only, once no live worker holds the old key. | E5 on the next worker |
| Host key | never rotated | Each slot generation uses its key once. | n/a |
| PVE CA | the PVE certificate changes | Stop clients, re-copy, and check the fingerprint out of band. | I6 |
| Harness credential | provider policy | New workers receive the new value; the old one is revoked at the provider. | E4 check of mode and presence |

### 4.9 Audit

The audit trail consists of:

- ops `audit.ndjson`, plus the journal's `Wire` and receipts;
- the PVE task log and access log (token user only);
- the sudo log;
- the helper's append-only events (4.2);
- the owner's host intent log for L-steps.

### 4.10 Failure and recovery

| Failure | Behaviour | Recovery |
| --- | --- | --- |
| An X1 trust file changes while ops runs | Ops refuses each command (`deploy/hermes/README.md:222-226`). | Stop clients, restore the pinned public bytes or re-enroll, restart. |
| `ops.env` changes | A running ops process **does not notice**. The next start reads the new file; FH-3 refuses only a replacement made during the read. | Prevented by the stopped-issuer contract in 4.3. |
| 401 or 403 on a mutation | UNKNOWN, possibly with no UPID (`proxmox_http.go:232-234`). | No source path. The fence holds until a reviewed owner procedure exists. Prevention: I3/I4 and expiry margins. |
| Custody full (ENOSPC or quota) | UNKNOWN, reservation held (`TestX5DurableDiskFullAndQuota`). | None in source. The I8 margin prevents it. |
| Custody root lost | Settlement revalidation fails (X9 `custody_tamper_blocks_attempt`). | Restore is BLOCKED (F5). |
| Ops crash | Leftover files in `<ops-tmp>`. | Inventory them and never reuse them. Removal is owner-run. |
| Helper effect interrupted or failed | The slot is **held** (5.3). | No retry. Destroy through ops is unavailable before a settled start (`server.go:642-643`), so the worker and its capacity stay held until a separately reviewed owner procedure exists (OPEN). |

### 4.11 Backup scope (R9)

**What L5 is.** An initial empty-worker baseline. It records verified absences:
the pool `codex-workers` is empty, no guest exists in 3000–3899, the journal has
zero operations, and there are no native run records, worktrees or leases.

**How it is taken.** With every writer stopped (process census and sudo-log
quiescence), the owner archives `<ops-state-dir>`, `<custody-root>` and the
Kanban state into root-only storage.

**What is hashed.** Manifest digests cover **non-secret** members only.
`ops.env`, the identity, the private keys, the credential files and any native
record that carries capabilities are excluded from the manifest and from
receipts. Secrets are not backed up.

**What it does not cover.** Once any worker exists, this archive no longer
represents the recovery boundary (W12 `:61-65`; recovery runbook
`:20-28,90-109`). F4 coordinated capture is required and stays OPEN. F5 restore
stays BLOCKED.

---

## 5. Component B: installation and host-enrollment plan

### 5.1 Roles

- **Owner:** the single runtime operator, one service or guest at a time.
- **Orchestrator:** prepares command files pinned by SHA-256 and line count, and
  checks receipts. No live mutation.
- **Verifier:** a named non-author agent with read-only access.

### 5.2 Helper artifact pinning (P3)

`homelab-worker-enroll` is a single Python file that uses the standard library
only and has no third-party dependencies. It runs as `python3 -I` (isolated
mode, so it ignores `PYTHON*` variables and the user site), as root on the PVE
host. Before its first invocation (step L0b), the owner verifies on the host:

- the helper file's SHA-256 and the policy file's SHA-256 against the reviewed
  digest sheet;
- the interpreter path, its `--version` and its binary SHA-256, recorded as the
  pinned runtime;
- FH-1 ancestry of `<enroll-root>`.

Every event records the helper digest and the policy digest; D15 now includes
`homelab-ops-launch` in the recipe and manifest, while worker tools and the helper
remain pending. Until the helper revision is accepted, the helper is pinned by
the separate reviewed digest sheet; no manifest readiness is fabricated.

### 5.3 Enrollment helper: effect model, states and subcommands

The policy is pinned. It contains the worker range, the denylist, the pool, the
tags, the attempt limit (`1` for W12), the bridge, the address block and the
firewall group. **It has no rehearsal mode.**

**Completion boundary (R3-B1).** This follows the run-agent's own approach
(`cmd/homelab-run-agent/supervisor_linux.go:16-17,107-110`): an empty census or
process group does not prove that no descendant remains, but subreaper
exhaustion does. The boundary has three parts. An effect may count as
`succeeded` only when **all** applicable parts hold.

- **H, host side.** The helper calls `prctl(PR_SET_CHILD_SUBREAPER)` (through
  `ctypes`) before it spawns any child, and spawns only one effect at a time. A
  descendant that calls `setsid` or double-forks stays in the host PID namespace
  and is therefore re-parented to the helper. After the direct child exits, the
  helper reaps until `waitpid(-1)` returns `ECHILD` on two consecutive passes,
  each preceded by a fresh `/proc` census of its children that comes back empty.
  The census only helps reaping; it is not proof. If this is not reached within
  the deadline, the result is `not-exhausted`.
- **G, guest side.** This applies to every `pct exec` kind. A process inside the
  container's PID namespace that is orphaned there is re-parented within that
  namespace, so a host subreaper cannot be relied on to catch it. Instead,
  `homelab-worker-tools` (for `install`, `check` and `prepare`) calls
  `PR_SET_CHILD_SUBREAPER` as its first action, before it opens any input or
  forks anything. It starts children only from a fixed list (`systemctl`, and
  `git` under `prepare`). Before it writes its result line, it reaps until it
  sees two `ECHILD` results. If that does not happen within its deadline, it
  outputs `not-exhausted` and exits non-zero. Its result line is the only
  in-guest evidence, and it reaches the helper only through the exit status and
  stdout of `pct exec`.
- **D, delegated work.** This needs terminal evidence from the delegate:
  - For `sshd-activate`, the delegate is the guest's systemd. Only one
    activation model is supported: **service activation, with socket activation
    disabled** (R4-B2). The provisioner unmasks and enables `ssh.service`, then
    runs `systemctl start ssh.service` without `--no-block`. It then requires
    two separate predicates, read with `systemctl show`:
    - `ssh.service` (a Service unit): `LoadState=loaded`,
      `UnitFileState=enabled`, `ActiveState=active`, `SubState=running`,
      `Result=success`, `Job=` empty, and a non-zero `MainPID`.
    - `ssh.socket` (a Socket unit): `LoadState=masked`, `ActiveState=inactive`
      and `Job=` empty. `MainPID` is a Service property only and is **never**
      checked on the socket.
    - If any other systemd unit owns a listener on the SSH port, the
      `sshd-activate` effect fails.
    E4's I7 listener-to-policy binding then checks that the port-22 listener is
    the service's `MainPID`. Any field that is missing or unexpected means
    `failed`, which holds the slot, with no retry. On the pinned template, the
    whole model (Ubuntu's default socket activation turned off, the
    service-only start, and the field values) is **OPEN**. It must be rehearsed,
    including its failure cases, before the PR-G2 gate.
  - For E1b and E1c, the delegate is the PVE firewall daemon. Success is the
    synchronous config record (the `pvesh get` readback). Whether the rules are
    actually enforced is a separate check at E4 and is **OPEN**.
  - For E1a, whether `pct set` hot-applies inline or spawns a PVE worker task is
    **OPEN** on the pinned version (rehearsal criterion). If it creates a task,
    PR-G2 must capture that UPID from the call itself and require its
    `stopped`/`OK` status. It must never select the task from a listing.
  - Ops-side lifecycle effects already require their original UPIDs (section 6,
    S3).

**Lost evidence means held.** If any part of the boundary is missing or
ambiguous, the result is `failed`, never `succeeded`. That covers a lost
`pct exec` status, an attached guest process orphaned because the host side
died, `not-exhausted` on either side, and an unreadable delegate record. A
`failed` or interrupted result **holds** the slot (below).

Original guest work might still finish after such a loss. The design does not
rely on preventing that. It relies on never using a held slot. The provisioner
lock only gives mutual exclusion between invocations. It is never completion
evidence.

**Effect events.** Each live effect writes, in order:

1. **`intent`** (fsynced). It records the effect id (slot serial plus substep),
   the VMID, the pinned boot ID, the kind, the exact validated non-secret
   arguments (inventory below), and a value-free intent: a config delta, a
   non-secret digest, or "secret: byte-compare".
2. **Submit once.** The helper spawns the fixed command from the inventory. The
   environment is a fixed minimal set. Stdin is a pipe that carries one frame.
3. **`exited`.** It records the direct child's exit status, the H result
   (`exhausted` or `not-exhausted`), and the provisioner's result line, which
   includes G and D where they apply.
4. **`readback`.** The helper runs a separate read-only `check` invocation,
   using the same discipline: H and G apply to it, and for secret kinds the
   frame carries the expected bytes. Its outcome is `match`, `mismatch` or
   `refused <category>`, together with the H result for the check itself.
5. **`settled`.** It records `succeeded` only when the exit status is 0, H is
   `exhausted`, G and D hold where they apply, and the readback is `match`.
   Every other fully observed outcome is recorded as `failed`.

Any `intent` that lacks `settled` is **`interrupted`**: helper death, a kill, or
a reboot. A `failed` or interrupted effect moves the slot to `held`.

`held` is terminal for the slot's live path. **There is no reconcile subcommand,
no retry and no relabelled copy.**

**Successor rule.** This applies to **every** effect, including `destroy-key`:

- every earlier effect for the slot must be `succeeded`;
- the new effect id must have no `intent` event yet;
- `retire` adds an event and never erases one. A retired slot whose history
  contains a `failed` or interrupted effect keeps its key, as evidence.

A held slot's worker cannot be destroyed through ops, because there is no
settled start (`server.go:642-643`). It remains a **retained hold**: it consumes
capacity (`MAX_WORKERS=1`) and blocks W12 S3 until a separately reviewed owner
procedure exists (OPEN). This document implies no operational recovery recipe.

**Frame (install and check).** Every `pct exec` effect writes exactly one frame
to the child's stdin:

- **Header.** The ASCII bytes `HWT1`, then one space, then the kind, then one
  space, then the length in decimal, then **one LF byte (0x0A)**.
  - The kind must be one of the closed set of names in the 4.2 table. That set
    covers the file kinds plus the two zero-payload control kinds,
    `sshd-activate` and `worktree`. Any other name is refused as an **unknown
    kind**.
  - The length is canonical: no sign and no leading zeros, except `0` itself.
  - The whole header, including its LF, is at most 64 bytes.
  - The header ends at the first LF. It contains no CR and no other control byte.
- **Payload.** Exactly `<length>` bytes follow the header, then EOF.
- **The provisioner refuses**, writing nothing and recording `refused input`, if:
  - the header is malformed, or its kind differs from the argv kind;
  - the length exceeds the kind's bound;
  - EOF arrives before `<length>` bytes (truncated or partial input, including
    helper death mid-frame);
  - any byte follows the payload;
  - 30 s pass without the frame completing.
- **Install handling.** The payload stays in memory and is validated. Only then
  is it staged and published (FH-5 to FH-7).
- **Output.** One value-free line: `ok <non-secret-digest|stored>`, or
  `refused <category>`, or `not-exhausted`.
- **Control kinds** (`sshd-activate`, `worktree`) send a zero-length frame. Any
  non-zero length for them is refused.

**Secret readback (R3-B2).** `check <kind>` for `host-key` and
`harness-credential` follows these rules:

1. It receives the **expected** bytes through the same frame and EOF rules. The
   helper reads them again from its store under FH-3.
2. It takes the provisioner lock, for mutual exclusion only.
3. It opens the destination under FH-2 and FH-3 and checks the exact owner, mode,
   `nlink` and size.
4. It compares the destination with the expected bytes **in memory only**.
5. It outputs exactly `match` or `mismatch`, or `refused <category>`.
6. It never writes, repairs, stages or publishes anything.
7. It never returns or records the secret, a digest of it, or its length.

How the helper treats each outcome:

| Situation | Result | Slot |
| --- | --- | --- |
| Truncated or malformed expected frame | `refused input`; readback failed | `held` |
| Helper dies during `check` | effect interrupted | `held` |
| `mismatch`, including a wrong secret of the same length and mode | readback failed | `held` |
| Destination missing, wrong type, owner, mode or `nlink`, changed during the read, or unreadable | `refused destination`; readback failed | `held` |
| `not-exhausted` from the check itself | readback failed | `held` |

**Readback inventory per kind (R4-N1).** Every readback only reads. No `check`
and no read command ever mutates, repairs, stages, publishes, restarts or runs
an arbitrary command. Each readback runs as a child under the H discipline, and
`check` runs under G as well. File metadata (owner, mode, `nlink`, size) is
reported **only for actual file kinds**.

| Effect | Read-only shape | Typed evidence compared with the intent |
| --- | --- | --- |
| E1a | `pvesh get /nodes/<node>/lxc/<V>/config --output-format json` and `pvesh get /nodes/<node>/lxc/<V>/pending --output-format json` | The parsed `net0` key set equals exactly `name`, `bridge`, `hwaddr`, `type`, `ip`, `gw` and `firewall=1`, with the intended values. There is no pending change to `net0`. |
| E1b | `pvesh get /nodes/<node>/lxc/<V>/firewall/rules --output-format json` | Exactly one rule: `type=group`, `action=<group>`, `enable=1`. |
| E1c | `pvesh get /nodes/<node>/lxc/<V>/firewall/options --output-format json` | `enable=1` |
| E2a, E2e (secret) | `check host-key`, `check harness-credential`, with the expected-byte frame | Owner, mode, `nlink` and type (no size, by rule 7), plus a `match` or `mismatch` boolean only. |
| E2b–E2d, P1 (non-secret files) | `check <kind>` for E2b–E2d; `check workload-bundle --bundle-effect <id>` for P1, zero-length frame | File metadata and a SHA-256 digest of the non-secret content. |
| E3a | `check sshd-activate`, zero-length frame | The `ssh.service` and `ssh.socket` predicate fields from the D rule, as typed values (no file metadata), plus a boolean that the port-22 listener belongs to `MainPID`. |
| P2 | `pct exec <V> -- runuser -u <run-account> -- <worker-tools> check worktree --bundle-effect <id> --base <sha> --branch <ref>`, zero-length frame, run as `<run-account>` | The worktree is canonical under the roots. `git symbolic-ref --quiet HEAD` equals `<ref>`. `git rev-parse HEAD` equals `<sha>`. `git --no-optional-locks status --porcelain` is empty. Git runs with the fixed preparation environment, and the option keeps status from writing the index. |
| P3 | `... runuser -u <run-account> -- <worker-tools> check objective`, zero-length frame, run as `<run-account>` | The objective, read with `O_NOFOLLOW` at its policy path: length and SHA-256 digest (the objective is not secret). It is untracked and excluded, and `git --no-optional-locks status --porcelain` is still empty. |

Any mismatch, refusal or `not-exhausted` from a readback counts as `failed`,
which holds the slot.

**Readback ordering.** A readback never runs before `exited` shows H exhaustion
and, where applicable, G and D. It therefore cannot race the original install.
What a later readback might observe from escaped original work is excluded by
that same proof. If the proof is missing, the effect is held instead.

**Logging of the secret path is OPEN.** It is an S0-R acceptance criterion and a
pre-merge gate for PR-G2:

- `pct exec` must forward stdin bytes and EOF unchanged;
- PVE must log neither, in the journal, syslog or task logs;
- no secret may appear in argv, environment or helper events.

If it fails, PR-G2 does not merge until a reviewed alternative transport exists.

**Command inventory (R3-N2).** No other argument is accepted. Each listed value
is validated before the `intent` event and recorded in it.

| Substep | Fixed command shape | Permitted validated non-secret arguments | Frame (kind, bound) | Boundary |
| --- | --- | --- | --- | --- |
| E1a | `pct set <V> --net0 <value>` | `<V>` in range. `<value>` is rebuilt from the **current** `net0`, changing only `ip=<addr>/<prefix>`, `gw=<gw>` and `firewall=1`. `<addr>` comes from the slot; `<prefix>` and `<gw>` come from the policy block. `name`, `bridge` (identifier grammar, must equal the policy bridge), `hwaddr` (MAC grammar, unchanged) and `type` are kept. Any other existing key refuses. | none | H; D task rule (OPEN) |
| E1b | `pvesh create /nodes/<node>/lxc/<V>/firewall/rules --type group --action <group> --enable 1` | `<node>` and `<group>` from policy; `<V>` | none | H; config readback |
| E1c | `pvesh set /nodes/<node>/lxc/<V>/firewall/options --enable 1` | `<node>`; `<V>` | none | H; config readback |
| E2a–E2e | `pct exec <V> -- <worker-tools> install <kind>` | `<V>`; `<kind>` from the five E2 kinds | that kind, with its 4.2 bound | H, G |
| E3a | `pct exec <V> -- <worker-tools> install sshd-activate` | `<V>` | `sshd-activate`, 0 | H, G, D (systemd) |
| P1 | `pct exec <V> -- <worker-tools> install workload-bundle --bundle-effect <id>` | `<V>`; `<id>` is the P1 effect id (same helper grammar as P2: `^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`) | `workload-bundle`, 64 MiB | H, G |
| P2 | `pct exec <V> -- runuser -u <run-account> -- <worker-tools> prepare worktree --bundle-effect <id> --base <sha> --branch <ref>` | `<V>`; `<id>` is the P1 effect id (helper grammar); `<sha>` is 40 or 64 lowercase hex digits; `<ref>` matches `output.go:19` | `worktree`, 0 | H, G |
| P3 | `pct exec <V> -- runuser -u <run-account> -- <worker-tools> prepare objective` | `<V>` | `objective`, 16 KiB | H, G |
| readbacks | as listed in the readback inventory above; `check` takes the same validated arguments as its `install` or `prepare` counterpart | the same arguments | secret kinds carry the expected bytes; every other kind carries a zero-length frame | H for host reads; H and G for `check` |

`<worker-tools>` and `<run-account>` are compiled into the policy, not passed as
arguments. `runuser` is root-owned and lives in the template.

**Slot states** (an illegal transition refuses before any intent):

| From | Subcommand (arguments) | Type | To |
| --- | --- | --- | --- |
| none | `mint --vmid V --host H` | local, offline | `minted` |
| `minted` | `render --serials S[,S2] --out DIR` | local, offline | `rendered` |
| `rendered` | `bind --serial S --bundle-digest D --check-config-receipt R` | local record | `bound` |
| `bound` | `observe --serial S --vmid V --create-key K` | read-only PVE | `created` |
| `created` or `enrolling` | `enroll --serial S --vmid V` (exactly one next substep, E1a…E3a) | **live effect** | `enrolling`; `enrolled` after E3a; `held` |
| `enrolled` | `verify --serial S --vmid V` | read-only, with the same H/G discipline | `verified`; `held` on any failure |
| `verified` | `record-probe --serial S --receipt R` | local record of E5 | `probed`; `held` on any E5 failure |
| `probed` or `preparing` | `prepare --serial S --vmid V --base SHA --branch B --bundle F --objective O` (one next substep, P1…P3) | **live effect** | `preparing`; `prepared`; `held` |
| `prepared` | `record-consumed --serial S --run-alias A` | local, after the ops `start_run` readback | `consumed` |
| any | `status --serial S` | read-only | unchanged |
| `held`, `consumed`, `minted`, `rendered` or `bound` | `retire --serial S --reason R` | local; appends an event | `retired` |
| `verified` or later, or a `retired` slot with an all-`succeeded` history | `destroy-key --serial S` | **separate owner-confirmed live effect** on the store: FH removal, directory `fsync`, absence readback; subject to the successor rule | flag `key_destroyed` |

**`observe` checks** (read-only). The target must:

- be in 3000–3899 and not denylisted;
- be in pool `codex-workers` and carry the tags `codex-worker` and `card-<id>`;
- be running on `pve-node`;
- have a description Key equal to `K`, where `K` matches
  `<card>:attempt:<N>:create` with `N` within the policy limit (1 for W12);
- have a description Binding (host plus fingerprint) equal to the slot.

`observe` also records the boot ID.

**Every live effect** reruns the `observe` checks and requires the same boot ID.
The helper never edits tags or description and never uses the token.

### 5.4 Ordered steps

| Step | Preconditions | Action | Readback | Rollback | Owner supplies or confirms |
| --- | --- | --- | --- | --- | --- |
| L0 Freeze | reviewed SHA plus CI; W10 artifacts (now including `homelab-ops-launch` declared bytes) `ready`; W11 receipt | none | pin sheet (W12 `:84-112`) | n/a | approves the pins |
| L0b Helper pin | L0 | install the helper and policy under FH-1 | 5.2 digests, runtime, ancestry | owner removal | the digest sheet |
| R0 Rehearsal | D14; a fresh guest (the old copy was deleted, board `:38-39`) | section 6, S0-R | S0-R evidence | owner disposal (exact confirmation) | **D14** |
| L1 PVE identity | I1–I5 clean | user, role, ACLs, token: each one effect | per-path permissions equal the sheet; privsep; expiry | owner removal | D2; exact confirmation |
| L1b Firewall group | L1 | create `homelab-worker` (SSH only from the ops source; egress only to approved provider endpoints) | `pvesh get` | owner removal | the rules |
| L2 Template | I1/I2 occupant; a backup if replacing | build, sanitation, convert | config; artifact hashes; sanitation booleans | backup kept | **D4**; exact confirmation |
| L3 Install | S0-R passed; issuers stopped | accounts, directories, binaries, launcher, sudoers, identity; `initialize-journal` run directly as `<ops-svc>` under the owner's initialization scope | `namei`/`stat`; `sudo -l`; hashes; `journal_initialized`; I8 and I11 | owner removal | **D1**; exact protected-guest confirmation |
| L4 Slot | L1, L3, L0b; I1/I5 absence | `mint`, `render`, copy, write `ops.env`, `bind` | launcher `check`; `check-config`; one `list_workers` (mutations 0) | `retire`; remove files | D5; the VMID and address |
| L5 Baseline | writers stopped; absences proven | archive (4.11) | non-secret manifest | n/a | D11 |
| S3-a Create | S1, S2, L0–L5 | runner `create_worker` once | ops reply; original clone and boot UPIDs; config `ack` plus exact readback **or** the original `vzconfig` UPID; RUNNING | none; a lost reply is UNKNOWN; config is never re-run | exact one-card authorization |
| S3-b Hold | create readback | sticky block (D9) | card blocked; no runner run | n/a | n/a |
| Enroll | hold proven | `observe`, then `enroll` once per substep | each one `succeeded` | none (5.3) | credential reference (D7) |
| E4 Verify | `enrolled` | `verify` | three-way fingerprint match; secret `check` reports `match`; I7 listener-to-policy binding (W12 `:165-255`); `sshd -T`; firewall enforcement for the guest (OPEN) | n/a | n/a |
| E5 Probe | `verified` | as `<ops-svc>` with the exact ops SSH options, one attempt each: (a) `tail --protocol-version 1 --run-id <unused-id>` → exit 1, no write (`output.go:198-202`; `status` creates the lock, `runner.go:398-402`); (b) another command → exit 2; (c) PTY refused; (d) forwarding refused | exit codes; private sshd log; `record-probe` | n/a; a failed probe moves the slot to `held` | authorizes the 4 probes |
| Prepare | `probed` | `prepare` once per substep | HEAD = base; branch; objective digest; clean status | none (5.3) | base, objective, branch |
| S3-d Start | `prepared` | unblock; runner `start_run` once | run id, request hash, protocol, attempt | none; UNKNOWN goes to `reconcile_run` | exact unblock |
| S3-e Retain | terminal plus quiescence | `retain_run` once, then `collect_run` | receipt; 1 collect; N chunks; 1 publication | none (X5 hold) | n/a |
| S3-f Proof | receipt | verifier import (W12 `:429-438`) | verify, cat-file, ancestry, fsck, length and digest | n/a | grants a read-only copy |
| S3-g Stop | n/a | no destroy, no release, no attempt 2, no guest execution | final receipt | n/a | any later step is a new decision |

**Attestation reading (part of D3).** W12's fence row `:124` asks for installed
attestation before create. W12 `:287-293` treats installed checks on a worker
that does not exist yet as OPEN until after creation. This plan splits the two:

- **Before create:** the minted slot, a census showing the VMID absent, and the
  bundle digest.
- **After create, before start:** E4 and E5, matched three ways against the
  Binding that ops wrote into the platform description.

The owner and the reviewer must both accept this reading.

### 5.5 Slot lifecycle across batches

Before the next create, a consumed or retired slot must be removed, or rebound
to a fresh unused host, while clients are stopped (`server.go:519-538`). For
production, generation-serial DNS names avoid exhausting literal addresses (D5).
W12 is limited to attempt 1 by policy.

---

## 6. Staged acceptance S0–S3

Order: S0-R, S1, S2, S0-L, S3.

### S0-R — rehearsal (D14, R0)

**Isolation contract (R2-B5).**

- `<rehearsal-guest>` is created by the owner, disposable, outside every
  reserved VMID range, in no worker pool, without the worker tags, and built
  from the candidate template image. It is not a worker.
- On it, the owner runs **only primitives, by hand**: `homelab-worker-tools
  install/check/exec/prepare`, `pct exec` stdin, `pct set net0`, `sshd -T`, and
  the leak checks.
- The helper never performs a live effect against it.

**Production guards stay closed. How that is proven:**

1. Hermetic CI tests (PR-G1/G2): the helper refuses, before writing any event,
   every target that is out of range, in the wrong pool, missing a tag, has a
   mismatched Key or Binding, has a changed boot ID, or is denylisted.
2. At R0, running `observe` against `<rehearsal-guest>` must refuse (it is
   read-only). This is recorded as live evidence.
3. The policy digest used at S3 must equal the reviewed digest. The policy has
   no rehearsal or override field.

The first live helper effects therefore happen on the S3 worker, which ops
creates through its guarded path.

A disposable *worker* rehearsal before S3 is rejected. A worker that never
starts cannot be destroyed (`server.go:642-643`), so it would hold the only
capacity slot.

**Acceptance criteria (each OPEN until met):**

- **Launcher installation.**
  - Installed hashes equal the manifest or digest sheet.
  - FH booleans hold for every path.
  - `sudo -l` shows one entry.
  - An owner-controlled `sudo -n env` rehearsal probe under an equivalent
    command-scoped `env_reset`/`!setenv` policy shows no inherited `GO*`/`LD_*`
    variable. Verify the effective launcher policy, including any `env_keep`
    settings. The production rule still permits only the no-argument launcher;
    it does not authorize Hermes to run `env`.
  - In `/proc` for ops: `Uid` is `<ops-svc>`, `NoNewPrivs` is 1, and
    `CapEff`/`CapPrm`/`CapAmb` are 0.
- **Launcher refusals.** Each of the following gives a fixed category: a symlinked
  or group-writable ancestor, a wrong mode, `nlink` greater than 1, a
  replacement during the read, a duplicate or unknown name, a `$`, quote,
  backquote or CR value, any argument other than a lone `check`, and `check`
  with extra arguments.
- **Launcher `check` boundary (R3-N1).**
  - (a) As `<hermes-user>`, `sudo -n <launcher> check` is refused by sudo
    itself, because the rule allows no arguments, and nothing runs.
  - (b) As a non-root user, running `<launcher> check` directly is refused by
    the launcher's uid test.
  - (c) As root, `check` prints the value-free summary and exits. The trace
    shows no `execveat` and no privilege change.
  - (d) As root, `check` against a synthetic `ops.env` reports token presence as
    a boolean, and the marker does not appear in its output.
- **Exit pass-through (R2-B6).** Through `sudo`:
  - (a) a missing required input in a synthetic `ops.env` gives exit 1;
  - (b) a real **admission refusal** gives exit 78. Use a `CLIENT_GENERATION`
    that differs from the initialized journal's generation; it maps to the
    `client_generation` `AdmissionError` (`admission.go:251-253`) and exits 78
    (`cmd/homelab-ops-mcp/main.go:78-85`);
  - (c) a root-installed synthetic child, pointed to by
    `HOMELAB_OPS_LAUNCH_BINARY` in a rehearsal-only `ops.env`, exits 78 and
    reports its uid, capabilities and argv, plus the *names* of its environment
    variables.
- **Journal initialization.** Tested separately and directly as `<ops-svc>`
  under the owner's initialization scope, not through `sudo`: `journal_initialized`
  first, then exit 78 on a repeat.
- **`ops.env` drift (R2-B7).** Replacing `ops.env` while an ops process runs
  leaves that process on its old values (the documented limitation). The next
  start reads the new file. A replacement during the read is refused.
- **Raw protocol.** Over the launcher, `initialize` and then `tools/list`
  returns the **full** `ToolTable()`. The digest of the name set equals a digest
  computed in a test from the pinned source.
- **Synthetic leak oracle (P3).** Use synthetic markers only; tracing real
  values is prohibited.
  - Run `strace -f -v -s 65536 -e trace=execve,execveat` over the `sudo`
    invocation; `-v` prints envp unabbreviated. Sample `/proc/*/cmdline` while it
    runs.
  - The token marker appears in **no argv** in the whole trace.
  - Within the launcher hop, the marker appears in envp only at the launcher's
    final `execveat`.
  - It does not appear in the sudo, auth or journal logs, in ops stdout or
    stderr, or in the journal or audit files.
  - Worker side: the same trace over `homelab-worker-tools exec`. The credential
    marker appears in no argv, and within the launcher hop only in the envp of
    the `execveat` of run-agent. Later run-agent and harness execs legitimately
    carry selected credentials (`runner.go:311-328`) and are outside this
    assertion, except that argv must stay clean everywhere. The marker must not
    appear in the `sshd -T` output.
- **Primitives (OPEN, real PVE, run by hand on `<rehearsal-guest>`).**
  - **Stdin.** `pct exec` forwards stdin bytes and EOF unchanged, and PVE logs
    neither.
  - **Mid-frame kill.** Killing the sender in the middle of a frame makes the
    provisioner refuse with nothing staged.
  - **`pct set net0`.** Record whether it hot-applies inline or creates a PVE
    task. If it creates a task, its UPID must be capturable from the call's own
    output.
  - **uid mapping.** Unprivileged uid mapping gives the expected owners.
  - **Firewall enforcement.** The attached group is shown to be enforced on the
    guest.
  - **Guest subreaper (G).** A synthetic provisioner build forks a descendant
    that calls `setsid` and delays. The provisioner must not report `ok` before
    it has reaped that descendant. If the descendant outlives the deadline, the
    provisioner reports `not-exhausted`.
  - **Orphaned attached process.** Killing the host-side `pct exec` while the
    guest command is running must produce a missing or ambiguous status. That
    is the lost-remote-completion case, and the slot is `held`.
  - **sshd activation model (D, R4-B2), on the pinned template.**
    - Success case: with `ssh.socket` masked and `ssh.service` started, the
      service predicate and the socket predicate both hold, and the port-22
      listener is the service's `MainPID`.
    - Each of the following must report `failed`: `ssh.socket` left enabled or
      active; a service that fails to start (for example a broken config
      rejected by `sshd -t`); a start job still pending at the deadline; and a
      listener owned by any other unit.
    - This must be rehearsed before the PR-G2 gate.
  - **Frame kinds (R4-B1).**
    - Success case: P2 `prepare worktree` with a `worktree` frame of length 0,
      followed by `check worktree`, succeeds as `<run-account>` and reports the
      expected HEAD, branch and clean status.
    - Each of the following must be refused before any write: an **unknown
      kind**; a frame kind that **does not match** the argv kind; a non-zero
      length on a control kind; and `prepare worktree` invoked as root.
  - **Secret readback.** `check` with the correct bytes returns `match`. With a
    **wrong secret of the same length and mode** it returns `mismatch`. With a
    truncated expected frame it returns `refused input`. Against a missing or
    wrong-mode destination it returns `refused destination`. None of these
    outputs or logs contains the marker or a digest of it.
- **Hermetic only (fakes, CI).**
  - **Host subreaper (H).** A fake effect child double-forks a delayed
    `setsid` descendant. The helper must not write `exited` with `exhausted`
    until that descendant is reaped. Past the deadline, the result is
    `not-exhausted`, and the slot becomes `held`.
  - **Lock taken after the first readback.** A fake escaped descendant takes the
    provisioner lock and writes **after** a readback would have been taken. The
    test shows the helper never reaches `readback` before H and G exhaustion, so
    this case resolves to `held`, not `succeeded`.
  - **Lost remote completion.** A fake `pct exec` exits without the
    provisioner's result line, or with an ambiguous one. The outcome is `failed`
    and the slot is `held`.
  - **Outcome classes.** `succeeded`, `failed`, interrupted (helper killed) and
    reboot (events truncated after `intent`) each reproduce their expected slot
    state.
  - **No sampling as proof.** A process-tree sample is never accepted as
    evidence anywhere.

The verifier re-runs or reviews these checks. Receipts carry no marker.

### S1 — W12 S1, plus Hermes resolver checks

These are separate from the raw `tools/list` check. They require:

- the resolved per-profile tool names equal the reviewed allowlists;
- the S3 runner list omits `destroy_worker`, `snapshot_vm101` and
  `rollback_vm101`;
- the VM101 profile is empty and not dispatched;
- no `HOMELAB_OPS_MCP_*` names appear in the Hermes environment (names-only,
  private inspection);
- the installed Hermes version is pinned.

### S2 — W12 S2, plus the hold

On a scratch card: create, sticky block, no runner run until an authorized
unblock, then the same card and attempt are re-dispatched. Exit 75 and exit 78
behave as W12 describes.

### S0-L — L0 to L5, live

- **L1:** per-path booleans; `privsep=1`; the expiry date.
- **L2:** config digest; artifact match; sanitation.
- **L3:** the S0-R installation checks; journal v3 at generation 1.
- **L4:** `check`, `check-config`, and one census read. The access log for
  `PVE-TOKEN-A` shows at least one GET and zero mutations. The census VMID set
  equals the admin I1 census.
- **L5:** the recorded absences and the non-secret manifest digest.

The verifier recomputes the ACL comparison from private `pveum` JSON. It never
sees or hashes the token.

### S3 — one card, one worker

- **Ops effects:**
  - clone 1 and boot 1, each with its original validated UPID;
  - config 1, as either a durable `ack` plus exact readback, or the original
    `vzconfig` UPID;
  - start 1, harness 1, collect 1, N chunks, publication 1, destroy 0.
- **Helper:** every substep has `intent`, an `exited` event that records H as
  `exhausted` (and G and D where they apply), a `readback` of `match`, and
  `settled: succeeded`.
- **Readback:** the three-way fingerprint match, the four E5 results, the P1–P3
  digests, the request hash, the length and digest of the receipt, the
  independent import, and an UNKNOWN list that is empty.

The verifier checks the task log for each UPID that exists, checks the `ack` in
the journal against the readback, compares the helper events, and confirms that
no destroy UPID exists.

**Receipt rule (all stages).** Allowed: aliases, booleans, counts, exit codes,
timestamps, digests of non-secret artifacts, and digests of secret-free private
evidence. Never allowed: digests of secret files, real addresses or hostnames,
numeric guest ids, the token id, or public-key fingerprints. Fingerprints stay
private; receipts record only whether they matched.

---

## 7. Owner decisions

| ID | Decision | Recommendation | Needed before |
| --- | --- | --- | --- |
| **D1** | `<ops-svc>`, the static launcher, the no-argument sudo rule, and the stopped-issuer contract for `ops.env`. Changes W8. | yes | PR-D, S0-R |
| **D2** | Token ACL sheet, cluster-wide `VM.Audit`, no pre-approved `Pool.Allocate`, expiry within 90 days | yes | L1 |
| **D3** | PVE helper with the 5.3 effect model: success only on subreaper exhaustion on both sides of `pct` plus delegate terminal evidence; held on any interruption, failure or missing evidence; no reconcile. Also the 5.4 attestation reading. | yes | PR-G, S3 |
| **D4** | Back up and rebuild 3900 (destructive), or leave W12 blocked | rebuild after backup | L2 |
| **D5** | IPv4 literal for W12; generation-serial names later | yes | L4 |
| D6 | Custody on rootfs for W12; a volume for production | yes | L3 |
| D7 | Dedicated worker-tier harness credential | yes | E2 |
| D8 | Owner as the operator; name the verifier | yes | S0-R |
| **D9** | Sticky-block hold between create and start | yes | S2 |
| D10 | Custody quota archival policy | before production | after W12 |
| D11 | Evidence and private custody locations | owner | S0-R |
| D12 | `destroy-key` as a separate confirmed effect after `verified` | yes | after E4 |
| D13 | Budgets: 1800 s, 64 MiB | yes | L4 |
| D14 | Rehearsal contract of section 6: an isolated non-worker guest, primitives by hand, no helper effects, guards proven closed | yes | R0 |
| D15 | `homelab-ops-launch` is now in the W10A recipe and closed prerequisite manifest. `homelab-worker-tools` and the helper (with its runtime pin) remain pending PR-F1/PR-G1; no install readiness is claimed. | yes | PR-D1, PR-F1, PR-G1 |
| D16 | Emergency worker containment (firewall drop or guest stop) as a separately reviewed procedure. OPEN. | Write it before production. For W12, the owner must **explicitly accept** the residual of relying only on token revocation, stopping issuers and provider revocation; otherwise W12 stays blocked. | S3 (acceptance), production (procedure) |

---

## 8. Review and PR slicing plan

Routing per `AGENTS.md:40-55`:

- The implementer is `<impl-guest>`.
- Reviews are by a non-author, on an exact SHA.
- Non-trivial code needs CI on the exact head, plus an `<impl-guest>` APPROVE
  and a codex-b APPROVE (`gpt-6.1-sol`, high, B-only) on the same commit.
- Docs-only changes need one `<impl-guest>` APPROVE.
- PR-F and PR-G are built in a local worktree with PVE access (D6), tested
  hermetically, and run live only by the owner.
- Merge one PR at a time.

| PR | Content | Reviews |
| --- | --- | --- |
| PR-A | This design (`docs/design/w12-custody-enrollment.md`) | `<impl-guest>` (codex-b recommended) |
| PR-B | Set `args: []` in five templates and `validate_templates.py:59`, with Python template regressions and Go command tests for `main.go` | both |
| PR-C | `homelab-ops-mcp check-config`: value-free local readiness, with no serve, no network and no new inputs | both |
| PR-D1 | `internal/execenv` and `cmd/homelab-ops-launch` with `check`. Unit tests: FH, parser refusals, environment construction, argv cleanliness, exec through a fake. The privilege drop and `execveat` are accepted in S0-R with a root-installed synthetic child. The launcher is now in the W10A recipe and D15 manifest; worker tools and the helper remain pending PR-F1/PR-G1. | both |
| PR-D2 | Hermes entries switched to the launcher; validator for the single `ops.env` with value-free output; runbook text for the stopped-issuer change contract | both |
| PR-E | ACL sheet and an offline `pveum` JSON checker | both |
| PR-F1 | `cmd/homelab-worker-tools`: `exec`; the `install` and `check` kinds of 4.2 with the framed stdin (single-LF header), compiled-in destinations, and the provisioner lock used for mutual exclusion only; the guest subreaper with two-`ECHILD` exhaustion and the `not-exhausted` result; the `sshd-activate` predicates for service-only activation (Service: `MainPID` non-zero; Socket: masked, inactive, no job; never `MainPID` on the socket); the closed kind set including the `worktree` control kind; `prepare` and `check` for `worktree` and `objective` running as `<run-account>` with `gc.auto=0` and `--no-optional-locks`; and the per-kind readback inventory, where file metadata applies to file kinds only. Tests: a delayed `setsid` descendant; a lock taken after exit; truncated or extra frame bytes; unknown kind, mismatched kind, and a non-zero control-kind length; a successful `worktree` prepare followed by `check`; secret `check` with correct, wrong-same-length-same-mode and truncated expected bytes, and an inaccessible destination; output never carrying a secret, its digest or its length; every `check` read-only. | both |
| PR-F2 | Template recipe: `ssh.socket` masked permanently, `ssh.service` masked until E3a; sshd policy; sanitation checker that verifies both unit states on the built template | both |
| PR-G1 | Helper store (append-only events), state machine, `mint`, `render`, `bind`, `record-probe`, `record-consumed`, `retire`, `status`; the digest sheet and runtime-pin procedure (5.2) | both |
| PR-G2 | Helper `observe`, `enroll`, `verify` and `destroy-key`, with the host subreaper (via `ctypes`), the command inventory of 5.3 and the readback protocol, using fake `pct` and `pvesh`. Acceptance: every guard refuses before any event; the four outcome classes; a delayed escaped descendant; a lock taken after the first readback; lost remote completion evidence; a wrong secret of the same length; frame truncation; unknown and mismatched kinds refused; the E1a/E1b/E1c `pvesh get` readbacks checked as typed values; the `sshd-activate` model with its failure cases (socket enabled, service failed, pending job, foreign listener); `destroy-key` refused when the history is not all `succeeded`. Merge depends on the S0-R stdin, `pct set` task, subreaper, sshd-model and readback results. | both |
| PR-G3 | Helper `prepare` (P1 to P3), with the same exhaustion, lost-evidence and readback tests, plus a successful P2 `worktree` install and `check` protocol case and refusals of unknown or mismatched kinds | both |
| PR-H | Operator runbook and receipt templates (R0, L0–L5, E1–E5, P1–P3) | `<impl-guest>` |
| PR-I | Board note when the orchestrator chooses (the 2026-10-31 checkpoint covers up to #131) | `<impl-guest>` |

Order: A, B, C, D1, D2, E, F1, F2, G1, G2, G3, H. PR-I can go at any point.

---

## 9. Risks and open questions

1. **PVE privilege behaviour is unverified:** clone-with-pool, tag policy,
   `SDN.Use`, and visibility of tasks across tokens. A missing privilege leads to
   UNKNOWN, possibly with no UPID.
2. **Rehearsal primitives are all OPEN:** `pct exec` stdin and EOF, absence of
   PVE logging, whether `pct set` and `pvesh` create tasks, `net0` hot-apply,
   uid mapping, firewall enforcement, subreaper behaviour in the guest's PID
   namespace, the systemd terminal fields, `sudo !use_pty`, and `execveat` with
   `AT_EMPTY_PATH`.
2a. **Lost completion evidence is held, not recovered.** If `pct exec` loses the
    guest status, or either side reports `not-exhausted`, the original guest
    work may still finish later. The slot is held for ever; there is no repair.
3. **The first live helper effects happen on the S3 worker.** A helper defect
   there leaves a held slot and blocks W12. Mitigations are the hermetic tests
   and rehearsing the same primitive command shapes by hand.
4. **A held worker cannot be destroyed before a settled start**
   (`server.go:642-643`). Recovery needs a reviewed owner procedure (OPEN).
5. **A start before E5 causes UNKNOWN and a global block,** so D9 must hold.
6. **The untracked objective:** whether the harness may commit it, and how
   collection treats it, is reviewed in PR-G3.
7. **The 16-key custody quota has no reclamation** (D10).
8. **Every batch needs a maintenance window to refresh bindings.** Ops-level
   enrollment is an open architecture question.
9. **The template rebuild is destructive** (D4).
10. **The worker credential stays until destroy.** Provider revocation is the
    control.
11. **Board claims are attributed;** W10 and W11 receipts must be re-established.
12. **The API certificate's SAN and CA are unverified** (I6).
13. **Raw MCP through the launcher exposes the full ToolTable.** Reachability
    rests on the resolver, the platform fences and the source guards.
14. **`ops.env` has no integrity pin across launches** (4.3). Stopped-issuer
    discipline is the only control.
15. **Emergency worker containment is undefined** (D16).

Unverified: items 1, 2 and 12; the privilege sheet; the occupant of 3900; the
sshd keywords; installed Hermes. No live system was contacted.

---

## 10. Changes per review item

### Round 1 (revision 2, retained)

- B1: in-memory launcher with `execveat`.
- B2: no-replay effect model.
- B3: FH contract.
- B4: state machine.
- B5: config `ack` or the original UPID.
- B6: raw list versus resolver.
- Citations, board attribution, backup scope, emergency revocation, D12 and the
  worker-launcher constraints.

### Round 2 (revision 3)

- **R2-B1, transient units.** Removed systemd transient units entirely. Each
  effect is now one direct child with append-only `intent`, `exited` and
  `settled` events. In revision 3, quiescence was an empty process group plus
  the guest-side provisioner lock; revision 4 replaces that proof (round 3,
  R3-B1). Any interruption or failure holds the slot, and reconcile no
  longer exists (5.3). The four outcome classes are covered by hermetic tests
  and the S0-R criteria.
- **R2-B2, secret stdin.** Defined the full path (helper → pipe → `pct exec`
  with fixed argv → guest stdin), the frame format, the refusals for partial or
  excess input, value-free output, and that no secret goes into argv,
  environment, units or events. Helper-death and stdin pass-through are OPEN
  S0-R acceptance criteria that gate PR-G2.
- **R2-B3, FH scope.** FH now covers only what root reads or publishes. FH-4
  applies to env files only. A per-kind table gives type, format, owner, mode,
  bound and rules (4.2). Preparation runs as `<run-account>`, so root never
  traverses a tree the worker can write. Helper records are immutable,
  append-only events consistent with FH-7.
- **R2-B4, revocation.** Removed `revoke-key` and `sshd-stop`. Worker
  containment is now external (PVE firewall or guest stop), covers existing
  sessions, and is an OPEN owner-approved procedure (D16). Token revocation,
  stopping issuers and provider revocation stay immediate. R11 and invariant 8
  are unchanged.
- **R2-B5, rehearsal.** The rehearsal guest is isolated and used for primitives
  only, by hand. There are no helper effects there and no rehearsal mode in the
  policy. Closed guards are proven by hermetic refusals, a live read-only
  `observe` refusal and the policy digest. The worker-rehearsal option was
  rejected with reasons. This is carried into D14, R0 and PR-G2.
- **R2-B6, exit codes.** Kept the no-argument sudo rule. `initialize-journal`
  is tested directly under the owner's scope. Launcher pass-through uses exit 1
  for a configuration refusal, a real `client_generation` admission refusal for
  exit 78, and a root-installed synthetic child. Corrected revision 2's "missing
  input exits 2": that is exit 1.
- **R2-B7, `ops.env` drift.** States the real scope: ops does not pin `ops.env`,
  and a running process keeps its old values. The contract is zero ops
  processes, stopped issuers and an independently accepted `check` summary.
  Updated the failure table, S0-R and PR-D2.
- **P3, citations.**
  - Qualified `cmd/homelab-ops-mcp/main.go:218-226`.
  - Token prevention now points to 4.4.
  - Reworded as a 1 GiB total quota with 64 MiB reserved per attempted key.
  - The source-basis comparison is now attributed provenance.
  - Added `server.go:642-643`, `admission.go:17-33,251-253` and `main.go:78-85`.
- **P3, transitions and PRs.** `record-probe` and `record-consumed` moved to
  PR-G1. Reconcile was removed, so no settlement happens after `held`.
  Pre-start destroy is described as a retained hold only. The attempt limit is
  set by policy, with `--create-key` bound at `observe`.
- **P3, helper artifact.** Added digest pinning (5.2): exact bytes, policy,
  isolated `python3 -I`, no third-party dependencies, interpreter pin and host
  verification before first use (L0b). D15 covers this.
- **P3, strace oracle.** `-v -s 65536` with synthetic markers only. The
  final-`execveat` assertion is limited to the launcher hop. Worker-side later
  execs are excluded by design (`runner.go:311-328`), while argv must stay clean
  everywhere.

### Round 3 (revision 4)

- **R3-B1, completion proof.**
  - The empty-process-group and free-lock test is replaced by a three-part
    completion boundary (5.3):
    - **H:** the host helper is a subreaper and needs two `ECHILD`s;
    - **G:** the guest `homelab-worker-tools` is a subreaper from its first
      action, needs two `ECHILD`s and reports `not-exhausted` otherwise;
    - **D:** delegated work needs terminal evidence: systemd job, unit state and
      result fields for `sshd-activate`; the config record for the firewall,
      with enforcement OPEN at E4; and the `pct set` task rule, OPEN, with the
      UPID captured from the call only.
  - Lost or ambiguous remote completion evidence counts as `failed`, which
    holds the slot.
  - The lock now gives mutual exclusion only, and a process-tree sample is never
    proof.
  - Readback cannot start before exhaustion is shown.
  - Git background maintenance is disabled.
  - New acceptance cases, in PR-F1, G2, G3 and S0-R: a delayed escaped `setsid`
    descendant, the lock taken after the first readback, an orphaned attached
    process, and lost remote completion. The no-retry rule is unchanged.
- **R3-B2, secret readback.**
  - `check <kind>` gets the expected bytes through the same framed and EOF
    rules, takes the lock for mutual exclusion only, reads the destination under
    FH-2 and FH-3, compares in memory only, and returns `match`, `mismatch` or
    `refused <category>`.
  - It never writes or repairs anything, and never returns or records the
    secret, its digest or its length.
  - Truncated input, helper death, mismatch, an inaccessible destination and
    `not-exhausted` each lead to `held` (table in 5.3).
  - A wrong secret of the same length and mode is added to PR-F1, PR-G2 and the
    primitive rehearsal.
- **R3-N1, launcher `check`.**
  - Arguments are classified first. No arguments takes the launch path. A lone
    `check` with real and effective uid 0 takes the check path, which never
    execs. Anything else is refused.
  - The sudo rule stays free of arguments, and the draft states that this rule,
    not the uid test, is what keeps `check` away from Hermes.
  - New S0-R acceptance cases (a) to (d).
- **R3-N2, inventory.**
  - A command table lists every substep with its fixed shape, the validated
    non-secret arguments it may take, its frame kind and bound, and its
    completion boundary. E1a rebuilds `net0` from the current value. P2 takes
    base, branch and the P1 effect id.
  - Added the `objective` kind: UTF-8, at most 16 KiB.
  - The header terminator is defined as the single LF byte (0x0A), with a
    canonical length and a header of at most 64 bytes.
- **R3-N3, wording and citations.**
  - `internal/resultcustody/storage.go:22` is now fully qualified.
  - The firewall group is described as available only after L1b is executed and
    verified and E1b/E1c attach it, with enforcement OPEN.
  - R11 and invariant 8 are limited to root and provisioning execution. The
    forced-command run-agent still executes in the worker for observation,
    cancellation and retention.
- **Review notes also applied.**
  - The successor rule now covers `destroy-key`.
  - `retire` only appends an event, so interruption evidence is never erased,
    and keys stay with any slot whose history is not all `succeeded`.
  - D16 now needs the owner's explicit acceptance of the W12 residual.

### Round 4 (revision 5)

- **R4-B1: P2 frame kind.**
  - Added `worktree` as an explicit zero-payload **control kind** in the 4.2
    table. It takes exactly `--bundle-effect`, `--base` and `--branch` as argv,
    validated as in the 5.3 inventory. It has bound 0, runs only as
    `<run-account>`, and has its own readback (`check worktree`).
  - The closed kind set is now stated in the frame rules: the file kinds plus
    `sshd-activate` and `worktree`. Unknown kinds are refused, and so is a
    non-zero length on a control kind.
  - S0-R, PR-F1 and PR-G3 gain a successful P2 `worktree` install and `check`
    case. S0-R, PR-F1, PR-G2 and PR-G3 gain the refusals for unknown kinds,
    mismatched kinds and non-zero control-kind lengths.
- **R4-B2: SSH activation model.**
  - Chose a single model: service activation with socket activation disabled.
    The template masks `ssh.socket` permanently and masks `ssh.service` until
    E3a.
  - There are now two predicates. For the Service: `LoadState=loaded`,
    `UnitFileState=enabled`, `active/running`, `Result=success`, no job, and a
    non-zero `MainPID`. For the Socket: `LoadState=masked`, `inactive`, no job,
    and `MainPID` is never checked. E4 binds the port-22 listener to the
    service's `MainPID`.
  - The model and its failure cases (socket enabled, service failed, pending
    job, foreign listener) are OPEN rehearsal criteria on the pinned template.
    They must pass before the PR-G2 gate. PR-F1, PR-F2 and PR-G2 are updated.
    Missing evidence still holds the slot, with no retry.
- **R4-N1: readback inventory.**
  - Replaced the generic metadata line with a per-effect table:
    - E1a: `pvesh get` of the config and of pending changes, with the exact
      `net0` key set and no pending change;
    - E1b: the firewall rules, with exactly one group rule;
    - E1c: the firewall options, with `enable=1`;
    - E2 secret kinds: metadata without size, plus a boolean;
    - E2 non-secret kinds and P1: metadata plus a digest;
    - E3a: the typed service and socket fields plus the listener binding;
    - P2 and P3, as `<run-account>`: HEAD, branch, clean `--no-optional-locks`
      status, and the objective's length and digest.
  - File metadata is now limited to file kinds. Every `check` and read command
    is read-only, and none implies a mutation, repair or arbitrary command.
  - Fixed a contradiction found while doing this: secret readback no longer
    reports size, which rule 7 forbids. PR-F1, PR-G2 and PR-G3 are updated.
