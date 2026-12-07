# Worker image rebuild and activation procedure (2026-12-07)

Status: **procedure only. Nothing in this document has been executed.** It
closes open question Q2 of
`docs/development/controller-redeploy-from-main-plan-20261204.md` ("the plan")
by recording how the current worker image was built and made available to the
workers, and it gives the steps that build a worker image from the deploy
commit and activate it (plan gate G4, step S6). Every live step needs the
owner's confirmation of that exact step (AGENTS.md, "Destructive and
outward-facing actions" and "Live infrastructure changes"). This procedure
deletes nothing: every earlier disk, archive, image and configuration copy
stays where it is, and any later clean-up is a separate owner decision.

Sources: the revival lane's private records of 2026-11-10 (build receipts on
the K3s guest, the lane's host build directory in its archived location, the
lane's session handoff and live results, the helper reviews v1-v4), the
running Controller's install manifest, and read-only observations of
2026-12-07 on the Proxmox host, the Controller guest, the K3s guest and the
development guest (file listings, hashes, `pct config`, `pvesm list`, the
host ACL file, `k3s ctr images ls`, `k3s kubectl get nodes`, and a read-only
`debugfs -c` listing and file read of the stopped template's raw disk). The
exact identifiers, paths and command outputs are in the orchestrator's
private facts file, not here. Statements that rest on inference are marked
**OPEN** or "inferred".

Placeholders (in addition to those of the plan):

| Placeholder | Meaning |
| --- | --- |
| `<template-id>` | `PROXMOX_TEMPLATE_VMID` (as in the plan) |
| `<storage>` | the Proxmox directory storage that holds the template's raw root disk |
| `<n>` | the number of the template's current root disk volume (`vm-<template-id>-disk-<n>.raw`); `<n+1>` is the next unused number |
| `<build-guest>` | the development guest that holds the reviewed image helpers and builds `codex-agentd` |
| `<helper-dir>` | the lane's helper directory on `<build-guest>` (holds `derive_image.py`, `make_worker_layer.py`, `test_derive_image.py` and the `candidate-b5fe` artifacts) |
| `<k3s-build-dir>` | the lane's root-only build directory on the K3s guest (holds the base image archive and the v4 build receipts) |
| `<host-record-dir>` | a new root-only directory on the Proxmox host for this procedure's intents, receipts and archives |
| `<k3s-record-dir>` | a new root-only directory on the K3s guest for this procedure |
| `<preload-file>` | the file name of the preloaded archive in the template's K3s images directory (private facts file) |
| `<mirror>` | the bare source mirror path that both repository policies name (`Location`), inside the Controller guest and inside the worker image |
| `<new-agentd>` | the sha256 of `codex-agentd` built from `<new-commit>` |
| `<new-manifest>` | the manifest digest of the new image (`sha256:…`) |

`<new-commit>` is the deployed commit `0332343` (tree `be16ebb8…`), unless the
owner names a later reviewed `main` commit; section 3 explains why the worker
must match the deployed Controller.

## 1. What runs today (established)

### 1.1 The image the Controller names

- The Controller's last environment file (`controller-live.env` in
  `<config-dir>`, loaded after `k3s.env`, so it wins) sets
  `KUBERNETES_WORKER_IMAGE="localhost/codex-worker@sha256:ac71b2fc3645f962141ba588fdd06301e08b02b072eaebb65c6076b7197a9bbc"`.
  `k3s.env` still holds an older tag-form value that is overridden. The saved
  copy `controller-live.env.before-packbound` holds the previous digest
  (`5433a564…`), the image before the lane's last fix.
- `PROXMOX_TEMPLATE_VMID` = `<template-id>`. **`SESSION_RUNTIME_TEMPLATE_VMID`
  has the same value**: the Session runtime template is the same template, so
  a template change also changes what a new Session runtime clones (Session
  create is one of the routes the intake pause switch refuses).
- The image is not in any registry. `localhost/codex-worker@sha256:…` has no
  `:latest` tag, so the Pod's default pull policy is `IfNotPresent`
  (the Job spec sets no `imagePullPolicy`, `internal/executor/k3s/kubernetes_runtime.go`);
  a node without the image tries to pull from `localhost` and the Pod ends in
  `ImagePullBackOff` (this happened in P26, `docs/migration/p26-recovery-2026-09-22.md`).
- The Controller pins each Job to its own worker node (`nodeName` =
  `claim.KubeNode`, `internal/orchestrator/broker.go`). The control node
  carries the `codex-control` `NoSchedule` taint. **The image is therefore
  needed in the containerd store of the cloned worker guest's K3s agent, not
  on the K3s server.** The K3s server holds copies of every image the lane
  built (its containerd lists the base image, the candidates and the final
  image under both tag and digest names), but no Job uses them.

### 1.2 How the image was built (lane, 2026-11-10)

Five stages, each recorded with an intent and a receipt:

1. **Base image.** The lane exported the image that the older Controller
   used, `localhost/codex-worker:agentd-glm-chat-0bc2b368` (manifest
   `sha256:d2c1eecde21b42348fad359e2de8995e2a6964a0cea989a6c6ceded4422e1818`,
   12 layers, linux/amd64), from the K3s server's containerd into
   `<k3s-build-dir>/base-image.tar` (796,748,800 bytes). The lane's inspection:
   all blob digests verified; no non-empty credential-named environment
   variable; tools seen include `codex`, `git`, `bash`, `python3` and an older
   `codex-agentd`; no Go. That archive is still there; its sha256 today is
   recorded in the private facts file (the lane recorded the manifest digest,
   not an archive digest). It is the only archive copy (the image itself is
   also still in the K3s server's containerd).
2. **Worker binary.** `codex-agentd` built from tree `b5fe833` with
   `go1.24.11`, `CGO_ENABLED=0`, `-mod=readonly -trimpath -buildvcs=false`:
   sha256 `479949288259ce5deb3804976b821373e90b17f88a8f80be7f20087bc1dd17ac`
   (in the running build's install manifest as `codex-agentd`,
   `worker_matches_image_input: true`).
3. **Worker layer** (`make_worker_layer.py`, on `<build-guest>`): a raw tar
   with exactly these members, all owned 0:0, mtime 0, no symlinks or special
   files:
   - `usr/local/bin/codex-agentd` (hash-pinned on input and checked on output);
   - the whole Go toolchain of the build guest under `usr/local/go`
     (`go1.24.11`) and two fixed wrapper scripts `usr/local/bin/go` and
     `usr/local/bin/gofmt` that set `GOROOT=/usr/local/go` (needed because the
     trimpath toolchain cannot be relocated and the worker's restricted `PATH`
     is `/usr/local/bin:/usr/bin:/bin`);
   - a bare source mirror at `<mirror>`: `HEAD`, `refs/heads/main` (the pinned
     commit), a fixed safe `config` (`bare = true`, `[pack] threads = 1`, no
     remote, hook or credential setting) and the `objects` of the given
     source repository, whose `refs/heads/main` must equal the pin and which
     must pass `git fsck --full --strict`;
   - empty private directories (mode 0700) for the worker's control root,
     source scratch root and `/etc/codex-worker`.

   The b5fe layer: 287,211,520 bytes, sha256
   `13441976a610f9de85961d20b5000cac65321649d0462bf391e5fa191f096974`, source
   commit **`74ae5a3`** (`main` of 2026-11-09). Its mirror is one pack, and it
   is the same pack as the Controller guest's own mirror at `<mirror>`.
4. **Derived image** (`derive_image.py`, run as root on the K3s guest with the
   base archive): copies the base blobs after re-verifying each digest,
   gzips the raw layer (`mtime=0`, level 6), appends it as layer 13, sets
   `Entrypoint ["/usr/local/bin/codex-agentd"]`, empty `Cmd`, prepends
   `/usr/local/go/bin` to `PATH`, drops any healthcheck, sets `created` to the
   epoch, refuses a base with a non-empty credential-named variable, and
   writes an OCI layout archive (index, manifest, config, blobs) under a
   `localhost/codex-worker:<tag>` reference, never overwriting an output. It
   starts and imports nothing. Result: tag `controller-revival-packbound-v4`,
   manifest `sha256:ac71b2fc…`, config
   `sha256:e37c0cc8944f4f91e225a4e6ba80b6b6a1d6c14a62daba810be271e6f91e3268`,
   layer diff_id = the raw layer's sha256.
5. **Digest name and export.** On the K3s guest the lane imported the archive
   into the K3s server's containerd (`k3s ctr images import`), added the
   digest reference `localhost/codex-worker@sha256:ac71b2fc…` as a second
   name, and exported both names into one "pinned" archive (889,988,096
   bytes, sha256
   `e6d6e2bd415d445ce3f9a20bae7c884b0b60e6dc7f812b15ff7a2e4fd161afd0`). Its
   `index.json` lists the same manifest twice, once per name. **Why:** an
   import of the tag-only archive gives the image no repository digest (the
   lane's e125 import receipt shows `repo_digests: []`), so a Pod that names
   the image by digest would not find it; the second name makes the digest
   reference resolvable after import.

The helper revisions used are the ones approved in the lane's review v4:
`derive_image.py` `cf9a17d1584f28919aa41d646d59a931a92874c04aeccb40f6d07cb3a848ff7c`,
`make_worker_layer.py` `f257da60ae29577ac2564c29d45ba0c00065cc1df5870d398c63bdd8b08814bd`,
`test_derive_image.py` `34779abe7f408f91c23c8cb6331d5f9f9dd796a6cf5eefe0481b29789251307e`
(review v4 ran five unit tests green). They are not in this repository; they
remain in `<helper-dir>` (identical copies in its frozen `helper-v4/files/`)
and, for `derive_image.py`, on the K3s guest as `derive_image_v4.py`. An
older `derive_image.py` revision also sits in the lane's archived host build
directory; it is **not** the approved one and must not be used.

### 1.3 How the image got into the template (established)

The preload is a **K3s air-gap image file**, not a write into a containerd
content store. Read-only evidence of 2026-12-07 on the stopped template's
current root disk (`debugfs -c`, no mount):

- `/var/lib/rancher/k3s/agent/` contains only `images/` and `etc/`; the
  inherited agent identity, kubelet state and containerd store were removed
  by the lane's sanitisation of the copy.
- `/var/lib/rancher/k3s/agent/images/<preload-file>` (root, 0600,
  889,988,096 bytes) has sha256 `e6d6e2bd…`, **byte-identical to the pinned
  archive of stage 5**.
- `/var/lib/rancher/k3s/agent/etc/containerd/config-v3.toml.d/90-nested-apparmor.toml`
  (root, 0600, 79 bytes, sha256
  `186f82d350cbdb702cda0e2aefd36f700082c866fea41d306141ed21c8f3e23c`)
  sets `disable_apparmor = true` for the CRI runtime plugin only (inner
  AppArmor; the outer LXC profile and capabilities are unchanged).
- The template's K3s binary is the same file as the K3s server's
  (`v1.37.0+k3s1`).

K3s imports every archive in `agent/images/` when its agent starts. A clone
of the template therefore imports the image on its first boot, before the
Controller's Job is pinned to it; the lane's live results record exactly this
("the real Controller created its own LXC, joined K3s, imported the fixed
image offline and started the worker"), and P27 recorded the same template
path in September. That the import is done by K3s's start-up behaviour is
upstream K3s behaviour, not re-proven since 2026-11-10; the first clone (S9)
re-proves it.

The lane's template sequence (host receipts): copy the original disk 1 to a
new unreferenced file `disk-2` (sparse; about 4.1 GB allocated); loop-mount
**only the copy** with `nodev,nosuid,noexec`; remove the inherited K3s agent
state, kubelet state, CNI state, node password directory, SSH host keys,
root's SSH directory, logs and machine identity (the K3s join settings stay);
place the pinned archive in `agent/images/`; unmount; switch the template's
`rootfs` pointer `1 -> 2` with `pct set` (the lane observed that `pct set`
does **not** register the old volume as `unused`; the file simply stays);
then derive `disk-3` from `disk-2` (nested AppArmor drop-in) and `disk-4`
from `disk-3` (the v4 pinned archive replacing the v3 one under the same
file name), each with its own pointer switch, and finally one Controller
restart with the new digest in `KUBERNETES_WORKER_IMAGE`.

### 1.4 Template state today

- `pct config <template-id>`: `template: 1`, privileged (no `unprivileged`),
  `features: nesting=1`, `/dev/kmsg` device, one root disk
  `<storage>:<template-id>/vm-<template-id>-disk-4.raw,size=16G` (5.6 GB
  allocated). `pvesm list` shows that one volume for the template.
- The earlier volumes 1, 2 and 3 were **not deleted**: they were moved off
  `<storage>` on 2026-11-11 into an archive directory on the host's ZFS pool,
  together with a copy of the template's configuration (which names disk-4).
  The lane's vzdump of the template and its host build directory were moved
  likewise into an archive directory on the backup storage. The board's and
  the takeover report's "removed on 2026-11-11" therefore means "moved"; who
  moved them is still not recorded.
- The template is not a member of the worker pool. The Controller's token
  user and its privilege-separated token both hold a non-propagating ACL on
  the template's path with a role whose only privilege is `VM.Clone`; the
  role has no `VM.Audit`, which explains why the token check (P16) could not
  see the template. Whether the Controller's configured token is that token,
  and whether a clone succeeds with it, is **OPEN** (S5): it needs the
  token's identity, which this procedure does not read.

### 1.5 What changed for the worker since `b5fe833`

`go list -deps ./cmd/agentd` names 15 packages of this module. Between tree
`b5fe833` and `<new-commit>` 75 files changed in them (9,705 insertions,
280 deletions; 44 non-test files, +3,285/−268), mostly in `internal/store`,
`internal/controllercustody` and `internal/repositorysource`, plus
`cmd/agentd`, `internal/agentd`, `internal/workerprotocol`,
`internal/workerartifact` and `internal/workspace`; `go.mod` and `go.sum` are
unchanged. The deployed build's install manifest already records
`codex-agentd` from tree `be16ebb8…` as
`6815db4c0ad9c39f69253cbb8baae4f6838c1c09ce107689e443890f8b803489`, and an
independent offline rebuild of `0332343` with the recorded toolchain and
flags on 2026-12-07 gave the same hash. That binary is not in any image yet.

## 2. Space

On 2026-12-07: the host filesystem that backs `<storage>` (and every
dir-backed guest disk) is at 95% with about 23 GB free; a new template disk
copy needs about 5.6 GB plus the difference of the archives. The K3s guest
root has about 14 GB free (the derive step writes about 0.9 GB, the import
about 0.85 GB, the export about 0.9 GB). The build guest root has about 23 GB
free (a layer is about 0.29 GB). Each step re-checks free space and stops
below 2 GB headroom after its write; nothing is deleted to make room.

## 3. Decisions before any live step (OWNER)

| # | Decision | Recommendation |
| --- | --- | --- |
| D1 | **Source commit in the image's mirror.** The Controller resolves a task's ref to a commit in its own mirror at `<mirror>` (Controller guest) and the worker checks that commit out from the mirror inside the image (same path; both repository policies use the `file` transport). The image's mirror must therefore contain every commit the Controller can pin. Both mirrors are at `74ae5a3` today, 197 commits behind `main`; tasks run against that tree. | For S9, keep `74ae5a3` (the Controller mirror is unchanged, and the new layer differs from the old one only in `codex-agentd`). Advancing to a newer `main` is a later, separate change of **both** mirrors: a new image built with the new mirror first, then the Controller guest's mirror, never the reverse. |
| D2 | **Where the digest name is added.** Stage 5 imports the image into the K3s server's containerd (adds images; removes nothing; no Pod uses them). | Keep the lane's reviewed path (section 6, A2). An offline alternative (writing the second index entry without containerd) would change a reviewed helper and needs its own review; not proposed here. |
| D3 | **Template disk copy.** A new unreferenced file `disk-<n+1>` on `<storage>`, loop-mounted on the host (`nodev,nosuid,noexec`) to replace the preload file. | Approve A4 as written; the current disk is never mounted or written. |
| D4 | **Pointer switch.** It changes what every later clone of `<template-id>` gets, including Session runtimes (1.1) and any other holder of clone rights on the template. | Approve A5 while intake is paused (no clone can start). |
| D5 | **Controller environment change and one restart** while intake is paused. | Approve A6. |
| D6 | **Token clone rights** (S5). | Owner-only; before S8. |

Nothing in this procedure deletes, overwrites or unregisters an existing
volume, archive, image or configuration file. A step that would need to
(full disk, name collision, unexpected existing output) stops.

## 4. Inputs to verify (read-only, before B1)

| Input | Where | Expected |
| --- | --- | --- |
| Approved helpers | `<helper-dir>` | the three sha256 values of 1.2 |
| Base image archive | `<k3s-build-dir>/base-image.tar` | contains blob `d2c1eecd…` (checked by `derive_image.py` itself); archive sha256 as recorded in the private facts file |
| Old layer | `<helper-dir>/candidate-b5fe/worker-v4-layer.tar` (also in `<k3s-build-dir>`) | `13441976…`, 287,211,520 bytes |
| Old worker binary | `<helper-dir>/candidate-b5fe/codex-agentd` | `47994928…` |
| Old pinned archive | `<k3s-build-dir>` and the lane's archived host build directory | `e6d6e2bd…` |
| Go toolchain | `/usr/local/go` on `<build-guest>` | `go1.24.11`, and every `usr/local/go/…` member of a fresh layer equal (name, size, sha256) to the same member of the old layer (B5) |
| Source mirror | a read-only copy of the Controller guest's `<mirror>` (D1) | `refs/heads/main` = `74ae5a3…` (full SHA), `git fsck --full --strict` exit 0, pack name equal to the old layer's |
| Template | host | `pct config` as in 1.4; preload file sha256 in the current disk = `e6d6e2bd…` (`debugfs -c -R "cat /var/lib/rancher/k3s/agent/images/<preload-file>" <disk> \| sha256sum`) |
| Controller | Controller guest | `KUBERNETES_WORKER_IMAGE` line in `controller-live.env` names `ac71b2fc…`; intake paused (`GET /v1/health` `"intake":"paused"`); plan P7 zero work in flight |

Any mismatch stops the procedure.

## 5. Build and offline verification (no live system changes)

On `<build-guest>`, as the build user, in a new private work directory
(`umask 077`), with `GOPROXY=off`, `GOFLAGS=` and an isolated `GOCACHE`:

- **B1 Worker binary.** As plan section 3, for `./cmd/agentd` only:
  `git verify-commit <new-commit>`; clean exact checkout;
  `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -mod=readonly -trimpath -buildvcs=false -o out/codex-agentd ./cmd/agentd`;
  twice in two empty directories; require identical bytes and
  `<new-agentd>` = the install manifest's `codex-agentd` value
  (`6815db4c…` for `0332343`). A different value stops the procedure.
- **B2 Helper tests.** Copy the three approved helpers into the work
  directory, verify their hashes, then
  `PYTHONDONTWRITEBYTECODE=1 python3 -m unittest -v test_derive_image`; expect
  five tests, exit 0. Re-verify the three hashes afterwards.
- **B3 Mirror copy.** Copy the source mirror read-only (D1) into the work
  directory; check `refs/heads/main`, `git fsck --full --strict`, and that it
  has no hooks or alternates in use (the helper rebuilds `HEAD`, `refs` and
  `config` and packs only `objects`).
- **B4 Layer.** `python3 make_worker_layer.py --agentd out/codex-agentd
  --agentd-sha256 <new-agentd> --source <mirror-copy> --source-commit
  74ae5a361fa9deba905d61f94f9712a71fc01e82 --output worker-layer.tar`
  (default `--goroot /usr/local/go`). It refuses an existing output, checks
  the pin and fsck, validates the result and writes `worker-layer.json`.
- **B5 Layer comparison.** List both tars (old b5fe layer, new layer) as
  (name, type, mode, uid, gid, size, sha256 of content). With D1's
  recommendation, the only difference must be the content and size of
  `usr/local/bin/codex-agentd`. Any other difference (a Go file, a pack file,
  the wrappers, a directory mode) stops the procedure and is explained first.

Then on the K3s guest, as root, in a new `<k3s-record-dir>` (0700), with the
new layer and the approved `derive_image.py` transferred and their sha256
read back on arrival (the transfer is a file write on the K3s guest: it is the
first owner-confirmed live step, A1):

- **B6 Determinism control.** Derive once more from the **old** layer:
  `python3 derive_image.py --base <k3s-build-dir>/base-image.tar
  --base-manifest sha256:d2c1eecd… --layer <old-layer> --output
  control.tar --reference localhost/codex-worker:control-b5fe
  --agentd-sha256 47994928… --source-commit 74ae5a3…`. Expected manifest
  `sha256:ac71b2fc…` and config `sha256:e37c0cc8…`, which shows that the base,
  the helper and this guest's Python and zlib still produce the recorded
  image. **OPEN:** if they differ, the gzip bytes are the likely cause (a
  different zlib); record both and ask the owner before continuing (the
  derived image is then still valid but not comparable byte for byte).
- **B7 Derive.** The same command with the new layer, `--agentd-sha256
  <new-agentd>`, `--output worker-image.tar` and a new tag
  (`localhost/codex-worker:main-<short-commit>-<short-agentd>`). Record the
  printed JSON: `<new-manifest>`, config, layer digest, diff_id.
- **B8 Offline verification of the derived archive** (read-only, with a small
  standard-library script):
  - every blob's sha256 equals its name; `index.json` has one manifest, the
    new tag, platform linux/amd64;
  - the manifest has 13 layers; the first 12 descriptors are identical to the
    base manifest's; the 13th is the new layer, and gunzipping it gives
    exactly the bytes of `worker-layer.tar` (diff_id);
  - the new config differs from the control config (`e37c0cc8…`) **only** in
    the last `rootfs.diff_ids` entry: `Entrypoint`, `Cmd`, `Env` (names and
    `PATH`), `User`, `WorkingDir`, `history`, `created`, `os` and
    `architecture` are identical;
  - unpacking only the 13th layer and hashing `usr/local/bin/codex-agentd`
    gives `<new-agentd>`;
  - nothing in the archive matches a credential file pattern (the helper's
    environment check already ran).

## 6. Activation (live steps; each one owner-confirmed)

Rules for every step: read the exact target first; write a durable intent
(JSON, root 0600) in the step's record directory before the submission; make
**one** submission; read the result back; an unknown outcome is settled by
reading the platform's own state, never by repeating the step. Steps A1-A4
change nothing a running service reads. A5 and A6 are the activation; both
happen while the intake pause is on, so no clone and no Job can start between
them.

| Step | What (one submission) | Read-back | Rollback |
| --- | --- | --- | --- |
| A1 | Stage inputs on the K3s guest: create `<k3s-record-dir>` (root 0700) and push the new layer and the approved `derive_image.py` into it (`pct push`). Then B6-B8 there. | sha256 of both files on arrival; free space | none needed; the files stay as evidence |
| A2 | Add the digest name and export (K3s guest, server containerd, namespace `k8s.io`): `k3s ctr images import worker-image.tar`; then tag `localhost/codex-worker:<tag>` as `localhost/codex-worker@<new-manifest>`; then export both names into `worker-image-pinned.tar`. Each of the three is its own submission with its own receipt (as the lane's `worker-v4-*` receipts). | `k3s ctr -n k8s.io images ls` shows both names with `<new-manifest>`; the pinned archive's `index.json` has exactly two entries, both `<new-manifest>`, one per name; its blobs verify; record its sha256 (`<pinned>`) and size | none needed: two image names added to the server's store, which no Job uses; removing them later is a separate owner-approved deletion |
| A3 | Pull the pinned archive to the host (`pct pull` into `<host-record-dir>`, root 0700). | sha256 = `<pinned>` | none needed |
| A4 | New template disk copy. Re-read `pct config <template-id>` (pointer = `disk-<n>`) and confirm `disk-<n+1>.raw` does not exist. Sparse-copy the current disk file to `disk-<n+1>.raw` (same directory, owner root, 0600). Loop-mount **only the copy** with `nodev,nosuid,noexec` on a new empty mount point; replace `var/lib/rancher/k3s/agent/images/<preload-file>` in the copy with the pinned archive (same name, root, 0600); leave every other file as it is; `sync`; unmount; detach the loop device. | Before and after: `pct config` unchanged; size and mtime of `disk-<n>` unchanged. On the copy, read-only (`debugfs -c`): the images directory lists exactly `<preload-file>` with sha256 `<pinned>`; the nested AppArmor drop-in still has sha256 `186f82d3…`; `/etc/rancher/node` is empty and `agent/` holds only `images` and `etc`; no mount or loop device left (`findmnt`, `losetup -a`). Free space recorded. | none needed: the copy is referenced by nothing; it stays as evidence |
| A5 | Pointer switch: `pct set <template-id> --rootfs <storage>:<template-id>/vm-<template-id>-disk-<n+1>.raw,size=16G` (intake paused; no clone in flight: plan 4.4 shows no running guest in the worker range and no `vzclone` task). | `pct config`: only the `rootfs` line changed, `template: 1` still set; `disk-<n>` file still present (expect no `unused` entry, as the lane observed); `pvesm list` shows both volumes | `pct set <template-id> --rootfs <storage>:<template-id>/vm-<template-id>-disk-<n>.raw,size=16G` (one submission, same read-back) |
| A6 | Controller image: save `controller-live.env` as `controller-live.env.before-<short-manifest>` (root 0600, `cp -p`); replace exactly the one `KUBERNETES_WORKER_IMAGE=` line with `KUBERNETES_WORKER_IMAGE="localhost/codex-worker@<new-manifest>"` (no other byte changes); then one `systemctl restart codex-controller-v3`. The file also holds credentials: never print it; compare with the saved copy by `diff` piped to a line count and by key names only. | Key names unchanged (plan P3 method); `grep -c` of the exact new line = 1, of the old digest = 0; the saved copy holds the old line; the restart follows plan section 8's L12 read-back: new PID, binary hash, `GET /v1/health` `"intake":"paused"`, exactly one `controller intake PAUSED` line for this start, no row change (plan S0 snapshot) | restore the saved copy (`cp -p`), one restart, same read-back with the old digest |

The gateway and UI backend need no change: only the Controller reads
`KUBERNETES_WORKER_IMAGE`.

## 7. Read-backs before S8 and the proof at S9

Before S8 (intake on), record together: the template's `rootfs` line and the
sha256 of the preload file inside it (A4 method on the referenced disk);
the Controller's image line (A6 method); `<new-agentd>`, `<new-manifest>`,
`<pinned>` and the source commit of the mirror; plan P14 (cluster DNS); S5's
result. They must name the same image.

What this procedure cannot prove offline, and S9 must observe: the clone of
the new template disk by the Controller's token; the worker's K3s agent
importing the archive at first boot (the image listed by digest in that
node's containerd before the Job's Pod starts, readable from the K3s guest as
the node's image list); the Pod starting with `<new-manifest>` (the Pod's
`imageID`); the new `codex-agentd` serving the new worker protocol to the
new Controller; and release of the worker. Any failure before the Job is
created leaves no Job; a Pod in `ImagePullBackOff` means the image or its
digest name is missing on the node (check A2's index and A4's file).

## 8. Rollback summary

- Image only (A6 back): restore the saved environment file and restart once.
  The template may keep the new disk or go back with A5's rollback; the
  Controller and template must name the same image before intake is on.
- Template (A5 back): switch the pointer back to `disk-<n>`; every later
  clone gets the old image again.
- Nothing is deleted on rollback. The new disk, the archives and the K3s
  server image names stay until the owner decides otherwise.
- A rollback after S9 has started a worker follows plan section 9: the worker
  already created keeps the image it imported.

## 9. Open items

- **S5**: whether the Controller's configured token is the token with
  `VM.Clone` on the template, and whether a clone with it succeeds. Only a
  real clone shows it; P16-style GETs cannot (the role has no `VM.Audit`).
- **B6**: whether this guest's Python and zlib reproduce the recorded
  manifest digest from the old layer.
- **D1**: the source mirror stays at `74ae5a3` unless the owner decides to
  advance both mirrors in a separate change.
- The K3s air-gap import at first boot is re-proven only by S9.
- Who moved the template's earlier volumes and the lane's archives on
  2026-11-11 and 2026-11-30 is not recorded.
- The image helpers are not in this repository and were reviewed only inside
  the revival lane (four reviews, the last an APPROVE of the exact hashes in
  1.2). Bringing them into the repository with tests is a separate change.
