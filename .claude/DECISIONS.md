# Settled decisions (do not reconsider without new contradictory evidence)

Full rationale lives in the P28 design (`docs/superpowers/specs/2026-09-30-p28-...-design.md`) and AGENTS.md.

- D1 VMIDs: workers 3000–3899, templates 3900–3902 (never modify), Sessions 4000–4999. Session runtimes are not disposable worker-cleanup targets.
- D2 Storage: system disks on SSD `local`, workspaces on HDD `pool`; DHCP for dynamic guests.
- D3 UNKNOWN is reconciled by read-only observation, never by replaying an ambiguous side effect.
- D4 Replace provisions a new VMID, moves the workspace with `move_volume`, destroys the old guest only once it no longer references the workspace (human approval required each time).
- D5 Delete destroys the workspace and requires `discard_workspace=true` plus fresh human approval; it requires STOPPED/FAILED first.
- D6 Bootstrap: nine generation-bound checkpoints; readiness re-observes every stage except the fence-bound four (isolation, guest_identity, host_pin, image_sanitized).
- D7 One lifecycle operation per Session epoch at a time in the Controller (`ErrOperationInProgress`, HTTP 409).
- D8 An epoch's provider thread is bound once; an epoch never switches or cross-resumes a provider thread. Backend changes go through the handoff state machine.
- D9 No credentials/user codes/emails in Git, SQLite, logs or browser; device-code challenges are shown only to the authorized operator, never persisted.
- D10 Automatic routing/failover stays disabled; the old Muse/MiMo route is not revived.
- D11 Claude is the single runtime operator of LXC210 and VMIDs 4000–4999 until an explicit handoff.
- D12 (human, 2026-10-04) Session guest threads run `sandbox=danger-full-access`, `approval_policy=never`; the Session LXC is the only boundary.
- D13 (human, 2026-10-04) Provider/model/effort are pinned once per epoch at thread creation, stored with the epoch, and immutable within it; changing them needs a new epoch/handoff.
- D14 (human, 2026-10-04) An epoch moves STARTING→ACTIVE in the same transaction that binds its provider thread (binding READY + guest logged in + thread/start succeeded). An ambiguous thread start becomes UNKNOWN and is reconciled via thread/list, never by starting a second thread.
