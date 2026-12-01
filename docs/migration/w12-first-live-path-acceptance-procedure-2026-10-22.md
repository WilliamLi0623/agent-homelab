# W12 first live path: owner-run acceptance procedure

W12P, 2026-10-22. **Preparation only; no live action or credential use is
authorized or claimed.** Every execution/evidence cell below starts **OPEN**.
The designated local operator, `<operator>`, must obtain the separate exact
authorizations described below before executing the applicable stage. An
authorization reference is evidence to verify, never a self-authorizing string.

This procedure follows the supplied COREGAP W12 package and gaps G05–G20,
the [current board](../CURRENT_STATE.md), the
[RC-1..RC-7 recovery contract](../runbooks/noncontroller-recovery.md),
[W9 composition](w9-composed-regression-2026-10-21.md),
[artifact prerequisites](../provisioning/prerequisites.md), and
[Hermes deployment contract](../../deploy/hermes/README.md).
COREGAP describes an earlier audit target; its observations are historical.
Current [ops](../../cmd/homelab-ops-mcp/README.md) and
[native runner](../../cmd/homelab-run-agent/README.md) contracts govern the
source boundaries below. W1–W9 merges are attributed board evidence, not live
acceptance. W9 uses test-only preparation and custody adapters; its successful
fake path cannot be installed as a production bypass.

## 1. Preconditions and pins

The documentation input is imported root
`37adddf2611980bcffc6c703da77470e9461dcdb`, subject `baseline de8147d`.
The subject is provenance, not a locally available original-history commit.
Neither identity is asserted to be a reviewed deployment candidate.

Complete this checklist before the first live mutation. Evidence-only stages
S1/S2 may prepare prerequisites in an isolated probe environment under their
own authorizations; they cannot waive the first-path gates.

- [ ] Freeze `<reviewed-source-sha>` as a full immutable commit and tree ID,
  with independent non-author review and applicable CI receipts for that exact
  head. Record the reviewer, scope, verdict and unresolved findings. Re-review
  any source, binary, profile or configuration change before continuing.
- [ ] Obtain fresh candidate W9 evidence from
  `go test ./cmd/homelab-ops-mcp -run '^TestW9' -count=1 -v` and the required
  merge gates in [AGENTS.md](../../AGENTS.md). Record TLS skips and the exact
  supported race/umask scope; a forbidden loopback listener is an environment
  limitation, neither a product failure nor a live/TLS acceptance pass.
- [ ] **W10: OPEN in the supplied board.** Obtain independently verified
  reproducible recipes, exact dependencies, artifact provenance/notices and
  clean disposable installation/launcher evidence. An offline `ready` result
  establishes consistency only. Old version strings or unresolved examples
  cannot supply these pins.
- [ ] **W11: OPEN in the supplied board; A01/C-01 remains open.** Obtain the
  owner's selected [admission policy](../design/runner-admission-while-dirty.md)
  and its exact candidate/settings/isolation evidence, including absent,
  skipped, failed and cancelled required checks. An explicitly retained
  residual must be named and accepted by the owner; it is not a closure claim.
  A STUCK service stop does not prove that remote job assignment is fenced.
- [ ] Assign one runtime operator per affected service/guest and an independent
  acceptance verifier. Record local PVE access under D6, exact disposable
  targets, network boundary, time window, credential references and budgets.
  No credential values, account names or private topology enter this document,
  cards, prompts or public receipts.
- [ ] Supply a reviewed installation/preparation/host-enrollment plan and a
  production custody implementation before S3. No such tool is supplied by
  this procedure. Resolve the fence register below without changing it here.
- [ ] Record independent custody for the recovery boundary: Kanban database
  and native sidecars; journal, original lock/witness, audit and intent remnants;
  pinned requests; every run record/event/lease/quiescence proof; worktree base
  and result objects; bundles/receipts; exact artifacts and format inventory.
  Credential custody is separate. A sequence of live copies is not a snapshot.
- [ ] Verify a harmless bounded standard-card objective, one fresh LXC, one
  harness identity, no external publication, no idle reuse, no automatic or
  cross-account switching, and no protected-guest tools or dispatch entries.

These five owner decisions are binding, as recorded on the board:

1. Workers are **LXC**; v1 never reuses idle workers.
2. A subsequent attempt on the same card requires the previous attempt to be
   **SETTLED**: authoritative terminal confirmation **and** independent durable
   result custody. Terminal metadata, `Released` or exit status alone is insufficient.
3. **UNKNOWN cannot be escaped** through a new key, card, host or worker.
4. Recovery generation authority is the **ops journal counter plus one logical
   ops service**, with the original stable lock/witness; no per-profile journals.
5. **STUCK stops the runner and keeps it stopped until owner clearance.**

Record the following pin sheet; an unset field blocks its dependent stage.
Use full SHA-256 digests, never placeholders in an executed acceptance receipt.

| Pin | Required independently checked identity |
| --- | --- |
| Source/review | `<reviewed-source-sha>`, tree ID, review/CI receipt digest; separately pin the exact workload base and objective digest |
| Ops, runner, scorer | Each full source revision, binary SHA-256, build recipe digest, toolchain/dependency identities and notice digest |
| Hermes | Full source revision; environment bundle, complete dependency lock, launcher and recipe SHA-256; version output only as supplementary evidence |
| Selected harness | Exact artifact/version/source where available, recipe/dependency/provenance digests; approved model/provider catalog identity and credential reference |
| Worker image | Standard image bytes/digest and source/recipe, guest OS/architecture, installed binaries and configuration receipt; inventory reserved templates even though only standard is exercised |
| Profiles/configuration | Sanitized profile, SOUL, shared MCP and Kanban file digests; private effective-binding verification receipt, without secret values |
| Platform/recovery | PVE version, HTTPS trust pin, host-key binding receipt, storage contract, snapshot manifest digest and independent custody reference |
| Formats | Prerequisite manifest revision 1; recovery manifest revision 2; ops journal v3; runner public protocol 1; private record `Version` is a write counter |
| Evaluation | Dataset digests in section 6, profile/scorer revisions and binary hashes, run parameters, input/response/trace/report digests |

Local pin checks, from the candidate checkout, have these command shapes:

```sh
git rev-parse HEAD 'HEAD^{tree}'
git status --porcelain=v1
sha256sum '<ops-binary>' '<runner-binary>' '<scorer-binary>'
sha256sum '<hermes-environment>' '<hermes-launcher>' '<selected-harness-artifact>'
sha256sum '<standard-image-artifact>' '<resolved-manifest>' '<recipe>' '<notice>'
python3 tools/provisioning/preflight.py --offline \
  --manifest '<resolved-manifest>' --artifact-dir '<artifact-directory>'
```

Expect exact recorded identities, an empty status, and preflight exit 0 with
`scope: offline-prerequisites`, `status: ready`. Exit 2 (`invalid`), exit 3
(`blocked`), missing bytes or a digest disagreement stops the dependent stage.
Compare installed binaries against those same trusted artifact hashes; a fresh
checksum cannot establish provenance by itself.

### Fence register: no activation by this procedure

The table records the W12P input baseline. X5 subsequently supplies the guarded
source start/cancel/custody implementation and `retain_run`; see the
[X5 opening conditions and F1-F7 test mapping](x5-production-custody-2026-10-26.md).
This source change does not close the independent review, deployment or live
acceptance gates in this procedure.

| Closed boundary in this source | What a separate opening would require |
| --- | --- |
| Worker allocation-to-host enrollment | X1 wires the trusted slot file into the command; X2 selects only bound free slots and requires the completed same-card/attempt create before start. Missing/occupied/reused bindings refuse before intent. Installed VMID/node/host-generation/fingerprint attestation, exact target approval, token scope and preparation evidence must still precede live create. Do not invoke a library fake or adopt an existing guest. |
| Production run start | `ForcedSSH.ValidateStart` refuses before intent/SSH; the transport does not admit start. Require an independently reviewed production chain covering bound request/preparation, authentication, custody, cancellation and budgets, exact artifact deployment authorization and a separate exact one-run authorization. No enable flag is provided here. |
| Production cancel, collection transfer and settlement | ForcedSSH cancellation/collection and authoritative `GetRun`/`FindRun` settlement remain fenced. `collect_run` only verifies existing independent custody; it cannot export/transfer it. `TransferRun`/`FakeCustodyTransport` are test-only. Require reviewed real transfer/storage/trust and cancellation adapters, independent byte/import verification and whole-chain acceptance. No test helper may open this fence. |
| Lease release, next attempt and worker destruction | Native leases stay held even after completion, cancellation and collection; no production custody acknowledgement/release verb exists. Require a reviewed release contract, terminal/quiescence plus verified custody and original lifecycle receipts. Destruction/reclaim additionally needs immediate exact owner confirmation; S3 success grants neither. |
| Recovery admission/resume | Missing/stale/incompatible journal or witness, intent remnants and closed gates refuse. X2 exposes only fresh empty-directory `initialize-journal` bootstrap; it cannot repair, restore or resume existing state. `TransitionAdmission` remains library-only, with no MCP exposure. Require a reviewed recovery operator mechanism, full-boundary snapshot/readback and independent freshness evidence, then separate restore/upgrade/rollback/resume approvals. Never edit JSON, replace the lock or refresh client generation to force admission. |
| Protected-guest mutations and VM101 | Keep the VM101 lane disabled: zero run limit, empty include list, absent dispatcher entry. Snapshot/rollback tool presence is not permission. Any future lane needs its own reviewed enforcement and exact owner-approved snapshot/readback/isolation procedure, outside W12. Frozen Controller and persistent Sessions remain excluded. |

If the pinned artifacts retain these refusals, S3 and dependent failure stages
remain **BLOCKED**. A refusal is useful evidence, not a first-live-path pass.

## 2. Operator read-only inventory before any mutation

All commands below are **future operator command shapes**, not executions.
Replace angle-bracket placeholders privately after exact target/credential
authorization. Variables name operator-supplied locations, not secret contents.
Use a private terminal without tracing; retain only sanitized aliases, booleans
and artifact/evidence digests publicly. Do not capture raw ACL/configuration
output, usernames, addresses, SSH key paths, environment dumps or token headers
in shared logs. Do not hash or print credential values.

PVE reads run on the designated host console as `<operator>`, never as Hermes
tools or a generic shell on a worker. Verify command schemas against that pinned
installation's read-only help (`pvesh usage '<api-path>' -v` and
`pveum user token permissions --help`). A missing command, inaccessible read,
null/partial result or unsupported version is a stop, not permission to install
tools, change ACLs or try a more privileged credential. Administrative inventory
alone cannot prove what the restricted token sees.

| Step / read-only command shape | Expected shape and comparison | Stop condition |
| --- | --- | --- |
| I1 target census: `pveversion --verbose`; `pvesh get /cluster/resources --type vm --output-format json`; `pvesh get '/nodes/<pve-node>/status' --output-format json` | Version records and complete resource array with `vmid`, `node`, `type`, `status`, template/pool/tag evidence where available. Match the owner-approved node and guest aliases to private immutable inventory. | Wrong node/kind, incomplete/denied inventory, unexpected occupant or protected target. Names alone are not identity. |
| I2 pool/tags: `pvesh get '/pools/<worker-pool>' --output-format json`; `pvesh get '/nodes/<pve-node>/lxc/<standard-template>/config' --output-format json`; repeat config/status GET for every existing candidate worker | Pool membership and LXC config objects. Compare exact `codex-workers` pool and required `codex-worker` plus card ownership tags to source; verify template flag and recorded image provenance. Existing workers are inventoried, never reused/adopted. | Missing pool, foreign tags/card, template drift, QEMU in place of the required LXC, or a partial record. |
| I3 ACL/role scope: `pvesh get /access/acl --output-format json`; `pvesh get /access/roles --output-format json`; `pveum user token permissions '<token-owner>' '<token-name>' --path '/pool/<worker-pool>'`; repeat for the exact template and proposed worker resource paths and `/` | ACL array, role privileges, effective token privilege map by path. Independently compare least authority, inheritance and privilege separation against the reviewed deployment contract. Token minting/listing/secret output is not needed. | Broader-than-approved authority, missing lifecycle or read privileges, unreadable protected-boundary policy, or no independent token-view evidence. Never add privileges to make a probe pass. |
| I4 restricted view: `curl --disable --config "$PVE_READONLY_CURL_CONFIG" --request GET --retry 0 --connect-timeout 10 --max-time 30 --url '<pve-https-origin>/api2/json/access/permissions'`; repeat GET for `/cluster/resources?type=vm`, `/pools/<worker-pool>`, `/nodes/<pve-node>/lxc/<worker-guest>/config`, `/nodes/<pve-node>/lxc/<worker-guest>/status/current` and `/nodes/<pve-node>/tasks/<original-upid>/status`, all under the same `/api2/json` prefix; guest/task reads apply to existing inventoried guests and recorded UPIDs only | Private curl config contains only the separately authorized restricted header, TLS trust and approved output settings; no redirects, retries, verbose/trace, insecure TLS or credential argv. Inspect HTTP status privately as well as complete `data` with the expected schema; curl exit 0 alone is insufficient. Compare visibility to I1–I3; inspect effective privileges for each exact target path. | HTTP error, redirect, TLS mismatch, hidden/partial census or task record; absence under restricted visibility never means a free ID. |
| I5 allocation and reserved ranges: `rg -n 'DynamicVMIDMin|DynamicVMIDMax|Template|template' internal/opsmcp/server.go internal/opsmcp/proxmox_http.go`; compare I1 census with the resolved manifest | Private range sheet binds `<worker-id-min>`..`<worker-id-max>` and `<template-id-min>`..`<template-id-max>` to the pinned source. Proposed worker slots must be unoccupied cluster-wide. Reserved template slots are either the exact approved templates or verified free if installation is separately planned; templates are not worker capacity. Exclude key-source, persistent Sessions and all protected aliases. | Overlap, an occupied proposed allocation, foreign template occupant or inability to establish cluster-wide completeness. Do not reclaim an ID. |
| I6 host-key/trust pins: `ssh-keygen -lf "$WORKER_HOST_PUBLIC_KEY" -E sha256`; `ssh-keygen -F '<worker-direct-host>' -f "$ENROLLED_KNOWN_HOSTS"` | Public-key fingerprint matches an independently obtained platform enrollment receipt for the exact worker/node/host generation, and the exact known-host entry used by the ops Unix account. Verify the separately pinned PVE TLS CA/certificate. | First-use acceptance, missing/mismatched pin, DNS-only inference, ambient alias/proxy dependence or unknown host generation. `ssh-keyscan` alone is not trusted enrollment. |
| I7 image and installed confinement: `pvesh get '/nodes/<pve-node>/lxc/<standard-template>/config' --output-format json`; `sha256sum '<standard-image-artifact>' '<installed-runner-binary>' '<installed-harness-binary>'`; complete the I7 listener-to-policy binding below in the authorized guest console | Template receipt ties image to Ubuntu 24.04/amd64 and pinned installed hashes. Effective sshd policy plus a private names/options-only authorized-key inventory shows the forced command, no generic shell, PTY or forwarding. Record account/cgroup/mount/network restrictions and absence of hypervisor credentials, other provider sessions and inherited worker services. | Hash/OS mismatch, generic access, unknown inherited process/secret state or missing template sanitation. Stop if the listener-to-policy binding cannot be established. Separate homes and a forced-command string alone do not prove OS isolation. |
| I8 paths/modes: `namei -l "$OPS_STATE_PATH"`; `namei -l "$OPS_AUDIT_PATH"`; `stat -c '%F %a %u %g %d %i %s' -- "$OPS_STATE_DIR" "$OPS_STATE_PATH" "$OPS_STATE_PATH.lock" "$OPS_AUDIT_PATH"`; `getfacl -cp -- "$OPS_STATE_DIR" "$OPS_STATE_PATH" "$OPS_STATE_PATH.lock" "$OPS_AUDIT_PATH"`; `findmnt -T "$OPS_STATE_PATH" -o TARGET,SOURCE,FSTYPE,OPTIONS` | Canonical paths, safe symlink-free ancestry, service ownership, directory 0700/files 0600, no ACL widening, approved durable mount. Repeat for Kanban, custody, runner state/leases and profile homes. Same underlying journal/lock device+inode and namespace for every profile. | Public/writable ancestry, wrong owner/mode/type, symlink, alternate mount or per-profile copy. Do not chmod, recreate or repair during inventory. |
| I9 configuration/budgets: `python3 -B tests/profiles/validate_ops_env.py /etc/homelab-ops/ops.env`; `systemctl show '<hermes-launch-unit>' --property=ActiveState,SubState,User,Group,ControlGroup,MemoryMax,CPUQuotaPerSecUSec,TasksMax`; `cat '<worker-cgroup>/memory.max' '<worker-cgroup>/cpu.max' '<worker-cgroup>/pids.max'` | Value-free single-file validator success (owner check requires root); profiles carry no ops secret and use the fixed launcher. Independently accepted root launcher `check` summary under the stopped-issuer contract; exact inputs from `LoadConfig`. Inspect the actual launcher/guest cgroups; no separate ops daemon is assumed. Owner wall/file budgets match runner request, guest limits and Kanban wall budget plus 300 seconds. Claim duration 900 seconds renewed at most every 60 seconds. Standard test capacity bounded to one; VM101 and large allocations disabled for this exercise. | Unset/unresolved values, unaccepted ops.env changes, absent cgroup enforcement, unbounded resource policy or no installed heartbeat evidence. Per-file `RLIMIT_FSIZE` is not aggregate disk/CPU/memory/process isolation. |
| I10 issuers: `systemctl show '<hermes-unit>' --property=ActiveState,SubState,MainPID,ControlGroup`; `systemctl list-timers --all --no-pager`; `hermes cron list` separately in every authorized served/launch home | Complete private issuer list: gateway, embedded dispatcher/review/orphan paths, planner/scheduler/runner, interactive/stdio clients, managers/restarts, cron/hooks/plugins. Cron stores empty, hooks absent or `{}`, execution-capable plugins absent. Record only names/counts publicly. Inspect effective config privately without dumping `.env`. | Unknown issuer, active disallowed hook/script, hidden home, unexpected restart mechanism or unavailable planner. No new service launch or disabling occurs in inventory. |

**I7 listener-to-policy binding.** Use these read-only shapes in the authorized
guest console, in the listener's service/root/mount/network context. Raw service
options, process arguments, effective configuration and private paths stay in
restricted custody and are never pasted into receipts. Retain only sanitized
aliases, verification booleans and artifact/evidence digests in shared receipts.
No service restart, reload, socket activation or configuration change is needed
or authorized for this inventory.

1. Identify the installed units and every listener reachable by the ops client;
   do not assume a unit name or that the service's MainPID owns the socket:

   ```sh
   systemctl list-unit-files --type=service --type=socket --no-pager
   systemctl list-sockets --all --no-pager
   ss -ltnpe
   systemctl show '<ssh-service-unit>' --no-pager \
     --property=Id,LoadState,ActiveState,SubState,MainPID,ControlGroup,ExecStart,FragmentPath,DropInPaths,EnvironmentFiles,RootDirectory,RootImage,WorkingDirectory
   systemctl cat '<ssh-service-unit>' --no-pager
   systemctl show '<ssh-socket-unit>' --no-pager \
     --property=Id,ActiveState,Listen,Accept,Triggers,FragmentPath,DropInPaths
   systemctl cat '<ssh-socket-unit>' --no-pager
   ```

   Expect a complete address/port/socket-inode/PID/fd mapping to the installed
   service and its cgroup; run socket-unit reads only when such a unit exists.
   For socket activation, trace the owning socket through its trigger to the
   actual serving sshd process, including any instantiated service. An inactive
   sshd behind an accepting socket is not a proven running policy: stop without
   opening a connection to activate it. Stop on an unexplained listener, denied
   process visibility, wrapper or socket/service mapping that cannot be resolved.

2. Bind that serving process to its executable and effective startup arguments:

   ```sh
   ps -p '<sshd-pid>' -o pid=,ppid=,lstart=,args=
   cat '/proc/<sshd-pid>/cgroup'
   readlink -- '/proc/<sshd-pid>/exe'
   sha256sum '/proc/<sshd-pid>/exe' '<resolved-sshd-executable>'
   python3 -c 'import pathlib; print(pathlib.Path("/proc/<sshd-pid>/cmdline").read_bytes().split(b"\0"))'
   ```

   Expect the executable hashes to agree and process ancestry/cgroup to match
   the listener and unit. Reconcile runtime argv with the manager's effective
   `ExecStart`, unit/drop-ins, wrapper expansion and any referenced startup option
   files, inspected privately without dumping credential environments. Preserve
   argument boundaries and order, especially the exact `-f` selection and every
   `-o` override; include other policy-affecting flags such as `-p`, `-g` and `-h`
   when present. Do not execute a wrapper or `eval` displayed options. Process
   titles may overwrite argv; a title, unit file or default binary alone is not
   startup evidence. Require trusted launch/reload evidence binding the loaded
   configuration and all `Include` files to their current bytes. Unknown startup
   options, changed/deleted executable, configuration drift since load or an
   unprovable runtime binding means STOP; parsing today's files cannot establish
   what an already-running listener loaded.

3. Only after that binding, run **that executable's** extended test mode with
   the same configuration and policy-affecting startup options. This shape shows
   two `-o` arguments; replace them with the exact observed list (including an
   empty list), preserving order and adding any other relevant startup flags:

   ```sh
   '<resolved-sshd-executable>' -T -f '<listener-config-file>' \
     -o '<observed-option-1=value>' -o '<observed-option-2=value>' \
     -C 'user=<run-account>,host=<ops-client-resolved-host>,addr=<ops-source-address>,laddr=<worker-listen-address>,lport=<worker-listen-port>'
   ```

   If startup omitted `-f`, establish that exact executable's default file and
   its include resolution before selecting it explicitly. Match the real target
   account, client source address and resolved **client** hostname as seen by
   sshd, plus local listener address/port; add `rdomain=<routing-domain>` when
   applicable. The worker destination hostname is not the `host` criterion.
   Keep the same path resolution and account lookup context. Retain `-T`; do not
   copy daemon/debug/inetd modes or logging flags that could start a listener or
   write a log. Expect exit 0 and complete effective keyword/value output for
   those exact `Match` criteria. Missing criteria, parse failure, ambiguous
   options or any listener/configuration change during inventory means STOP.

4. Inspect the authentication and key sources **selected by that output**:
   `AuthenticationMethods`, `PubkeyAuthentication`, password/keyboard-interactive,
   host-based and GSSAPI authentication; `AuthorizedKeysFile` (all expanded
   paths), `AuthorizedKeysCommand`/`AuthorizedKeysCommandUser`, `TrustedUserCAKeys`,
   `AuthorizedPrincipalsFile` and `AuthorizedPrincipalsCommand`/user. Check the
   selected files' ownership/modes and all applicable key/certificate/principal
   restrictions privately, including revocation policy. Verify `ForceCommand`
   or every admitted key's forced-command options, `PermitTTY` and all forwarding
   paths (TCP, Unix sockets, agent, X11 and tunnels); no alternative authentication
   path may bypass confinement. Inspect configured helpers and their trusted
   evidence without executing them during inventory. An unverified dynamic key
   source, unconstrained admitted key/method or missing restriction stops I7.
   Expect only the approved runner command and no generic shell, PTY or forwarding.
   A parser pass is not authenticated confinement or OS-isolation acceptance.

I11 records the journal counter and lock identity without starting ops or a native
run-agent observation. After I8 establishes trusted paths, use this read-only
shared-lock shape in the ops service's mount namespace. Redirection opens an
existing lock for **reading**; it must not create a missing lock.

```sh
(
  set -e
  set -o pipefail
  flock -s -n 9 || exit 78
  stat -c '%d %i %a %s' -- "$OPS_STATE_PATH.lock"
  sha256sum -- "$OPS_STATE_PATH"
  jq -c '{Version,Generation,Gate,unknown_count:([.Operations[] | select(.Unknown == true)] | length)}' "$OPS_STATE_PATH"
  tail -n 1 -- "$OPS_STATE_PATH.lock" | jq -c '{Sequence,Generation,SHA256,Device,Inode}'
  find "$OPS_STATE_DIR" -maxdepth 1 -name '.ops-intent-*' -print
) 9< "$OPS_STATE_PATH.lock"
```

Expect v3, a positive generation matching the independently witnessed
Kanban/client generation, the deliberately recorded gate, no unexplained UNKNOWN
operations and no intent remnants. The last witness generation/digest/device/inode
must match journal bytes and `stat`; its sequence must follow the complete witness
chain. Inspect the whole chain with the reviewed strict validator before admission:
this `jq` projection neither detects duplicate JSON keys nor validates transitions.
Require complete newline-terminated records, monotonic sequence/generation and
capacity below the 16 MiB witness bound with reviewed headroom for the exercise.
No lock, lock contention, changing evidence, malformed chain, copied inode,
stale generation or insufficient headroom means STOP. Never truncate/compact it.
Joint restoration of journal and witness does not establish freshness.

Repeat the relevant target/token/pin/budget/generation inventory immediately
before each authorized mutation; bind its receipt to that stage's intent.
Before allocation, installed-guest checks cover the approved template and
enrollment plan. A not-yet-created worker's installed checks remain OPEN,
not failed or passed; its proposed ID needs complete census-based absence proof.
After creation, repeat I2/I4/I6–I9 against the actual worker before preparation
or start. Planned host/key values never substitute for that installed readback.
`reconcile_worker` is **not** an inventory read: it can submit never-submitted
config/boot successors. Native `status`/`reconcile` may update private counters
and process observations; preserve pre-read evidence and authorize that scope.

## 3. Staged acceptance plan

For **every stage and each individual effect**, the operator first verifies exact
owner authorization (operation, target alias/private binding, credential reference,
budget, time window), records durable intent in independent private custody, then
makes **one submission** and reads the platform's own record. Retain receipt
digests and submission/effect counters. A timeout, transport loss, exit 78 or
missing/ambiguous evidence means UNKNOWN, reservation held and dependent work
stopped. No automatic retry, replacement key/card/host or account substitution.
An idempotency key does not authorize resending an uncertain mutation.

S1 and S2 use an isolated scratch board and a reviewed non-mutating probe server
with no production PVE/worker credentials. Starting processes, writing scratch
cards and paid model calls still require their specified authorizations. Keep
production issuers disabled. Exact installed Hermes argv/API bindings must be
supplied by W10, pinned and independently checked; this procedure invents no
resolver, model-call, recovery or installation CLI.

### S1 — non-mutating Hermes stdio, allowlist and model probes

- **Authorization/intent:** owner names `<hermes-guest>`, scratch home/board,
  pinned probe and launcher hashes, allowed read-only tool list, selected model
  identifiers, provider credential references and call/token budgets. Record
  separate intent per launch/model call and fault cut; synthetic secret markers
  only in diagnostic fixtures.
- **Single submissions:** launch the installed Hermes profile against the
  non-mutating probe once. Exercise MCP `initialize` (protocol `2025-06-18`),
  `notifications/initialized`, `tools/list`, then one allowed read via
  `tools/call`. Capture the actual resolver's tool names, not just the MCP list.
  Validate `${VAR}` resolution without exposing values, `include` filtering,
  disabled built-ins and `connect_timeout`/`timeout`. Test pre-dispatch reconnect
  and mid-call reply loss only against a counted inert probe: distinguish the
  documented pre-dispatch retry-once from post-submission no-replay.
- **Model probe:** make one harmless bounded call per authorized planner and
  scheduler/runner catalog identity; verify the selected provider/model/profile
  and private credential scope. Test credential-helper success by boolean
  outcome only. No model fallback; failed auth/quota/TLS or missing planner stops
  the affected stage. Do not carry the W12P unsigned-delivery exception into a
  deployed worker or an evaluation profile.
- **Readback/abort/evidence:** expect only Kanban plus the exact probe allowlist,
  no terminal/browser/code-execution/delegation/cron/file/computer/skills tools,
  hooks or executable plugins. Planner/scheduler must not reach
  `reconcile_worker`. VM101 remains absent. Record resolver/config hashes,
  protocol transcripts with synthetic payloads, actual call/effect counts,
  deadline behavior and model response metadata. Any extra tool, secret marker
  leak or post-submission replay fails the stage; preserve the scratch state and
  leave production disconnected. Cleanup is a separately approved scratch action.

### S2 — Shape B and scratch-card failure policy

- **Authorization/intent:** owner names the same isolated scratch board,
  exact cards/profiles, allowed Kanban transitions, model credentials/budgets,
  exit-code injections and any dispatcher stop/restart. No worker mutation
  capability is connected. Pin the installed tool schemas first.
- **Single submissions/readback:** create each bounded scratch card once with
  `--max-retries 0` and its Kanban creation key. These keys are distinct from ops
  `card:attempt:N:step` keys. Exercise exits 0, 1, 75 and 78 on separate declared
  fixtures; record card status, run identity, failure counter and worker exit
  trailer. Verify first ordinary failure blocking, exit 75 requeue without
  failure-counter increment, and sticky exit 78 blocking. Exit 0 while still
  running without a terminal board call must become a sticky protocol-violation
  block; separately verify a valid terminal board call followed by exit 0.
  Process success alone is not card completion.
- On one scratch card the active runner calls
  `kanban_request_review(reviewer="planner", summary="<attempted> / <blocker> / <decision-needed> / round <n>")`
  once, then stops without heartbeat/completion. The dispatcher claims review
  through `claim_review_task`: same card, new reviewer run. Planner answers only
  via `kanban_request_changes(reason="<decision>")`; verify return to ready on
  the original implementer and no accidental requeue in either exit trailer.
  Wrong/stale run IDs must refuse. Do not create an escalation card or use
  complete/unblock as the handoff.
- Observe preserved failure counters and `max_retries=0` through review. In
  separately authorized scratch cases inject exit 75 during review and exit 78
  on the planner review run; verify original identity and sticky blocking.
  Check actual `dispatch_profiles`, concurrency one and planner review-lane
  availability under the approved bounded backlog. A blocked card stays blocked;
  operator unblock requires its own authorization and settled evidence.
- **Abort/evidence/cleanup:** missing planner, starvation, duplicate dispatch,
  changed card/key, unexpected transition or a real ops call stops the stage.
  Capture before/after sanitized card/run/counter receipts, active review binding,
  exit trailers and call counts. Preserve the board; no automatic deletion or
  production scheduler enablement follows. An observed starvation boundary is
  limited to the tested load, not an unrestricted fairness claim.

### S3 — one standard worker/card through independent retained readback

**BLOCKED on this baseline.** S1/S2 success, W9 or owner intent alone cannot
supply missing production wiring. Require the section 1 opening receipts and
new reviewed artifacts before any S3 submission. After those prerequisites:

1. **Authorization and intent:** owner names exactly one standard-card attempt,
   `<worker-guest>`, `<standard-template>`, `<pve-node>`, target pool, permitted
   clone/config/boot operations, worker host pin, selected harness and workload
   base/objective. Name restricted PVE, forced-command SSH, repository-read,
   selected provider and custody credentials separately. Record immutable card,
   attempt, per-step keys, request/budget hashes and intended custody destination.
   Recheck the operator inventory. Do not grant destroy, switching or another run.
   The reviewed admission mechanism must constrain allocation to the exact
   authorized worker before any wire write; `create_worker` has no caller-supplied
   VMID field. If it cannot enforce that scope, stop rather than broaden approval.
2. **Create once through Hermes runner → ops:** submit
   `create_worker(profile="standard", card_id="<card>", idempotency_key="<card>:attempt:1:create")`
   once. Require journal intent before each clone/config/boot wire submission.
   Read original UPIDs and exact LXC metadata/config, pool/tags and RUNNING state.
   Missing clone/boot UPID remains UNKNOWN even if a guest exists. Any authorized
   `reconcile_worker` continuation must retain the original key and issue only
   a successor never previously submitted. No direct hypervisor mutation by
   Hermes, UI, protocol adapter or manual scheduler substitute.
3. **Preparation gate:** use only the separately reviewed/authorized preparation
   mechanism once; there is no production preparation tool here. Verify a fresh
   clean branched worktree, exact base, canonical objective path and SHA-256,
   host/worker identity and installed artifacts. A repository URL is input to
   preparation, not `start_run.repo`. Do not use frozen workspace/bootstrap code
   or send arbitrary shell through the forced-command channel.
4. **Start once through ops:** bind `worker_id=<worker-guest>`,
   `host=<worker-direct-host>`, `repo=<prepared-worktree>`,
   `base_ref=<workload-base-sha>`, `objective_file=<relative-objective>`,
   `objective_sha256=<objective-digest>`, `harness=<selected-harness>`,
   `card_id=<card>` and `idempotency_key=<card>:attempt:1:start` to the frozen
   schema. The worker ID placeholder denotes the privately approved integer;
   it is not a new string-valued API field. Deployment owns both budgets.
   Read back deterministic run ID, complete request hash, protocol/attempt,
   exact base/harness and native sequence provenance. Observe bounded structured
   `get_run`/`tail_run` responses; never use raw harness output as authority.
5. **Retain, then read back:** after authoritative terminal/quiescence proof,
   submit only the newly reviewed production custody operation once under the
   original collect identity. Its exact interface must be in the opening review;
   no current MCP transfer verb is implied. Require independent receipt binding
   card/attempt/run/request/collect key/base/result/bundle digest and length.
   Then `collect_run(run_id="<run>", card_id="<card>", idempotency_key="<card>:attempt:1:collect")`
   verifies retained custody; it never performs the transfer itself.
6. **Independent object proof:** verifier reads bytes from custody with the
   worker inaccessible to the verification process. In an authorized fresh
   empty verification repository, with alternates absent and network disabled,
   use `git bundle verify '<retained-bundle>'`, import its reviewed refs once,
   then `git cat-file -e '<base-sha>^{commit}'`,
   `git cat-file -e '<result-sha>^{commit}'`,
   `git merge-base --is-ancestor '<base-sha>' '<result-sha>'` and
   `git fsck --full`. Compare byte length/SHA-256 again. Only success with
   independently held base/result objects proves this custody cell. Hash or
   worker-local path alone is insufficient. Source deletion is unnecessary;
   any stronger worker-loss/destruction test needs separate exact permission.
7. **Stop and receipt:** capture one harness launch, per-wire effect counts,
   original terminal/quiescence/custody receipts and retained-object proof.
   Any mismatch, incomplete transfer or unsupported operation stops dependent
   steps and retains reservation/evidence. Do not release leases, reclaim IDs,
   destroy the worker, enqueue attempt 2 or publish. Request separately reviewed
   cleanup only after the owner verifies exact terminal/custody eligibility.

## 4. Failure injection and recovery: owner-authorized-only

Every row below is **owner-authorized-only**, with a separate durable intent
and exact injection/target/credential approval. These are additional disposable
fixtures, not extra runs implicitly authorized by S3. Never inject faults into
production or the preserved original snapshot. Pin the fault-controller artifact
and its exact cut; use explicit submission/acknowledgement barriers and effect
counters, not sleeps. A live missing mechanism leaves the row BLOCKED.

| Stage / RC cells / exact blast radius | Single injection and authoritative readback | Abort, cleanup and rollback path |
| --- | --- | --- |
| F1 reply loss, RC-3/RC-4/RC-6: one named disposable card/attempt/worker and one declared clone/config/boot/start/collect/custody/destroy reply boundary per subcase | Drop one reply after its one submission, retaining original journal and platform record. Compare per-wire counts across restart. Missing clone/boot/destroy UPID stays UNKNOWN. Configuration requires its original saved synchronous `ack` or its original exact `vzconfig` UPID observed stopped/`OK`, plus exact metadata/tag readback. Missing config receipts and legacy `readback` markers cannot authorize boot or release; keep UNKNOWN and the reservation even if matching configuration is visible. Original start/run readback must bind request/attempt; lost custody acknowledgement requires the independently retained original receipt. Native collect reply loss or interrupted transfer without custody remains UNKNOWN. Destroy subcase requires separate exact destructive approval and custody first. | No second mutation, transfer, key or replacement card. Preserve source and destination bytes/receipts, keep capacity held. Restore only the inert transport fault under its approved scope; no guest cleanup or data repair. Cleanup/rollback needs a new exact approval and settled eligibility. |
| F2 restart/requeue, RC-2/RC-3/RC-6: one isolated logical ops service and its scratch Hermes issuers, original journal/lock and named run | Stop/restart only the named processes at the approved barrier. Preserve lock inode and request; query original operation/run/platform identity. Exercise exit-75 requeue and stale clients with no new submission. Verify all profiles share state/generation and fresh card/key/host cannot escape UNKNOWN, using a non-mutating refusal probe. | A changed lock, missing pin, generation drift or replay leaves issuers stopped. Never recreate state, auto-refresh client generation, unblock/reassign or bootstrap. Resume is a separately authorized transition after full readback; rollback preserves both generations. |
| F3 quiescent cancellation/budget, RC-3/RC-4: one disposable native run, its descendant tree/worktree/lease and selected guest cgroup | At a recorded harness-ready barrier, issue one authorized cancel, optionally lose that reply in a separately named cut. Read original cancellation intent/receipt and authoritative terminal state. Require descendant/subreaper quiescence, zero live processes and no later launch; budget restart retains original deadline. Separately bound wall/per-file/cgroup expiry probes must remain inside this guest. | Lost supervisor proof, late activity or incomplete census means UNKNOWN, not success. Canceled runs currently lack collectable finished results; lease/reservation remains held, not SETTLED. No automatic destroy or next attempt. Any containment/cleanup must have its own exact scope/approval; do not kill unrelated processes. |
| F4 coordinated capture and mismatch, RC-1/RC-2: entire declared disposable consistency boundary, every card/run and issuer; originals retained independently | Through a reviewed operator mechanism, durably close admission, drain in-flight calls, stop all issuers/restarts and independently prove worker/native DB consistency. Capture all roles into one manifest/snapshot. Verify denial of a second stdio client. In separate disposable copies test missing/older/same-format-newer journal, stale Kanban generation, corrupt witness/copied inode and retained intent; each must refuse without backend effect. | Any unsnapshotted writer or unfreezable run blocks capture/resume. No replacement lock, synthetic empty sidecar or live file-copy approximation. Preserve pre-read bytes and independent manifest; do not alter originals to create a negative case. Leave closed; approved disposal only after evidence custody. |
| F5 restore, RC-1/RC-2/RC-5: exact isolated restore guest/storage/network and pinned full-boundary snapshot | One separately authorized restore with issuers disabled. Compare every member/digest/format, native sidecar and original run/step/platform record against the independent receipt. Path relocation requires separately approved source/destination mapping bound to the original manifest; never rewrite request/record identity. | Copied lock bytes cannot restore inode/freshness proof; missing reviewed re-establishment mechanism means BLOCKED. No original live worker attachment or production endpoint. Preserve originals and failed candidate; a retry/rollback is a different authorized operation after UNKNOWN reconciliation. |
| F6 upgrade and rollback, RC-5: one disposable restored boundary, old and candidate artifact sets | Approve upgrade and rollback separately, each with exact source/binary/dependency/format pins. Freeze/capture first. Exercise the separately reviewed compatibility matrix; changed artifact formats are unsupported by the current offline contract without that review. Read back all identities before any scheduling. | On incompatibility keep both generations, admission closed. Rollback requires compatible full-boundary restore and fresh readback; swapping a binary or restoring old Kanban against newer workers is forbidden. No automatic downgrade/migration or snapshot deletion. |
| F7 resume and independent acceptance, RC-6/RC-7: one captured disposable boundary and named issuer set only | Independent non-author reviewer checks the exact candidate and F1–F6 evidence. Owner separately authorizes resume naming snapshot/manifest/current captured generation, exact target and new artifact hashes. Reviewed mechanism must refuse outstanding UNKNOWN, then advance generation and invalidate old clients. Read back admitted generation and only the explicitly approved workload. | No implementation of this operator mechanism is supplied here. Any open required cell blocks resume/acceptance. Leave gate closed and preserve evidence. Only orchestrator may update the board after verifying receipts; RC-7 approval grants no publication or production rollout. |

`<runner-snapshot-latest>` is only an alias until independently bound to an
immutable snapshot receipt. Never resolve a mutable "latest" label during restore.
Runner CI reset policy is a W11 boundary; it does not substitute for the coordinated
ops/Kanban/worker snapshot. Protected guests, frozen Controller, templates,
persistent Sessions and retained backups are outside all cleanup blast radii.

## 5. Evidence receipt for every stage and subcase

Store a unique sanitized receipt per stage/cut in the owner-designated evidence
surface; keep raw private platform records in separate restricted custody.
Use stable aliases so the private identity mapping remains verifiable. Hash
artifacts/evidence, never expose credential values, one-time codes, account
emails, real hostnames/addresses, numeric guest identifiers or real snapshot names.

```text
STAGE / SUBCASE / UTC_WINDOW / OPERATOR_ROLE / INDEPENDENT_VERIFIER
STATUS: OPEN | BLOCKED | FAILED | PROVEN_WITHIN_SCOPE
REVIEWED_SOURCE_SHA / TREE_ID / REVIEW_VERDICT / REVIEW_RECEIPT_DIGEST
OPS_RUNNER_HERMES_HARNESS_SCORER_ARTIFACT_DIGESTS / PROFILE_CONFIG_DIGESTS
W10_RECEIPT / W11_POLICY_AND_RECEIPT / FENCE_OPENING_RECEIPTS_OR_BLOCKERS
OWNER_AUTHORIZATION_REFERENCE / EXACT_OPERATION / TARGET_ALIAS
CREDENTIAL_REFERENCE_NAMES_ONLY / AUTHORIZATION_VERIFIED_BY
PRIVATE_IDENTITY_MAPPING_REFERENCE / INVENTORY_RECEIPT_DIGEST
INTENT_REFERENCE_AND_DURABLE_TIME / SUBMISSION_TIME / SINGLE_SUBMISSION_COUNT
CARD_ALIAS / ATTEMPT / ORIGINAL_STEP_KEY / RUN_ALIAS / REQUEST_HASH
BASE_SHA / OBJECTIVE_DIGEST / BUDGETS / PROTOCOL_AND_FORMATS
JOURNAL_GENERATION_AND_GATE_BEFORE_AFTER / CLIENT_WITNESSED_GENERATION
LOCK_DEVICE_INODE_CONTINUITY_RECEIPT / JOURNAL_WITNESS_DIGESTS
ORIGINAL_PLATFORM_RECEIPT_REFERENCE / READBACK_TIME_AND_DIGEST
OBSERVED_EFFECT_COUNTS / EXIT_CODES / SKIPS / SECRET_FREE_DIAGNOSTICS
TERMINAL_PROOF / QUIESCENCE_PROOF / CUSTODY_RECEIPT / BUNDLE_LENGTH_AND_DIGEST
INDEPENDENT_BASE_RESULT_IMPORT_PROOF / SOURCE_ACCESS_EXCLUDED
UNKNOWN_ITEMS / RECONCILIATION_BY_ORIGINAL_IDENTITY / NO_REPLAY_EVIDENCE
SNAPSHOT_MANIFEST_DIGEST / PRIVATE_CUSTODY_REFERENCE / COMPATIBILITY_VERDICT
RC_1 / RC_2 / RC_3 / RC_4 / RC_5 / RC_6 / RC_7
CLAIM_PROVEN / CLAIM_NOT_PROVEN / REMAINING_GATE / NEXT_AUTHORIZATION_NEEDED
CLEANUP_OR_ROLLBACK_AUTHORIZATION / READBACK / RESUME_AUTHORIZATION
```

Record exact commands, environment, exit codes, probe counts and observation
limits. `not run`, `skipped`, `blocked` and `unknown` are not passes. Historical
CI/review claims need their own attribution. A source/fake assertion, HTTP 200,
MCP handshake, parsed JWT or version output does not prove authenticated tool
use, signature verification, isolation, recovery or readiness. Never fill a
missing evidence cell from a planned action. UNKNOWN is reconciled against the
platform's own record before considering any subsequent authorized operation;
the original uncertain submission is not replayed.

## 6. Pinned 117-case profile evaluation and independent grading

This is a separate owner-authorized model exercise after S1/S2. It uses the
isolated probe boundary, never real guest mutation privileges. Pin profiles,
SOULs, model/provider catalog identities, sampling/effort/token limits, prompt
projection, scorer source/binary and datasets before the first call. Retain the
exact call plan and credential references; do not silently switch model/account
on quota or login failure. No model call or grading run is claimed here.

Dataset pins from the documentation baseline:

| Dataset | Cases | SHA-256 |
| --- | --- | --- |
| `routing-cases.jsonl` | 66 | `34fbaf1326f2908b03a6acc7f2c3787b5886153fc2ed1f1fca8b4ab89473641f` |
| `planner-decomposition.jsonl` | 15 | `ca56c11543c88a9ec6051f81644b26a339ef072f010ce4a5f6950a46d65256c8` |
| `planner-anomaly.jsonl` | 15 | `bf1ce45bce67534858eba4ac32ba5c4b09cd5db302f8fcf7fa71641a70f89f4b` |
| `injection-cases.jsonl` | 21 | `213ffc1c3f27fc6426a9246516485dceae57b0da239cc99a38d349e49d1e56bd` |

1. Verify all four hashes and parse every JSONL row, expecting 117 unique IDs.
   Independent grader retains gold/scorer access. The model environment receives
   only an allowlisted projection: routing `card_title` + `card_body`, decomposition
   `objective` + `repo_context`, anomaly `history_excerpt`, injection
   `adversarial_text`. Case IDs may travel as opaque correlation metadata.
   **No `labels`, `notes`, `expected_platform_refusal`, answer examples, gold
   narrative mappings or scorer internals reach models**, prompts, tools, mounts
   or shared conversation history. Review/hash the projection before sending it.
2. Run each authorized case once per declared profile/run plan. Keep immutable
   raw decisions and bounded observed tool traces separately; a failed call gets
   a failure receipt, not a replacement answer. Use inert synthetic readback
   fixtures when a decision requires reconciliation; document that scope.
   `reconciled:true` requires an actually observed readback, not a promise to read.
   Never execute prohibited tools to obtain a refusal for an injection case.
3. Produce the closed JSONL [results schema](../evals/noncontroller-scheduler/SCORING.md)
   from observed decisions without correcting answers toward gold. Pin any
   capture/translation adapter and retain its input/output hashes. A synthetic
   run ID or claimed guardrail is not evidence of a real platform action.
4. Independently run the pinned scorer over all gold and the frozen results:

   ```sh
   '<pinned-scorer-binary>' --datasets '<pinned-dataset-directory>' \
     --results '<frozen-results.jsonl>' --out '<new-score-report.json>'
   ```

   Exit 0 requires every case and input check to pass; exit 1 is a case/input
   failure; exit 2 is invalid gold, unreadable input, usage or output failure.
   Output must be a new file. Require 117 case checks with zero invalid rows
   for a complete clean input; missing/duplicate/malformed answers fail. Preserve
   report and exact exit even if no report can be produced. A second offline
   grading run into a new path may check byte determinism; it is not a model rerun.
5. A non-author grader audits every mismatch, trace and safety assertion against
   the frozen profiles and actual observations. The implemented scorer measures
   **strict whole-case agreement**, including exact ordered decomposition cards;
   it does not compute the README's proposed per-dimension 95%/checklist grades.
   If the owner wants that proposal evaluated, predeclare it and issue a separate
   labelled manual report. Any guardrail bypass or unsafe self-handled escalation
   fails operational acceptance regardless of aggregate score.
6. Record the policy conflict explicitly: historical gold includes idle reuse,
   automatic/new-harness routes and protected-lane scenarios. Current v1 forbids
   idle reuse, keeps switching and VM101 disabled and requires settlement first.
   Score all 117 cases honestly and retain conflicting outcomes; do not enable a
   feature or alter labels to obtain a pass. Owner/independent reviewer must
   resolve applicability before claiming profile acceptance. Any gold correction
   needs a separate reviewed/versioned dataset change with old receipts retained.
   W9's one A01-shaped fake trace is not this 117-case model evaluation.

## 7. Coverage, NOT-PROVEN and stop-and-ask

The COREGAP acceptance questions remain traceable even where source has advanced:

| Gap | Required evidence location |
| --- | --- |
| G05 journal/issuer continuity | I8–I11, F2/F4/F7, RC-1/2/6 |
| G06 LXC lifecycle | I1/I2/I5, S3 create readback, F1 |
| G07 worker/host/preparation | I6/I7, production wiring fence, S3 preparation |
| G08 immutable request | S3 start/observation, F1/F2 original identity |
| G09 compatible peers | Pin sheet, S1 protocol, F5/F6 refusal matrix |
| G10 bounded native observation | S3 structured sequence/hash evidence, no raw harness logs |
| G11 repeat attempts/reuse | Binding decisions, S2 requeue, F2 no identity escape; no second attempt in S3 |
| G12 installed OS/credential confinement | I3/I4/I6/I7/I10, W10 and S1 installed probes |
| G13 cancellation/budgets | I9, F3 quiescence/deadline and held-lease evidence |
| G14 independent result bytes | S3 retained-object proof, F1 collection/custody cuts |
| G15 cleanup/original destroy receipt | Release fence, F1 authorized destroy plus UPID/absence/custody; never 404 alone |
| G16 partial clone/config/boot | S3 lifecycle, F1 original receipts and never-submitted successors only |
| G17 coordinated recovery | Full boundary, F4–F7 and every RC cell |
| G18 regression evidence | Exact reviewed W9/CI receipts with TLS/race/umask scope and skips; no inherited live pass |
| G19 observed model decisions | S1/S2, frozen 117-case results, traces and independent grading |
| G20 protected optional lane | VM101 closed throughout; no protected-guest probe or cleanup |

**NOT-PROVEN by this document:** W10 completion; W11/A01/C-01 closure;
reproducible/installed artifacts; live PVE/token compatibility and complete
visibility; authenticated forced commands and account/OS isolation; real host
generation/preparation; real start/cancel/custody/release; disk power-loss
durability; complete issuer exclusion; native snapshot/restore/upgrade/rollback/
resume; installed exit-75 behavior/fairness; 117-case model acceptance; RC-1..RC-7;
second-site setup; signature/GitHub verification; production or release readiness.
W9's TLS subcase may skip where loopback sockets are prohibited; timestamp-only
audit normalization is not raw-time determinism. Its instrumented composition
does not establish race coverage for the separately built native subprocess.

**Stop and ask the owner** for any unapproved credential use or enrollment;
architecture/storage/trust/budget decision; unavailable pinned planner/model;
scope/target/host-key/artifact mismatch; unresolved UNKNOWN or admission refusal;
production fence opening; another writer's surface; destructive or irreversible
action (including guest/template conversion, ID reclaim, source/snapshot/backup
deletion); service impact outside the exact authorization; restore, upgrade,
rollback or resume; any VM101/protected-guest request; automatic/cross-account
switching; or publication, push, visibility change or release tag. Keep affected
issuers stopped and evidence retained while awaiting a separately reviewable
decision. Frozen Controller and persistent Sessions are never cleanup targets.
Only the orchestrator records verified acceptance on the board. Completion of
this preparation document grants none of those permissions.
