# W12 operator runbook (PR-H, documentation only)

**On hold since 2026-11-10 (board D40, [record](../design/controller-kanban-boundary-owner-decision-20261110.md)).** The owner chose the
Controller as the executor behind Hermes Kanban. This path is frozen and
preserved: nothing here is prepared, requested or run until the owner reopens
it, and every cell keeps its recorded state.

**This text authorizes nothing. Nothing has been run, installed, minted or
enrolled by this document. Every live step and every individual effect needs
the owner's immediate, exact confirmation of its target, credential reference
and time window. A previous approval, receipt or command file is not authority.**

Use [custody design revision 5](../design/w12-custody-enrollment.md), especially
sections 4.2–4.11, 5.1–5.5 and 6, together with the
[owner decisions](../design/w12-owner-decisions-20261101.md). The latter approves
D1–D16 at design level, names Antigravity as verifier, chooses evidence custody
and explicitly accepts the D16 residual for W12. It does not approve execution.
The reported creation of the stopped, networkless rehearsal guest is attributed
evidence; it does not authorize starting, networking, using or disposing of it.
All live acceptance cells remain **OPEN** until independently verified.

Companions: [receipt templates](w12-receipt-templates.md) and
[gate and OPEN-item table](w12-gates-and-open-items.md). The table also records
command-interface gaps; do not work around them in a live command.

## Operating contract and command notation

The **owner** is the only runtime operator, one service or guest at a time.
The **orchestrator** prepares command files pinned by non-secret SHA-256 and
line count and checks receipts; it makes no live change. **Antigravity**, the
named non-author verifier, inspects read-only evidence under the owner's access
grant. If unavailable, verification-dependent stages wait; no substitute is
adopted. A verifier import writes only its separately authorized scratch copy.

The confirmation required at the top of each step below expands to this exact
private statement, with every placeholder resolved privately:

> I confirm only <step-and-effect>, command-file <artifact-reference>, target
> <target-alias-and-exact-private-binding>, credential reference
> <credential-reference-or-none>, budget <budget-reference>, during
> <UTC-start> through <UTC-end>, one submission, readback <readback-reference>.

Each effect gets its own confirmation and durable intent before submission.
Names in angle brackets are placeholders, never executable defaults. Public
receipts contain aliases, not resolved values or command lines. An executable
placeholder must resolve to the pinned compiled path; placeholders provide no
runtime path override. Root handling follows FH-1–9: trusted root ancestry,
same-descriptor reads, strict parsing, private exclusive staging, ownership/mode
before publication, fsync and no-replace publication. Only quiescent root-config
rotation may replace a file. Do not source an env file, echo a secret, trace a
real secret, put one in argv, or hash secret files.

Keep raw logs, platform identities, key material and private command files in
owner-controlled custody outside Git. Sanitized receipts go to
`docs/migration/w12-<stage>-receipt-<date>.md`; private evidence goes to the
root-only `0700` `<private-custody>` on the PVE host's large pool storage. This
is separate from the runtime `<custody-root>` on the control guest. Never digest
raw private exports that have not been established secret-free; the ACL
collection runbook specifically forbids hashing its private evidence into a
receipt. Fingerprints remain private; publish only whether they matched.

**UNKNOWN, applicable to every step:** never retry or relabel an uncertain
submission. Preserve intent, receipts, keys, staging files and reservations;
read the platform's own record for the original identity. Stop dependent work
and hold. Missing original task identity cannot be replaced by a convenient
task from a listing. `reconcile_worker` can submit an unsubmitted successor and
therefore needs separate exact scope; it is not a general inventory read.
Helper `held` is terminal: there is no reconcile, retry, repair or new label.
Any rollback mentioned below also needs its own immediate exact confirmation.

**Source boundary.** [The merged helper](../../tools/enroll/README.md) implements
G1 offline commands only. `observe`, `enroll`, `verify`, `destroy-key` and
`prepare` return `refused not-implemented`, exit 2, before file IO. Their shapes
below are **design-only, BLOCKED**, not available commands. G2/G3 require reviewed
code and merge, and S0-R requires the real primitive results listed at R0 before
the G2 merge gate passes. There is no helper rehearsal mode. A separately
reviewed candidate's read-only `observe` refusal may be assessed for that gate;
do not call a G1 not-implemented refusal proof of target guarding.

Order: freeze L0 and pin L0b; R0/S0-R; isolated S1 and S2; S0-L (L1, L1b,
L2, L3, L4, L5); S3-a, S3-b, S3-c with Enroll/E4/E5/Prepare, then S3-d–g.
L0/L0b are prerequisites to rehearsal, not permission to begin other live
installation. The L2 candidate image must already be pinned for R0; any build
or replacement needed to supply it needs its own D4 authorization first.

## L0 — freeze the candidate

**Owner confirmation required now:** approve only L0's exact pin sheet,
candidate/source and artifact aliases, credential reference `none`, and window.
This is pin acceptance, not live installation approval.

- Preconditions: exact reviewed source plus applicable CI; W10 artifacts
  `ready`, including declared launcher bytes; re-established W11 receipt or
  specifically named owner-accepted residual. Board claims are historical.
- Actors: orchestrator assembles; owner approves; verifier checks immutable
  source/tree, workload base/objective, recipes, dependencies, notices, binaries,
  profiles, formats and private platform inventory against W12's pin sheet.
- Command shapes, only on non-secret pinned artifacts:

  ```sh
  git rev-parse '<reviewed-source-sha>' '<reviewed-source-sha>^{tree}'
  git status --porcelain=v1
  sha256sum '<non-secret-artifact>'
  python3 tools/provisioning/preflight.py --offline \
    --manifest '<resolved-manifest>' --artifact-dir '<artifact-directory>'
  ```

- Evidence/readback: exact source/tree and artifact comparisons, empty tree,
  preflight exit 0 and `ready`. Offline consistency alone proves no installation
  readiness. W10/W11, D15 artifact readiness and every unset pin stay **OPEN**.
- Rollback: n/a (no effect). UNKNOWN: stop, read the original pin/review records,
  retain disagreement and hold the dependent stage.

## L0b — pin the helper, policy and runtime

**Owner confirmation required now:** exact helper/policy/sheet/store installation
on `<pve-node>`, root-console credential reference, each publication and window;
separately confirm each local helper use.

- Preconditions: L0 and the independently reviewed
  [digest sheet](../provisioning/enroll-digest-sheet.md); compiled locations agree.
- Actors: orchestrator pins files/line counts; owner installs; verifier compares.
  Installation shell syntax is not specified by the design; no generic copy,
  overwrite or recursive permission recipe is supplied here.
- Required layout: root/store and `slots` root:root `0700`; helper `0700`;
  policy, sheet and separately provisioned empty lock `0600`; FH-1 ancestry.
  Command shapes for non-secret pins and the local comparison:

  ```sh
  sha256sum '<enroll-root>/<helper-file>' '<policy-file>' '<resolved-python-binary>'
  '<resolved-python-binary>' --version
  namei -l '<enroll-root>'
  stat '<helper-file>' '<policy-file>' '<digest-sheet>' '<enroll-root>'
  '<resolved-python-binary>' -I '<enroll-root>/<helper-file>' self-check \
    --digest-sheet '<digest-sheet>'
  ```

- Evidence/readback: reviewed helper/policy digests; resolved interpreter path,
  version and binary digest privately; public runtime alias and match booleans.
  Expect exit 0 and all five `self-check` match fields. This does not pin the
  interpreter's libraries/stdlib or prove target `renameat2` support (**OPEN**).
- Rollback: owner removal, separately confirmed; never erase slot evidence.
  UNKNOWN: inspect original publication/store records, hold; no reinstall over
  partial files. Re-review and repin changes; never relabel an existing slot.

## R0 / S0-R — isolated primitive rehearsal

**Owner confirmation required now:** each exact rehearsal launch, primitive,
fault cut, synthetic input, credential reference and window on
`<rehearsal-guest>`. Starting, adding networking, host/cluster firewall enablement
and disposal are separate confirmations; creation approval covers none of them.

- Preconditions: D14 isolation verified fresh: non-worker, outside reserved
  ranges, no pool or worker tags, candidate image pinned; L0/L0b; D8/D11 grants.
  Candidate source and CI tests must prove closed guards. No production token
  or provider secret is used. Synthetic markers only.
- Actors: owner runs primitives by hand; orchestrator supplies pinned cases;
  Antigravity reviews/reruns only the authorized read-only checks.
- Shapes: worker-tools' existing `install <kind>`, `check <kind>`, `exec`,
  `prepare worktree --bundle-effect <effect-id> --base <base-sha> --branch <ref>`
  and `prepare objective` under the exact E/P shapes below. Run preparation as
  `<run-account>`, never root. Send framed stdin through the reviewed test
  sender, not a shell interpolation of bytes. Other named shapes:

  ```sh
  sudo -l -U '<hermes-user>'
  sudo -n '<launcher>'
  sudo -n '<launcher>' check
  '<launcher>' check
  HOMELAB_OPS_MCP_STATE_PATH='<fresh-journal-path>' '<ops-binary>' initialize-journal
  strace -f -v -s 65536 -e trace=execve,execveat sudo -n '<launcher>'
  pct set '<rehearsal-guest>' --net0 '<reviewed-net0-value>'
  '<pinned-sshd>' -T -f '<intended-sshd-config>' \
    -C 'user=<run-account>,host=<ops-client-resolved-host>,addr=<ops-source-address>'
  ```

  The sudo-with-`check` shape is an expected **sudo refusal** as Hermes. Direct
  `check` as non-root must refuse; direct root `check` must not exec/drop uid.
  Initialization runs directly as `<ops-svc>` under a separate scope, never
  through Hermes' no-argument sudo rule. The owner-controlled `sudo -n env`
  synthetic probe needs an equivalent, separately scoped policy, never a new
  production Hermes permission. G2 candidate `observe --serial <serial>
  --vmid <rehearsal-guest> --create-key <create-key>` must refuse before events;
  that check is **BLOCKED** in merged G1.
- Evidence/readback, all **OPEN** until measured on the pinned target:
  - Installed artifact/FH matches; sudo allows only no arguments; effective
    `env_reset`/`!setenv`/`!use_pty` removes inherited `GO*`/`LD_*`, including
    `env_keep` effects. Ops uid matches, `NoNewPrivs` true, capabilities empty.
  - Every design section 6 launcher refusal: unsafe ancestry, symlink, mode,
    link count, replacement, duplicate/unknown names, prohibited env bytes and
    invalid arguments. Root synthetic `check` reports presence without marker.
  - Exit 1 for missing config; exit 78 for real `client_generation` admission
    refusal; synthetic child exit 78 with names-only env/argv/uid/capabilities.
    The child requires a **rehearsal-only reviewed source build** with compiled
    binary path pinned to it; an env-file binary selector is not supported.
  - Initialization first reports `journal_initialized`, repeat exits 78;
    preserve evidence. Synthetic drift test proves old running values persist,
    a later start reads new values and replacement during read refuses.
  - MCP initialize and full raw `tools/list` name-set digest matches source;
    resolver filtering is separately S1, never inferred from this full list.
  - Synthetic trace and `/proc` cmdline samples show no marker in **any argv**;
    inside each launcher hop, marker in envp only at final `execveat`. Later
    run-agent/harness execs may carry selected credentials. No marker in sudo,
    auth, journal, task, audit, stdout/stderr or `sshd -T` output. Do not publish
    markers, traces containing them or marker/secret digests.
  - `pct exec` preserves frame bytes and EOF and PVE logs neither. Mid-frame
    sender death stages nothing. Correct secret compares true; wrong secret
    of same length/mode mismatches; truncated input and missing/wrong-mode
    destination refuse without secret, digest or length output.
  - `net0` inline/task behaviour and `pvesh` task behaviour recorded. Any task
    identity must come from its own submission and reach stopped/OK, not a
    listing. Unprivileged uid mapping and actual firewall enforcement proven.
  - Guest subreaper delays `ok` until two ECHILD results; deadline yields
    `not-exhausted`. Killing host `pct exec` with guest work running yields
    lost/ambiguous completion and a held outcome, never success from sampling.
  - SSH service-only success, socket masked/inactive/no job, listener bound to
    service MainPID; socket enabled/active, service failure, pending job and
    foreign listener cases fail. Never check MainPID on the Socket unit.
  - P2 prepare/check succeeds as run account; unknown/mismatched frame kind,
    nonzero control length and root preparation refuse before writes.
  - Hermetic H tests separately cover escaped delayed descendants, late lock
    acquisition, missing/ambiguous remote result, success/failure/interruption/
    reboot and no sampling as proof. They do not replace real guest G evidence.
- **S0-R gate:** verifier accepts the complete above evidence, in particular
  stdin/EOF and no logging, original task capture, H/G exhaustion, service/socket
  model and secret/P2 readback. Failed transport requires a reviewed alternative
  before G2 merges. PR-G2/G3 remain **BLOCKED** pending this evidence and their
  own exact-source reviews/CI/merge. G1 not-implemented is not a guard test.
- Rollback: owner disposal only with exact confirmation. UNKNOWN: preserve
  the rehearsal and records; hold dependent merges/live stages. Never turn it
  into a worker or disable helper guards to complete the rehearsal.

## S1 — installed Hermes resolver and model checks

**Owner confirmation required now:** scratch board/home, profile and probe
artifacts, each launch/read/model call/fault cut, provider credential references,
call/token budgets and window. Production remains disconnected.

- Preconditions: R0; pinned actual installed Hermes (version drift is **OPEN**),
  inert probe server, no production PVE/worker credentials, exact installed
  Hermes bindings supplied by W10. No resolver/model CLI is invented here.
- Actors: owner launches authorized fixtures; orchestrator pins allowlists;
  verifier compares actual resolver output, not just raw MCP discovery.
- Protocol shapes: `initialize`, `notifications/initialized`, `tools/list`,
  then one permitted `tools/call` over stdio (protocol pinned by W12).
  Hermes entry is `command: /usr/bin/sudo`,
  `args: ["-n", "<launcher>"]`, `env: {}`. No `stdio` argument.
- Evidence/readback: exact per-profile resolved names; S3 runner omits
  `destroy_worker`, `snapshot_vm101`, `rollback_vm101`; protected profile empty
  and not dispatched. Only approved Kanban/ops tools; no terminal, browser,
  coding/delegation/cron/file/computer/skills toolsets, hooks or executable
  plugins. Names-only private inspection finds no `HOMELAB_OPS_MCP_*` in Hermes.
  Check interpolation/include/timeouts and counted inert reconnect/reply-loss:
  pre-dispatch retry-once does not permit post-submission replay. Each planner
  and runner model identity gets its single authorized bounded call, no fallback.
- Rollback: none; preserve scratch state disconnected. Cleanup separate.
  UNKNOWN: read inert probe/call records, stop dependent stages, hold; no repeat
  paid call or identity substitution. Installed acceptance stays **OPEN**.

## S2 — scratch-card transitions and sticky hold

**Owner confirmation required now:** each scratch card/transition, exact
profiles/keys, injected exits, dispatcher stop/restart, credential references,
budgets and window. Every unblock has a separate exact confirmation.

- Preconditions: S1, isolated scratch board and inert capability, pinned actual
  Kanban schemas; D9 hold contract. Actors: owner executes, orchestrator pins,
  verifier reads card/run/counter evidence. No production allocation.
- Shapes from W12: card creation with `--max-retries 0` and its Kanban creation
  key (not an ops key); installed creation CLI otherwise remains W10-supplied.
  `kanban_request_review(reviewer="planner", summary="<sanitized-summary>")`,
  `claim_review_task`, `kanban_request_changes(reason="<decision>")` use pinned
  installed schemas; no shell/API binding is guessed.
- Evidence/readback: separate exits 0/1/75/78; first failure blocks, 75 requeues
  without failure increment, 78 sticky-blocks. Exit 0 without terminal board
  call sticky-blocks as protocol violation; valid terminal call plus 0 works.
  Review uses same card/new reviewer run, returns to original implementer,
  rejects stale/wrong run, preserves counters/retries; review-exit 75/78 cases
  preserve identity and blocking. Test bounded planner availability/concurrency
  one. Create → sticky block → no runner launch → authorized unblock → same
  card and attempt redispatched. No escalation card or complete/unblock handoff.
- Rollback: none; preserve board. UNKNOWN: inspect original Kanban/probe records,
  hold, no requeue/replacement. Missing planner, starvation, duplicate dispatch
  or changed identity fails; S2 and real D9 enforcement remain **OPEN**.

## S0-L — live installation envelope

**Owner confirmation required now:** S0-L target/credential/window envelope;
this does not replace the per-effect L-step confirmations below.

Recheck W12 I1–I11 privately before each effect. Use read-only shapes from the
[W12 inventory](../migration/w12-first-live-path-acceptance-procedure-2026-10-22.md#2-operator-read-only-inventory-before-any-mutation):
complete all-kind census; pool/template; ACLs/restricted view; reserved-range
absence; TLS/host pins; installed confinement; durable paths and free space;
budgets; every issuer/restart; journal/witness/generation continuity. The
orchestrator assembles, owner grants reads, verifier checks. `check-config`
alone does not check free space, writes/fsync, audit, authentication or ACLs.
Rollback: n/a for this envelope. UNKNOWN: stop S0-L and preserve original
records; do not initialize existing state or auto-refresh a stale generation.

## L1 — owner creates the restricted PVE identity

**Owner confirmation required now:** each exact user, role, ACL and token
effect on `<pve-node>`, root-console credential reference, delivery target,
approved candidate sheet, expiry and window. Separately confirm any token use.

- Preconditions: I1–I5 clean, D2 design accepted, exact private targets supplied.
  Actors: owner alone mints/delivers; orchestrator supplies reviewed sheet;
  verifier recomputes ACL equality from private exports without seeing token.
- Creation/delivery shapes: design names user → role → ACL → token as separate
  effects, console umask `077`, root-only transient delivery, FH publication of
  `ops.env`, transient removal plus absence readback. Exact mint/transfer argv
  is not provided by the merged READMEs: **OPEN**, pin against PVE usage and
  review before execution; never improvise secret-bearing shell commands.
  Read-only shapes:

  ```sh
  pvesh usage '<api-path>' -v
  pveum user token permissions '<token-owner>' '<token-name>' --output-format json
  pveum user token list '<token-owner>' --output-format json
  pveum user list --output-format json
  pveum acl list --output-format json
  pveum role list --output-format json
  python3 -B tools/provisioning/check_pve_acl.py \
    --sheet '<reviewed-sheet>' --binding '<private-binding-json>' \
    --permissions '<private-permissions-json>' --tokens '<private-token-list-json>' \
    --users '<private-user-list-json>' --acls '<private-acl-list-json>' \
    --roles '<private-role-list-json>' --now '<trusted-unix-seconds>'
  ```

- Evidence/readback: per-path census/pool/template/storage/other-guest booleans,
  exact user/token ACL equality, no groups and independent no-password proof,
  privsep true, enabled user, expiry within 90 days (actual date privately).
  `MAX_LARGE=0`; audit visibility only on protected resources. Keep unrelated
  users private, record count and separate owner grant review. Candidate JSON,
  propagation semantics, clone-with-pool, tag policy, task visibility and
  bridge/SDN scope remain **OPEN**. Checker exit 0 proves supplied data only.
  Its v1 refuses conditional `Pool.Allocate`, `Sys.*`, `SDN.Use`; required rights
  need new reviewed sheet/checker and exact owner approval, never broadening to
  make a probe pass. Do not filter incompatible raw exports. Follow
  [ACL collection](pve-token-acl-readonly.md), including no private-export hashes.
- Rollback: owner removal, separately confirmed. UNKNOWN: read the original
  identity/ACL/task records, hold; 401/403 mutations can be UNKNOWN without UPID
  and have no source recovery path. No second mint or mutation probe.

## L1b — firewall group

**Owner confirmation required now:** exact group/rules on `<pve-node>`, ops
source and approved provider endpoint references privately, root credential
reference, each effect/window; host/cluster enablement separately if required.

- Preconditions: L1 and reviewed rules. Actors: owner applies; orchestrator
  pins rules; verifier reads config. Design names group creation but supplies
  no complete group-creation argv: **OPEN** until pinned usage/review. Do not
  confuse worker attachment E1b with group creation.
- Shape for group readback: `pvesh get '<approved-group-readback-api-path>'
  --output-format json`. The design does not name that API path; pin it using
  `pvesh usage '<api-path>' -v` and review before use. Keep the step blocked
  until the target-specific command file supplies that readback.
- Evidence/readback: group equals approved rules (SSH only from ops source,
  egress only to approved provider endpoints). No installed baseline is assumed;
  it exists only after verified L1b and E1b/E1c attachment. Actual enforcement
  stays **OPEN**, checked at R0/E4.
- Rollback: owner removal only. UNKNOWN: inspect original firewall config and
  host intent, hold; no repeated create or firewall-enable action.

## L2 — backed-up template build and sanitation

**Owner confirmation required now:** exact `<standard-template>` occupant,
backup destination/reference, rebuild and conversion as separate effects,
root credential reference and window. D4 design approval is not this approval.

- Preconditions: I1/I2 identify occupant/provenance; verified retained backup
  before replacement; pinned W10 candidate, R0 results. Actors: owner builds;
  orchestrator pins recipe; verifier reads artifact/config/sanitation evidence.
  Build/conversion follow the reviewed W10 recipe, not invented commands here.
- Existing offline command shape (immutable unpacked evidence only):

  ```sh
  python3 -B tools/provisioning/check_worker_template.py \
    --rootfs '<unpacked-template-rootfs>' --binding '<private-binding-file>' \
    --sshd-capture '<captured-sshd-T-stdout>'
  ```

- Evidence/readback: private config comparison, artifact matches, offline
  `WORKER-TEMPLATE-A` ok plus independently verified sanitation: pinned run-agent,
  tmux/git/harness/tools; `/bin/sh` run account with root-owned empty home; no
  host keys, authorized keys, credentials or pins; no rc/env injection; strict
  public-key-only forced command; no PTY/forwarding/tunnel. Both SSH units masked
  in template; socket stays permanently masked, service until E3a. Offline links
  do not prove runtime predicates. Occupant, sshd keywords/include order,
  inspection without host keys, uid mapping, actual artifacts and isolation
  remain **OPEN** until measured. The sanitation README's historical statement
  that F1 is absent is superseded by the worker-tools present in this copy;
  actual compiled destination agreement still must be checked.
- Rollback: **backup kept**; no automatic restore or deletion. UNKNOWN: inspect
  original platform build/conversion record and retained backup; hold.

## L3 — control-guest installation and fresh journal

**Owner confirmation required now:** exact protected `<hermes-guest>`, accounts,
directories, each binary/sudoers/identity publication and fresh initialization,
root/service credential references and window; no blanket protected-guest grant.

- Preconditions: S0-R passed; all issuers stopped and zero ops processes proven
  by census/sudo log; D1/D6, W10 readiness, immutable compiled policy checked.
  Actors: owner installs; orchestrator pins; verifier reads installation evidence.
- Layout: `<ops-svc>` has no shell, sudo or supplementary groups, owns state,
  trust, custody and tmp. Runtime custody is disjoint rootfs `0700`, at least
  2 GiB free recommended; space sufficiency remains **OPEN**. Identity `0600`,
  trust files `0600`, journal directory `0700`, journal/lock `0600`, tmp `0700`.
  Launcher uid/gid/paths are compiled: incompatible account/layout requires a
  reviewed source build, not env overrides. Root-only `ops.env` is written at L4.
- Shapes (separate service-account context privately pinned; no secret argv):

  ```sh
  namei -l '<ops-state-dir>'
  stat '<ops-state-dir>' '<custody-root>' '<ops-tmp>'
  sudo -l -U '<hermes-user>'
  ssh-keygen -t ed25519 -N '' -C '' -f '<ops-identity-file>'
  HOMELAB_OPS_MCP_STATE_PATH='<fresh-journal-path>' '<ops-binary>' initialize-journal
  ```

  Generate identity as `<ops-svc>`; only public half leaves. Initialization runs
  directly as `<ops-svc>` with only the existing state-path input, under the
  owner's scope. No sudo-launched argument or per-profile initializer.
- Evidence/readback: namei/stat/FH and hashes match; one sudo no-argument rule
  with `env_reset`, `!setenv`, `!use_pty`; journal_initialized, v3/generation 1,
  original lock/witness, zero operations; I8/I11 plus S0-R identity/capabilities
  checks. An existing member or partial initialization refuses: never delete
  and reinitialize. Installed paths/storage/readiness remain **OPEN**.
- Rollback: owner removal, separately authorized, preserving durable evidence.
  UNKNOWN: inspect original files/lock and intent, hold; no repeat initializer.

## L4 — mint, render and bind one absent slot

**Owner confirmation required now:** exact private slot/address on `<pve-node>`,
`<serial>` mapping, each offline record/publication and token-backed census,
root/service/PVE-TOKEN-A credential references, approved limits and window.

- Preconditions: L1/L3/L0b; I1/I5 complete absence; D5 private address and D11
  custody supplied; clients/issuers stopped with zero ops processes. One bound
  eligible lowest slot must enforce exact future create scope. Actors: owner
  operates; orchestrator pins; verifier compares before-create attestation.
- Existing G1 shapes:

  ```sh
  '<resolved-python-binary>' -I '<enroll-root>/<helper-file>' mint --vmid '<V>' --host '<worker-host>'
  '<resolved-python-binary>' -I '<enroll-root>/<helper-file>' render --serials '<serial>' --out '<enroll-root>/<public-bundle-name>'
  '<launcher>' check
  '<ops-binary>' check-config
  '<resolved-python-binary>' -I '<enroll-root>/<helper-file>' bind --serial '<serial>' \
    --bundle-digest '<public-bundle-digest>' --check-config-receipt '<successful-check-receipt-digest>'
  ```

  Owner publishes public worker-hosts/known_hosts/SSH_HOSTS, login and API CA,
  and writes root-only `ops.env` via FH with no secret shell evaluation. Root
  launcher `check` is separate. `check-config` runs as `<ops-svc>` with the
  existing deployment environment: the launcher cannot take that argument and
  `check` never execs. The merged docs supply **no secure operator invocation to
  deliver that environment**; keep this substep **BLOCKED/OPEN** pending a
  reviewed command file. Do not add sudo arguments or source `ops.env`.
  The sole network read is MCP `list_workers()` through the approved launcher;
  it is not an ops CLI subcommand.
- Evidence/readback: public render digest, successful check-config reference,
  root check non-secret summary accepted by owner/verifier, bound boolean;
  complete restricted census equals admin I1 set, at least one token GET and
  zero mutations. Do not record slot host/id/fingerprint. Apply D13 runtime
  1800 seconds/file cap 64 MiB, MAX_WORKERS one, MAX_LARGE zero and protected
  run limit zero. CA/SAN and freshness remain **OPEN** until I6 accepted.
- Rollback: `retire --serial <serial> --reason <sanitized-reason>` appends only;
  owner file removal separately confirmed. Retire does not free a held worker,
  erase history or destroy keys. UNKNOWN/partial mint/render: preserve files,
  inspect original events/platform census, hold; no rerender over partial output.

## L5 — initial empty-worker baseline

**Owner confirmation required now:** exact archive boundary/destination on
`<hermes-guest>`, root/custody credential references and capture window.

- Preconditions: every writer/issuer stopped, census and sudo-log quiescence;
  verified empty worker pool and worker-range absence, journal zero operations,
  no native records, worktrees or leases. Actors: owner archives; orchestrator
  pins manifest; verifier reads absences and manifest.
- Shape: archive `<ops-state-dir>`, `<custody-root>` and Kanban state by the
  reviewed capture command file; design supplies no archive CLI. Use
  `sha256sum '<non-secret-manifest-member>'` only for non-secret members.
- Evidence/readback: each absence boolean/count; coordinated stopped boundary;
  non-secret manifest digest. Exclude ops.env, identities/private keys,
  credentials and capability-bearing records from archive/manifest/receipts.
  Secrets are rotated, never restored or hashed. Once any worker exists, L5
  no longer represents recovery: F4 capture **OPEN**, F5 restore **BLOCKED**.
- Rollback: n/a. UNKNOWN: preserve original capture and quiescence evidence,
  inspect original records, hold; no live-copy approximation or restore.

## S3-a — create once

**Owner confirmation required now:** one exact standard card/attempt, slot,
template/node/pool binding, clone/config/boot effects, PVE-TOKEN-A and other
credential references, pinned workload/harness/budgets and window; no destroy.

- Preconditions: S1/S2/L0–L5, W10/W11 receipts, before-create attestation
  accepted by owner and reviewer (minted slot, absence census, bundle digest).
  G2/G3 merged after S0-R; all dependent OPEN cells accepted. D16 W12 residual
  is accepted by the decision record; production containment still **OPEN**.
- Actors: owner authorizes; Hermes runner submits through ops; orchestrator
  checks pins and verifier reads evidence. No manual scheduler/PVE substitute.
- MCP shape: `create_worker(profile="standard", card_id="<card>",
  idempotency_key="<card>:attempt:1:create")`. No caller VMID argument; stop if
  bindings do not constrain allocation to the exact approved absent target.
- Evidence/readback: clone one, boot one with original validated stopped/OK
  UPIDs; config one as durable `ack` **plus exact readback**, or original
  validated `vzconfig` UPID plus readback; exact pool/tags/description Binding,
  node/kind and RUNNING. Task identities remain private aliases publicly.
- Rollback: **none**. UNKNOWN: retain original journal/reservation and read
  original platform tasks; never re-run config or infer ack from matching state.
  Missing original receipt stays UNKNOWN; no successor without its own scope.

## S3-b — prove the sticky block

**Owner confirmation required now:** exact card hold transition/readback,
Kanban credential reference and window; no unblock or run authority.

- Preconditions: S3-a create readback. Owner uses pinned D9 Kanban binding;
  orchestrator checks and verifier reads card/run records. Exact hold CLI is
  supplied by the installed schema, not invented by this document.
- Evidence/readback: card sticky-blocked, same attempt, start/harness counts
  zero. Hold remains until E4/E5/P1–P3 succeed. D9 installed enforcement **OPEN**.
- Rollback: n/a. UNKNOWN: inspect original card/run records, leave blocked;
  no launch, new card or attempt.

## S3-c — enrollment, probe and preparation checkpoint

**Owner confirmation required now:** exact held worker and each E/P effect
below with root/service/harness credential references and window. This checkpoint
does not authorize them in bulk or release the sticky block.

Preconditions: S3-b, same create/slot/boot binding. Owner acts; orchestrator
checks; verifier reads each subreceipt. Readback is E1a–E3a succeeded, E4
verified, E5 probed and P1–P3 prepared. **BLOCKED** until G2/G3 merge and command
gaps close. Rollback: none. UNKNOWN: original platform/helper readback only,
hold. No provisioning or root execution in the worker after first harness launch.

### Enroll entry — observe, then one substep at a time

**Owner confirmation required now:** exact read-only observation and each next
E-step on `<V>`, `<serial>`, root-console and D7 credential references, window.

- Preconditions: hold proven; G2 merged after S0-R. Owner alone invokes;
  orchestrator pins; verifier compares. **Design-only, BLOCKED in G1:**
  `python3 -I <enroll-root>/<helper-file> observe --serial <serial> --vmid <V>
  --create-key <card>:attempt:1:create`, followed by one `enroll --serial
  <serial> --vmid <V>` per authorized E-step, never a loop.
- Observe readback: range/denylist, worker pool, both ownership tags, RUNNING
  on approved node, exact description Key and Binding, recorded boot ID.
  Every effect reruns these checks with the same boot ID; no tag/description
  edits and no PVE token in helper. Revalidate before **each** effect.
- Effect completion: fsynced `intent`, one submit, `exited` with H exhaustion
  (two ECHILD passes), G exhaustion for pct exec (two ECHILD results), D terminal
  evidence where applicable; only then separate read-only readback with its own
  H/G proof; `settled: succeeded` only on exit 0 and match. Lock/census alone
  proves no completion. Any other observed result fails; missing settled is
  interrupted. Both hold, even if original guest work finishes later.
- Rollback: **none**. UNKNOWN: read original effects/platform record, retain hold;
  helper has no reconciliation. `held` worker/capacity cannot be destroyed via
  ops before settled start; recovery is **OPEN**, no recipe is supplied.

### E1a — configure only net0's allowed delta

**Owner confirmation required now:** exact E1a network delta on held `<V>`,
root-console credential reference and window.

Preconditions: observed identity, next unissued E1a, no earlier failure. Owner
invokes one helper enroll; verifier reads; orchestrator checks intent. Fixed
child shape: `pct set <V> --net0 <rebuilt-net0>`. Keep current name/bridge/hwaddr/
type; bridge must match policy. Change only ip/prefix, gw, firewall=1; reject
extra existing keys. Read `pvesh get /nodes/<pve-node>/lxc/<V>/config
--output-format json` and corresponding `/pending`: exact parsed key set
name/bridge/hwaddr/type/ip/gw/firewall, intended values, no pending net0 delta.
Inline/task semantics **OPEN** at R0; any task must be captured from submission
and reach stopped/OK. Public evidence: booleans, original-task alias, H/D proof.
**BLOCKED G2/S0-R.** Rollback: none. UNKNOWN: read original config/pending/task,
hold; never another set.

### E1b — attach the firewall group

**Owner confirmation required now:** exact E1b attachment on held `<V>`, group
reference, root-console credential reference and window.

Preconditions: E1a succeeded, verified L1b group, new E1b identity. Owner invokes
one enroll; verifier reads; orchestrator checks. Fixed child shape:
`pvesh create /nodes/<pve-node>/lxc/<V>/firewall/rules --type group
--action <firewall-group> --enable 1`. Read same rules path via `pvesh get
<rules-path> --output-format json`: exactly one rule, type group, approved action,
enabled true. H plus synchronous config readback required; enforcement **OPEN**
until E4. **BLOCKED G2/S0-R.** Rollback: none. UNKNOWN: original config/event
readback, hold; never duplicate rule creation.

### E1c — enable the worker firewall

**Owner confirmation required now:** exact E1c guest firewall enablement on
held `<V>`, root-console credential reference and window, no host-wide grant.

Preconditions: E1b succeeded, next new E1c. Owner invokes one enroll;
orchestrator checks; verifier reads. Fixed child shape:
`pvesh set /nodes/<pve-node>/lxc/<V>/firewall/options --enable 1`.
Read options with `pvesh get <options-path> --output-format json`, enabled true,
H and synchronous config evidence. Enforcement remains **OPEN** at E4.
**BLOCKED G2/S0-R.** Rollback: none. UNKNOWN: original options/events, hold.

### E2a–E2e — five separately confirmed file installs

**Owner confirmation required now, for each row separately:** exact E2 substep,
kind/held `<V>`, root-console and D7 credential references as applicable, window.

Preconditions: E1c and every earlier row succeeded, unchanged boot binding;
G2 merged/S0-R accepted. Owner invokes exactly one next enroll; orchestrator
checks; verifier reads value-free comparison. Fixed child shape for each row:
`pct exec <V> -- <worker-tools> install <kind>`; separate readback
`pct exec <V> -- <worker-tools> check <kind>`. Both use reviewed stdin sender,
H/G discipline, FH, and exactly one `HWT1 <kind> <length>` header, single LF,
payload, EOF. No secret in argv/env/events. Header at most 64 bytes; canonical
length; unknown/mismatched kinds, partial/extra bytes or 30-second incomplete
frame refuse. Secret check gets expected bytes privately; other checks length 0.

| Step | Kind / bound | Intended ownership/mode | Evidence and readback |
| --- | --- | --- | --- |
| E2a | host-key / 4 KiB | root:root 0600 | Secret byte match only; no secret size/digest; metadata predicates privately checked. |
| E2b | host-key-pub / 1 KiB | root:root 0644 | Canonical public key, file metadata predicates; public receipt records only fingerprint-match boolean, no key/fingerprint. |
| E2c | authorized-key / 1 KiB | root:root 0644 | Exactly restricted ops public key; file metadata and comparison booleans. |
| E2d | run-agent-pins / 4 KiB | root:root 0644 | Strict names/host/worker binding; file metadata and non-secret comparison. |
| E2e | harness-credential / 16 KiB | root:<run-account> 0640 | D7 selected codex credential names only; secret presence/mode/byte-match booleans, no size/digest. |

Destinations/account are compiled; no install-path flag exists. Worker-tools
secret check emits only match/mismatch/refusal, not metadata. The design's
secret-metadata expectation needs separate accepted private evidence (**OPEN**),
not invented output fields. Public checks may emit numeric metadata and digests
privately; sanitize identifiers and key fingerprints out of public receipts.
**BLOCKED G2/S0-R.** Rollback: none for every row. UNKNOWN: inspect original
effect and destination with the prescribed readback only when exhaustion permits;
otherwise hold without further guest work. Never replace/reinstall a file.

### E3a — service-only SSH activation

**Owner confirmation required now:** exact E3a service activation on held `<V>`,
root-console credential reference and window; socket activation forbidden.

Preconditions: E2a–e succeeded, verified template model. Owner invokes one enroll;
orchestrator checks; verifier reads. Fixed shape: `pct exec <V> -- <worker-tools>
install sshd-activate`, then `check sshd-activate`, each zero-length control
frame. Internally unmask/enable/start `ssh.service` synchronously; socket untouched.
Readback typed Service fields: loaded, enabled, active/running, success, Job empty,
MainPID nonzero. Socket: masked, inactive, Job empty; never MainPID. H/G/D proof
required. Listener-to-MainPID boolean is **not emitted by merged worker-tools**;
E4/I7 is a separate **OPEN** acceptance gate, not implied by unit predicates.
**BLOCKED G2/S0-R.** Rollback: none. UNKNOWN: original service/job/events,
hold; do not restart, reactivate or unmask the socket.

## E4 — installed verification, before any harness

**Owner confirmation required now:** exact enrolled worker, each read-only
console verification/enforcement check, root/service credential references and
window. No arbitrary helper execution or post-start guest provisioning.

- Preconditions: enrolled, all E-step success events; G2 merged. Owner runs
  design-only `python3 -I <enroll-root>/<helper-file> verify --serial <serial>
  --vmid <V>` (**BLOCKED in G1**); orchestrator checks; verifier compares private
  evidence. Recheck I2/I4/I6–I9 on the actual guest, not just template.
- Shapes: the exact readbacks above; `ss -ltnpe`, `systemctl show <ssh-service-unit>
  --no-pager --property=<reviewed-property-list>`, `readlink /proc/<sshd-pid>/exe`,
  and the pinned `sshd -T -f <listener-config-file> -C <exact-Match-context>`
  with the observed policy-affecting options, as specified in W12 I7. Do not
  copy daemon/debug/start flags. These are separately authorized private
  inventory reads, not extra helper commands.
- Evidence/readback: fingerprint comparison three ways (minted/rendered public
  bundle, platform description Binding, installed key); secret byte matches,
  owner/mode predicates; listener belongs to service MainPID and actual binary/
  argv/config/include bytes/Match context; full effective forced-command and
  authentication/TTY/forwarding policy; no alternate key source; firewall really
  enforced, uid/OS/cgroup/mount/network isolation verified. Keep raw output private.
  TLS CA/SAN, firewall, keywords/listener binding and installed isolation all
  remain **OPEN** until measured. Unit predicates or offline sanitation alone
  are insufficient. No invented generic listener boolean in worker-tools.
- Rollback: n/a. UNKNOWN/mismatch/missing exhaustion: original platform/helper
  evidence only, slot held; no repair or start. Held recovery stays **OPEN**.

## E5 — four forced-command probes

**Owner confirmation required now:** four named one-attempt probes on verified
`<V>`, ops SSH credential reference, unused run alias privately mapped, window;
no harness launch or run-agent status command.

- Preconditions: verified; exact ops SSH policy pinned; G2 available to accept
  the result. Owner runs as `<ops-svc>`; orchestrator pins probe argv; verifier
  reads exit codes and private sshd log. Baseline from `pinnedSSHCommand`:

  ```sh
  '<ssh-binary>' -F /dev/null -T -o BatchMode=yes -o StrictHostKeyChecking=yes \
    -o ClearAllForwardings=yes -o ForwardAgent=no -o ForwardX11=no \
    -o PermitLocalCommand=no -o ProxyCommand=none -o ProxyJump=none \
    -o UserKnownHostsFile='<known-hosts-file>' -o GlobalKnownHostsFile=/dev/null \
    -o IdentitiesOnly=yes -o IdentityAgent=none -i '<ops-identity-file>' -l '<run-account>' \
    -o CertificateFile=none -o KnownHostsCommand=none -o VerifyHostKeyDNS=no \
    -o UpdateHostKeys=no -o ControlMaster=no -o ControlPath=none -o ControlPersist=no \
    -- '<worker-host>' 'tail --protocol-version 1 --run-id <unused-run-id>'
  ```

  Child environment is exactly fixed PATH/LANG; no ambient provider secrets.
  Keep the production deadline/pipe-drain bounds. (a) Tail unknown run: exit 1,
  no writes; never substitute `status`, which creates a lock. (b) Same baseline,
  remote `<non-run-agent-command>`: exit 2, proving forced-command refusal.
  (c) PTY request refused. (d) forwarding request refused. Production `-T` and
  ClearAllForwardings suppress those requests locally: their success would not
  prove server refusal. **OPEN command-shape gap:** design names c/d but gives
  no request-producing diagnostic argv. Pin/review minimal rehearsal probe
  shapes and exact expected readback before live use; c/d remain **BLOCKED**
  until then. Do not invent a generic SSH/shell probe.
- Readback/evidence: all four outcomes and no-write/no-launch checks, real sshd
  denial evidence for c/d, then local G1 record:
  `python3 -I <enroll-root>/<helper-file> record-probe --serial <serial>
  --receipt <ok-or-failed-prefixed-secret-free-receipt-digest>`.
  Prefix is `ok:` or `failed:`; record all failures, never assert an unperformed
  pass. G1 records owner assertion, not authentication of the probe.
- Rollback: n/a; failed probe moves slot to held. UNKNOWN: private original
  sshd/native/probe evidence, hold; never retry a probe or relabel the result.

## Prepare — P1, P2 and P3, once each

**Owner confirmation required now:** each P-step's exact held/probed worker,
bundle/base/branch/objective references, root/run-account credential references
and window. No general root access to run-owned trees.

Preconditions: E5 probed, all earlier effects succeeded, before first harness;
G3 merged after S0-R/G2. Owner runs one design-only helper command per next step:
`python3 -I <enroll-root>/<helper-file> prepare --serial <serial> --vmid <V>
--base <base-sha> --branch <ref> --bundle <bundle-file> --objective <objective-file>`.
**BLOCKED in G1.** Orchestrator pins inputs; verifier reads subreceipts. No loop.

### P1 — publish the workload bundle

**Owner confirmation required now:** exact P1 bundle effect on `<V>`, root
credential reference, non-secret bundle digest and window.

Fixed child: `pct exec <V> -- <worker-tools> install workload-bundle`, framed
non-secret bundle, at most 64 MiB; separate `check workload-bundle`, frame length
0, file metadata predicates/digest. **OPEN integration mismatch:** merged F1
publishes a fixed inbox slot, P2 reads an effect-named inbox; G3 must supply a
reviewed mapping, not a new destination flag or manual copy here. Readback is
H/G exhaustion, non-secret digest/size/mode match. Rollback: none. UNKNOWN:
original effect/file record, retained hold; never reinstall or move a partial file.

### P2 — create a fresh branched worktree as the run account

**Owner confirmation required now:** exact P2 base/branch/P1 effect reference
on `<V>`, run-account credential reference and window.

Preconditions: P1 succeeded, reviewed inbox mapping, fresh run-owned roots;
actor owner via runuser, verifier reads, orchestrator checks. Fixed shapes:

```sh
pct exec '<V>' -- runuser -u '<run-account>' -- '<worker-tools>' prepare worktree \
  --bundle-effect '<P1-effect-id>' --base '<base-sha>' --branch '<ref>'
pct exec '<V>' -- runuser -u '<run-account>' -- '<worker-tools>' check worktree \
  --bundle-effect '<P1-effect-id>' --base '<base-sha>' --branch '<ref>'
```

Each has `worktree` frame length 0. Base is full lowercase object digest, branch
matches runner validator; actual Git may additionally refuse invalid refs.
The P1 effect id must remain the original helper identity and match the merged
worker-tools grammar; never truncate or relabel it. Git has no system/global config,
hooks, alternates, fsmonitor or background maintenance, and uses an empty
template. Root never traverses or executes inside the run-owned worktree.

Readback/evidence: **typed P2 identity** `canonical`, `head_match`, `branch_match`,
`clean`, `hooks_absent` booleans from merged output; independently compare
canonical roots/linkage, symbolic-ref equals approved ref, HEAD equals approved
base and empty `git --no-optional-locks status --porcelain`. Record the booleans
as typed values, not paths, branch strings or ids, in the S3 receipt (R5-N1).
H/G exhaustion required. Rollback: none. UNKNOWN/refusal: preserve partial
repository/worktree/locks, read original records, hold; no cleanup or second init.

### P3 — publish the untracked objective as the run account

**Owner confirmation required now:** exact P3 non-secret objective effect on
`<V>`, run-account credential reference and window.

Preconditions: P2 succeeded; objective nonempty UTF-8/no NUL, at most 16 KiB;
private helper/runtime bindings unchanged. Actors as P2. Shapes:
`pct exec <V> -- runuser -u <run-account> -- <worker-tools> prepare objective`,
then same `check objective`; objective payload frame then zero-length readback
frame. O_EXCL/no-follow publication at policy path, run-owned `0600`, excluded
through private Git info/exclude, never tracked.

Readback: objective length/non-secret digest, untracked/excluded/clean booleans,
canonical worktree/linkage and base/branch still match, H/G exhaustion. Whether
the harness may commit the objective and collection treatment remains **OPEN**
for G3 review; exclusion alone does not settle it. Rollback: none. UNKNOWN:
retain objective/exclude/partial evidence, original readback only, hold; no repair.

## S3-d — unblock and start once

**Owner confirmation required now:** exact unblock of this same card/attempt
and one start, worker/host/worktree/base/objective/harness bindings privately,
ops SSH/provider credential references, budgets and window; no second run.

- Preconditions: prepared and E/P receipts independently accepted, every
  dependent OPEN item resolved within W12 scope. Owner authorizes unblock;
  Hermes runner submits ops; orchestrator checks; verifier reads. Shape:
  `start_run(worker_id=<V>, host="<worker-host>", repo="<prepared-worktree>",
  base_ref="<base-sha>", objective_file="<relative-objective>",
  objective_sha256="<objective-digest>", harness="<selected-harness>",
  card_id="<card>", idempotency_key="<card>:attempt:1:start")`.
  Worker id is a privately bound integer, not a new string-valued API field.
- Evidence/readback: deterministic run alias, request hash, protocol/attempt,
  base/harness agreement and one harness launch; bounded structured get_run/
  tail_run with native sequence. Then local existing `record-consumed --serial
  <serial> --run-alias <run-alias>` records the original ops readback.
- Rollback: **none**. UNKNOWN goes to separately authorized `reconcile_run`
  reading the original run/operation, never resubmission. Hold. After first
  harness launch, no helper root/provisioning execution inside that guest;
  only ops-driven forced-command run-agent observation/cancel/retention.

## S3-e — retain, then collect readback

**Owner confirmation required now:** exact terminal run/card/collect identity,
custody destination, ops SSH/custody credential references and window;
no release or destructive permission.

- Preconditions: authoritative terminal evidence **and quiescence**, no live
  descendants; installed independent custody ready. Owner authorizes, runner
  submits, orchestrator checks, verifier reads.
- Shapes: once `retain_run(run_id="<run>", card_id="<card>",
  idempotency_key="<card>:attempt:1:collect")`, then
  `collect_run(run_id="<run>", card_id="<card>",
  idempotency_key="<card>:attempt:1:collect")`. Never a new retain key.
- Readback/evidence: original collect one, bounded chunk count, independent
  publication one, receipt binding card/attempt/run/request/collect/base/result,
  non-secret receipt/bundle lengths and digests. collect_run only reads retained
  custody. 1 GiB total reservation quota: 16 attempted keys, each charged 64 MiB,
  no reclamation. ENOSPC/quota holds; margin sufficiency/archival remain **OPEN**.
- Rollback: **none (X5 hold)**. UNKNOWN: reconcile original operation/independent
  receipt only; never repeat transfer. No collectable result (cancel/budget/
  prelaunch failure) retains capacity/leases; no synthetic empty result.

## S3-f — independent object proof

**Owner confirmation required now:** read-only copy of the exact retained
receipt/bundle, isolated verifier scratch boundary, custody credential reference
and window. Worker is inaccessible to verifier; no worker deletion is needed.

- Preconditions: original custody receipt. Owner grants copy; orchestrator pins;
  Antigravity verifies in a new empty private repository with no network,
  alternates, hooks or imported config. Shapes from W12: `git bundle verify
  <retained-bundle>`, one reviewed-ref import under the pinned verification
  command file, `git cat-file -e <base-sha>^{commit}`, `git cat-file -e
  <result-sha>^{commit}`, `git merge-base --is-ancestor <base-sha> <result-sha>`,
  `git fsck --full`; compare length and `sha256sum <retained-bundle>` again.
  Exact isolated import argv is supplied by that reviewed command file, not
  guessed here. No checkout or remote fetch.
- Evidence/readback: independently held base/result objects, ancestry and object
  integrity success, length/digest match with source access excluded. Artifact
  hash or worker-local path alone is insufficient; installed proof **OPEN**.
- Rollback: n/a. UNKNOWN: preserve original custody and scratch evidence, hold;
  no second import/transfer or source deletion to strengthen the claim.

## S3-g — stop at the acceptance boundary

**Owner confirmation required now:** exact final read-only receipt inspection,
target/card/run aliases, evidence credential reference and window. No mutation
authority follows; later effects require a new decision.

Preconditions: prior receipts; owner stops the sequence, orchestrator checks,
verifier signs. Shape: inspect original ops/helper/platform/card receipts under
the read scopes above; no new guest execution. Expected/readback: clone one,
config one, boot one, start one, harness one, collect one, N chunks, publication
one, destroy zero; original task aliases checked, no destroy task; all helper
effects succeeded with H/G/D and readback; fingerprint-match boolean, four E5
results, P1/P3 digests and **P2 typed identity booleans** (canonical, head_match,
branch_match, clean, hooks_absent), request/receipt/bundle hashes and lengths,
independent import, empty UNKNOWN list. See S3 template for exact fields.

Rollback: n/a. UNKNOWN: retain evidence/reservations and hold. No destroy,
lease release, attempt two, host reuse, reclaim, publication or additional
guest/provisioning execution. Only the orchestrator may later update the board
after checking receipts; a source merge or this document closes no live gate.

## Rotation — routine quiescent credential changes

**Owner confirmation required now, per credential/effect:** exact old/new
credential references, target service/store, change sheet, revoke/readback scope
and window. D12 key destruction has its own confirmation; routine rotation
approval never grants it.

Owner acts; orchestrator pins change files; verifier independently compares.
For token/root-config changes require zero ops processes (census plus sudo log),
all issuers stopped, no UNKNOWN and no open lifecycle task. Trigger token change
14 days before expiry or on privilege change. Mint/deliver as L1, FH-5/6 stage
and replace by rename only with all readers stopped, root `<launcher> check`,
service `<ops-binary> check-config`, one `list_workers()` census and I3/I4.
The L4 environment-delivery gap blocks check-config here too. Owner/verifier
accept, then revoke old token; zero old-token log lines afterwards. Cross-token
task visibility remains **OPEN** until proven. No integrity pin spans launches.

| Credential | Preconditions / shape | Expected evidence and readback | Rollback |
| --- | --- | --- | --- |
| Token | Above quiescence; L1 mint/delivery, root check, check-config, census, old revoke (exact PVE mutation argv still needs review). | ACL/expiry/check booleans, one census, old-token use count zero. | None specified; no automatic return to old token. |
| Ops SSH identity | Scheduled; no live worker holds old key; L3 key-generation shape, bindings for new slots only. | E5 on next worker; no existing guest rewrite. | None specified. |
| Host key | Never rotated; generation key used once. | No rotation effect. | n/a. |
| PVE CA | Certificate change; stop clients; reviewed re-copy and out-of-band private fingerprint comparison. | I6 CA/SAN match booleans; never publish fingerprint. | None specified. |
| Harness credential | Provider policy; new workers get new value, provider revokes old. | E4 mode/presence checks; no real value or digest. | None specified. |

D12 `destroy-key --serial <serial>` is design-only **BLOCKED G2/S0-R**: after
verified or later, or clean retired history, every earlier effect succeeded,
new intent, separate owner confirmation, store FH removal/directory fsync and
absence readback. Never delete a held/tainted key. `retire` never erases evidence.
Before a later batch, stopped clients must remove/rebind consumed/retired binding
to a fresh unused host; current W12 authorizes no later batch. Ops-level
enrollment/generation-serial DNS and D10 production archival remain **OPEN**.

UNKNOWN for every rotation/removal: inspect original platform/store/provider
record, keep clients stopped and hold. No second mint, replacement or revocation
submission, no recovery recipe inferred from this table.

## Emergency containment — immediate controls, no worker procedure

**Owner confirmation required now, per exact action:** token revocation,
issuer stop or provider credential revocation, exact target/credential reference
and immediate window. These emergency actions do not wait for quiescence,
settlement or destroy eligibility; they still require exact owner authorization.

Owner alone acts; orchestrator pins scope; verifier reads original records.
Design 4.8 names three immediate controls: revoke the PVE token on PVE, stop
gateway/dispatcher/every ops process on the control guest, revoke harness
credential at provider. Exact mutation argv/provider API is not supplied by
merged tooling: pin/review the target-specific command file, no guessed command.
Readback: original PVE revocation/access records, complete issuer census/sudo
log, provider revocation record, secret-free booleans/counts. Rollback: none
specified. UNKNOWN: read original platform/provider records, keep hold; never
replay the affected run or uncertain emergency action.

**D16: no worker-containment procedure exists.** PVE firewall drop-inbound-SSH
and guest stop are candidate external mechanisms only, not runnable instructions
here. Firewall may leave established sessions; only guest stop ends sessions.
Both would be out-of-ops worker mutations, making in-flight runs UNKNOWN.
A separately reviewed owner-approved procedure must bind each original effect,
one submission and firewall/status readback, and explicitly cover existing
sessions before production. W12 residual acceptance is recorded, not a procedure.
Never use helper revoke-key/sshd-stop or root/provisioning after harness launch.

## Failure, retained hold and audit

**Owner confirmation required now:** exact failure-stage reads, target/original
operation, evidence credential reference and window; any stop/removal/change
requires its own confirmation. This section grants no operational recovery.

Owner controls runtime; orchestrator checks; verifier reads. Use only the
original readbacks above and the audit inventory: ops audit.ndjson, journal Wire
and receipts; PVE token-user task/access logs; sudo log; helper append-only
events; owner host intent log for L steps. No raw log/secret-bearing-file hashes
in public evidence. Readback and public evidence are secret-free booleans,
counts, aliases and eligible artifact digests. A trace/sample/free lock never
proves H/G exhaustion. Rollback and UNKNOWN handling are specific below:

| Failure | Permitted design response / readback | Rollback or unresolved gate |
| --- | --- | --- |
| X1 trust file drift | Ops refuses each command; stop clients, restore pinned **public** bytes or re-enroll under separate scope, restart only after accepted readback. | No automatic repair; re-enrollment and restart need exact scope. |
| ops.env replacement | Running process keeps old values; next launch accepts valid new file; FH detects only visible during-read change. | Stopped-issuer/owner+verifier change contract; no cross-launch integrity mechanism. |
| Mutation 401/403, including no UPID | UNKNOWN, journal-wide create/start fence, original platform evidence only. | No source recovery path; reviewed owner procedure OPEN. |
| Custody ENOSPC/quota | UNKNOWN, reservation held; original transfer/custody records retained. | None in source; no reclamation or repeat transfer. |
| Custody root lost | Settlement revalidation fails; preserve remaining boundary. | Restore F5 BLOCKED; L5 never restores a populated boundary. |
| Ops crash / tmp leftovers | Inventory private leftovers, never reuse them. | Removal owner-run and separately confirmed; not a retry mechanism. |
| Failed/interrupted helper, mismatch, missing G/H/D or lost remote result | Slot held terminal, preserve keys/stages/events, no next effect/check until proof permits. | Retained worker and capacity hold; no pre-start ops destroy; recovery OPEN. Retire only appends and keeps tainted key. |
| Start before E5 or missing result after terminal run | UNKNOWN/global block or unsettled retained capacity as applicable; original run/custody record only. | No replacement card/key/host/credential, empty result or attempt two. |

Do not retry, reconcile a helper slot, manufacture ack/UPID/custody, delete a
partial tree, replace journal/lock, refresh client generation, restore secrets
or improvise a held-slot recovery. F4 capture remains OPEN; F5 restore BLOCKED.
