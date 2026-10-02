# P28 Task 4 — new-clone bootstrap feasibility

Status: **bootstrap without Codex account auth passed; approved inherited-credential paths cleaned; production readiness remains gated**. The sanitation addendum below supersedes the original retained-secret stop gate for the exact approved targets, not for the entire image.
Date: 2026-10-01 (client Asia/Taipei). Baseline: `codex-homelab-v3`, `ab722e0`.

## Approved scope and actual boundary

The user confirmed a new clone for independent SSH identity and verified Codex installation. Existing LXC4000, frozen templates, worker/controller services, Windows private keys and Codex account credentials were outside the mutation scope. No destructive cleanup was performed.

Stateful PVE clone/config/start/console requests used the independent `codex-sessions@pve!session-v1` token, read only in remote process memory from LXC210's existing private environment file. TLS verified the PVE CA and certificate hostname. Root SSH to PVE was used to launch diagnostic helpers, inspect host isolation, and stage an already-approved binary; it was **not** substituted for API permission checks. This is not yet production Controller-process bootstrap integration.

```text
PVE diagnostic helper → restricted Session-token HTTPS / console → new LXC4001
                                        │ non-secret public host key
                                        ▼
LXC210: per-instance client private key + pinned known_hosts
    → strict SSH → LXC4001 → Codex CLI / App Server stdio
```

This is a fixed-target, operator-authorized spike, not a public arbitrary-command API, deployed bootstrap service, Store-bound runtime or second capacity allocator.

## Verified matrix

| Check | Observed result |
| --- | --- |
| Global VMID gate | 4001 was free before exactly one clone POST; PVE later correctly reported it occupied |
| Clone authority | Session token clone task completed `OK`, source 3900, full clone, destination pool `codex-sessions` |
| Root disk | `local:4001/vm-4001-disk-0.raw,size=16G` on SSD |
| Workspace | `pool:subvol-4001-disk-0,mp=/workspace,size=8G`; guest reports ZFS |
| Initial isolation | `link_down=1`, host `veth4001i0` DOWN without bridge membership; PVE guest netin/netout both zero while fenced |
| Identity | UID 0; actual hostname `codex-session-4001-bootstrap`; privileged clone; `onboot=0` |
| Worker startup | Template contained enabled `k3s-agent`; only the clone's service was disabled, stopped and masked before networking |
| New SSH host identity | New ed25519 key selected as the sole effective sshd host key; public identity retrieved through authenticated console before networking |
| Client identity | Fresh per-instance ed25519 private key generated and retained only on LXC210, root/0600; only public key installed in guest |
| Pin order | `known_hosts` written on LXC210 before link enabled; no TOFU or `accept-new` |
| Strict SSH | LXC210 → 4001 succeeded with explicit identity, `StrictHostKeyChecking=yes`, `IdentitiesOnly=yes`, `-F /dev/null` and per-instance HostKeyAlias |
| Negative pin check | Unknown alias with the same pin file failed with exit 255 / host-key verification error; actual mismatched-key and reboot tests remain unperformed |
| IP discovery | Session-token `/interfaces` API found DHCP `192.0.2.91`; this address is a snapshot, not a static allocation |
| Codex | `codex-cli 0.155.0`; installed binary SHA-256 below matched source, transport staging and installed guest |
| App Server | Through LXC210 pinned SSH, matching `initialize` response, then `initialized`, `account/read`, and empty `thread/list`; stdin remained open through responses |
| Authentication | `account` was null; no `/root/.codex/auth.json`; no login or model turn |
| Process shutdown | App Server closed after probe; final guest process inspection found no remaining `codex` process |
| Existing state | Template3900 and diagnostic4000 config hashes unchanged; no production Controller binary deployment/restart, ACL broadening, Session API or routing enablement |

Codex binary:

```text
660e159a49e823ac8e5986cb238f73158ce4b957d40d9292f8de90862644b501
```

Source was only the existing LXC3006 binary at `/opt/codex-0.155.0-v3-install-20260920-final2/vendor/x86_64-unknown-linux-musl/bin/codex`, whose expected digest was already recorded in `p22-p25-runtime-2026-09-22.md`. No auth/config/home was copied. This proves integrity against the approved existing artifact, not fresh independent vendor signature verification. Other bundled tools and real coding execution remain untested in this clone.

Final sanitized App Server result:

```json
{"vmid":4001,"version":"0.155.0","appserver_initialize":true,"account_authenticated":false,"history_empty":true,"healthy_after_rpc":true,"installed_sha256":"660e159a49e823ac8e5986cb238f73158ce4b957d40d9292f8de90862644b501"}
```

## Failures and safe reconciliation

1. Clone completed successfully, but the first helper's exact description check rejected PVE's appended newline. Read-only config/task checks established ownership and stopped state. A separate guarded configure step continued from that checkpoint; clone was not replayed.
2. The first read-only console inspection timed out. A subsequent bounded read-only probe returned complete UID/hostname/service/network evidence. The original transient cause is **unresolved**; do not label it fixed or infer safe mutation retries from this result.
3. Identity setup generated new keys, stopped/masked worker service and stopped SSH, then `sshd -t` failed because stopping the service removed `/run/sshd`. Read-only inspection established exactly those completed effects while the NIC stayed fenced. A distinct `finish-identity` operation checked the existing key and authorized public key, created the missing runtime directory, validated/started sshd and pinned its public identity. Key rotation/client-key generation were not replayed.
4. Independent review found Python `assert` safety gates inappropriate for production. Later console/SSH/App Server drivers explicitly reject optimized Python, but this is a diagnostic mitigation, **not** a production-grade guard implementation. Early clone/config helpers were invoked without optimization and need unconditional typed checks before reuse.

## Credential-isolation stop gate

The clone has no Codex account credentials, but it is **not infrastructure-secret-free**. A metadata-only inspection found `/etc/systemd/system/k3s-agent.service.env` with field names `K3S_TOKEN` and `K3S_URL`; no values were printed. A subsequent path-only inventory also found `/etc/rancher/node/password` and inherited private keys/kubeconfigs under `/var/lib/rancher/k3s/agent`, including kubelet, kube-proxy and k3s-controller material. `/root/.kube` was absent. Masking the service prevents joining K3s but does not remove those secrets from a future full-access agent's filesystem. The initial path listing was bounded and truncated among container image files; it is not an exhaustive whole-image credential audit.

Inherited SSH host private keys remain in the cloned filesystem and the root-only SSH backup. They are not the keys served by sshd or used for trusted connections, but they must not be exposed to a real Session agent. No credential/private-key deletion or overwrite cleanup is authorized by this spike; retained backups cannot be treated as sanitized just because they are root-only inside a privileged full-access guest.

**Do not inject account auth, submit a model turn, expose this guest as a Session, or promote READY until an exact credential inventory and authorized clone-only sanitization have passed.** A production path must sanitize all inherited worker secrets/shared private keys before account use, or use a separately approved clean immutable Session image; frozen templates remain untouched. Do not assume the environment file is the only inherited secret.

Task 4 also still needs reviewed/tested production bootstrap integration, post-restart pin verification, mismatch-key rejection, account/epoch identity readiness, and the full persistent lifecycle/replacement/reconciliation gate. Task 5 live authenticated acceptance is not passed. `CheckReady` remains fail-closed; Session API remains unavailable; automatic failover/failback remains disabled.

## Retained state and recovery evidence

LXC4001 is running, DHCP, in `codex-sessions`, `onboot=0`, SSH active, k3s-agent masked, no Codex account auth or active App Server. It is retained as a diagnostic spike, not a ready Session. Do not recreate or delete it automatically.

- PVE source/clone config backups: `/var/tmp/p28-bootstrap-4001-kxxb57vj`, `/var/tmp/p28-bootstrap-4001-config-ckfg8v42` (root-only).
- Guest original SSH configuration/private keys and moved worker unit: `/root/p28-bootstrap-4001-backup` (root-only, sensitive).
- Controller-side per-instance identity/pin and staged binary: `/var/lib/codex-controller/session-bootstrap-spikes/4001-20261001` (root-only, sensitive private key retained).
- PVE binary staging: `/var/tmp/p28-codex-4001-eb7irmwb`.
- Helpers are retained at their distinct `/var/tmp/*4001*20261001*` paths; the final fixed console binary is `/var/tmp/console-4001-finish-20261001`, SHA-256 `f229ddea3f25debf413e65533c02ba69709c96d7809af248d8024a05e66418af`.
- Existing template3900 config SHA-256: `bafe51301f727e8308fd27c9b02ee71629b8c008f263944bccd0000553edc316`.
- Existing4000 config SHA-256: `48845fa1220a52d51b75b704f46f0b3879e12b978377863ca24718a8ef8b8a56`.

Cleanup requires a non-destructive exact-target inventory and immediately prior explicit confirmation. None of these directories, keys, volumes or guests was deleted.

## Source regression

Fresh `go test ./internal/sessionruntime ./internal/codexsession -count=1` and `git diff --check` passed. Go emitted the existing Windows telemetry-cache permission warning but exited zero. No production source was changed; scratch diagnostics are not shipped code. The three pre-existing tracked Windows Session UI modifications were preserved.

## Approved clone-only sanitation — 2026-10-01

The user explicitly confirmed the proposed backup and deletion. A fresh non-destructive preview verified ownership of running LXC4001, all ten targets existed without root symlinks, and no target contained a live mount. The fixed-target helper used unconditional guards, required the clone hostname/pool/rootfs/workspace metadata, no Codex/k3s process or account auth, and masked k3s-agent. It was not a production bootstrap adapter.

Before deletion, all ten targets were streamed directly from guest tar to a PVE-host backup; private material never passed through Windows or stdout. The PVE directory is `/var/tmp/p28-sanitize-4001-svgxne67` (root/0700); `inherited-sensitive-state.tar` and `manifest.json` are root/0600. The tar metadata was parsed, all approved roots were present, and every archive member was within those roots (34,227 members). Backup SHA-256:

```text
5ee1e906b4f6d6c72340197b180c0a0e645a20918336d6c6576813f7e19cb010
```

Deleted **only inside LXC4001**, after that backup:

- `/etc/rancher`
- `/var/lib/rancher/k3s`
- `/etc/systemd/system/k3s-agent.service.env`
- `/root/p28-bootstrap-4001-backup`
- `/etc/ssh/ssh_host_rsa_key` and `/etc/ssh/ssh_host_rsa_key.pub`
- `/etc/ssh/ssh_host_ecdsa_key` and `/etc/ssh/ssh_host_ecdsa_key.pub`
- `/etc/ssh/ssh_host_ed25519_key` and `/etc/ssh/ssh_host_ed25519_key.pub`

Postconditions verified every exact target absent, new P28 host key/private and public files, sshd drop-in, authorized client public key, and Codex binary byte-identical; `/workspace` device/inode unchanged; sshd config valid and SSH active; no account auth file. PVE configs for3900,4000,4001 remained byte-identical. No guest/volume was destroyed, no frozen template or other guest file was cleaned, and the original controller identity/pin on210 was untouched. The removed material can be recovered from the sensitive PVE backup; archive extraction/restoration was **not** rehearsed and must be separately authorized, not automatic.

Fresh post-cleanup verification through LXC210 passed pinned SSH and missing-pin rejection, plus App Server initialize/initialized, `account=null`, empty thread history and healthy RPC transport with the same Codex hash. No login or model request was performed. The prior guest-local SSH/worker backup path in the retained-state section is now absent; its contents are recoverable only from the external archive. Earlier “no cleanup authorized” statements describe the pre-confirmation checkpoint, not current authorization/state.

A separate real **mismatched-key** probe also passed: it read only the old PUBLIC ed25519 key from the external archive, wrote an exclusive independent `known_hosts.mismatch-probe-20261001` fixture on210, and required SSH exit255 plus host-identification-changed and verification-failed errors. The correct pin/client identity was untouched and no command executed through the rejected connection. This supersedes the earlier unperformed mismatched-key gate; reboot/pin-persistence remains unverified. The public-only fixture is retained, not silently deleted. External backup readback verified directory root/0700, archive root/0600 and archive size2,678,947,840 bytes.

This resolves the **known exact inherited-secret paths**, not a forensic whole-image credential audit or logical erasure of deleted disk blocks. The PVE backup deliberately contains secrets and is kept outside the future Session filesystem; do not copy it back to the agent guest or browser. Full image provenance/sanitation and reviewed production bootstrap/readiness integration still need validation before real account use. Task4 lifecycle and Task5 authenticated acceptance remain open; no READY promotion, Session API or automatic routing was enabled.

## Diagnostic reboot and source account baseline — 2026-10-01

One Session-token reboot of exact diagnostic LXC4001 was submitted only after ownership/configuration, no pending changes, no account/Codex process, masked k3s, sanitation and pin/key/workspace preflight. An exclusive intent was persisted before submission under external root-private `/var/tmp/p28-reboot-4001-095vjf_y`; intent was never reused to retry the mutation. A changed guest startup was observed (LXC boot IDs can be host-shared). Postconditions verified unchanged guest/client keys, Controller known_hosts pin, workspace device/inode, and PVE configurations for3900/4000/4001.

After restart, LXC210 strict pinned SSH and missing-pin rejection passed. Codex0.155.0 App Server initialize, account-null, empty thread history and healthy RPC passed again with the recorded binary hash. No production Controller restart, account login or model turn occurred. This closes diagnostic reboot/pin persistence, not production bootstrap or authenticated restart acceptance. Sensitive snapshots remain outside the guest and are not copied into this repository.

The user selected LXC3006's currently logged-in account as Codex A. A bounded Linux App Server `account/read` with `refreshToken=false` reported `type=chatgpt`, `planType=plus`, and fields `email/planType/type`. Raw email and token values were neither printed nor persisted here; no credentials were copied. This is a source-only cached identity baseline, not proof of current model entitlement, stable workspace/account-ID matching, or authentication in4001. Codex B remains unused.

## Publication checkpoint

Read-only GitHub inspection found `origin/codex-homelab-v3` at `331d587da07e27027bbea52c08043bbd65fb384b`; local baseline1888bf1 was144 commits ahead, spanning286 files. No push occurred. A value-redacted heuristic scan across those144 commits found no matching candidate paths after correcting a false-positive `sk-` substring pattern. It is not a standard secret scanner or publication clearance: encoded/binary secrets and the complete publication scope still require review. No release tag is justified by this probe.

## Reviewed durable bootstrap source slice

Store migrations9–11 originally added generation-bound seven-stage checkpoints. Migration12 adds the separate image-backup stage, bringing the current ordered bootstrap to eight stages. Only a fresh atomic claim permits Apply; existing INTENT/UNKNOWN can only be observed, never replayed. Evidence is a lowercase SHA256 digest only, empty until completion. Database constraints/triggers reject noncomplete evidence and completed-row changes, including SQLite `INSERT OR REPLACE` with recursive triggers default/OFF/ON. Repeated Begin returns existing checkpoints without new authority.

The injected coordinator keeps each guest action separate from read-only reconciliation. Optional Manager integration invokes Ensure only for newly created fenced guests; resume/reconcile require existing checkpoints and never bootstrap missing phases. Runtime/account `CheckReady` remains mandatory. Canceled bootstrap uses a bounded uncanceled context only to persist the ambiguous binding; it cannot continue guest actions. A storage failure can still leave a stage INTENT rather than UNKNOWN, which remains ambiguous and cannot authorize replay. No real production driver or account provisioning was implemented in this slice, and no existing database or service was migrated/deployed.

Independent review identified and then cleared the evidence/REPLACE blockers. Fresh main `go test ./... -count=1`, `go vet ./...`, and `git diff --check` passed. Go's telemetry upload-token permission warning did not affect exit status. Frozen Linux suites ran in the existing isolated temporary directory after SCP completed and both hashes matched; each full suite passed `-test.count=3`:

| Linux test | SHA256 |
| --- | --- |
| Store | `dcd3db1c08d8c19450396c99207ef9eb142453518411f0b6dd430381983d422d` |
| Session runtime | `d05d105d421cb6f29a03ef1e654354a79dd7d7ace877172eacee624f4c646c1b` |

Artifacts remain under `/var/tmp/p28-console-regression.95l0Hq/`. These tests use isolated SQLite databases and mock transports, not production guest operations. An initial remote command failed Python parsing because of PowerShell quoting; it executed neither tests nor file changes. The corrected stdin script succeeded. Expected negative TLS fixture warnings occurred without test failure. Race detection remains unverified because this environment has cgo disabled.

## SSH material and App Server transport source validation

The frozen SSH material Linux binary SHA256 `3502a0ee2cf8b931f3d021253d2d65a8bcbcc5c70a9c9c942ff512c69ed0f995` passed all `TestSSHMaterial` tests on PVE. This includes valid host-pin substitution rejection, private/public/manifest tampering, symlinks, writable ancestors, generation continuity, failed keygen without retry, and partial pin rejection. The upload had mode0644 rather than executable; a separate mode0700 execution copy retained identical bytes. No guest or production service was modified.

Material fixes add parent-directory fsync before keygen, current-UID/root ownership and non-sticky writable ancestor rejection, an exclusive pin digest, and post-write pin readback. Trusted console provenance and network ordering remain production-driver responsibilities; this library alone cannot prove them.

Pinned SSH transport Linux binary SHA256 `e6db39be5d915dffaf98acf9580f4336dc2450d245c688e37abf965e11cd8118` passed the command-validation, POSIX path checks and fake SSH subprocess lifecycle tests. Explicit identity/pin/alias, no agent/password/forwarding, sanitized environment and EOF shutdown are covered. Windows package tests and vet passed; a subsequent full `go test ./... -count=1` and `go vet ./...` also passed. The existing Go telemetry permission warning remains unrelated to test exit status. Real production driver integration, account readiness and A/B isolation are still open.

Read-only live reinspection found the existing8007 proxy and192.0.2.187:8006 upstream each returning HTTP200. The proxy unit already names that upstream, and the PVE allowlist includes the host address. Historical screenshot worker IDs3011–3026 were absent except the retained stopped legacy template3013. No cleanup or proxy change was performed. The first K3s inventory command used an unavailable `kubectl` entry and suppressed its diagnostics; its empty output is not proof of an empty cluster and requires a corrected `k3s kubectl` check.

The next source prerequisite is `VerifyBootstrapIsolation`: one read-only configuration snapshot validates generation ownership, SSD root, HDD workspace, console mode, default-zero startup/privilege fields and every NIC's DHCP/fence options. It returns a digest of selected non-secret fields. It does not establish packet-level fencing or authorize future mutations. Focused source tests and vet pass. Frozen Linux binary SHA256 `6a452c482546108a869e5abfa26956b4d6f517dbd99a7eb3dff7a0da44f143c1` passed `TestBootstrapIsolation` and `TestSSHMaterial` after completed-transfer hash verification. Independent review approved this config-level prerequisite. Fresh combined full Go tests and vet pass after the Linux-only SSH launch restriction. Production READY, Session API, account use and automatic switching remain gated.

Independent SSH review cleared the Linux material/transport slice, with one important finding about unsupported Windows launch. `StartSSHAppServerProcess` now rejects non-Linux hosts before starting any process; a Windows regression test passes and the scoped rereview approves this restriction. Portable command-construction tests do not claim Windows runtime/ACL support.

Corrected live `k3s kubectl` inventory shows3006 and the control node Ready, plus an old NotReady3017 Node whose LXC is absent. Historical completed/failed Jobs and two old P13 Jobs reporting Running remain. These are observations requiring Controller/Pod reconciliation, not authority to delete or replay work. LXC4001 remains running. No Node/Job mutation was performed.

## Diagnostic image audit continuation

Fresh metadata-only inspection of4001 found no account auth file, K3s/rancher credentials, root cloud credential directories, Git credential file or netrc at the previously enumerated paths. `k3s-agent` remains masked and SSH active. Root SSH contains only the authorized public key file. A bounded private-key-header path scan across `/etc`, `/root`, `/home`, `/opt`, `/usr/local` and `/var/lib` found the served per-instance P28 host key and `/etc/ssl/private/ssl-cert-snakeoil.key`; no private key contents were emitted. The default TLS key's provenance/reuse remains unresolved. This scan does not detect arbitrary binary/encrypted stores or credentials outside those paths and is not whole-image clearance.

Effective sshd uses `/etc/ssh/ssh_host_p28_ed25519_key` with password authentication disabled. The public path is `/etc/ssh/ssh_host_p28_ed25519_key.pub`; production console probes will use this existing spelling. `/root/.codex` contains runtime databases and an installation ID created by the earlier diagnostic App Server probes. No model turn or account login was performed in this continuation.

The live PVE configuration-update schema explicitly supports a SHA1 `digest` precondition to reject concurrent configuration changes. The production network-enable adapter should use this together with fresh ownership/fencing checks and readback; a prior isolation digest alone does not authorize enabling a NIC.

`bootstrapNetworkEnableForm` now constructs that compare-and-set patch without issuing any requests: a valid40-character lowercase SHA1 digest is mandatory, every NIC must already be fenced/DHCP with unique options, and the patch preserves all NIC parameters except setting `link_down=0`. Focused rejection/preservation tests, the Session runtime suite and vet pass. It remains an unconnected helper; production must enforce durable completed sanitation/host-pin prerequisites and readback around a single mutation.

Further live Pod inspection establishes that the old P13 Jobs' actual Pods are Pending on3006, rather than executing model work. The absent-guest3017 Node retains `wrangler.cattle.io/node` finalizer and only standard node labels. Controller `/v1/health` returned `status=ok`. This narrows the stale-resource investigation but does not close cleanup/reconciliation acceptance or authorize deletion.

## Reviewed fenced console host-key probe

`ProbeBootstrapHostKey` now performs a fixed authenticated console read of `/etc/ssh/ssh_host_p28_ed25519_key.pub`. It requires the owned generation to be running and config-fenced, validates root/Linux/bound hostname, bounds terminal output/time, redacts transport errors and rejects changed selected isolation fields before returning. This is a read-only observation, not a bootstrap mutation or readiness check.

A live metadata-only check found three fields in4001's public-key file. The parser therefore canonicalizes a standard optional comment to the two-field Ed25519 public key while rejecting controls, authorized-key options, malformed blobs and multiple output lines. Independent static rereview approved compliance and quality after full-line control rejection was verified.

Fresh full `go test ./... -count=1`, `go vet ./...` and tracked diff checks pass on the final source. The nonfatal Windows Go telemetry permission warning persists. Final frozen Linux mock-test binary SHA256 `81dd2787777dbc9c80f1848f795ea6e9b283a56bd896024d94e8196f65d432b9` at `/var/tmp/p28-console-regression.95l0Hq/p28-hostkey-console-final-20261001.test` passed all `TestProbeBootstrapHostKey|TestBootstrapHostKey` cases three times after completed-transfer hash verification. An earlier frozen snapshot also passed, but lacked the final controls/multiple-line cases and is not the final acceptance artifact.

These tests do not exercise the new probe against a production-owned guest. Diagnostic4001 has a different ownership/hostname and must not be silently adopted or modified to make it pass. Production driver, sanitation policy/provenance, authenticated accountA Session and Task4/5 acceptance remain open; no account transfer, READY promotion, service deployment or push occurred.

### Default TLS identity provenance

Read-only `debugfs` access to stopped template3900's resolved raw disk and public certificate fingerprint comparison confirms4001 inherited the same default snakeoil certificate. A Linux-only private-file digest equality check further returned `snakeoil_private_key_template_clone_match=true`; neither key contents nor digests left the host. The template was not mounted writable or changed. This establishes shared default TLS private identity at `/etc/ssl/private/ssl-cert-snakeoil.key`, not use of that identity by SSH. Current SSH explicitly uses the new per-instance P28 Ed25519 key.

The clone sanitation policy must address this default TLS identity before account provisioning. Prior approval removed ten other precise4001 paths and does not authorize removing this additional private key/certificate. No cleanup was performed; an external scoped backup and immediate precise confirmation are required before a live destructive step. Source integration can continue while this live image gate remains open.

## HostPin stage integration prerequisite

The private `bootstrapHostPinStage` connects a fresh fenced console observation to exclusive generation-bound pin creation and bounded strict pin readback. It never prepares or rotates SSH material. Observe compares existing material to the current console public key and cannot create, repair or replace a missing/partial/mismatched pin. Evidence is a deterministic non-secret SHA256 bound to runtime ID, Session, epoch, generation, VMID, material alias, observed public key and selected isolation proof. The future production driver must invoke Apply only after a fresh durable HostPin claim; this private adapter does not enforce a Store claim itself and is not wired into Controller startup.

Independent static review approved this bounded stage. Fresh full Go tests/vet pass; Windows fixture-backed HostPin tests skip explicitly and do not establish Linux runtime behavior. Final frozen Linux SHA256 `192d616060dd4d85b86294398a70d8df3ba4314ab1659ce0493f0660e99406a1` at `/var/tmp/p28-console-regression.95l0Hq/p28-hostpin-final-20261001.test` passed combined HostPin/console/material tests three times after completed-upload checksum verification. A second post-report local build produced the same SHA256, confirming the tested source snapshot. Tests use real isolated Linux material/keygen and mocked PVE console, never account credentials or real guest mutations.

A transient in-progress source snapshot initially failed compilation because Apply returned Observe's three-value shape; the implementer corrected it before final verification. Initial Linux snapshot passed but lacked the final partial-pin cases. Neither result substitutes for the final frozen acceptance artifact. Task4 remains open: guest identity installation, approved image sanitation, digest-guarded network release, artifact verification, transport/readiness and real generation-bound restart integration are not yet connected as a complete production driver. No live cleanup, deployment, account injection, READY, API enablement or publication occurred.

## Approved clone-only default TLS cleanup

The user confirmed backup and removal of exactly4001's `/etc/ssl/private/ssl-cert-snakeoil.key` and `/etc/ssl/certs/ssl-cert-snakeoil.pem`. A fixed-target Bash helper checked running guest identity/description, exact root/workspace volumes, no additional PVE mount points, non-symlink ancestors and targets, no mounted targets, no account auth/Codex/K3s process, and the effective independent P28 SSH host identity. It backed up the two regular files directly to the Proxmox host and compared each archived entry to the source before either unlink. No private contents or individual key hashes left the host.

External backup: `/var/tmp/p28-tls-sanitize-4001.Cb0mKg` root/0700, `inherited-tls.tar` root/0600, 10,240 bytes; archive SHA256 `bf7ff118c74da0c8b186369e877006730b4091cbeea884694f5f18d412242fdb`. Durable intent records INTENT, APPLY_ONCE, COMPLETE. The uploaded checked helper SHA256 is `358c212dca933a2a2fcb72183d9ea7571bf43fd631844318d06966ae23669aab`; syntax and uploaded hash were verified before execution. The earlier unexecuted helper remains preserved.

Both exact files are absent. Per-instance SSH private/public keys, authorized client key, Codex binary, sshd config/drop-ins, workspace device/inode and3900/4000/4001 PVE config hashes remained unchanged. sshd config validation and active SSH passed. Fresh inspected verify-only helpers through210 also passed pinned SSH/missing-pin rejection and App Server initialize, account-null, empty history and healthy RPC with Codex0.155.0 SHA256 `660e159a49e823ac8e5986cb238f73158ce4b957d40d9292f8de90862644b501`. No network/install action, authentication, model request, template change, guest/volume destruction or production deployment occurred.

This closes the additional exact default-TLS cleanup gate for diagnostic4001 only. Backup restoration was not rehearsed and requires separate authorization. Deleted disk blocks are not proven physically erased; future clones from3900 still inherit the default TLS identity and need their own approved sanitation path. The complete production bootstrap/identity/account lifecycle gates remain open.

## Console backup stream prerequisite

Read-only Session role inspection confirms the Session token lacks `VM.Backup`; storage grants cover local/pool, not the backup datastore. Production sanitation must not implicitly acquire host-root SSH or widen those grants. A private bounded base64 stream decoder is being prepared for a future fixed-command restricted-console export. It validates canonical encoding, markers, bounded preamble/line/decoded bytes, writer success and a streaming SHA256 without collecting the archive in memory. Failure returns no success digest and redacts upstream/writer details; partial destinations require quarantine, not replay. This parser does not establish tar semantics, fsync, provenance or deletion authority.

Test-first compile failure established the missing decoder, followed by passing decoder tests (three runs), full `go test ./... -count=1` and `go vet ./...`. The existing nonfatal Go telemetry access warning remains. Frozen Linux artifact SHA256 `f11d288e08db9879d46084ee557401882c1c6f5159c9bfce09a6f976371f06bd` at `/var/tmp/p28-console-regression.95l0Hq/p28-archive-stream-20261001.test` passed decoder tests three times after completed upload and matching checksum. Initial execution lacked the executable bit; applying root-only0700 to that exact test artifact resolved it. An initial upload safety rejection was resolved by verifying the configured tailnet destination with strict SSH host-key checking and root0700 test-directory metadata, not by bypassing the rejection.

Independent parser review found a base64-only end-marker collision that could truncate a payload. A behavioral regression failed before the fix; markers now require an underscore outside the standard base64 alphabet. Scoped rereview approved the fix. Final frozen Linux decoder artifact SHA256 `c6c52a77eee2d67784a1bfdefe8b2c4c9b09e805b8769a9f04784fc309565ed3` at `/var/tmp/p28-console-regression.95l0Hq/p28-archive-stream-final-20261001.test` passed all decoder tests three times after completed upload/hash verification. The earlier artifact is retained but does not establish collision coverage. A subsequent combined test run overlapped the tar validator's test-first policy transition and failed compilation; it is not a passing final regression. Re-run after that writer completes.

Separately delegated tar-content validation remains pending at this checkpoint. No console archive export, sanitation, new credential injection, Controller deployment or production READY occurred.

### TLS archive semantic validation checkpoint

The private validator now has an explicit TLS-only policy: both exact relative snakeoil key/certificate paths must occur once as regular files. Unknown policies, other paths, traversal, links/devices/directories, missing roots, oversized input and appended nonzero payload are rejected without extraction or member-content logging. Historical diagnostic cleanup roots are not a generic production policy.

Main review corrected fixture duplication that masked type validation. Missing end-block regressions exposed `archive/tar` accepting EOF without the required trailer. Because `Next` also hides PAX/GNU metadata, final validation additionally checks the actual last1024 zero bytes and limits the EOF read to the normal padding-plus-two-block range. An initially invalid metadata fixture failed inside `tar.Writer`, not the validator, and was not counted as behavioral regression evidence. Final fixtures use generated metadata; an independent manually checksummed GNU-header fixture checks the same boundary.

The decoder/validator integration tests distinguish transport success from valid archive success: malformed tar or appended content is rejected even when Base64 framing and hash complete. Exact five-file tests ran three times and vet passed; frozen Linux artifact SHA256 `269238db9ee663410d99941685d02f983abee700e594c5cf8c24e9f7a1fd3cd3` at `/var/tmp/p28-console-regression.95l0Hq/p28-archive-pipeline-final-20261001.test` passed the complete isolated parser/validator/integration suite three times after completed transfer and matching hash. The earlier full-package snapshot passed, but final full-package testing is pending the concurrently owned console export implementation; its test-first intermediate state is not a buildable final artifact. Independent semantic review remains pending here.

Final independent review then identified slash-suffixed regular-file aliases. The validator rejects these before exact-path matching. A valid manually checksummed USTAR fixture, with the baseline key omitted, failed against the old suffix-stripping behavior and passed after the fix; its header offset is recorded after the writer flushes previous-file padding. Scoped rereview approved the fixed archive policy. Final isolated five-file tests (three runs) and vet pass. The newer frozen Linux artifact is recorded below; the prior pipeline artifact does not cover this last regression.

Final Linux archive-policy artifact `/var/tmp/p28-console-regression.95l0Hq/p28-archive-policy-final-20261001.test`, SHA256 `c18c8aa1c9665b1e429488ea9fc22e4eafba789c013da11c9339d901790f4004`, passed the complete isolated suite three times after transfer exit0 and matching remote checksum. This covers all final archive/decoder/pipeline tests, not the in-progress console exporter.

This remains a source prerequisite: no external durable backup store, live console export, fsync/readback proof, sanitation authorization, full production driver or account readiness is established by these tests. The console exporter is independently owned and still in implementation; full-package regression must wait for its stable checkpoint rather than use its transient unused-variable state as final evidence.

## Restricted console export source validation

The private fixed TLS exporter now uses the existing Session-token termproxy boundary, requires the owned generation to be running and fenced, checks root/Linux/exact-bound hostname before writing archive payload, and repeats fence and running checks after completion. Only the two TLS paths are selectable in source; callers cannot pass arbitrary guest commands or paths. Frames, wire bytes, decoded bytes and deadline are bounded. Successful export returns byte count/hash/isolation evidence; failures leave partial output untouched for caller quarantine. No deletion or retry authority follows from a successful transport result.

Main review replaced URL-base64 random nonces with hex because hyphens would fail the decoder's marker alphabet intermittently. The Linux-only fixed-command characterization uses a harmless tar executable in a private temporary PATH and a minimal environment without `BASH_ENV`, `ENV` or inherited shell functions. The shim never reads real TLS files: it either emits fixture bytes or fails while base64 succeeds. Success markers appear only for the successful pipeline. No live guest export or real private-key read was performed by these tests.

Fresh full `go test ./... -count=1` and `go vet ./...` pass on the stable exporter snapshot. Frozen Linux artifact `/var/tmp/p28-console-regression.95l0Hq/p28-console-export-safe-final-20261001.test`, SHA256 `16d60c351cc7c4620e85442c9326e0f66719f39fb08b5fbdb140325d4a6c9b23`, passed combined exporter/markers/Linux pipeline-failure/decoder/archive/integration tests three times after completed transfer and matching hash. Initial WSL characterization was unavailable (`E_ACCESSDENIED`); the remote Linux run supplies the missing test evidence. Earlier full-package probes during active editing failed compilation and were not counted as acceptance. Independent exporter review approved these two files with no actionable findings; actual guest GNU-compatible tools and readable fixed paths remain assumptions requiring a live controlled test.

Actual Proxmox terminal behavior, trusted external archive persistence/fsync/readback, sanitation and the complete production driver remain unverified. Account provisioning and READY remain gated.

## Private external backup persistence source checkpoint

A private Linux-only backup store now reuses the existing owner/mode/ancestor/symlink checks. Binding/Session/epoch/generation/VMID determine an exclusive directory. Save persists an intent before one export, bounds writes, syncs/closes the archive, verifies actual disk hash and TLS tar policy, then exclusively persists and syncs a completion manifest and directory. Existing complete or partial directories never authorize a second export; failures leave their data untouched. Observe is read-only and verifies private files, exact generation, intent/completion identity, archive hash/size and archive policy without repairing or deleting anything. The production caller still must hold a fresh durable bootstrap claim; this store is not wired into Controller.

Tests were added before implementation (initial build failed for missing symbols). Windows explicitly skips the Linux filesystem cases, so its test pass was not runtime evidence. Fresh full Go tests/vet pass. Frozen Linux artifact `/var/tmp/p28-console-regression.95l0Hq/p28-backup-store-20261001.test`, SHA256 `4fee603b8d6c757e04f2fbbc610bd6982928ef7aaaa2635b1abc48605e28f501`, passed combined backup-store/exporter/decoder/archive tests three times after completed upload and matching hash. Real isolated temporary-file tests cover reopen/reconciliation, no replay after success/failure, private permissions, hash tampering, symlinks and canceled requests. Fixtures contain no credentials; no live guest export or production backup directory was created.

Independent backup-store review passed spec compliance and quality with no findings for this source-only slice. These tests establish the software persistence prerequisite, not a complete production bootstrap, physical storage fault-tolerance, image sanitation or account acceptance. The fixed TLS policy does not cover inherited K3s/legacy credential roots; those require their own verified policy and explicit live sanitation authorization before the complete ImageSanitized stage can pass.

## Guest identity installer command and binding marker

The GuestIdentity command generator now validates a strict normalized Ed25519 client public key, carries only base64-encoded binding/key payload, and emits fixed hexadecimal terminal markers. The guest-side script checks the expected root/Linux/generation hostname, rejects existing generated identity artifacts, appends only the supplied key while preserving existing `authorized_keys`, generates a generation-local Ed25519 host identity, verifies its public/private match and effective `sshd -T` settings, then writes a private binding marker. The marker binds the canonical material binding and client public key; it is installation evidence only, never Session READY proof. The generator does not start SSH or claim/complete the durable bootstrap stage. A production caller still must possess the fresh durable GuestIdentity claim and reconcile ambiguous/partial outcomes without replay.

Independent review found and drove fixes for preflight ordering, directory ownership/mount/mode, hard-linked `authorized_keys`, fixture portability, and grep I/O error handling. The final command checks fixed identity artifacts, existing file mount points, and authorized-key ownership/link/write mode before creating directories or modifying files. Grep status 1 alone means “key absent”; read errors fail closed before host-key generation or append. Fixtures cover hard-link refusal, an existing artifact rejected before directory creation, and grep status 2 with no mutation/completion marker. The command slice passed independent static review. Full `go test ./... -count=1`, `go vet ./...`, focused GuestIdentity tests, and the fixed Linux test binary pass; the focused Linux fixtures passed three runs in the existing root-private regression TMPDIR after hash verification. Final frozen Linux test binary SHA256: `3ce39f6086f4487b1244fc03bf81fb6d81665baf0a27cd17115058da0da814dd`.

This is still a source-only command builder and fixture result. Independent static review approved the final command after the preflight and grep-error fixes. No real LXC identity files, SSH service, templates, or production Controller were changed; no durable GuestIdentity completion row or account acceptance was produced.

### GuestIdentity console action, observer and stage adapter

The source now includes a fixed termproxy installer for the GuestIdentity step, a separate read-only observer for reconciliation, and a private adapter that connects those operations to the existing generation-bound bootstrap coordinator contract. The adapter does not claim or complete checkpoints: its caller must have a fresh durable stage claim before `Apply`; `Observe` only reads already-prepared controller material and never repairs or replays an incomplete guest mutation. Evidence is deterministic, non-secret and bound to the runtime generation, client-key digest, isolation digest and installer version.

Both console paths verify the owned guest and network fence before and after the interaction, require the expected root/Linux/generation hostname, use bounded termproxy transcripts and return no key material. The installer runs only the fixed identity command. The observer checks the exact marker/client key, derived and stored host public key, sole authorized client key and effective sshd directives; guest command output is bounded before it is buffered, oversized output and child-command failures fail closed. Neither path enables/restarts services or updates Store state.

Independent review first found that a child process could spoof the in-band capture terminator before exiting unsuccessfully. The observer now runs its fixed script under Bash with `set -o pipefail`, propagates the child status through the bounded pipeline, and has a regression where the child prints the exact terminator then exits3. The final regression extracts the pipefail setting from the generated command rather than supplying it in the test harness. Independent rereview approved this correction.

Verification on the final source snapshot: `go test ./... -count=1`, `go vet ./...` and `git diff --check` passed. Final frozen Linux `internal/sessionruntime` test artifact SHA256 `8183ca140dd24066873086b36d4a0b940c4e157e60a991a07876788540ee6601` was transferred to the existing root-private PVE regression directory, its remote SHA256 matched, and the complete package suite passed (`PASS`). The TLS bad-certificate line in the test output is an expected negative fixture.

This closes only a source/test slice. No production driver wires the stage adapters into Controller startup, no durable GuestIdentity checkpoint was created in a real Session, and no guest/template/service was changed. Full legacy/K3s credential inventory and approved sanitation, backup provenance, network release, artifact transport/verification, Controller assembly, accountA authenticated turn, accountB login, Session API and READY remain gated. The five intended diagnostic/test binaries and their existing private temporary artifacts were retained; no cleanup was performed.

## Read-only template 3900 credential inventory and plan correction — 2026-10-02

The earlier view of template3900 as a clean Session image was incomplete. A fresh read-only `debugfs` inventory of the stopped raw root disk `/var/lib/vz/images/3900/vm-3900-disk-1.raw` found inherited K3s agent credentials: `/etc/rancher/node/password`, `/etc/systemd/system/k3s-agent.service.env`, and the 13 exact files under `/var/lib/rancher/k3s/agent` covered by `bootstrapArchivePolicyK3sCredentials`. It also confirmed the image contains RSA/ECDSA/Ed25519 SSH host private keys and the previously identified snakeoil TLS key. No file contents, tokens, or key material were read or emitted; template3900 remains stopped and unchanged.

The distinct diagnostic LXC4001 remains running and is not a production Session. Read-only inspection found no files at the shallow inspected Rancher/Kubernetes/CNI paths, three kubelet manager-state files under `/var/lib/kubelet`, a public-key-only `/root/.ssh/authorized_keys`, and Codex App Server probe-created `/root/.codex` SQLite databases plus installation ID. No database contents were read. These diagnostic runtime artifacts are not evidence that the same files were inherited from template3900.

The source defines and tests an exact 15-file K3s policy and a combined 17-file Session-image policy (the 15 K3s entries plus the exact TLS key/certificate pair). The durable backup store now verifies a candidate archive against the allowlisted policies and persists which exact policy passed; it keeps the prior on-disk namespace and can still read old TLS-only manifests. The fixed console exporter now shares a policy-driven command builder: the legacy TLS-only entry point remains unchanged, while a new Session-image entry point emits a tar command containing exactly the combined policy roots. Unknown policies fail closed; paths are validated as fixed relative roots before becoming absolute guest arguments. Tests assert all 17 roots in order and exercise the mocked fenced console path. This is source/mock evidence only; no real archive was exported and no guest file was removed. Exact clone-only removal/readback and the complete ImageSanitized adapter remain missing. The production sequence remains: create the guest isolated; establish fresh GuestIdentity and HostPin; back up and sanitize the exact audited inherited material before network release; verify the completed backup and removal read-only; then enable network with a fresh config digest. Do not clean or modify template3900. No diagnostic guest or production instance was changed by this inventory.

The private backup observer also now has a policy-specific read-only method for downstream stages. A TLS-only backup is explicitly refused where `session-image-credentials-v1` is required, while an exact combined archive is accepted only after the same binding, manifest, file mode, digest and tar-content checks as the generic observer. The regression passed on Linux three times. Current full `go test ./... -count=1`, `go vet ./...`, and `git diff --check` passed; frozen Linux `internal/sessionruntime` test binary SHA256 `491b07ef09b6f3725e343937e4229db16e2d80a72326ed561c2b20224a841451` matched in the existing root-private PVE test area and the complete package suite passed once. The TLS handshake diagnostic is from an expected negative fixture. No guest or template was contacted by the test binary.

### Separate durable backup and sanitation checkpoints — 2026-10-02

The backup export and guest deletion are now distinct ordered bootstrap stages. SQLite migration 12 inserts `image_backup_created` between HostPin and `image_sanitized`; it preserves existing checkpoint rows/evidence and reinstates the completed-row UPDATE/DELETE/INSERT guards. A migration regression seeds a v11 database with completed HostPin evidence, upgrades it, verifies the evidence remains immutable, proves sanitation cannot be claimed before backup completion, and then proves the ordered claims succeed.

The backup stage adapter performs one fixed v2 archive export only after its own fresh durable claim, then requires exact-policy readback. Its observer is read-only. The sanitation stage refuses to call the guest mutator unless that exact archive policy independently verifies; its observer requires the same private external archive plus the fixed guest read-only probe showing all 23 exact v2 paths absent. Evidence binds the generation, backup evidence digest, isolation digest, policy and installer version. The adapters never claim/complete Store rows; the coordinator remains responsible for checkpoint transitions, and UNKNOWN remains observation-only.

A separate network-release adapter now performs one compare-and-set PVE config update using the observed configuration digest. It revalidates ownership, VMID, generation, hostname, privileged mode, SSD root, pool workspace and the fenced isolated snapshot in the exact config snapshot used for CAS; it only changes existing DHCP NICs from `link_down=1` to `link_down=0`, then reads enabled config back before producing generation-bound evidence. An ambiguous PUT is not retried; coordinator recovery must use the adapter's read-only observer. Mock tests cover successful CAS/readback, mismatched ownership/storage rejection, unsafe network rejection, and exactly-one PUT on 503. This does not prove host-side VLAN/firewall isolation or an end-to-end network path.

Final verification after the network CAS identity-race regression: full Go suite, `go vet`, and diff check passed. Frozen Linux `internal/sessionruntime` test binary SHA256 `07d238460b7fc40bb43c550dfdb26ce58c251377f8f7bf9f89e9d2af39bfafe2` matched on transfer and passed the complete package suite in the existing root-private PVE test directory. This remains mock-only source validation; no guest or template was contacted.

### Session-image archive policy v2 — SSH host identity coverage

A fresh read-only `debugfs -R 'ls -l /etc/ssh'` against the stopped template3900 raw disk confirmed all six inherited SSH host-key files: RSA, ECDSA and Ed25519 private keys and their public counterparts. Only directory metadata/names were read; file contents were not accessed, and the template was not changed. The original `session-image-credentials-v1` remains an immutable 17-root policy for compatibility. New `session-image-credentials-v2` contains those same 17 roots plus the six exact `/etc/ssh/ssh_host_{rsa,ecdsa,ed25519}_key[.pub]` paths. The current Session-image exporter now targets v2, and the backup store records and requires the exact v2 policy for the next sanitation stage. No SSH files were exported or removed; the exporter is still only mock-tested.

TDD added an exact v1/v2 root-list regression and v2 export/store manifest assertions. Full `go test ./... -count=1`, `go vet ./...` and `git diff --check` passed. Frozen Linux `internal/sessionruntime` test binary SHA256 `e66b34c4574b006cc1d7788cb8aa32ca3a9f844da2ed5dfa28a51b76b5ad4db6` matched in the existing root-private PVE test area and the complete package suite passed. No template/guest files were read by the tests or changed; the TLS error line was the expected negative TLS fixture.

The K3s allowlist test was observed failing while policy `2` had no roots, then passed after adding the exact 15-file policy; it proves K3s archives are rejected by TLS-only validation. The combined backup-store test was observed failing on Linux because the store previously accepted only TLS; it now passes after policy detection/persistence was added. Full `go test ./... -count=1`, `go vet ./...`, and `git diff --check` passed. Final frozen Linux `internal/sessionruntime` test binary SHA256 `3e2cea33c4039e913004cfd6a4221ac475508241f0e1834c65e36abb46fd0e69` was transferred to the existing root-private PVE test directory, the remote digest matched, and the complete package suite passed. No console export, guest cleanup or production wiring has occurred.

### Verified Codex artifact cache on LXC210

On 2026-10-02 the complete Linux Codex CLI 0.155.0 bundle was copied from the existing LXC3006 installation at `/opt/codex-0.155.0-v3-install-20260920-final2/vendor/x86_64-unknown-linux-musl` to LXC210. An initial additive copy under `/var/lib/codex-controller/artifacts` was retained but the live Go verifier correctly rejected it because its ancestor `/var/lib/codex-controller` is group-writable mode 0770. That copy is not trusted or eligible for installation; no shared permissions were changed and nothing was deleted. The final trusted cache is `/var/lib/codex-bootstrap-artifacts/codex-0.155.0-x86_64-unknown-linux-musl`, under a separate `root:root` mode-0700 parent. Its destination was confirmed absent before creation; transfer used a PVE-host tar stream between the exact LXC IDs. No existing path was replaced.

Verification compared all 44 source and destination files by relative path, POSIX mode, size and SHA256; both complete listings matched, and the trusted destination contained zero symlinks. `bin/codex --version` returned `codex-cli 0.155.0` in both LXC3006 and LXC210. The main binary SHA256 is `660e159a49e823ac8e5986cb238f73158ce4b957d40d9292f8de90862644b501`, matching the source verifier manifest. The trusted cache parent is `root:root` mode 0700 and bundle directory `root:root` mode 0755. An opt-in test (`CODEX_P28_ARTIFACT_ROOT`) runs the actual Go verifier against a configured bundle root; a bad group-writable/untrusted path was rejected and the final root-private cache passed. This establishes byte-for-byte homelab provenance only; no independent upstream vendor signature/provenance claim is made.

The Go verifier and fixture tests are in `internal/sessionruntime/bootstrap_artifact.go` and `internal/sessionruntime/bootstrap_artifact_test.go`. The live cache copy did not install or activate the bundle, change Controller service/configuration, read/copy credentials, touch any guest/template, or enable Session API/READY. Production installer integration must invoke the verifier against this cache before installing into a newly owned Session generation; no live generation has consumed the cache yet.

Final source validation on Windows passed `go test ./... -count=1`, `go vet ./...`, and formatting checks. Frozen Linux `internal/sessionruntime` test binary SHA256 `d30e153f8a2834f9e81805464ce3c703c088b440a0304b9659ecdaa52a02d999` was transferred through PVE to LXC210's root-only `/var/tmp/p28-artifact-verification-20261002/sessionruntime-live.test`; its digest matched. The test rejected an invalid configured root (expected RED), passed against the final root-private artifact cache, and then the complete package suite passed (`PASS`) with `PATH=/usr/bin:/usr/sbin`, the configured artifact root and a private `TMPDIR`. The controlled PATH matters because LXC210's `/bin` is a symlink and these security tests deliberately reject symlinked keygen paths. The initial PVE-host run could not create fixtures because its 32-GiB `/tmp` tmpfs was full; no files were removed or cleaned, and that environmental failure was not counted as a test result. Both Linux test binaries and the private LXC test directory were retained; no cleanup was performed.

### Linux runtime validation of the verified Codex artifact installer — 2026-10-02

Cross-compiled the current `internal/sessionruntime` test binary for Linux/amd64 with `CGO_ENABLED=0`; local SHA256 `60fa4fcb81f2126cc996097929deadec3251935b8416afb6deb3457889d57a67` matched the copy in LXC210. The first run used a private `TMPDIR` beneath `/root`; fixture tests rejected generated scripts because they contained the literal production-looking path token ` /root/`. This was a test-environment false positive, not a production command failure. Re-running the same binary with `TMPDIR=/var/tmp/p28-live-linux-20261002` and `PATH=/usr/bin:/bin` passed the complete Linux `internal/sessionruntime` suite (167 top-level PASS entries; final output `PASS`). This run exercises Linux-only guest installer and no-overwrite/partial-stage tests as root, unlike the earlier Windows run that skipped them.

The binary and logs are retained at `/root/.cache/p28-live-linux-20261002/` inside LXC210; test `TMPDIR` is `/var/tmp/p28-live-linux-20261002/`. PVE staging file `/var/tmp/p28-sessionruntime-20261002.test` is also retained. No template, Session guest, service, Controller configuration, database, or credentials were changed. This closes the Linux runtime-test gap for installer source only; the installer has not been deployed to a Session guest and artifact stage remains unwired to a production BootstrapDriver/address resolver.

### PVE LXC DHCP address source check — 2026-10-02

The current Proxmox node reports PVE 9.2.20. Read-only inspection of its installed `/usr/share/perl5/PVE/API2/LXC/Status.pm` shows `GET /nodes/{node}/lxc/{vmid}/status/current` returns `PVE::LXC::vmstatus_return_properties` plus HA state; `/usr/share/perl5/PVE/LXC.pm` defines those status properties without a guest-IP field. A read-only response for existing LXC100 also had no address field. Therefore this API cannot provide the dynamic Session LXC SSH destination. The follow-up uses an ephemeral, post-network read-only console observation; it does not query an unrelated guest or persist the DHCP address.

### Post-network guest IPv4 console observation — 2026-10-02

Added `ProbeBootstrapGuestIPv4` as a bounded read-only Proxmox termproxy operation. It requires a valid generation binding, exact guest ownership/storage/privilege/shell checks, exactly one enabled `net0` mapped to `eth0` on `vmbr0` using DHCP, and a running guest. It runs a fixed `ip -o -4 addr show dev eth0 scope global` command, accepts exactly one RFC1918 unicast host address, and re-reads the full config to require an unchanged PVE digest. The result includes a config projection SHA256; the observed IP is returned in memory only for the caller and is not added to the Store schema.

Tests reject stopped guests, wrong interface/bridge, a still-fenced NIC, multiple NICs, changed before/after config, public/loopback/malformed/multiple addresses. The enabled-network projection now also enforces the same single `net0`/`eth0`/`vmbr0` contract. TDD showed the tests failing because the probe API was absent, then the focused network and address-probe tests passed. The follow-up `newBootstrapAddressSSHConfigResolver` now feeds a fresh ephemeral observation into the existing SSH transport config, carries forward the generation-pinned identity/known_hosts/alias, and derives a distinct remote `CODEX_HOME` for each runtime binding; it still does not persist the DHCP address. Full Windows `go test ./... -count=1`, `go vet ./...`, and `git diff --check` passed. Linux runtime validation also passed in LXC210 using the exact cross-compiled test-binary SHA256 `3cccf1261e6cf988f215e3c0e469e6533eb26042ebf39656ee5b8e57023416fe`: the complete `internal/sessionruntime` suite returned `PASS`. The expected negative TLS fixture emitted one handshake-error log before the final `PASS`. Test binary and isolated TMPDIR remain at `/root/.cache/p28-address-resolver-20261002/sessionruntime.test` and `/var/tmp/p28-address-resolver-20261002`; PVE staging file `/var/tmp/p28-address-resolver-20261002.test` also remains. No template, guest, service, configuration, or database was changed. Production BootstrapDriver wiring, use of this resolver by a live ArtifactVerified stage, SSH execution against a newly created Session guest, address provenance beyond the guest's console report, and end-to-end bootstrap remain unverified.

### Bootstrap stage dispatcher and App Server handshake source checkpoint — 2026-10-02

Added a strict internal stage dispatcher. Construction requires exactly the stages returned by `bootstrapStages()` (including `transport_verified`), rejects missing/extra/nil adapters, and forwards Apply/Observe/VerifyIdentity without retry or swallowing the adapter error. Added a transport stage that reloads the SSH identity and host pin from the generation-bound integrity-checked `SSHMaterialRegistry`, re-resolves the dynamic guest address for each invocation, requires the exact generation/binding-derived remote CODEX_HOME, validates the existing strict OpenSSH command builder, and performs only the App Server `initialize` RPC plus `initialized` notification before bounded process close. Evidence is a digest over binding, pinned host alias, isolated home and handshake label; it does not retain the DHCP address, credentials, prompts or turns. This stage does not prove selected account identity or quota.

TDD source tests were observed failing before the dispatcher/transport symbols existed. They pass on the Windows host where supported; the transport tests skip because its production Linux private-material constraints are unavailable on Windows. Full `go test ./... -count=1`, `go vet ./...` and `git diff --check` passed. Linux/amd64 `internal/sessionruntime` test binary SHA256: `BB018F9AA6CFB6778A1D454EE8E6127CA4FC6AA6D5C6DD3DC5080D1CCA50A78E`.

The Linux runtime test has not been run. Strict SSH to PVE `192.0.2.187` failed because the current Windows SSH trust store has no matching known-host entry. Host-key checking was not disabled and no key learned from an unauthenticated connection was trusted. Test binary remains local at `artifacts/p28-transport-driver-20261002/sessionruntime.test`; no remote staging path was written. Production driver/Controller composition remains absent; no live guest or address was touched. Next steps: restore a verifiable trusted Linux test route, run the frozen Linux package suite, then compose all stage adapters into the disabled-by-default Controller bootstrap configuration without opening Session API/READY or inferring account readiness.

Follow-up: `NewBootstrapDriver` now assembles all eight ordered source adapters around one `ProxmoxRuntime`, taking explicit existing private roots and trusted executable paths. It creates no directories and performs no stage action. The coordinator/manager/Controller environment path still does not invoke this factory. Invalid/incomplete factory inputs are covered by tests; full Windows tests and vet pass. This is reusable source composition, not a production-enabled bootstrap.

### Linux validation of P28 bootstrap driver source — 2026-10-02

The initial direct-address SSH probe failed strict host-key verification for `192.0.2.187`; instead of accepting an unauthenticated key, used the pre-existing trusted SSH alias `<pve-ssh-alias>`. It resolved to `pve-node`, confirmed PVE 9.2.20, and provided the existing PVE→LXC210 test path. The cross-compiled Linux/amd64 `internal/sessionruntime` test binary SHA256 `bb018f9aa6cfb6778a1d454ee8e6127ca4fc6aa6d5c6dd3dc5080d1cca50a78e` matched on PVE and LXC210. The full Linux package suite returned `PASS`; the retained log specifically shows `TestBootstrapStageDriver*`, `TestBootstrapTransportStageInitializesPinnedAppServerAndClosesProcess`, and `TestBootstrapTransportStageDoesNotReportEvidenceWhenInitializeFails` passing.

Retained test-only files: PVE `/var/tmp/p28-driver-c0de539-20261002.test`; LXC210 `/root/.cache/p28-stage-driver-20261002/sessionruntime.test`, `/root/.cache/p28-stage-driver-20261002/sessionruntime.log`, and `/var/tmp/p28-stage-driver-20261002`. LXC paths are root:root 0700. No cleanup or overwrite occurred. This run used fakes for App Server handshake and did not connect to a real Session guest. No production service/configuration/database, Session LXC, template, credential, or guest network was changed. Controller assembly, dynamic address→pinned SSH against a real session, authenticated accountA acceptance, and Session API/READY remain unverified.

### Durable bootstrap readback readiness — 2026-10-02

Added `BootstrapCoordinator.VerifyReady`: it requires COMPLETE/valid checkpoints for all eight stages, verifies the still-current exact binding identity, then calls each stage's read-only `Observe` in order and requires exact evidence-digest equality. It does not Apply, rewrite checkpoints, or resolve unknown state by replay. `Manager` uses this proof for create/resume/reconcile only when bootstrap is configured; otherwise the existing `Runtime.CheckReady` fail-closed path remains. The resulting runtime READY is intentionally not account readiness: Task5 still requires an authenticated account A identity and live model turn.

Tests were first observed failing because `VerifyReady` did not exist, then passed. Full Windows Go suite, vet and diff check pass. Linux `internal/sessionruntime` suite passes in LXC210 with test binary SHA256 `d9ad1d885c172bcad1afadb566912408598ca5bd3ebfca500548109dbb41f06a`, matching local/PVE/LXC copies. The log shows both new `TestBootstrapVerifyReady*` tests and Manager create/resume/UNKNOWN checks passing, final `PASS`.

Retained test-only artifacts: PVE `/var/tmp/p28-readiness-f9f2632-20261002.test`; LXC210 `/root/.cache/p28-readiness-20261002/sessionruntime.test`, `/root/.cache/p28-readiness-20261002/sessionruntime.log`, and `/var/tmp/p28-readiness-20261002`, root:root 0700. No live Session or production service/configuration/database was modified. Controller assembly and an actual new Session guest over SSH remain unverified.
### Controller bootstrap composition — 2026-10-02

The Controller source now accepts an explicit `SESSION_BOOTSTRAP_ENABLED=true` opt-in plus five required private path/executable settings, constructs the production stage driver and durable coordinator, and attaches that coordinator to the Session Manager. Default is disabled; partial settings fail closed, and bootstrap paths supplied while disabled are rejected. Existing OpenAI/task routing and Session API exposure are unchanged. No production environment was configured, no binary deployed, no database migrated, and no Session guest created. This is source assembly only; real Session lifecycle, SSH host pinning against a newly provisioned guest, account A authentication, and authenticated READY remain open.

Verification: `go test ./cmd/controller -count=1`, `go test ./... -count=1`, `go vet ./...`, and `git diff --check` passed on Windows. The first test attempt using the default `%LOCALAPPDATA%\go-build` cache failed with access denied; rerun with an isolated worktree-local `GOCACHE` passed. The isolated cache directory is an untracked test artifact and was intentionally left untouched.

The first Linux/amd64 Controller test binary was compiled with `CGO_ENABLED=0`, staged through the trusted `<pve-ssh-alias>` SSH alias, and run in LXC210. Local/PVE/LXC SHA256 matched at `88454259d44059d37abf6b0a670d79481db83b3b42dfb886f5cd50f643e7a3e7`; all Controller tests passed. The binary and its private test directory are retained at PVE `/var/tmp/p28-controller-bootstrap-compose-20261002.test` and LXC210 `/root/.cache/p28-controller-bootstrap-compose-20261002/`. No production process or configuration was touched.

A Linux-only handler integration test now constructs the real production bootstrap driver from private temporary material/backup roots and verifies `/v1/ready` is healthy while `/v1/sessions` remains 404. Windows full tests/vet pass; the Linux-only test passed in LXC210 using binary SHA256 `faaea18ca2ebbd1e32944a3ae7fbf0359612598f418ec8e76ea013a473fb8b21`, matching PVE and LXC copies. Retained at PVE `/var/tmp/p28-controller-bootstrap-integration-20261002-r2.test` and LXC210 `/root/.cache/p28-controller-bootstrap-integration-20261002-r2/`. It uses private temporary fixture directories and did not create persistent material, contact Proxmox, or expose routes.

Read-only follow-up on LXC210 found the active service is `codex-controller-v3.service`; its existing environment files are `static.env`, `proxmox.env` (0600), and `k3s.env`. The expected SSH-material and backup directories are absent. No bootstrap variables are configured. This is an explicit live-bootstrap blocker: do not enable the gate, generate/install a Controller SSH identity, change systemd confinement/environment, or restart the Controller until the least-privilege material lifecycle and exact runtime paths are reviewed. The staged Codex artifact cache does exist with root:root ownership; it is not sufficient by itself.

Read-only Codex A source inspection on LXC3006 used the exact installed 0.155.0 CLI path; `codex login status` returned logged in. `/root/.codex/auth.json` is root:root mode 0600 (4116 bytes); only JSON key names/value types were inspected (`tokens` object, `OPENAI_API_KEY` null), never token contents. The guest also has 18 sleeping process leaders with PPID 1 and elapsed lifetimes over eight days. Follow-up confirmed every executable is a retained `/run/codex-responses-bridge-p27-20260924-final*` bridge copy, not Codex/App Server, and none was interrupted; their full arguments were not read. They do not explain/use the Codex A auth file. No credential was copied. Safe identity import still needs a generation-bound implementation, single-shot transfer/reconciliation, account identity verification, and a concurrency test before permitting multiple simultaneous Codex A Session runtimes.

### Private Controller bootstrap roots prepared — 2026-10-02

After a read-only review confirmed `codex-controller-v3.service` runs as root (systemd `User`/`Group` unset), has no `ProtectSystem`/path sandbox, and the artifact cache is root-owned, created only the previously absent Controller paths `/var/lib/codex-session`, `/var/lib/codex-session/ssh`, and `/var/lib/codex-session/backups` on LXC210. Each is `root:root` mode `0700`; `ssh` and `backups` are empty. No environment file, service unit, SQLite database, binary, guest, template, or credential was changed. The service was not restarted and `SESSION_BOOTSTRAP_ENABLED` remains unset/off. This removes only the missing-directory prerequisite; production enablement remains gated on the generation-bound Codex A identity adapter and its reconciliation/concurrency tests.

The concurrency gate is now explicit: OpenAI's [token and session guidance](https://developers.openai.com/siwc/token-sharing-open-source/profiles-and-sessions) says refreshes for the same renewable session must be serialized to avoid racing a rotating refresh token. That guidance is not proof of Codex CLI's exact `auth.json` implementation, so the latter remains to be established experimentally. Until then, never install one copied A credential set into multiple concurrently active Session LXCs. The source account remains untouched; no auth file was read or copied in this checkpoint.

### Codex A identity schema probe — 2026-10-02

Rechecked the exact Codex 0.155.0 executable on LXC3006 (`codex login status` reported ChatGPT login; `auth.json` remained root:root 0600, 4116 bytes after the probe; no Codex process remained). App Server `initialize` followed by read-only `account/read` returned this schema only: `account.email`, `account.planType`, `account.type`, and `requiresOpenaiAuth`; no account/workspace ID is exposed by that RPC. A separate local schema-only inspection of the stored `id_token` payload found claim names/types including `https://api.openai.com/auth.chatgpt_account_id`, `chatgpt_user_id`, `user_id`, and `organizations[].id`. Claim values were not emitted or persisted. The JWT signature was not independently validated, so this is schema discovery only—not proof that the Session runtime has the same effective identity. `account/read` email alone remains insufficient; a future verifier must compare stable identity claims in-process, validate their trust source, cross-check the live App Server account response, and never log/persist raw claims.

The same fresh LXC210 environment inventory exposed only `SESSION_PROXMOX_TOKEN` among `SESSION_*` settings; neither `SESSION_RUNTIME_TEMPLATE_VMID` nor `SESSION_WORKSPACE_SIZE_GIB` is configured, and no environment file sets `SESSION_BOOTSTRAP_ENABLED=true`. Thus bootstrap remains disabled and Controller restart was correctly deferred. No production env/config was changed.
