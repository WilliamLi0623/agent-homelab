# Worker image rebuild and activation procedure (2026-12-07)

Status: **procedure only. Nothing in this document has been executed.** It
closes open question Q2 of
`docs/development/controller-redeploy-from-main-plan-20261204.md` ("the plan")
by recording how the current worker image was built and made available to the
workers, and it gives the steps that build a worker image from the deploy
commit and activate it (plan gate G4, step S6). The plan marks G4 and S6
**OWNER**; this procedure therefore asks the owner's confirmation of each live
step in section 6, a stricter rule than the routine delegation in AGENTS.md
(owner decision of 2026-11-30). This procedure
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
| `<build-guest>`, `<build-guest-ctid>` | the development guest (and its container ID) that holds the reviewed image helpers and builds `codex-agentd` |
| `<helper-dir>` | the lane's helper directory on `<build-guest>` (holds `derive_image.py`, `make_worker_layer.py`, `test_derive_image.py` and the `candidate-b5fe` artifacts) |
| `<k3s-build-dir>` | the lane's root-only build directory on the K3s guest (holds the base image archive and the v4 build receipts) |
| `<pool-record-dir>` | a new root-only directory on the host's ZFS pool storage (not the host root filesystem, not `/tmp`) for this procedure's intents, receipts, archives and mount point |
| `<work>` | a new private work directory on `<build-guest>` |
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
  built (its containerd lists the base image and the r4 candidate under tag
  names only, and the e125, v3 and final v4 images under both tag and digest
  names), but no Job uses them.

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

## 2. Space and where files live

Measured on 2026-12-07 (private facts file has the byte counts):

- The host filesystem that backs `<storage>` is at 95%, about 24.4 GB free.
  It also holds the raw disks of the **running** Controller guest, the K3s
  guest, the build guest and other running guests. Those disks are sparse and
  their logical sizes exceed the free space many times over, so any of them
  can take the free space; at 0 bytes free those guests get I/O errors (the
  Controller's database among them). This happened on 2026-11-30 (about 1.5 GB
  free).
- The current template disk occupies 5.91 GB (allocated, `du -B1`) of its
  16 GiB. Inside it, the ext4 filesystem uses about 2.6 GB; the rest are
  blocks freed by the lane's earlier replacements, which stay allocated in the
  raw file. Placing a new archive in the copy can therefore allocate up to the
  archive's size again (about 0.89 GB), because ext4 may write it into blocks
  that are still holes in the raw file.
- The K3s guest root has about 14 GB free, the build guest about 23 GB. Both
  guests' disks are on the same host filesystem, so their build writes
  (section 5 and A2: about 4 GB on the K3s guest, under 1 GB on the build
  guest) also reduce the host's free space. That is why A4's check is made
  immediately before A4, after the build.

Placement: every new file of this procedure on the **host** goes to
`<pool-record-dir>`, a new root-only directory on the host's ZFS pool storage
(10 TB free), never on the host root filesystem and never in the host's
`/tmp`. Only the new template disk itself must be on `<storage>`, next to
the current one (a template root disk on another storage type would be a
different change).

**A4 minimum.** Immediately before A4a, `df -B1 --output=avail` of the
filesystem of `<storage>` must be at least

  `allocated(disk-<n>)` (`du -B1`, 5.91 GB today)
  + `size(<pinned>)` (about 0.89 GB)
  + **10 GiB reserve**,

that is about **17.5 GB today**. If it is less, A4 does not start; the
owner frees or adds space first (nothing is deleted by this procedure). The
reserve is sized from the measurements above: the build work alone moves
about 5 GB between the guests' disks during the procedure; the remaining
5 GiB cover ordinary growth of the running guests' disks and the journal
(0.5 GB today) for the duration of A4. On today's numbers (24.4 GB free,
about 4.3 GB of build writes, about 6.8 GB for the copy and its archive) the
filesystem keeps about 12.6 GB free after A4; if A4 starts at exactly the
minimum, about 10.7 GB. In that edge case A4h's 10 GiB stop (10.74 GB) can
trigger right after A4e; that is safe (the copy is still referenced by
nothing) and means the owner frees space before A5.
During A4 nobody runs builds, CI or large copies on the guests whose disks
are on that filesystem. Free space is recorded before and after A3, each
A4 sub-step and A5; A4b and A4h stop if free space falls below 10 GiB.

**Before every build step that writes on a guest whose disk is on that
filesystem**, the host's free space (`df -B1 --output=avail` of the
filesystem of `<storage>`, run on the host) must be at least the A4 minimum
plus the writes still to come from that step through A2c, so that A4 can
still start afterwards; and the guest's own free space must exceed the
step's write by at least 1 GB. Otherwise the step does not start. Measured
or derived writes:

| Step | Guest | Write | Host minimum before the step (today) |
| --- | --- | --- | --- |
| B1 | build | about 0.4 GB (two builds: Go cache 0.15 GB, source 13 MB and binary 16.5 MB each, measured) | A4 minimum + 4.4 GB (about 21.9 GB) |
| B4 | build | about 0.3 GB (layer 0.29 GB, mirror 6 MB) | + 4.0 GB (about 21.5 GB) |
| A1 | K3s | about 0.3 GB (layer and two scripts) | + 3.7 GB (about 21.2 GB) |
| B6 | K3s | about 1.0 GB (0.89 GB archive, 0.09 GB temporary gzip) | + 3.4 GB (about 20.9 GB) |
| B7 | K3s | about 1.0 GB (as B6) | + 2.4 GB (about 19.9 GB) |
| A2a | K3s | about 0.5 GB (inferred, D2; measured by `du` before and after) | + 1.4 GB (about 18.9 GB) |
| A2c | K3s | about 0.9 GB (the pinned archive) | + 0.9 GB (about 18.4 GB) |

A shortfall found early lets the owner add or free space before anything is
written; this procedure deletes nothing to make room.

## 3. Decisions before any live step (OWNER)

| # | Decision | Recommendation |
| --- | --- | --- |
| D1 | **Source commit in the image's mirror.** The Controller resolves a task's ref to a commit in its own mirror at `<mirror>` (Controller guest) and the worker checks that commit out from the mirror inside the image (same path; both repository policies use the `file` transport). The image's mirror must therefore contain every commit the Controller can pin. Both mirrors are at `74ae5a3` today, 197 commits behind `main`; tasks run against that tree. | For S9, keep `74ae5a3` (the Controller mirror is unchanged, and the new layer differs from the old one only in `codex-agentd`). Advancing to a newer `main` is a later, separate change of **both** mirrors: a new image built with the new mirror first, then the Controller guest's mirror, never the reverse. |
| D2 | **Where the digest name is added.** A2 imports the image into the running K3s server's containerd: it adds two image names, about 0.1 GB of content and about 0.3 GB of unpacked snapshot (inferred: the 12 base layers are shared with images already there); it removes nothing, and no Pod uses them. | Keep the lane's reviewed path (A2). An offline alternative (writing the second index entry without containerd) would change a reviewed helper and needs its own review; not proposed here. |
| D3 | **Template disk copy and host space.** A new unreferenced file `disk-<n+1>` on `<storage>` (about 6.8 GB on a 95%-full filesystem that holds running guests' disks, section 2), loop-mounted on the host (`nodev,nosuid,noexec`) to replace the preload file; all other new host files on the ZFS pool. | Approve A4 with the section 2 minimum; the current disk is never mounted or written. |
| D4 | **Pointer switch.** Every later clone of `<template-id>` gets the new disk. A new Session runtime (same template, 1.1) then gets a root filesystem identical to today's except the one preload file. Besides the Controller's principals, the Session principal and the frozen W12 ops principal hold clone rights on the template; the W12 path is outside the intake pause (it is frozen and runs nothing). | Approve A5 while intake is paused (no Controller or Session clone can start). |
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
| Template | host | `pct config` as in 1.4; preload file sha256 in the current disk = `e6d6e2bd…` (`debugfs -c -R "cat /var/lib/rancher/k3s/agent/images/<preload-file>" <disk> \| sha256sum`); its `debugfs -c -R "stat …"` (owner 0:0, mode 0600, `File ACL: 0`, the expected size) and `ea_list` (no attribute lines) recorded as the reference for A4h, each under the debugfs rule of section 6 |
| Controller | Controller guest | exactly one `KUBERNETES_WORKER_IMAGE` line in `controller-live.env`, naming `ac71b2fc…`; the running process's environment holds that value (A6 method); intake paused (`GET /v1/health` `"intake":"paused"`); plan P7 zero work in flight |

Any mismatch stops the procedure.

## 5. Build and offline verification (no live system changes)

On `<build-guest>`, as the build user, in a new private work directory
`<work>` (`umask 077`), with `GOPROXY=off`, `GOFLAGS=` and an isolated
`GOCACHE`:

- **B1 Worker binary.** As plan section 3, for `./cmd/agentd` only:
  `git verify-commit <new-commit>`; clean exact checkout;
  `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -mod=readonly -trimpath -buildvcs=false -o out/codex-agentd ./cmd/agentd`;
  twice in two empty directories; require identical bytes and
  `<new-agentd>` = the install manifest's `codex-agentd` value
  (`6815db4c…` for `0332343`). A different value stops the procedure.
- **B2 Helper tests.** Copy the three approved helpers into `<work>`, verify
  their hashes, then
  `PYTHONDONTWRITEBYTECODE=1 python3 -m unittest -v test_derive_image`; expect
  five tests, exit 0. Re-verify the three hashes afterwards.
- **B3 Mirror from the old layer.** The old layer already carries the
  `74ae5a3` mirror (the same pack as the Controller guest's mirror, 1.2), so
  the Controller guest is not read at all:

  ```sh
  mkdir -m 0700 <work>/old-layer && tar -x -C <work>/old-layer \
    -f <helper-dir>/candidate-b5fe/worker-v4-layer.tar opt/codex-repositories
  M=<work>/old-layer/<mirror>          # the bare repository inside the layer
  git --git-dir="$M" rev-parse refs/heads/main   # 74ae5a361fa9deba905d61f94f9712a71fc01e82
  git --git-dir="$M" fsck --full --strict        # exit 0
  ```
- **B4 Layer.**

  ```sh
  python3 make_worker_layer.py --agentd out/codex-agentd \
    --agentd-sha256 <new-agentd> --source "$M" \
    --source-commit 74ae5a361fa9deba905d61f94f9712a71fc01e82 \
    --output <work>/worker-layer.tar          # --goroot defaults to /usr/local/go
  ```

  It refuses an existing output, checks the pin and fsck, validates the
  result and writes `worker-layer.json`.
- **B5 Layer comparison.** `python3 -I check_image.py layers
  <helper-dir>/candidate-b5fe/worker-v4-layer.tar <work>/worker-layer.tar`
  (script below). With D1's recommendation the only difference must be the
  content and size of `usr/local/bin/codex-agentd`; anything else stops the
  procedure and is explained first.

Then on the K3s guest, as root, after `cd <k3s-record-dir>` (created in A1;
B6 and B7 write relative output names there), with
the new layer, the approved `derive_image.py` and `check_image.py`
transferred in A1. On the K3s guest `k3s` is not on the `PATH` under
`pct exec`; every command uses `/usr/local/bin/k3s`.

- **B6 Determinism control.** Derive once more from the **old** layer:

  ```sh
  python3 -I derive_image.py --base <k3s-build-dir>/base-image.tar \
    --base-manifest sha256:d2c1eecde21b42348fad359e2de8995e2a6964a0cea989a6c6ceded4422e1818 \
    --layer <k3s-build-dir>/worker-v4-layer.tar --output control.tar \
    --reference localhost/codex-worker:control-b5fe \
    --agentd-sha256 479949288259ce5deb3804976b821373e90b17f88a8f80be7f20087bc1dd17ac \
    --source-commit 74ae5a361fa9deba905d61f94f9712a71fc01e82
  ```

  Expected manifest `sha256:ac71b2fc…` and config `sha256:e37c0cc8…`, which
  shows that the base, the helper and this guest's Python and zlib still
  produce the recorded image. **OPEN:** if they differ, the gzip bytes are the
  likely cause (a different zlib); record both and ask the owner before
  continuing (the derived image is then still valid but not comparable byte
  for byte).
- **B7 Derive.** The same command with `--layer worker-layer.tar`,
  `--agentd-sha256 <new-agentd>`, `--output worker-image.tar` and
  `--reference localhost/codex-worker:<tag>` (`<tag>` =
  `main-<short-commit>-<short-agentd>`). Record the printed JSON:
  `<new-manifest>`, config, layer digest, diff_id.
- **B8 Offline verification.** `python3 -I check_image.py image control.tar
  worker-image.tar worker-layer.tar <new-agentd>` exits 0 (script below);
  when B6 reproduced the recorded image, add the fifth argument
  `sha256:ac71b2fc3645f962141ba588fdd06301e08b02b072eaebb65c6076b7197a9bbc`
  so the control manifest is checked too.

The A1b dry run was run on 2026-12-07 against copies of those lane
archives streamed read-only to the author's machine (not on a guest); all
seven cases gave the expected result. Before that, the script was run
against synthetic archives for each pass and fail case it claims to detect.

`check_image.py` (standard library only, read-only; its sha256 is recorded
before the first use and re-checked before each use):

```python
#!/usr/bin/env python3
"""Read-only checks for the worker image procedure (B5, B8, A1b, A2c).

Every check fails closed: a missing member, an unreadable file or any
exception ends the program with a non-zero exit status.
"""
import gzip, hashlib, io, json, sys, tarfile

def sha_stream(f):
    h = hashlib.sha256()
    for block in iter(lambda: f.read(1 << 20), b""):
        h.update(block)
    return h.hexdigest()

def members(path):
    """name -> (type, mode, uid, gid, size, sha256 of content or '')."""
    out = {}
    with tarfile.open(path, "r:") as t:
        for m in t:
            h = sha_stream(t.extractfile(m)) if m.isfile() else ""
            out[m.name] = (m.type, m.mode, m.uid, m.gid, m.size, h)
    return out

def layers(old, new):
    a, b = members(old), members(new)
    diff = sorted(n for n in set(a) | set(b) if a.get(n) != b.get(n))
    print("differing members:", diff)
    if diff != ["usr/local/bin/codex-agentd"]:
        sys.exit("layer differs beyond codex-agentd")
    if a[diff[0]][:4] != b[diff[0]][:4]:
        sys.exit("codex-agentd type, mode or owner differs")

class Archive:
    """An OCI layout archive whose blobs are all verified against their names."""
    def __init__(self, path):
        self.path = path
        self.blobs = {}          # hex digest -> size
        self.small = {}          # hex digest -> bytes, for blobs under 1 MiB
        with tarfile.open(path, "r:") as t:
            self.index = json.loads(t.extractfile("index.json").read())
            for m in t:
                if not (m.name.startswith("blobs/sha256/") and m.isfile()):
                    continue
                name = m.name.rsplit("/", 1)[1]
                if m.size < (1 << 20):
                    data = t.extractfile(m).read()
                    digest = hashlib.sha256(data).hexdigest()
                    self.small[name] = data
                else:
                    digest = sha_stream(t.extractfile(m))
                if digest != name:
                    sys.exit("blob digest mismatch: " + m.name)
                self.blobs[name] = m.size

    def need(self, descriptor):
        """The descriptor's blob exists with the descriptor's size."""
        name = descriptor["digest"].removeprefix("sha256:")
        if self.blobs.get(name) != descriptor["size"]:
            sys.exit("blob missing or size differs: " + descriptor["digest"])
        return name

    def manifest(self, descriptor):
        m = json.loads(self.small[self.need(descriptor)])
        c = json.loads(self.small[self.need(m["config"])])
        for layer in m["layers"]:
            self.need(layer)
        if len(c["rootfs"]["diff_ids"]) != len(m["layers"]):
            sys.exit("diff_ids and layers differ in number")
        return m, c

def check_image(control, new, raw_layer, agentd, control_manifest=None):
    ca, na = Archive(control), Archive(new)
    if len(ca.index["manifests"]) != 1 or len(na.index["manifests"]) != 1:
        sys.exit("derived archive must have one manifest")
    if control_manifest and ca.index["manifests"][0]["digest"] != control_manifest:
        sys.exit("control manifest is not " + control_manifest)
    if na.index["manifests"][0].get("platform") != {"os": "linux", "architecture": "amd64"}:
        sys.exit("platform")
    cm, cc = ca.manifest(ca.index["manifests"][0])
    nm, nc = na.manifest(na.index["manifests"][0])
    if len(nm["layers"]) != 13 or nm["layers"][:12] != cm["layers"][:12]:
        sys.exit("base layers differ")
    with open(raw_layer, "rb") as f:
        raw = f.read()
    if nc["rootfs"]["diff_ids"][-1] != "sha256:" + hashlib.sha256(raw).hexdigest():
        sys.exit("diff_id is not the raw layer")
    cc["rootfs"]["diff_ids"][-1] = nc["rootfs"]["diff_ids"][-1]
    if cc != nc:
        sys.exit("config differs beyond the last diff_id")
    with tarfile.open(new, "r:") as t:
        gz = t.extractfile("blobs/sha256/" + nm["layers"][-1]["digest"][7:]).read()
    if gzip.decompress(gz) != raw:
        sys.exit("layer blob does not gunzip to the raw layer")
    with tarfile.open(fileobj=io.BytesIO(raw)) as t:
        if sha_stream(t.extractfile("usr/local/bin/codex-agentd")) != agentd:
            sys.exit("codex-agentd hash")
    print("image ok manifest", na.index["manifests"][0]["digest"], "config", nm["config"]["digest"])

def pinned(path, manifest, tag_ref, derived=None):
    a = Archive(path)
    entries = a.index["manifests"]
    names = sorted(e["annotations"]["io.containerd.image.name"] for e in entries)
    want = sorted([tag_ref, "localhost/codex-worker@" + manifest])
    if names != want or {e["digest"] for e in entries} != {manifest}:
        sys.exit("pinned index: %r" % names)
    m, _ = a.manifest(entries[0])           # manifest, config and every layer present
    if derived:                             # same layer set as the derived archive
        d = Archive(derived)
        dm, _ = d.manifest(d.index["manifests"][0])
        if [l["digest"] for l in m["layers"]] != [l["digest"] for l in dm["layers"]] \
                or m["config"]["digest"] != dm["config"]["digest"]:
            sys.exit("pinned layers or config differ from the derived archive")
    print("pinned ok", names)

if __name__ == "__main__":
    cmd, args = sys.argv[1], sys.argv[2:]
    {"layers": layers, "image": check_image, "pinned": pinned}[cmd](*args)
```

Every blob is hashed against its name; `pinned` and `image` also require
the manifest blob, the config blob and every layer blob to exist with the
descriptor's size, so a missing or truncated blob fails. `check_image` holds
the raw layer (about 0.3 GB) and the new layer blob in memory.

## 6. Activation (live steps; each one owner-confirmed)

**Fail-closed read-backs.** A read-back passes only when its command exits
with the stated status **and** prints the stated positive value; empty output,
`command not found` or an error message never pass. A4a first proves each
host tool with its own `command -v` (one call per tool, each exit 0):
`debugfs`, `e2fsck`, `losetup`, `findmnt`, `python3`, `sha256sum`, `cmp`,
`install`. `getfattr` is not installed on the host and is not used. `debugfs`
exits 0 even when a path does not exist (measured), so every `debugfs`
read-back is run as `debugfs -c -R "<request>" <disk> 2><err>` and passes only
if `<err>` holds exactly the one version banner line and stdout shows the
expected content (a listing must include its `.` and `..` entries; a `cat`
is checked by its sha256, never by emptiness). `losetup -j <file>` also exits
0 for a missing file, so it is only used after `stat <file>` exits 0.

Rules for every step: read the exact target first; write a durable intent
(one JSON line: time, step, command, target, expected result; root 0600) in
`<pool-record-dir>/intents.jsonl` (on the K3s guest: in `<k3s-record-dir>`)
before the submission; make **one** submission; write its exit code and
read-back as the receipt; stop on any anomaly. An interrupted or UNKNOWN step
is settled by reading back the state named in its row, never by running it
again blindly. Steps A1-A4 change nothing the Controller or a clone reads;
A2 does change the running K3s server's image store (D2). A5 and A6 are the
activation; both happen while the intake pause is on, so no clone and no Job
can start between them.

Placeholders for this section: `<disk-n>` and `<disk-n1>` are the full host
paths of `vm-<template-id>-disk-<n>.raw` and `…-disk-<n+1>.raw` in the
storage's image directory; `<mnt>` is a new empty directory under
`<pool-record-dir>`; `<loop>` is the loop device A4c attaches.

| Step | What (one submission) | Read-back | Interrupted or UNKNOWN | Rollback |
| --- | --- | --- | --- | --- |
| A1 | Stage: `install -d -m 0700 <pool-record-dir>`; `pct pull <build-guest-ctid> <work>/<file> <pool-record-dir>/<file>` for `worker-layer.tar`, `derive_image.py` and `check_image.py` (one per file; sha256 on arrival equals the build guest's); then `pct exec <k3s-ctid> -- install -d -m 0700 <k3s-record-dir>` and `pct push <k3s-ctid> <pool-record-dir>/<file> <k3s-record-dir>/<file>` for each | sha256 of each file on arrival (pool and K3s guest) equals the source; guest and host free space | re-hash what arrived; pull or push only a missing or differing file, to a new name | none needed; files stay as evidence |
| A1b | Dry run of the checks on the **existing** lane archives (read-only, K3s guest, `cd <k3s-build-dir>`, `C=<k3s-record-dir>/check_image.py`): (1) `python3 -I $C layers worker-v4-layer.tar worker-v4-layer.tar` must **fail** (no `codex-agentd` difference; B5 requires exactly one); (2) `python3 -I $C layers worker-v4-layer.tar r4-worker-layer.tar` must fail (mirror and other members differ); (3) `python3 -I $C image worker-v4-image.tar worker-v4-image.tar worker-v4-layer.tar 479949288259ce5deb3804976b821373e90b17f88a8f80be7f20087bc1dd17ac sha256:ac71b2fc3645f962141ba588fdd06301e08b02b072eaebb65c6076b7197a9bbc` must **pass**; (4) the same with `<new-agentd>` in place of the old agentd hash must fail; (5) `python3 -I $C pinned worker-v4-image-pinned.tar sha256:ac71b2fc… localhost/codex-worker:controller-revival-packbound-v4 worker-v4-image.tar` must **pass**; (6) `python3 -I $C pinned e125-worker-image.tar sha256:d3a659c38102e3c913283a0cf7b91cc5ba1d8f8d4ade35aaac9f05fb764dc618 localhost/codex-worker:controller-revival-e125-57fc57bf` must fail (tag-only); (7) case 5 with `e125-worker-image.tar` as the derived archive must fail (different layers) | exit status of each case as stated (0 for pass, non-zero for fail, with the script's own message) | repeat (read-only) | — |
| A2a | Import: `pct exec <k3s-ctid> -- /usr/local/bin/k3s ctr -n k8s.io images import <k3s-record-dir>/worker-image.tar` | `/usr/local/bin/k3s ctr -n k8s.io images ls name==localhost/codex-worker:<tag>` lists exactly `<new-manifest>` (byte-equal to B7's printed value); `du -sh` of the guest's containerd directory before and after | read back by that listing; an import that is present is complete (its digest is content-addressed); if absent, record and ask before a second import | none needed (names added, nothing removed) |
| A2b | Digest name: `pct exec <k3s-ctid> -- /usr/local/bin/k3s ctr -n k8s.io images tag localhost/codex-worker:<tag> localhost/codex-worker@<new-manifest>` | `images ls name==localhost/codex-worker@<new-manifest>` lists `<new-manifest>` | read back by that listing | none needed |
| A2c | Export both names: `pct exec <k3s-ctid> -- /usr/local/bin/k3s ctr -n k8s.io images export <k3s-record-dir>/worker-image-pinned.tar localhost/codex-worker:<tag> localhost/codex-worker@<new-manifest>` | `python3 -I check_image.py pinned <k3s-record-dir>/worker-image-pinned.tar <new-manifest> localhost/codex-worker:<tag>` exits 0 (two entries, one per name, both `<new-manifest>`, every blob verified); record sha256 `<pinned>` and size | if the file exists, check it; if the check fails, export to a new file name, never over the old one | none needed |
| A3 | Pull to the pool: `install -d -m 0700 <pool-record-dir>`; `pct pull <k3s-ctid> <k3s-record-dir>/worker-image-pinned.tar <pool-record-dir>/worker-image-pinned.tar` | sha256 = `<pinned>`; host root free space unchanged | re-hash; pull to a new name if the file is incomplete | none needed |
| A4a | Pre-check (read-only): `pct config <template-id>` names `<disk-n>`; `test ! -e <disk-n1>`; `stat -c '%i %s %Y' <disk-n>` and `sha256sum <disk-n>` recorded; section 2 minimum holds; `stat` exit 0 then `losetup -j` (exit 0, no output) for `<disk-n>`; `e2fsck -fn <disk-n>` exit 0; each tool's `command -v` exit 0 | as stated | repeat (read-only) | — |
| A4b | Copy: `cp --sparse=always --reflink=never <disk-n> <disk-n1>` | `stat -c '%U:%G %a %s' <disk-n1>` = `root:root 600 <size of disk-n>`; `sha256sum <disk-n1>` = `<disk-n>`'s; `du -B1`; free space ≥ 10 GiB | the copy is complete only when size **and** sha256 equal the source's. If not: the partial file is referenced by nothing; record its state and ask the owner (it is not deleted by this procedure); never copy over it | — (unreferenced) |
| A4c | Check the copy: `e2fsck -fn <disk-n1>` | exit 0 | repeat (read-only) | — |
| A4d | Mount only the copy: `install -d -m 0700 <mnt>`; `mount -o loop,nodev,nosuid,noexec <disk-n1> <mnt>` | `findmnt -n -o SOURCE,TARGET,OPTIONS <mnt>` shows `<loop>` with `nodev,nosuid,noexec`; `losetup -a` shows `<loop>` backed by `<disk-n1>` only | read `findmnt` and `losetup -a`: if mounted, continue; if a loop exists without a mount, detach only that `<loop>` (`losetup -d <loop>`) after confirming its backing file is `<disk-n1>` | `umount <mnt>`; `losetup -d <loop>` if still attached |
| A4e | Place: `install -o root -g root -m 0600 <pool-record-dir>/worker-image-pinned.tar <mnt>/var/lib/rancher/k3s/agent/images/<preload-file>` (replaces the old file in the copy only) | `ls -la <mnt>/var/lib/rancher/k3s/agent/images` lists exactly `<preload-file>`; `sha256sum` = `<pinned>`; `stat -c '%U:%G %a %s'` = `root:root 600 <size>`; `python3 -I -c 'import os,sys; x=os.listxattr(sys.argv[1]); print(len(x)); sys.exit(0 if not x else 1)' <file>` exits 0 and prints `0` (a missing file or any error exits non-zero; the old file had no xattrs) | re-hash the file in the copy; if it differs, run A4e once more only after recording the state (the copy is still unreferenced) | — |
| A4f | Sync and unmount: `sync -f <mnt>`; `umount <mnt>`; `losetup -d <loop>` if `losetup -a` still lists it | `stat <mnt>` exit 0, then `findmnt <mnt>` exit 1 (not mounted); `stat <disk-n1>` exit 0, then `losetup -j <disk-n1>` exit 0 with no output | read `findmnt` and `losetup -a`; act only on the copy's own mount and loop | — |
| A4g | Check again: `e2fsck -fn <disk-n1>` | exit 0 | repeat (read-only) | — |
| A4h | Read back the copy without mounting: `debugfs -c -R "ls -l /var/lib/rancher/k3s/agent/images" <disk-n1>`; `debugfs -c -R "cat …/<preload-file>" <disk-n1> \| sha256sum`; `debugfs -c -R "stat …/<preload-file>"` and `ea_list`; the drop-in's sha256; `ls -l /etc/rancher/node`; `ls -l /var/lib/rancher/k3s/agent` | each under the debugfs rule: the images listing shows `.`, `..` and exactly `<preload-file>`; its sha256 `<pinned>`; `stat` shows owner 0:0, mode 0600, `File ACL: 0` and the expected size, and `ea_list` prints no attribute line, as the old file (section 4); drop-in sha256 `186f82d3…`; the `/etc/rancher/node` listing shows exactly `.` and `..`; the `agent` listing shows exactly `.`, `..`, `images` and `etc`. `<disk-n>`: inode, size, mtime and sha256 unchanged from A4a; `pct config` unchanged; free space ≥ 10 GiB | repeat (read-only) | — |
| A5 | Pointer switch: `pct set <template-id> --rootfs <storage>:<template-id>/vm-<template-id>-disk-<n+1>.raw,size=16G` (intake paused; no clone in flight: plan 4.4 shows no running guest in the worker range and no `vzclone` task) | `pct config`: only the `rootfs` line changed, `template: 1` still set; `<disk-n>` still present (no `unused` entry expected, as the lane observed); `pvesm list` shows both volumes | read `pct config`: the pointer is either the old or the new volume; never submit again without reading it | `pct set <template-id> --rootfs <storage>:<template-id>/vm-<template-id>-disk-<n>.raw,size=16G` (one submission, same read-back) |
| A6a | Save: `cp -p <config-dir>/controller-live.env <config-dir>/controller-live.env.before-<short-manifest>` | `cmp` of the two files exit 0; mode 0600 root | read back by `cmp` | — |
| A6b | Edit one line: `sed -i 's#^KUBERNETES_WORKER_IMAGE=.*#KUBERNETES_WORKER_IMAGE="localhost/codex-worker@<new-manifest>"#' <config-dir>/controller-live.env` (the file holds credentials: never print it) | key-name lists of both files (plan P3 method) are non-empty, have the recorded number of names and equal sha256; `cmp -s <saved> <file>` exits 1 (changed); `python3 -I -c 'import sys; a=open(sys.argv[1],"rb").read().split(b"\n"); b=open(sys.argv[2],"rb").read().split(b"\n"); d=sum(x!=y for x,y in zip(a,b))+abs(len(a)-len(b)); n=b.count(sys.argv[3].encode()); o=sum(sys.argv[4].encode() in l for l in b); print(d,n,o); sys.exit(0 if (d,n,o)==(1,1,0) else 1)' <saved> <file> 'KUBERNETES_WORKER_IMAGE="localhost/codex-worker@<new-manifest>"' ac71b2fc` exits 0 and prints `1 1 0` (counts only) | read back by those counts | `cp -p <saved> <config-dir>/controller-live.env` |
| A6c | One `systemctl restart codex-controller-v3` | new `MainPID`; **effective value**: `python3 -I -c 'import sys; e=open(sys.argv[1],"rb").read().split(b"\0"); n=e.count(sys.argv[2].encode()); o=sum(sys.argv[3].encode() in x for x in e); print(n,o); sys.exit(0 if (n,o)==(1,0) else 1)' /proc/<pid>/environ 'KUBERNETES_WORKER_IMAGE=localhost/codex-worker@<new-manifest>' ac71b2fc` exits 0 and prints `1 0` (an unreadable file exits non-zero; counts only, the environment is never printed; `systemctl show -p Environment` does not list environment-file values); then plan section 8's L12 read-back: binary hash, `GET /v1/health` `"intake":"paused"`, exactly one `controller intake PAUSED` journal line for this start, no row change (plan S0 snapshot) | read `systemctl show -p MainPID -p ActiveState -p NRestarts` and the journal; never restart again without that read-back | restore the saved file (A6b rollback) and one restart, same read-back with the old digest |

The gateway and UI backend need no change: only the Controller reads
`KUBERNETES_WORKER_IMAGE`.

**Caution while both volumes exist.** `<disk-n>` (after A5) and `<disk-n1>`
(before A5) are files named after the template but not referenced by its
configuration. `pct rescan` would register such a file as `unusedN` on the
template, and destroying the template removes its `unused` volumes. Nobody
runs `pct rescan` or a destroy of the template while this procedure's
volumes exist; the owner decides their retention later.

## 7. Read-backs before S8 and the proof at S9

Before S8 (intake on), record together: the template's `rootfs` line and the
sha256 of the preload file inside it (A4h method on the referenced disk);
the Controller's image line and its effective value (A6b and A6c methods);
`<new-agentd>`, `<new-manifest>`, `<pinned>` and the source commit of the
mirror; plan P14 (cluster DNS); S5's result. They must name the same image.

What this procedure cannot prove offline, and S9 must observe: the clone of
the new template disk by the Controller's token; the worker's K3s agent
importing the archive at first boot (the image listed by digest in that
node's containerd before the Job's Pod starts, readable from the K3s guest as
the node's image list); the Pod starting with `<new-manifest>` (the Pod's
`imageID`); the new `codex-agentd` serving the new worker protocol to the
new Controller; and release of the worker. Any failure before the Job is
created leaves no Job; a Pod in `ImagePullBackOff` means the image or its
digest name is missing on the node (check A2c's index and A4h's file).

## 8. Rollback summary

- The new template disk holds **only** the new image (A4e replaces the
  file), so a clone of it cannot run the old image. The Controller's image
  and the template pointer are therefore rolled back **together**: A6
  rollback (restore the saved file, one restart) and A5 rollback (pointer
  back to `<disk-n>`), in that order, while intake is paused. Rolling back
  only one of them leaves every new worker in `ImagePullBackOff`.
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
- `pct rescan` and template destroy must not run while unreferenced
  template volumes exist (section 6, caution).
- The image helpers are not in this repository and were reviewed only inside
  the revival lane (four reviews, the last an APPROVE of the exact hashes in
  1.2). Bringing them into the repository with tests is a separate change.
