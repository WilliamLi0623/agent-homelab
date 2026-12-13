# Worker image rebuild and activation procedure (2026-12-07)

Status: **revision 2026-12-11 (section 0).** The 2026-12-07 version was
executed on 2026-12-07/08 (B1-B8, A1-A6) and its image failed every task at
the first execution proof (S9) on 2026-12-11. Section 0 records the cause,
the chosen fix and the new mandatory in-image gate; the sections below are
changed in place where steps change (marked "rev. 2026-12-11"). Nothing of
revision 2026-12-11 has been executed. D8 was decided by the orchestrator on
2026-12-11 (wait for the agentd self-test); the owner approved D7 and D9-D13
as recommended on 2026-12-12. **Revision 2026-12-12 (D11):** the image helpers
are now in this repository (`tools/provisioning/worker_image_*.py`, with the
v5 change of 0.5) and every step below calls them there (0.5, "Implemented").
Section 0.8 gives the **current live state**, which
replaces the values of sections 1.1, 1.4 and 4. The original status follows. It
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

**Toolchain change 2026-12-13.** From the commit that updated
`golang.org/x/net` to v0.55.0 on, `go.mod` requires Go 1.25.0 and trees must
be built with **Go 1.27.5** (`tools/provisioning/build_binaries.py` and the
Ansible build role refuse every other version, including 1.24.11, 1.25.14
and 1.27.4). Before the next build, install Go 1.27.5 (official
`go1.27.5.linux-amd64.tar.gz`, sha256
`174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91` as published on
the Go download page, verified before unpacking) as `/usr/local/go` on
`<build-guest>`. The toolchain check of section 4 (input row "Go toolchain":
`go1.24.11` there) then expects `go1.27.5`, and B4 copies that toolchain into
the worker layer, so B5's rule that every `usr/local/go/…` member equals the
reference layer, and that `codex-agentd` is the only differing member, no
longer holds against the 2026-12-07 layer: the next rebuild needs a reviewed
B5 reference or comparison for the toolchain change before it runs. The
recorded hashes and results below stay as executed with Go 1.24.11; binaries
and images already deployed were built with 1.24.11 and stay valid until the
next rebuild (the deployed image's Go 1.24.11 serves its own pinned mirror
commit, whose `go.mod` still declares 1.22; it cannot build trees from this
commit on, so a mirror that names a newer commit needs the new layer).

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
| `<helper-dir>` | the lane's helper directory on `<build-guest>` (holds the v4 helpers `derive_image.py`, `make_worker_layer.py`, `test_derive_image.py` and the `candidate-b5fe` artifacts; rev. 2026-12-12: only its artifacts are still used) |
| `<tools>` (rev. 2026-12-12) | `tools/provisioning` inside `<tools-export>`, a new directory on `<build-guest>` holding a clean `git archive` export of `<new-commit>` (0.5, "How the tools reach the guests") |
| `<k3s-build-dir>` | the lane's root-only build directory on the K3s guest (holds the base image archive and the v4 build receipts) |
| `<pool-record-dir>` | a new root-only directory on the host's ZFS pool storage (not the host root filesystem, not `/tmp`) for this procedure's intents, receipts, archives and mount point |
| `<work>` | a new private work directory on `<build-guest>` |
| `<k3s-record-dir>` | a new root-only directory on the K3s guest for this procedure |
| `<controller-record-dir>`, `<drop-in-dir>` (rev. 2026-12-11) | a new root-only directory on the Controller guest for this procedure's intents and saved copies (as the redeploy plan's `<record-dir>`), and the Controller unit's drop-in directory that holds `zz-controller-revival.conf` |
| `<move-dir>` (rev. 2026-12-11) | the root-only pool directory that holds the files moved off the host on 2026-12-11, with its log and checksum lists |
| `<work-20261207>` (rev. 2026-12-11) | the 2026-12-07 work directory on `<build-guest>` (holds that run's `worker-layer.tar`) |
| `<preload-file>` | the file name of the preloaded archive in the template's K3s images directory (private facts file) |
| `<mirror>` | the bare source mirror path that both repository policies name (`Location`), inside the Controller guest and inside the worker image |
| `<new-agentd>` | the sha256 of `codex-agentd` built from `<new-commit>` |
| `<new-manifest>` | the manifest digest of the new image (`sha256:…`) |

`<new-commit>` is the deployed commit `0332343` (tree `be16ebb8…`), unless the
owner names a later reviewed `main` commit; section 3 explains why the worker
must match the deployed Controller.

## 0. Revision 2026-12-11: the image's Git is too old

### 0.1 Incident note

The image built on 2026-12-07/08 with this procedure (`<new-commit>` =
`40be8b4`, agentd `6815db4c…`, mirror pin `74ae5a3`) passed every check of
sections 4-6 and worked at platform level in S9 (clone, first-boot import,
Pod start, release), but the task failed in setup (`setup_failed`).

- **Cause.** The image's only Git is Debian bookworm's
  `1:2.39.5-0+deb12u3` (base layer 3). Since the changes after `b5fe833`
  (included in `40be8b4`), the worker's source
  acquisition (`internal/repositorysource`, `verifyCheckoutBudget` and the
  checkout) runs `git --attr-source=<commit> …` whenever the pinned tree has a
  `.gitattributes` file. `--attr-source` needs **Git >= 2.41**; Git 2.39
  exits 129 ("unknown option"), which the code maps to a resource error and
  then to `setup_failed`. The pinned commit has a `.gitattributes` file, so
  every task fails. Reproduced offline in a rootfs assembled from the image's
  own layers (read-only investigation of 2026-12-11).
- **Why the checks missed it.** B2-B8 and A1b check archive structure,
  hashes and the helper's own tests. The only Git they ran was the build
  guest's (2.53), never the image's. No step executed a binary of the image.
  Gate G (0.4) closes this gap: from now on the image's own `git` and
  `codex-agentd` run before any live step.
- Config cannot fix it: the worker's repository policy names one Git binary
  (`GitBinary`, today `/usr/bin/git`), and that path holds the old Git in the
  image.

### 0.2 Git usage of the worker (what the new Git must support)

Worker code at `40be8b4` (`cmd/agentd`, `internal/repositorysource`,
`internal/workspace`, `internal/workerartifact`):

| Use | Commands and options | Minimum Git |
| --- | --- | --- |
| Source fetch from the image's bare mirror (`file` transport, `protocol.allow=never` except `file`) | `init --bare --template= --object-format=`, `fetch --no-tags --no-write-fetch-head -- <mirror> <sha>`, `index-pack --verify --strict --max-input-size=`, `fsck --full --strict --no-reflogs`, `cat-file -t`, `rev-parse --verify` | 2.29 (`--object-format`) |
| Checkout budget | `ls-tree -r -t -l -z --full-tree`, then per blob `--attr-source=<sha> cat-file --filters --path=<p> <oid>` | **2.41** (`--attr-source`) |
| Checkout | `clone --template= --no-checkout --no-hardlinks`, `[--attr-source=<sha>] checkout --detach <sha> --`, `rev-parse --verify HEAD` | **2.41** |
| Process environment | `GIT_CONFIG_NOSYSTEM`, `GIT_CONFIG_GLOBAL`/`GIT_CONFIG_SYSTEM`=`/dev/null`, `GIT_ATTR_NOSYSTEM`, `GIT_CONFIG_COUNT`/`KEY_n`/`VALUE_n`, `-c fetch.writeCommitGraph=false`, `pack.writeReverseIndex=false` | 2.32 (`GIT_CONFIG_GLOBAL`/`SYSTEM`) |
| Result commit and export | `rev-parse --show-toplevel`, `add --all`, `diff --cached --quiet --exit-code`, `commit -m`, `rev-parse --verify HEAD^{commit}`; export into a new bare store with `protocol.allow=never` | old |

- **Network transports are not used** by the worker: the only source is the
  local mirror (`file`), every repository command sets `protocol.allow=never`
  except the configured transport, and the export writes a local store. No
  HTTP(S), SSH or credential helper is needed.
- **A fetch from the local mirror runs `git-upload-pack` through `PATH`**
  (Git prepends its exec path). Measured: with `git-upload-pack` absent from
  `/usr/bin`, the checkout fails at once. The Git installation must therefore
  provide `/usr/bin/git-upload-pack` (and, for consistency,
  `git-receive-pack` and `git-upload-archive`).
- **Path contract.** `GitBinary` must be an absolute, clean path to a regular
  executable file (`trustedExecutable`). The Controller sends the worker
  policy as a Secret byte-identical to its own worker policy file, which names
  `/usr/bin/git`. The commit step, the export and every model tool that runs
  `git` through `PATH=/usr/local/bin:/usr/bin:/bin` also find `/usr/bin/git`.
  The new Git therefore **replaces `/usr/bin/git`** in the image; the policy
  is not changed. No other Git (2.39 or any helper of it) may stay reachable
  on `PATH` or in the exec path.
- The Pod runs as the image's default user (root; the Job sets no security
  context) and the mirror is owned by 0:0, so ownership checks
  (`safe.directory`) do not apply; gate G runs with the same uid relation.
- Other external programs on the configured (tool-loop) route: `/usr/bin/prlimit`
  (util-linux 2.38.1, in the base) and `/bin/sh` (validation command). The
  `codex` CLI is used only on the native route and for an optional version
  probe at start.

### 0.3 Options for Git >= 2.41 and the choice

| Option | Finding (2026-12-11) | Verdict |
| --- | --- | --- |
| (a) Debian bookworm-backports `git` `.deb`s | The signed bookworm-backports index (InRelease verified with the base image's own Debian archive keyring) has **no `git` package**, and the snapshot archive lists no `~bpo12` Git ever. Trixie's `git` (`1:2.47.3-0+deb13u1`) depends on `libc6 >= 2.38`; the base has glibc 2.36. | Not available. Unpacking trixie `.deb`s would need trixie's glibc, that is a new base. |
| (b) **Git built from the signed upstream tarball inside the image's own base rootfs** | Built offline (no network, `bwrap`) with the base's own compiler and headers, so it links only against libraries the image already has: `libc.so.6` (2.36), `libz.so.1` (1.2.13), `libpcre2-8.so.0` (10.42). Two builds in different directories gave identical files; the installed tree is 27 MB (40 MB raw layer, 20 MB gzip). In a rootfs assembled from the image's layers plus this layer, the real source checkout of `74ae5a3` passed in 5.3-6.6 s and of current `main` in 6.4-7.9 s on one CPU. | **Chosen.** |
| (c) Newer base (Debian trixie variant of the base image) | Changes glibc, Python, Perl, every library and probably Node and the vendored `codex` tree of later layers; needs a new base image pulled from a registry (new supply-chain input, not offline) and re-validation of the codex CLI, the tool loop, nested runtime and all 12 base layers. | Rejected for this fix; a later, separate base refresh. |

**Why (b).** It changes only Git, keeps the 12 base layers and the worker
layer byte-identical, reuses the image's own toolchain (no ABI risk, no new
library), verifies its input by the upstream maintainer's signature, builds
without network and is reproducible. A static Git was considered and not
chosen: static glibc programs warn on NSS lookups and gain nothing here,
because the image already holds the exact libraries the dynamic build links
against. `RUNTIME_PREFIX` is not needed, because the build uses the image's
own prefix `/usr`.

**Inputs (rev. 2026-12-11; the private facts file has the values measured
on 2026-12-11).**

| Input | Expected |
| --- | --- |
| Upstream tarball | `git-<git-version>.tar.xz` from the upstream Git release directory of the kernel archive (exact URL in the private facts file); `<git-version>` = the newest maintenance release on the day, **2.56.1** on 2026-12-11 (tarball sha256 `f0b0bf89264b9bd2e1c640363e7529643989da76281600473c50745cd34a607f`, decompressed tar sha256 `8e444d00f44965089dacdbac48a3768a8bf19850d198270f46559dc0309fc9ce`) |
| Signature | `git-<git-version>.tar.sign` (detached signature over the **decompressed** tar), checked with `gpgv` against the release manager's key, primary fingerprint `96E07AF25771955980DAD10020D04E5A713660A7` (Junio C Hamano). The pass condition is a `VALIDSIG` status line whose **last field is that full primary fingerprint** (BG1 below); "Good signature" text alone is not enough. |
| Release key | Fetched from the kernel archive's `pgpkeys` repository (armored). **Independent anchor:** Git's own repository carries the same key as the blob of its tag `junio-gpg-pub`, fetched from the Git project's mirror on a different hosting service; the primary fingerprints of both copies must be equal to the one above (BK below). Debian's `git` source packages (bookworm, trixie, sid; source indexes verified with the base image's Debian archive keyring) carry **no** `debian/upstream/signing-key.asc`, so they cannot serve as the anchor (checked 2026-12-11). Public keyservers gave the same fingerprint to the reviewer, a weak check because a fingerprint lookup proves only the subkey binding. |
| Build root input | the **base image archive** `base-image.tar` of the lane (sha256 in the private facts file; manifest `sha256:d2c1eecde21b42348fad359e2de8995e2a6964a0cea989a6c6ceded4422e1818`, its 12 layers), on the K3s guest in `<k3s-build-dir>`; copied read-only through `<pool-record-dir>` to the build guest's tmpfs (BG0). It holds `gcc-12`, `make` and the zlib and pcre2 headers (base layer 4). Layers 5-12 do not touch `/usr/bin` or `/usr/lib` (checked). |

**First steps on the build guest (none has run there yet; each stops the
procedure on failure):**

- **BG-1 Sandbox smoke test.** As the build user:
  `bwrap --ro-bind / / --dev /dev --proc /proc --unshare-all --die-with-parent true`
  exits 0, and `bwrap --ro-bind / / --dev /dev --proc /proc --unshare-all --uid 0 --gid 0 --die-with-parent id -u`
  prints `0`. bwrap has run so far only on another, privileged guest; the
  build guest is an unprivileged container with nesting. If either fails,
  stop: the build and gate G need a different sandbox (decision first).
- **BG0 Build root.** `pct pull <k3s-ctid> <k3s-build-dir>/base-image.tar
  <pool-record-dir>/base-image.tar` and `pct push <build-guest-ctid>
  <pool-record-dir>/base-image.tar <bg>/base-image.tar` (the build guest's
  tmpfs); sha256 equal to the recorded value at each end; then
  `python3 -I <tools>/worker_image_rootfs.py --archive <bg>/base-image.tar
  --manifest sha256:d2c1eecd… --output <build-root> --expect-layers 12
  --sha256 usr/bin/x86_64-linux-gnu-gcc-12` (0.5): exit 0, the printed JSON
  has `"layers": 12`, and `<build-root>/usr/bin/gcc-12` is present (a
  symbolic link to `x86_64-linux-gnu-gcc-12`, which `--sha256` hashes). Then
  `mkdir <build-root>/build <build-root>/out` (mount points).
- **BK Key.** In a new `GNUPGHOME` (mode 0700) under `<bg>`:

  ```sh
  gpg --batch --with-colons --import-options show-only --import release-key.asc \
    | awk -F: '$1=="fpr"{print $10; exit}'           # must print the fingerprint
  git init -q --bare anchor.git
  git --git-dir=anchor.git fetch -q --depth=1 <git-project-mirror> \
    refs/tags/junio-gpg-pub:refs/tags/junio-gpg-pub
  git --git-dir=anchor.git cat-file blob 'junio-gpg-pub^{}' > anchor-key.asc
  gpg --batch --with-colons --import-options show-only --import anchor-key.asc \
    | awk -F: '$1=="fpr"{print $10; exit}'           # must print the same fingerprint
  gpg --batch --dearmor < release-key.asc > release-key.gpg
  ```

  (`<git-project-mirror>`: the Git project's repository URL on its second
  hosting service, in the private facts file.) `gpgv` accepts only a binary
  keyring: with the armored file it reports "No public key" and fails, hence
  `--dearmor`. A path for `--keyring` must contain a `/` (else `gpgv` looks
  in `GNUPGHOME`).
- **BG1 Signature**, before extraction:

  ```sh
  xz -dc git-<git-version>.tar.xz \
    | gpgv --status-fd 1 --keyring ./release-key.gpg git-<git-version>.tar.sign - 2>/dev/null \
    | awk '$2=="VALIDSIG"{print $NF}'
  ```

  must print exactly `96E07AF25771955980DAD10020D04E5A713660A7`, and every
  element of the pipeline exits 0. The tarball's sha256 must equal the pinned
  value. (These commands were run as written on 2026-12-11.)
- **BK2 Optional third anchor (independent maintainer review).** Two
  distributions pin the same primary fingerprint in their Git packaging:
  Arch's `git` `PKGBUILD` (`validpgpkeys=('96E07AF2…60A7')`, `pkgver` equal
  to `<git-version>` on 2026-12-11) and Fedora's `git.spec`, which runs
  `%gpgverify` against its `gpgkey-junio.asc` (primary fingerprint the
  same). Both packaging repositories are served over HTTPS only (not
  individually signed). For a signed path, take `gpgkey-junio.asc` from
  Fedora's `git` source RPM in Fedora's repository and check the RPM with
  `rpm -K` against Fedora's release key (shipped in Fedora's
  `fedora-gpg-keys`), then compare the fingerprint as in BK. A mismatch from
  either source stops the procedure; not checking them is allowed. Checked
  over HTTPS on 2026-12-11 (private facts file); the signed RPM path was not
  run.

**Build (step BG, on `<build-guest>`, as the build user, in a tmpfs
directory; no network inside the build):**

```sh
mkdir -m 0755 <bg>/src <bg>/out
tar -xJf git-<git-version>.tar.xz -C <bg>/src --strip-components=1 --no-same-owner
bwrap --ro-bind <build-root> / --bind <bg>/src /build --bind <bg>/out /out \
  --dev /dev --proc /proc --tmpfs /tmp --unshare-all --die-with-parent --clearenv \
  --setenv PATH /usr/bin:/bin --setenv LANG C --setenv LC_ALL C --setenv TZ UTC \
  --setenv SOURCE_DATE_EPOCH 0 --setenv HOME /tmp --chdir /build \
  /bin/sh -c 'make -j4 "$@" all strip && make "$@" DESTDIR=/out install' sh \
  prefix=/usr gitexecdir=/usr/lib/git-core sysconfdir=/etc \
  template_dir=/usr/share/git-core/templates \
  NO_RUST=1 NO_GETTEXT=1 NO_PERL=1 NO_PYTHON=1 NO_TCLTK=1 NO_CURL=1 NO_EXPAT=1 \
  NO_OPENSSL=1 USE_LIBPCRE2=1 SKIP_DASHED_BUILT_INS=1 NO_INSTALL_HARDLINKS=1 \
  'CFLAGS=-O2 -g0 -ffile-prefix-map=/build=.' 'LDFLAGS=-Wl,--build-id=none'
```

(`<build-root>` needs empty `/build` and `/out` directories as mount points.)
`NO_RUST` is required (Rust is on by default since 2.52 and the base has no
Cargo); `NO_CURL`/`NO_EXPAT`/`NO_OPENSSL` leave out the HTTP(S) transport,
which the worker does not use (0.2). Git still has its built-in `git://`
transport and its `ssh://` transport (through the base's `ssh` client); the
build flags cannot remove them. That is acceptable: the worker's own
repository commands allow only the configured `file` transport
(`protocol.allow=never`), the worker holds no repository credential, and
whatever network a task's own commands can reach is decided by the Pod's
network, not by Git;
`SKIP_DASHED_BUILT_INS` keeps the installation small (no 150 copies of the
binary). The build is run **twice** in two new directories; the tree
manifests (one line per entry: type, mode, size, sha256, path; sorted) must
be byte-identical and equal to the expected manifest hash for
`<git-version>` (73 regular files and 3 symlinks for 2.56.1). Rev.
2026-12-12: the manifest is the one of
`python3 -I <tools>/worker_image_layers.py git-manifest --tree <bg>/out`
(one line per entry: type, mode, size, sha256, path; sorted by path); for
2.56.1 the two prototype install trees of 2026-12-11 give
`tree_manifest_sha256` `be5733b88a71f2c02886184c824ff7358da0ac7d64bea86b1a56a71e3150951b`
(12 directories, 73 files, 3 symlinks). The private facts file's earlier
value is in another format and is not compared. Also `git --version` inside the build root must print
`git version <git-version>`. The result: `usr/bin/git` (also as the regular
file `usr/lib/git-core/git`), `git-shell`, `scalar`, the stubs that `NO_PERL`
installs, `usr/lib/git-core/*` helpers and mergetools, templates and the
bash completion; the three dashed `usr/bin/git-{receive-pack,upload-archive,upload-pack}`
are symlinks to `git` in the install tree.

**Git layer (step BL).** A new raw tar layer made from the install tree by
`python3 -I <tools>/worker_image_layers.py git --tree <bg>/out --git-version
<git-version> --output <work>/git-layer.tar` (0.5; it also writes
`<work>/git-layer.json`): every entry 0:0, mtime 0,
mode 0755/0644, sorted, PAX format; the three dashed symlinks become regular
copies of `usr/bin/git`; directories `usr/lib/git-core` and
`usr/share/git-core/templates` each carry the OCI opaque marker
`.wh..wh..opq`, so **every file of the old Git's exec path and templates is
hidden**; the four old `usr/bin/git*` files are replaced by name. Nothing
else of the base changes (Debian's `dpkg` status still lists `git
1:2.39.5`; that record is stale by design and is noted in the layer's
receipt, so package scanners will misreport the Git version). The old
`/usr/share/git-core/contrib` directory stays: it holds no executable on
`PATH` or in the exec path and is harmless. Two runs must give the same
layer sha256 (`<git-layer>`). Rev. 2026-12-12: from both 2026-12-11
prototype install trees of 2.56.1 the in-repo helper gives
`06be8e36117500125b98492ec21531167f385643787f0e758b9cf51d739bc34b`
(39,925,760 bytes), the prototype layer's hash; a different value for 2.56.1
is a stop. The second run needs its own output name (the helper refuses an
existing output and receipt): `--output <work>/git-layer2.tar`, then
`cmp <work>/git-layer.tar <work>/git-layer2.tar`.

The image then has **14 layers**: the 12 base layers, the Git layer
(`<git-layer>`), and the worker layer. `<new-commit>` is **the reviewed
`main` commit that contains the agentd self-test** (D8; it also adds the
start-up tool preflight, 0.6), so `<new-agentd>` changes and the worker
layer is **not** byte-identical to the 2026-12-07 one: B5 compares it with
that layer and requires that only `usr/local/bin/codex-agentd` differs (the
mirror pin stays, D12).

### 0.4 Gate G: the image's own binaries, offline, before any live step

Gate G runs on `<build-guest>` after B8, with the **real derived archive**
of B7 (made by the reviewed v5 helpers), as the build user, in a tmpfs
directory, **without a container runtime and without network**. It fails
closed: any non-zero exit, missing output, unexpected output or exception
stops the procedure, and no step of section 6 may start until every G step
has passed on the exact archive (by sha256) that A2a imports. So far G has
run only on a prototype layer and a prototype assembler (2026-12-11, on
another guest); its first run on a real derived archive is part of this
procedure, and a difference from the prototype results is a stop.

`<sandbox>` below is `bwrap --ro-bind <rootfs> / --dev /dev --proc /proc
--tmpfs /tmp --unshare-all --uid 0 --gid 0 --die-with-parent --clearenv
--setenv PATH /usr/bin:/bin` (uid 0 inside, so the image's root-owned files
and the process have the same owner, as in the Pod).

| Step | What | Pass only if |
| --- | --- | --- |
| G0 | Assemble the rootfs from the **derived** archive: apply all 14 layers in manifest order, each layer blob re-hashed against its digest, OCI whiteouts and opaque markers applied, device nodes skipped: `python3 -I <tools>/worker_image_rootfs.py --archive <derived> --manifest <new-manifest> --output <rootfs> --expect-layers 14 --sha256 usr/local/bin/codex-agentd --sha256 usr/bin/git` (0.5) | exit 0; the printed JSON has `"layers": 14`, `sha256` of `usr/local/bin/codex-agentd` = `<new-agentd>` and of `usr/bin/git` = the Git layer's `usr/bin/git` |
| G1 | `<sandbox> /usr/bin/git --version` | prints exactly `git version <git-version>` and the parsed version is >= 2.41 |
| G2 | Same sandbox: `/usr/bin/git --attr-source=<pin> --git-dir=<mirror> cat-file --filters --path=.gitattributes <pin>:.gitattributes` | exit 0, non-empty output (the old Git fails here with exit 129) |
| G3 | Same sandbox: `ldd /usr/bin/git` | only `linux-vdso`, `libpcre2-8.so.0`, `libz.so.1`, `libc.so.6`, `ld-linux-x86-64.so.2`, each resolved inside the rootfs; no "not found" |
| G4 | **No old Git reachable.** `<sandbox> /bin/sh -c 'find /opt /usr/local /usr/sbin /usr/bin /usr/lib/git-core -xdev -type f -perm -0100 \( -name "git*" -o -name scalar \) -exec sha256sum {} +' > g4.txt` (`/bin` and `/sbin` are links into `/usr` in the base); then, outside the sandbox, `awk '{print $1}' g4.txt \| sort -u \| comm -23 - <git-layer-hashes>` (`<git-layer-hashes>`: sorted sha256 of every non-empty regular file of the Git layer) and `diff <(ls -A <rootfs>/usr/lib/git-core \| sort) <(tar -tf <git-layer-tar> \| sed -n 's#^usr/lib/git-core/\([^/][^/]*\)/\{0,1\}$#\1#p' \| grep -v '^\.wh\.' \| sort)` (`<git-layer-tar>`: the raw Git layer of BL) | `g4.txt` is non-empty; the `comm` output is empty (no foreign Git executable); the `diff` exits 0; `/usr/bin/git-upload-pack` exists and `cmp` with `/usr/bin/git` exits 0. Measured on the prototype: 32 executables, 0 foreign. |
| G5 | **Real source checkout through the shipped binary**: `taskset -c 0 <sandbox> --tmpfs /run --ro-bind <policy-fixture> /run/policy.json --perms 0700 --tmpfs <scratch-root> --setenv HOMELAB_LEGACY_EXECUTABLE_UNFREEZE owner-break-glass-retained-line /usr/local/bin/codex-agentd -self-test-source /run/policy.json -self-test-repository <repository> -self-test-commit <pin>` (the bwrap options go before the command; rev. 2026-12-12: the fixture is bound under a tmpfs at `/run`, because a bind target must exist and the rootfs is read-only; the environment variable is the retirement opt-in that the worker Job also sets, without which every mode refuses to run; `<policy-fixture>`: a copy of the Controller guest's worker policy file, sha256 equal to the Secret's recorded value, made with `install -m 0600` (the start-up reader requires a regular file of mode exactly 0600, owner uid 0 and link count 1; checked before G5 with `stat -c '%a %h %F' <policy-fixture>` = `600 1 regular file`), owned by the build user, which is uid 0 in the sandbox; `<scratch-root>`: the policy's `ScratchRoot`; one CPU as the Pod's `KUBERNETES_CPU_LIMIT=1`) | the only output line is `self-test: pass source_checkout <seconds>` (printed with three decimals), exit 0, and `<seconds>` <= 15 (half the policy's 30 s timeout). Run three times; record each. Measured 2026-12-11 with the self-test built from the agentd branch under review, in the prototype rootfs: 2.8-4.0 s for the pin, 3.8 s for a mirror at current `main`. |
| G6 | **The gate can fail.** The same command with the **new** binary bound over `/usr/local/bin/codex-agentd` into the rootfs of the **current** image (`<current-digest>`, Git 2.39.5) | the only output line is `self-test: fail tools/tool_unsupported:git`, exit 1 (measured so on 2026-12-11). A different commit (one not in the mirror) in the new rootfs fails as `self-test: fail source.fetch/git_exit:128` (also measured). |
| G7 | Tools of the configured route, same sandbox: `/usr/bin/prlimit --version`, `/bin/sh -c 'test -f /etc/os-release'` | exit 0 each |

**Optional cross-check, never a gate and never in the image.** The first
2026-12-11 measurements used a small harness instead of the self-test. It may
be rebuilt from source to cross-check G5; its result never replaces G5.
Source (`cmd/gitprobe/main.go` in a scratch export of `<new-commit>`, not
committed):

```go
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"time"

	"github.com/WilliamLi0623/agent-homelab/internal/repositorysource"
	"github.com/WilliamLi0623/agent-homelab/internal/workspace"
)

// usage: gitprobe <repository> <mirror> <commit> <workspace-parent> <attempt-id>
func main() {
	name, mirror, commit, parent, attempt := os.Args[1], os.Args[2], os.Args[3], os.Args[4], os.Args[5]
	policy := repositorysource.SourcePolicy{GitBinary: "/usr/bin/git", ResourceLimiterBinary: "/usr/bin/prlimit", ScratchRoot: "/var/lib/codex-worker/source", Timeout: 30 * time.Second,
		Repositories: map[string]repositorysource.Source{name: {Transport: "file", Location: mirror, AllowFile: true}}}
	sum := sha256.Sum256([]byte("file\x00" + mirror))
	pin := repositorysource.Pin{Repository: name, RepositoryIdentity: "sha256:" + hex.EncodeToString(sum[:]), CanonicalRef: "refs/heads/main", CommitSHA: commit, ObjectFormat: "sha1"}
	start := time.Now()
	r, err := repositorysource.New(policy)
	if err != nil {
		fmt.Println("FAIL new")
		os.Exit(1)
	}
	if err = workspace.PreparePinned(context.Background(), pin, parent+"/"+attempt, attempt, r); err != nil {
		fmt.Printf("FAIL prepare %.1fs\n", time.Since(start).Seconds())
		os.Exit(1)
	}
	fmt.Printf("PASS %.1fs\n", time.Since(start).Seconds())
}
```

Build: `git archive <new-commit> | tar -x -C <scratch>`, add the file, then
`GOPROXY=off GOFLAGS= CGO_ENABLED=0 go build -mod=readonly -trimpath -buildvcs=false -o <scratch>/gitprobe ./cmd/gitprobe`;
record its sha256. Run it in `<sandbox>` with the scratch root and a
workspace parent as tmpfs mounts.

What G cannot prove offline, and S9 still observes: the Pod's CPU quota as
opposed to one pinned CPU, and the clone/import/release path. Containerd's
own unpack of the opaque markers is **not** observable by S9 (fetch and
checkout would still pass if the markers were ignored, because the old
`git-*` links in the exec path would then reach the new binary by name,
while the old HTTP(S) helpers stayed reachable), and no layer of this image
has used a whiteout before. It is therefore proven by the mandatory steps
**A2d/A2e** (section 6) on the K3s guest after A2a, with the same K3s binary and
snapshotter (`overlayfs`) as the worker nodes, also privileged containers
with nesting; what remains unobserved is the worker instance itself (D10).

### 0.5 Helper change (v5) for review

**Implemented (rev. 2026-12-12, D11).** The helpers are in this repository:
`tools/provisioning/worker_image_derive.py` (v4 `derive_image.py`, with
`check_git_layer` and the Git options), `worker_image_layers.py` (v4
`make_worker_layer.py` as the `worker` subcommand, plus `git` and
`git-manifest`), `worker_image_check.py` (the reviewed inline
`check_image.py`, revision 3, plus the 14-layer `image` mode) and
`worker_image_rootfs.py` (the `assemble_rootfs` of item 4), with the tests
in `tests/provisioning/test_worker_image.py` (contract suite
`provisioning`). The first commit of that change imports v4 unchanged in
behaviour: the v4 tests pass unchanged, and pinned outputs recorded from the
original v4 files on synthetic inputs are reproduced byte for byte; the
committed check runs beside a byte-exact copy of the inline revision 3
(`tests/provisioning/fixtures/worker_image_check_reference.py`, sha256
`c68f2734…`) on 20 pass and fail cases with the same results. Offline on
real inputs (2026-12-12, the author's machine, nothing live): `derive`
without the Git options reproduced the live image `18827c86…` from the base
archive and the 2026-12-07 worker layer; the Git layer from the prototype
trees is `06be8e36…` (above); a 14-layer image from `main` `13245e8`
(agentd `dbc52e58…`, pin `74ae5a3`) passed B5, B8 (with the sixth
argument), G0-G5 and G7 with these tools, and the old rootfs failed G6 as
stated. Interpretations of the items below, as implemented:

- `derive` takes a third option, `--git-version`, with the other two (all
  three or none): the history entry names the version, which the layer
  itself does not carry.
- `check_image`: `''` as the fifth argument skips the control manifest
  check when a sixth is given (B6 did not reproduce the recorded image).
- `assemble_rootfs` (`worker_image_rootfs.py`): every filesystem operation
  (create, replace, remove, link, chmod, read) is made relative to a
  directory descriptor reached from the output's own descriptor one
  component at a time with `O_NOFOLLOW|O_DIRECTORY`, so no host symbolic
  link is ever followed and nothing outside the output can be named (review
  fix of 2026-12-12: the first version pruned opaque directories by path at
  the end of the layer, and a later member of the same layer replacing the
  directory by an absolute link made it delete files outside the output).
  An opaque marker is applied when it is read (entries its layer wrote
  before it are kept, later entries are new), and a later member of the same
  layer that replaces that directory or one of its ancestors by a
  non-directory, or whites it out, is refused. Limits fail closed:
  uncompressed bytes per layer (`--max-layer-bytes`, default 8 GiB),
  extracted file bytes (`--max-total-bytes`, 32 GiB) and members
  (`--max-entries`, 1,000,000), all above the real image (largest layer
  under 1 GiB, about 2 GB and 50,000 members in all); run it on a filesystem
  with headroom above them. Parent paths are resolved
  inside the rootfs through the image's own symbolic links (an absolute
  target is anchored at the image root, as in the container); a parent that
  would climb above the root, a relative link target that leaves it, and a
  hard link to anything but a regular file written earlier by the **same**
  layer are refused; sparse and unknown member types are refused; FIFOs are
  skipped like devices; set-uid/set-gid bits are stripped (counted in the
  JSON); directories keep owner `rwx` so that the build user can remove the
  tree; extended attributes (file capabilities) and timestamps are not
  applied. Files are created by the invoking user, never chowned. A failure
  leaves an incomplete output that must not be used. Host-side commands
  that read the rootfs (G4's `ls`, `cmp`) do not follow the image's
  absolute links: they only name paths of the Git layer, which has none.

The original proposal follows. The reviewed helpers (1.2) cannot carry a Git layer: `check_layer` refuses
every member outside the worker scope, and `derive_image.py` appends exactly
one layer (B8's check expects 13). Proposed patch, to be reviewed like v4 (the
helpers stay on `<build-guest>` until D11):

1. **New `make_git_layer.py`** (standard library): `--tree <dir>
   --git-version <v> --output <tar>`; refuses an existing output; walks the
   install tree in sorted order; allows only directories, regular files and
   exactly the three dashed `usr/bin` symlinks whose target is `git` (written
   as regular copies of `usr/bin/git`); writes the two opaque markers as empty
   0644 regular files right after their directory entry; normalises owner,
   mtime and mode as `make_worker_layer.py`; then validates the result with
   `check_git_layer` and writes `<tar>.json` (sha256, bytes, Git version,
   tree manifest sha256, note "dpkg status still lists the base Git").
2. **`derive_image.py`**: new `check_git_layer(path, expected_sha256)`:
   raw sha256 equals the pin; members only under `usr/bin/{git,git-receive-pack,git-shell,git-upload-archive,git-upload-pack,git-cvsserver,scalar}`,
   `usr/lib/git-core/`, `usr/share/git-core/`,
   `usr/share/bash-completion/completions/git` and their parent
   directories; both opaque markers present and empty; no other `.wh.`
   name; regular files and directories only, 0:0, no set-id bits;
   `usr/bin/git` and `usr/bin/git-upload-pack` present and byte-equal.
   `derive()` and the CLI gain `--git-layer <tar> --git-layer-sha256 <hex>`
   (both or neither): the Git layer is gzipped like the worker layer and
   inserted **before** the worker layer, with its own history entry
   (`install pinned Git <version>`); the output JSON adds `git_layer`,
   `git_diff_id`. Without the options the behaviour and output stay exactly
   as v4 (B6 still reproduces `ac71b2fc…`).
3. **`check_image.py` `image` mode** (section 5): an optional sixth argument,
   the raw Git layer: then 14 layers, `[:12]` equal to the control's, layer
   13's `diff_id` = the Git layer's sha256 and its blob gunzips to it,
   layer 14 as today; the config equals the control's except the two last
   `diff_ids` and the one extra history entry.
4. **New `assemble_rootfs.py`** for G0 (standard library, read-only on its
   inputs, refuses an existing output): verifies every blob against its
   digest, applies layers in order with whiteout and opaque-marker semantics
   (an opaque marker hides only entries from **lower** layers, never entries
   of its own layer, wherever the marker sits in the tar), skips device
   nodes, refuses absolute or `..` names, symbolic links whose target leaves
   the rootfs and hard links whose target is outside the rootfs or not yet
   extracted (hard-link names are normalised like member names). The
   assembled rootfs is owned by the build user (every owner maps to it; it
   is uid 0 inside the sandbox).
5. **Tests** (`test_derive_image.py` plus new cases): Git layer accepted;
   rejected for a symlink other than the three, a path out of scope, a set-id
   bit, a missing or non-empty opaque marker, a sha mismatch; derive with the
   Git layer gives 14 layers in the stated order and is deterministic (two
   runs equal); derive without it is unchanged (v4 test vectors);
   `assemble_rootfs` applies a whiteout and an opaque marker and refuses an
   escaping link; `--git-layer` without `--git-layer-sha256` (and the
   reverse) is refused; an opaque marker keeps same-layer entries listed
   before and after it; an escaping hard link is refused.

**Proposal (D11):** bring the helpers into this repository so that they are
reviewed and versioned with the code: modules under `tools/provisioning/`
(`worker_image_derive.py`, `worker_image_layers.py`,
`worker_image_check.py`), tests as
`tests/provisioning/test_worker_image.py`, registered in the `provisioning`
suite of `scripts/run-python-contracts.py` and in its policy pin, following
the existing modules. That is a separate change (four files of about 30 KB
plus tests), not part of this revision. (Rev. 2026-12-12: done, see
"Implemented" above; the rootfs assembler is a fourth module.)

**How the tools reach the guests (rev. 2026-12-12).** `<new-commit>` must
contain this change. On `<build-guest>`, in a new directory `<tools-export>`:
`git archive <new-commit> tools/provisioning/worker_image_derive.py
tools/provisioning/worker_image_layers.py tools/provisioning/worker_image_check.py
tools/provisioning/worker_image_rootfs.py tests/provisioning/test_worker_image.py
tests/provisioning/fixtures/worker_image_check_reference.py | tar -x -C <tools-export>`
from a repository whose `<new-commit>` passes `git verify-commit`; record
the sha256 of each of the six files before first use, and re-check the
tool's hash before each use (the rule the inline script had). Guests that
receive a tool (A1) receive these exact bytes, and the hash on arrival
equals the recorded one. The tools are run with `python3 -I`; the layers
tool loads the derive module from its own directory, so both are always
copied together.

### 0.6 The agentd self-test (D8: wait for it)

The orchestrator decided D8 on 2026-12-11: the rebuild waits for the agentd
change that adds the self-test (on a branch under review when this revision
was written, not yet in `main`). `<new-commit>` is **the reviewed `main`
commit that contains that change**; B1's expected `<new-agentd>` is the hash
recorded for that commit's build, and the Controller runs the same commit
(section 3). As implemented there:

- `codex-agentd -self-test-source <policy-file> -self-test-repository <name>
  -self-test-commit <sha>` runs alone: it is refused together with
  `-listen` or `-codex`, and the existing retirement guard still applies, so
  the environment variable `HOMELAB_LEGACY_EXECUTABLE_UNFREEZE` must carry
  the same opt-in value the worker Job sets (G5).
- It decodes the policy with the start-up reader (strict decoder; the policy
  file must be owned by uid 0), runs the start-up tool preflight (Git >= the
  exported `MinimumGitVersion` 2.41, a real `--attr-source` probe, and
  `prlimit`), then `repositorysource.New` and `workspace.PreparePinned`
  with the policy's timeout and resource guards into a private temporary
  attempt directory, removed afterwards.
- It prints exactly one line: `self-test: pass source_checkout <seconds>`
  (exit 0) or `self-test: fail <detail>` (exit 1), `<detail>` being
  `<stage>/<class>` from the setup-detail vocabulary (for example
  `tools/tool_unsupported:git`, `source.fetch/git_exit:128`); never paths,
  URLs, Git output or policy contents.
- The same preflight runs at control start, so a worker with a too-old Git
  now fails at start with a fixed reason instead of per task.

### 0.7 Corrected read-backs from the 2026-12-07/08 execution and S9

- **A5:** Proxmox VE 9.3 writes a `meta: rtime=…` line on `pct set`. The A5
  read-back is: "only the `rootfs` line changed, apart from the platform's
  own `meta:` line" (changed in the A5 row below).
- **Clone task:** Proxmox files the `vzclone` task under the **template's**
  ID (the source), not the new worker's. Read-backs find the clone in the
  task list by task type `vzclone`, the template's ID and the time window,
  and confirm the target by the new guest's configuration; they never expect
  a task under the worker's ID (section 7).
- **Kubelet pull before import:** on the first Pod of a fresh worker the
  kubelet tried twice to pull the image from `localhost` (connection refused)
  before the K3s agent had finished importing the preloaded archive, then
  found it ("already present on machine"); about 24 s plus back-off were
  lost. Known behaviour until fixed (the Job sets no `imagePullPolicy`); S9
  read-backs treat these two events as expected when they are followed by
  the import and "already present". A `ImagePullBackOff` that persists after
  the import line is still a failure.
- K3s logs "failed to retag images … NamedTagged" for the digest-only name
  of the preload archive; both names were present at the right digest.
  Cosmetic; not changed without a test.

### 0.8 Current live state and the parameters of section 6 (rev. 2026-12-11)

The 2026-12-07/08 execution changed the state that sections 1.1, 1.4 and 4
describe; those sections are **historical** (state of 2026-12-07 before
A1). Read-only observations of 2026-12-11 (exact values in the private
facts file):

| Item | Current value |
| --- | --- |
| Template root disk | `disk-5` (`<n>` = 5; the next copy is `disk-6`), with the `meta:` line of 0.7; it holds the preload file of the 2026-12-07 image (sha256 `6a52fbc948f93236cb0b091ee53da64ccda224d2a03b64d8b76b10aa93a893e7`, the A2c archive, verified by A4h) |
| Unreferenced template volume | none on `<storage>` since 2026-12-11. `disk-4` (the 2026-11 image `ac71b2fc…`, preload `e6d6e2bd…`) was moved to `<move-dir>` on the pool (2.1, move executed 2026-12-11); returning to it would first need the copy back (M4) |
| Free space on `<storage>` | about 29.2 GB after the move of 2026-12-11 (94% used); the section 2/2.1 minimums are met today and are still checked before each step |
| Controller image | `controller-live.env` names `localhost/codex-worker@sha256:18827c865ed07408237fd775b5eee3aee0ed214ee9f4cd6e8184ff09dd9cfa8e`, and the running process's environment holds it (A6c method); the saved copy `controller-live.env.before-18827c86` holds the previous `ac71b2fc…` |
| 2026-12-07 worker layer | sha256 `d9f2b2ef80b3600db7b9fc16c1286cc63b3d7a00eac0206c0bc329a365128763`; agentd `6815db4c…`; mirror pin `74ae5a3` |
| Intake | **open** since the Controller start of 2026-12-11. Every new task fails in setup with the current image. |

Section 6 is written with two parameters read at preflight (section 4) and
never taken from this table without reading them again:

- `<current-digest>`: the manifest digest that `controller-live.env` and the
  running Controller's environment both name at preflight (today
  `18827c86…`); A6b and A6c count it to prove it is gone, and the A5/A6
  rollback returns to it.
- `<new-digest>`: the new image's manifest digest (`<new-manifest>` of B7).

**Rollback is not a return to a working state.** Rolling back A5/A6 returns
to `<current-digest>`, whose image fails every task at setup. Intake must
therefore be paused (A0) before A2a and **stay paused** after a rollback;
turning intake back on is an **OWNER** decision (D13), never part of a
rollback.

## 1. What runs today (established)

### 1.1 The image the Controller names (historical: 2026-12-07; current state in 0.8)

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
(review v4 ran five unit tests green). Rev. 2026-12-12: they are now in this
repository as `tools/provisioning/worker_image_*.py` (0.5, "Implemented");
the originals remain in `<helper-dir>` (identical copies in its frozen `helper-v4/files/`)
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

### 1.4 Template state on 2026-12-07 (historical; current state in 0.8)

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

### 2.1 Space on 2026-12-11 (rev. 2026-12-11; supersedes the numbers above)

**Move executed 2026-12-11** (owner-approved S1, verified; values and log in the private facts file): the unreferenced old template disk `disk-4` and three scratch directories (a rehearsal tree, a console-regression directory and a 2025 third-party build tree) were copied to `<move-dir>` on the ZFS pool, each copy verified (`disk-4`: size and sha256 `55f96add…` equal on both ends, sparse, `root:root 600`; directories: entry counts and per-file checksums equal), and then the sources were removed. Free space on `<storage>` was about 29.2 GB afterwards; the template's image directory holds only `disk-5`.
`<move-dir>` is a root-only directory on the ZFS pool (path in the private
facts file). The rest of this section is the analysis **before** the move;
M1-M3 are done and must not be repeated, S2 is no longer available, and D9
is closed as far as space is concerned. The minimum checks of section 2
stay in place and use the measured free space.

Read-only measurements of 2026-12-11 before the move (exact bytes in the
private facts file):

- The filesystem of `<storage>` had **12.4 GB free (98% used)**. The
  2026-12-07 execution used about 9.5 GB of it (the copy `disk-5` and the
  build writes). S9's clone took about 2.6 GB more for the worker's lifetime
  (low point 7.4 GB while the worker unpacked the image), returned at release.
- `<storage>` holds two volumes of the template: **`disk-5`** (referenced by
  the template, 5.92 GB allocated, the failed image) and **`disk-4`** (no
  longer referenced since A5 on 2026-12-07, 5.91 GB allocated, the previous
  image `ac71b2fc…`; its sha256 was recorded in A4a).
- The K3s guest has 10.9 GB free, the build guest 24 GB; the build guest's
  `/tmp` is a tmpfs (33 GB, RAM), where BG, BL and gate G run without
  writing to `<storage>`.
- **Need for a new copy** (A4 unchanged): `allocated(disk-5)` 5.92 GB + the
  new pinned archive about 0.91 GB + 10 GiB reserve = **about 17.6 GB at
  A4a**, and before that the build writes on the K3s guest (B6 0.9 GB, B7
  0.93 GB, A1 0.33 GB, A2a about 0.4 GB, A2c 0.91 GB; the build guest's
  layers are made in its tmpfs): about **21.0 GB at the start of B1**. The
  shortfall is about 8.6 GB. Not even a run without B6 and with the reserve halved fits.
  The arithmetic is conservative: a guest's raw disk may reuse blocks it has
  already allocated, so the real draw can be smaller; the checks before each
  step (section 2) still use the measured free space.

Options for the owner (**none is approved; D9 decides**):

| Option | What | Space effect on `<storage>` | Safety and rollback |
| --- | --- | --- | --- |
| S1 **Relocate, then copy** (recommended; **executed 2026-12-11** for `disk-4` and three scratch directories) | Move `disk-4` to `<pool-record-dir>` on the ZFS pool (steps M1-M4 below; this is the lane's own 2026-11-11 method), and move enough superseded build scratch from the host's temporary and root directories to the pool the same way (candidates below); then run the procedure unchanged with a new `disk-6` copied from `disk-5` | +5.9 GB from `disk-4`, plus what is moved; at least about 8.6 GB must be gained in total | Nothing is lost while the pool copy exists, and every moved file can be moved back (moving `disk-4` back needs about 5.9 GB free on `<storage>`). Removing the source after a verified copy **is a deletion** and needs the owner's immediate, exact confirmation of that one file. `disk-4` is no longer a rollback target (the rollback target of the next A5 is `disk-5`). The template's disks are full-copy raw files (no `base-` volume), so no linked clone depends on `disk-4`. The usual A4-A5 safety holds: the referenced disk is never written. |
| S2 Reuse `disk-4` in place (**no longer available**: `disk-4` is not on `<storage>` since the move of 2026-12-11) | First copy `disk-4` to the pool (sha256 equal), then mount **`disk-4`** (unreferenced) and replace its preload file with the new archive (A4d-A4h on `disk-4` instead of a fresh copy), then A5 points the template to `disk-4` | No 6 GB copy; up to 0.9 GB for the archive; still needs about 15.1 GB at B1 (2.7 GB short), so some relocation is needed as well | The referenced `disk-5` is never written; rollback = pointer back to `disk-5`. Costs: the volume name `disk-4` then holds new content (the old content exists only as the pool copy and in the archived pinned archives), and an ext4 filesystem that has been rewritten twice. Acceptable if S1's relocation is refused. |
| S3 In place on the referenced `disk-5` | Replace the preload file inside the disk the template points to | none | **Not recommended.** A clone during the write would copy a half-written filesystem; the intake pause stops the Controller's clones but not the Session and frozen W12 principals' clone rights (D4); rollback is a second in-place write of the old archive. Pointing back to `disk-4` first turns this into S2 on `disk-5` with no advantage. |
| S4 Template disk on another storage | The ZFS pool storage allows container root disks | none on `<storage>` | A different change: the disk becomes a ZFS volume type instead of a raw file, clone behaviour and target storage change, and the Controller's token has space rights only on `<storage>`. Not for this fix. |
| S5 Owner deletes something | Owner decision only; this procedure never deletes | as chosen | Backups are never candidates. |

Moving `disk-4` (S1), each step with intent and read-back as in section 6.
**M1-M3 were executed on 2026-12-11; do not repeat them** (M1 would now fail,
because `disk-4` no longer exists on `<storage>`). The read-back that proves
it: `stat <move-dir>/var/lib/vz/images/<template-id>/vm-<template-id>-disk-4.raw`
exits 0 with `root:root 600 17179869184`, its `sha256sum` equals the recorded
`55f96add…`; `stat` of the original path exits non-zero; `pvesm list
<storage> --vmid <template-id>` lists only `disk-5`. M4 remains the way back.

- **M1 Pre-check (read-only).** `pct config <template-id>` names `disk-5`
  and has **no** `unused` line; `grep -rl 'vm-<template-id>-disk-4' /etc/pve/`
  prints nothing (exit 1), so no guest or template configuration in the
  cluster names the volume; `pvesm list <storage> --vmid <template-id>`
  lists both volumes; `stat -c '%i %s %Y'`, `du -B1` and `sha256sum` of
  `disk-4` recorded (sha256 equal to A4a's 2026-12-07 value); `stat` then
  `losetup -j` (exit 0, no output); nothing mounts it.
- **M2 Copy.** `cp --sparse=always --reflink=never <disk-4> <pool-record-dir>/vm-<template-id>-disk-4.raw`
  (sparse-preserving); read-back: size equal, `sha256sum` over the full
  16 GiB equal on both ends, `du -B1` of the copy recorded.
- **M3 Remove the source** (owner's exact confirmation, a deletion): only
  after M1 and M2 read back as stated, `rm <disk-4>` once; read-back:
  `pvesm list <storage> --vmid <template-id>` lists only `disk-5`,
  `pct config <template-id>` unchanged (still `disk-5`, no `unused` line),
  free space increased by about `du(disk-4)`. An interrupted removal is
  settled by `stat` of the source, never by repeating blindly.
- **M4 Way back** (if needed; the pool copy is at
  `<move-dir>/var/lib/vz/images/<template-id>/vm-<template-id>-disk-4.raw`):
  `cp --sparse=always --reflink=never -p` from
  the pool copy to the original name (needs about 5.9 GB free), then
  `chown root:root` and `chmod 0600` on the restored file; read-back:
  `stat -c '%U:%G %a %s'` = `root:root 600 17179869184`, sha256 equal to the
  pool copy and to M1's value, `pvesm list` lists it again; nothing else
  references it.

Candidates that look superseded (read-only listing; sizes rounded; **for
relocation or an owner decision, none is recommended for deletion**): the
host's temporary directory holds about 12.5 GB of build and rehearsal
scratch from 2026-09 and 2026-10 (the largest: a rehearsal tree 3.0 GB, a
sanitize directory 2.7 GB that contains an archive of inherited sensitive
state and must only be handled by the owner, several earlier worker-image
repack and deploy directories 0.7-0.9 GB each, and an exported 2026-09
worker image archive 0.8 GB); the host's root home holds about 13.8 GB, of
which a 2025 third-party build tree is 6.9 GB and a runner archive, Go and
tool caches 0.2-0.8 GB each; the storage's template cache holds 1.6 GB of
cloud images and container templates; the old template volume `disk-4`
5.9 GB. The journal is 0.5 GB. (Of these, `disk-4`, the rehearsal tree, one
console-regression directory and the 2025 build tree were moved on
2026-12-11, see the note above.)

## 3. Decisions before any live step (OWNER)

| # | Decision | Recommendation |
| --- | --- | --- |
| D1 | **Source commit in the image's mirror.** The Controller resolves a task's ref to a commit in its own mirror at `<mirror>` (Controller guest) and the worker checks that commit out from the mirror inside the image (same path; both repository policies use the `file` transport). The image's mirror must therefore contain every commit the Controller can pin. Both mirrors are at `74ae5a3` today, 197 commits behind `main`; tasks run against that tree. | For S9, keep `74ae5a3` (the Controller mirror is unchanged, and the new layer differs from the old one only in `codex-agentd`). Advancing to a newer `main` is a later, separate change of **both** mirrors: a new image built with the new mirror first, then the Controller guest's mirror, never the reverse. |
| D2 | **Where the digest name is added.** A2 imports the image into the running K3s server's containerd: it adds two image names, about 0.1 GB of content and about 0.3 GB of unpacked snapshot (inferred: the 12 base layers are shared with images already there); it removes nothing, and no Pod uses them. | Keep the lane's reviewed path (A2). An offline alternative (writing the second index entry without containerd) would change a reviewed helper and needs its own review; not proposed here. |
| D3 | **Template disk copy and host space.** A new unreferenced file `disk-<n+1>` on `<storage>` (about 6.8 GB on a 95%-full filesystem that holds running guests' disks, section 2), loop-mounted on the host (`nodev,nosuid,noexec`) to replace the preload file; all other new host files on the ZFS pool. | Approve A4 with the section 2 minimum; the current disk is never mounted or written. |
| D4 | **Pointer switch.** Every later clone of `<template-id>` gets the new disk. A new Session runtime (same template, 1.1) then gets a root filesystem identical to today's except the one preload file. Besides the Controller's principals, the Session principal and the frozen W12 ops principal hold clone rights on the template; the W12 path is outside the intake pause (it is frozen and runs nothing). | Approve A5 while intake is paused (no Controller or Session clone can start). |
| D5 | **Controller environment change and one restart** while intake is paused. | Approve A6. |
| D6 | **Token clone rights** (S5). | Owner-only; before S8. |
| D7 (rev. 2026-12-11) | **How Git >= 2.41 enters the image.** Options of 0.3. | (b): upstream `<git-version>` (2.56.1 on 2026-12-11), signature-verified, built offline in the base's own rootfs, as a separate 13th layer before the worker layer. |
| D8 (rev. 2026-12-11) | **Gate G5/G6 method and `<new-commit>`.** | **Decided by the orchestrator (2026-12-11): wait** for the agentd self-test (0.6). `<new-commit>` = the reviewed `main` commit that contains it; the Controller is redeployed from the same commit (section 3); the harness of 0.4 is only an optional cross-check. |
| D9 (rev. 2026-12-11) | **Space** (section 2.1). | **Decided and executed 2026-12-11 (owner):** S1, `disk-4` and three scratch directories moved to the pool, verified, sources removed; about 29.2 GB free afterwards. Closed as far as space is concerned; the minimum checks stay. |
| D10 (rev. 2026-12-11) | **Containerd unpack of the Git layer.** A2d/A2e are **mandatory** (0.4). Residual risk: A2d checks the unpack on the K3s server guest, not on a worker node. Both are privileged containers with `nesting=1` (so the overlay snapshotter uses `trusted.*` xattrs in both), and the template's `k3s` binary was byte-identical to the server's on 2026-12-07 (A4h now re-checks it); the worker additionally has the nested-AppArmor drop-in, which does not concern unpacking. The remaining difference is therefore the instance, not the code or the privileges. | Accept the residual; S9's first turn then also exercises the worker's unpack. |
| D11 (rev. 2026-12-11) | **Helpers** (0.5): approve the v5 change for review; bring the helpers into the repository in a separate change. | Yes to both; review v5 before BL. **Approved by the owner 2026-12-12; implemented** in `tools/provisioning/worker_image_*.py` (0.5), review pending. |
| D12 (rev. 2026-12-11) | **Mirror pin** (D1 again). Current `main` has 1,191 blobs (the pin 937); its checkout took 6.4-7.9 s with the harness and 3.8 s with the self-test (with the agentd change's faster attribute check), one CPU, new Git, so the 30 s limit is not the obstacle. | Keep `74ae5a3` in this rebuild: fewer changes at once, and B5 then shows only the `codex-agentd` difference. Advance both mirrors (image first, then the Controller guest's) in the next rebuild after S9 has passed. If space (D9) allows only one more template cycle, advancing now is technically possible but makes B5 a full review of the mirror difference. |
| D13 (rev. 2026-12-11) | **Intake.** Pausing (A0) is required before A2a and stays on through A6 and after any rollback. While the current image is live, every new task fails in setup. Turning intake back on (redeploy plan S8 method) is **OWNER**. | Pause now (orchestrator, under the routine delegation; it is reversible and protects tasks), not only at A0; build steps B1-B8, BG0-BL, G, A1 and A1b may run with intake open or paused. |

Nothing in this procedure deletes, overwrites or unregisters an existing
volume, archive, image or configuration file. A step that would need to
(full disk, name collision, unexpected existing output) stops.

## 4. Inputs to verify (read-only, before B1)

| Input | Where | Expected |
| --- | --- | --- |
| Helpers (rev. 2026-12-12) | `<tools-export>` on `<build-guest>`, a clean export of `<new-commit>` (0.5) | each file's sha256 equals the value recorded at the export; `<new-commit>` passes `git verify-commit` and contains the v5 tools |
| Base image archive | `<k3s-build-dir>/base-image.tar` | contains blob `d2c1eecd…` (checked by `worker_image_derive.py` itself); archive sha256 as recorded in the private facts file |
| Old layer | `<helper-dir>/candidate-b5fe/worker-v4-layer.tar` (also in `<k3s-build-dir>`) | `13441976…`, 287,211,520 bytes (B6 control) |
| 2026-12-07 worker layer (rev. 2026-12-11) | `<work-20261207>/worker-layer.tar` on the build guest (also in the 2026-12-07 `<pool-record-dir>`) | `d9f2b2ef…` (0.8), 287,293,440 bytes; the B5 reference |
| Old worker binary | `<helper-dir>/candidate-b5fe/codex-agentd` | `47994928…` |
| Old pinned archive | `<k3s-build-dir>` and the lane's archived host build directory | `e6d6e2bd…` |
| Go toolchain | `/usr/local/go` on `<build-guest>` | `go1.24.11`, and every `usr/local/go/…` member of a fresh layer equal (name, size, sha256) to the same member of the old layer (B5) |
| Template | host | (rev. 2026-12-11: values of 0.8: `disk-5`, preload `6a52fbc9…`; the 1.4 values below are historical) `pct config` as in 1.4; preload file sha256 in the current disk = `e6d6e2bd…` (`debugfs -c -R "cat /var/lib/rancher/k3s/agent/images/<preload-file>" <disk> \| sha256sum`); its `debugfs -c -R "stat …"` (owner 0:0, mode 0600, `File ACL: 0`, the expected size) and `ea_list` (no attribute lines) recorded as the reference for A4h, each under the debugfs rule of section 6 |
| Git inputs (rev. 2026-12-11) | `<build-guest>` | the tarball, its signature and the release key as in 0.3; the key's fingerprint compared before use; the signature verified before extraction |
| Worker policy fixture (rev. 2026-12-11) | Controller guest's worker policy file, copied read-only to `<work>` | sha256 equal to the recorded Secret value (private facts file); used only by gate G5/G6 |
| Controller | Controller guest | (rev. 2026-12-11) exactly one `KUBERNETES_WORKER_IMAGE` line in `controller-live.env`, naming one digest, recorded as `<current-digest>` (expected `18827c86…`, 0.8); the running process's environment holds the same value (A6 method); this is read again at A0 and A6a. Intake paused (A0, `GET /v1/health` `"intake":"paused"`) and plan P7 zero work in flight are required before A2a, not before B1 |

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
  (`6815db4c…` for `0332343`; rev. 2026-12-11: the value recorded for the
  build of `<new-commit>`, the commit with the self-test, which the
  Controller also runs). A different value stops the procedure.
- **B2 Helper tests.** (Rev. 2026-12-12.) In `<tools-export>`, after the
  hash check of 0.5:
  `cd <tools-export> && python3 -B -m unittest -v tests.provisioning.test_worker_image`;
  expect the test count of `<new-commit>` (43 after the review fixes of
  2026-12-12), no skip, exit 0. Re-verify the six hashes afterwards. The
  tests build their gzip inputs with a header that no Python version
  changes and pin only uncompressed digests (config, diff_id); the gzip
  digests are checked against values computed in the same run, and compared
  with the values recorded from the original v4 files only where the local
  zlib gives the same deflate bytes, so B2 also passes on Python 3.11-3.13 and
  another zlib. The `provisioning` contract suite of
  `scripts/run-python-contracts.py` took 587 s on an idle development host
  and 775 s on a loaded one (2026-12-12), close to the longest CI shard.
- **B3 Mirror from the old layer.** The old layer already carries the
  `74ae5a3` mirror (the same pack as the Controller guest's mirror, 1.2), so
  the Controller guest is not read at all (rev. 2026-12-11: still valid with
  the pin kept, D12; the 2026-12-07 worker layer carries the same pack):

  ```sh
  mkdir -m 0700 <work>/old-layer && tar -x -C <work>/old-layer \
    -f <helper-dir>/candidate-b5fe/worker-v4-layer.tar opt/codex-repositories
  M=<work>/old-layer/<mirror>          # the bare repository inside the layer
  git --git-dir="$M" rev-parse refs/heads/main   # 74ae5a361fa9deba905d61f94f9712a71fc01e82
  git --git-dir="$M" fsck --full --strict        # exit 0
  ```
- **B4 Layer.**

  ```sh
  python3 -I <tools>/worker_image_layers.py worker --agentd out/codex-agentd \
    --agentd-sha256 <new-agentd> --source "$M" \
    --source-commit 74ae5a361fa9deba905d61f94f9712a71fc01e82 \
    --output <work>/worker-layer.tar          # --goroot defaults to /usr/local/go
  ```

  It refuses an existing output, checks the pin and fsck, validates the
  result and writes `worker-layer.json`.
- **BG, BL (rev. 2026-12-11).** Build Git twice and make the Git layer
  twice as in 0.3 (the second time with `--output <work>/git-layer2.tar`),
  in `<work>` on the build guest's tmpfs; both tree manifests and both layer
  hashes must be equal. Record `<git-layer>`.
- **B4/B5 (rev. 2026-12-11).** `<new-commit>` is the `main` commit with the
  self-test (D8), so `<new-agentd>` differs from `6815db4c…` and B4's layer
  is **not** byte-identical to the 2026-12-07 worker layer. B5 compares it
  with the 2026-12-07 worker layer (`d9f2b2ef…`, 0.8) instead of the b5fe
  layer: the only differing member must be `usr/local/bin/codex-agentd`
  (same pin, same Go toolchain).
- **B5 Layer comparison.** `python3 -I <tools>/worker_image_check.py layers
  <work-20261207>/worker-layer.tar <work>/worker-layer.tar` (tool below;
  rev. 2026-12-11: the reference is the worker layer of the **current live
  image**, sha256 `d9f2b2ef…` (0.8), re-hashed before use;
  `<work-20261207>` is the 2026-12-07 work directory on the build guest,
  private facts file). With D1/D12 (same pin) the only difference must be
  the content and size of `usr/local/bin/codex-agentd`; anything else stops
  the procedure and is explained first. The b5fe layer is used only by B6
  (determinism control) and A1b (dry run), never as B5's reference.

Then on the K3s guest, as root, after `cd <k3s-record-dir>` (created in A1;
B6 and B7 write relative output names there), with
the new layer, the Git layer, and `worker_image_derive.py` and
`worker_image_check.py` from `<tools>` transferred in A1 (rev. 2026-12-12). On the K3s guest `k3s` is not on the `PATH` under
`pct exec`; every command uses `/usr/local/bin/k3s`.

- **B6 Determinism control.** Derive once more from the **old** layer:

  ```sh
  python3 -I worker_image_derive.py --base <k3s-build-dir>/base-image.tar \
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
  for byte). Rev. 2026-12-12: the derive step writes its gzip header itself
  (`GzipFile`, no name, mtime 0), identical on every Python from 3.11, so
  only the zlib build's deflate bytes can change the digests. Both guests
  run Python 3.14.4 with zlib 1.3.1 (read 2026-12-12), the versions with which
  the in-repo derive step, without the Git options, reproduced the live image
  `18827c86…` from the base archive and the 2026-12-07 worker layer; B6 is
  therefore expected to hold on the K3s guest. A guest with another zlib
  would not reproduce it; that changes no gate (every digest is computed
  where it is used), and B8 then takes `''` as its fifth argument.
- **B7 Derive.** The same command with `--layer worker-layer.tar`,
  `--agentd-sha256 <new-agentd>`, `--output worker-image.tar` and
  `--reference localhost/codex-worker:<tag>` (`<tag>` =
  `main-<short-commit>-<short-agentd>`; rev. 2026-12-11: with the v5 helper
  also `--git-layer git-layer.tar --git-layer-sha256 <git-layer>
  --git-version <git-version>` (rev. 2026-12-12: all three or none), and
  `<tag>` = `main-<short-commit>-<short-agentd>-git<git-version without dots>`). Record the printed JSON:
  `<new-manifest>`, config, layer digest, diff_id (rev. 2026-12-12: and
  `git_layer`, `git_diff_id`; `git_diff_id` must be `sha256:<git-layer>`).
- **B8 Offline verification.** `python3 -I worker_image_check.py image control.tar
  worker-image.tar worker-layer.tar <new-agentd>` exits 0 (tool below);
  when B6 reproduced the recorded image, add the fifth argument
  `sha256:ac71b2fc3645f962141ba588fdd06301e08b02b072eaebb65c6076b7197a9bbc`
  so the control manifest is checked too. (rev. 2026-12-11: add the raw
  Git layer as the sixth argument; the v5 check expects 14 layers. Rev.
  2026-12-12: if B6 did not reproduce the recorded image, pass `''` as the
  fifth argument; the output line ends with `layers 14`.)
- **G (rev. 2026-12-11).** Gate G of section 0.4 on the derived archive,
  on the build guest (the derived archive is pulled back from the K3s guest
  through the pool directory, sha256 equal on arrival). Every G step must
  pass before A1's transfer of anything that a live step uses; the archive
  that A2a imports must have the same sha256 as the one G checked.

The A1b dry run was run on 2026-12-07 against copies of those lane
archives streamed read-only to the author's machine (not on a guest); all
seven cases gave the expected result. Before that, the script was run
against synthetic archives for each pass and fail case it claims to detect.

`tools/provisioning/worker_image_check.py` (rev. 2026-12-12; standard
library only, read-only) replaces the script that was listed here. Its
sha256 is recorded from the clean export of `<new-commit>` before the first
use and re-checked before each use (0.5); the A1 copies on the K3s guest
must have the same sha256. Modes: `layers <old> <new>` (B5),
`image <control> <new> <raw-layer> <agentd> [<control-manifest>|'' [<raw-git-layer>]]`
(B8, A1b) and `pinned <archive> <manifest> <tag-ref> [<derived>]` (A1b,
A2c). Without the sixth argument it behaves exactly as the reviewed inline
revision 3 (sha256 `c68f27340c6c7566171c8ed21ab5f03bb5791ec8199313507aecb03994285dcd`),
which the repository keeps byte for byte as
`tests/provisioning/fixtures/worker_image_check_reference.py` and runs
beside the tool in its tests. Every check fails closed: a missing member,
an unreadable file or any exception ends it with a non-zero exit status.

Every blob is hashed against its name; `pinned` and `image` also require
the manifest blob, the config blob and every layer blob to exist with the
descriptor's size, so a missing or truncated blob fails. `image` holds
the raw layer (about 0.3 GB) and the new layer blob in memory (with the
sixth argument also the Git layer, about 40 MB, and its blob).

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
| A0 (rev. 2026-12-11) | **Pause intake** (D13; skip only if a read-back shows it is already paused). Read `<current-digest>` again (section 4 method) and plan P7 once (record the work in flight). `install -d -m 0700 <controller-record-dir>/before`; save the Controller's drop-in **outside its drop-in directory**: `cp -p <drop-in-dir>/zz-controller-revival.conf <controller-record-dir>/before/zz-controller-revival.conf` (a copy inside the drop-in directory would be loaded by systemd as a second drop-in if it ends in `.conf`, and is poor practice under any name); `cmp` exit 0. Add the redeploy plan's `PAUSE` line `Environment=CODEX_CONTROLLER_INTAKE_PAUSED=1` to the drop-in, `systemctl daemon-reload`, one `systemctl restart codex-controller-v3` (the inverse of the redeploy plan's S8) | `systemctl show -p Environment` contains `CODEX_CONTROLLER_INTAKE_PAUSED=1`; `ls <drop-in-dir>` lists the same file names as before; new `MainPID`, active, `NRestarts` 0; exactly one `controller intake PAUSED` journal line for this start; `GET /v1/health` `"intake":"paused"`; `GET /v1/status` `"intake_paused":true`; plan L12-style snapshot shows no row change; then plan P7 returns `0`, `0`, `0` (work already in flight is allowed to finish, never cancelled for this step) before A2a | read `systemctl show` and the journal; never restart again without that read-back | restoring the saved drop-in turns intake on: that is **OWNER** (D13), not part of any rollback |
| A1 | Stage: `install -d -m 0700 <pool-record-dir>`; `pct pull <build-guest-ctid> <work>/<file> <pool-record-dir>/<file>` for `worker-layer.tar`, `git-layer.tar` (rev. 2026-12-11), `worker_image_derive.py` and `worker_image_check.py` from `<tools>` (rev. 2026-12-12; one per file; sha256 on arrival equals the build guest's and, for the two tools, the value recorded at the export); then `pct exec <k3s-ctid> -- install -d -m 0700 <k3s-record-dir>` and `pct push <k3s-ctid> <pool-record-dir>/<file> <k3s-record-dir>/<file>` for each | sha256 of each file on arrival (pool and K3s guest) equals the source; guest and host free space | re-hash what arrived; pull or push only a missing or differing file, to a new name | none needed; files stay as evidence |
| A1b | Dry run of the checks on the **existing** lane archives (read-only, K3s guest, `cd <k3s-build-dir>`, `C=<k3s-record-dir>/worker_image_check.py`): (1) `python3 -I $C layers worker-v4-layer.tar worker-v4-layer.tar` must **fail** (no `codex-agentd` difference; B5 requires exactly one); (2) `python3 -I $C layers worker-v4-layer.tar r4-worker-layer.tar` must fail (mirror and other members differ); (3) `python3 -I $C image worker-v4-image.tar worker-v4-image.tar worker-v4-layer.tar 479949288259ce5deb3804976b821373e90b17f88a8f80be7f20087bc1dd17ac sha256:ac71b2fc3645f962141ba588fdd06301e08b02b072eaebb65c6076b7197a9bbc` must **pass**; (4) the same with `<new-agentd>` in place of the old agentd hash must fail; (5) `python3 -I $C pinned worker-v4-image-pinned.tar sha256:ac71b2fc… localhost/codex-worker:controller-revival-packbound-v4 worker-v4-image.tar` must **pass**; (6) `python3 -I $C pinned e125-worker-image.tar sha256:d3a659c38102e3c913283a0cf7b91cc5ba1d8f8d4ade35aaac9f05fb764dc618 localhost/codex-worker:controller-revival-e125-57fc57bf` must fail (tag-only); (7) case 5 with `e125-worker-image.tar` as the derived archive must fail (different layers) | exit status of each case as stated (0 for pass, non-zero for fail, with the script's own message) | repeat (read-only) | — |
| A2a | Import: `pct exec <k3s-ctid> -- /usr/local/bin/k3s ctr -n k8s.io images import <k3s-record-dir>/worker-image.tar` | `/usr/local/bin/k3s ctr -n k8s.io images ls name==localhost/codex-worker:<tag>` lists exactly `<new-manifest>` (byte-equal to B7's printed value); `du -sh` of the guest's containerd directory before and after | read back by that listing; an import that is present is complete (its digest is content-addressed); if absent, record and ask before a second import | none needed (names added, nothing removed) |
| A2b | Digest name: `pct exec <k3s-ctid> -- /usr/local/bin/k3s ctr -n k8s.io images tag localhost/codex-worker:<tag> localhost/codex-worker@<new-manifest>` | `images ls name==localhost/codex-worker@<new-manifest>` lists `<new-manifest>` | read back by that listing | none needed |
| A2c | Export both names: `pct exec <k3s-ctid> -- /usr/local/bin/k3s ctr -n k8s.io images export <k3s-record-dir>/worker-image-pinned.tar localhost/codex-worker:<tag> localhost/codex-worker@<new-manifest>` | `python3 -I <k3s-record-dir>/worker_image_check.py pinned <k3s-record-dir>/worker-image-pinned.tar <new-manifest> localhost/codex-worker:<tag>` exits 0 (two entries, one per name, both `<new-manifest>`, every blob verified); record sha256 `<pinned>` and size | if the file exists, check it; if the check fails, export to a new file name, never over the old one | none needed |
| A2d (rev. 2026-12-11, mandatory) | **Mount the new image read-only for inspection.** Preflight (read-only, recorded): `pct exec <k3s-ctid> -- /usr/local/bin/k3s ctr -n k8s.io snapshots ls \| awk -v k=<k3s-record-dir>/mnt '$1==k' \| wc -l` prints `0` (no snapshot keyed by the target), `pct exec <k3s-ctid> -- /usr/local/bin/k3s ctr -n k8s.io leases ls \| awk -v k=<k3s-record-dir>/mnt '$1==k' \| wc -l` prints `0` (no lease with that ID), and, as a secondary record only, `pct exec <k3s-ctid> -- /usr/local/bin/k3s ctr -n k8s.io snapshots ls \| wc -l` (`<snap-count>`); `pct exec <k3s-ctid> -- findmnt <k3s-record-dir>/mnt` exit 1; `pct exec <k3s-ctid> -- install -d -m 0700 <k3s-record-dir>/mnt` (part of the preparation, not the submission). Submission: `pct exec <k3s-ctid> -- /usr/local/bin/k3s ctr -n k8s.io images mount localhost/codex-worker@<new-digest> <k3s-record-dir>/mnt` (without `--rw`: it creates a lease and a read-only view snapshot, both with the target path as ID, and an overlay mount; it changes no image, name or blob) | `pct exec <k3s-ctid> -- findmnt -n -o FSTYPE,OPTIONS <k3s-record-dir>/mnt` shows `overlay` with `ro`; `pct exec <k3s-ctid> -- /usr/local/bin/k3s ctr -n k8s.io leases ls \| awk -v k=<k3s-record-dir>/mnt '$1==k' \| wc -l` prints `1`; `pct exec <k3s-ctid> -- /usr/local/bin/k3s ctr -n k8s.io snapshots ls \| awk -v k=<k3s-record-dir>/mnt '$1==k' \| wc -l` prints `1` (the view keyed by the target path); the total count is recorded only (unrelated containerd activity, for example a kubelet pull or garbage collection, may change it) | read `findmnt`, `leases ls` and `snapshots ls`; if a mount exists, continue with A2e-inspect; if only a lease or view exists, go to A2e-unmount; never mount a second time | A2e-unmount |
| A2e-inspect (rev. 2026-12-11, read-only) | **Inspect the mounted tree** (nothing is executed from it): `pct exec <k3s-ctid> -- sha256sum <k3s-record-dir>/mnt/usr/bin/git <k3s-record-dir>/mnt/usr/bin/git-upload-pack <k3s-record-dir>/mnt/usr/local/bin/codex-agentd`; `pct exec <k3s-ctid> -- ls -A <k3s-record-dir>/mnt/usr/lib/git-core`; `pct exec <k3s-ctid> -- find <k3s-record-dir>/mnt/usr/bin <k3s-record-dir>/mnt/usr/lib/git-core -xdev -type f -perm -0100 \( -name 'git*' -o -name scalar \) -exec sha256sum {} +` | `usr/bin/git` and `usr/bin/git-upload-pack` hash = the Git layer's `usr/bin/git` (the `<git-version>` binary, identified by hash); `usr/lib/git-core` lists exactly the Git layer's entries (in particular no `git-remote-http`, and not the base's 169 entries); every hash from the `find` is a Git-layer hash (G4 method); `codex-agentd` = `<new-agentd>` | repeat (read-only) | — |
| A2e-unmount (rev. 2026-12-11) | **Unmount and remove the view**, also after a failed inspection: `pct exec <k3s-ctid> -- /usr/local/bin/k3s ctr -n k8s.io images unmount --rm <k3s-record-dir>/mnt` | `pct exec <k3s-ctid> -- findmnt <k3s-record-dir>/mnt` exits 1; `pct exec <k3s-ctid> -- /usr/local/bin/k3s ctr -n k8s.io leases ls \| awk -v k=<k3s-record-dir>/mnt '$1==k' \| wc -l` prints `0`; `pct exec <k3s-ctid> -- /usr/local/bin/k3s ctr -n k8s.io snapshots ls \| awk -v k=<k3s-record-dir>/mnt '$1==k' \| wc -l` prints `0`; the total snapshot count is recorded and compared with `<snap-count>` for information only; the image names of A2a/A2b still listed | read the three; if anything is left, run `images unmount --rm <k3s-record-dir>/mnt` once more (it removes the mount, the lease and the view together) before any manual removal, which needs its own intent | — |
| A3 | Pull to the pool: `install -d -m 0700 <pool-record-dir>`; `pct pull <k3s-ctid> <k3s-record-dir>/worker-image-pinned.tar <pool-record-dir>/worker-image-pinned.tar` | sha256 = `<pinned>`; host root free space unchanged | re-hash; pull to a new name if the file is incomplete | none needed |
| A4a | Pre-check (read-only): `pct config <template-id>` names `<disk-n>`; `test ! -e <disk-n1>`; `stat -c '%i %s %Y' <disk-n>` and `sha256sum <disk-n>` recorded; section 2 minimum holds; `stat` exit 0 then `losetup -j` (exit 0, no output) for `<disk-n>`; `e2fsck -fn <disk-n>` exit 0; each tool's `command -v` exit 0 | as stated | repeat (read-only) | — |
| A4b | Copy: `cp --sparse=always --reflink=never <disk-n> <disk-n1>` | `stat -c '%U:%G %a %s' <disk-n1>` = `root:root 600 <size of disk-n>`; `sha256sum <disk-n1>` = `<disk-n>`'s; `du -B1`; free space ≥ 10 GiB | the copy is complete only when size **and** sha256 equal the source's. If not: the partial file is referenced by nothing; record its state and ask the owner (it is not deleted by this procedure); never copy over it | — (unreferenced) |
| A4c | Check the copy: `e2fsck -fn <disk-n1>` | exit 0 | repeat (read-only) | — |
| A4d | Mount only the copy: `install -d -m 0700 <mnt>`; `mount -o loop,nodev,nosuid,noexec <disk-n1> <mnt>` | `findmnt -n -o SOURCE,TARGET,OPTIONS <mnt>` shows `<loop>` with `nodev,nosuid,noexec`; `losetup -a` shows `<loop>` backed by `<disk-n1>` only | read `findmnt` and `losetup -a`: if mounted, continue; if a loop exists without a mount, detach only that `<loop>` (`losetup -d <loop>`) after confirming its backing file is `<disk-n1>` | `umount <mnt>`; `losetup -d <loop>` if still attached |
| A4e | Place: `install -o root -g root -m 0600 <pool-record-dir>/worker-image-pinned.tar <mnt>/var/lib/rancher/k3s/agent/images/<preload-file>` (replaces the old file in the copy only) | `ls -la <mnt>/var/lib/rancher/k3s/agent/images` lists exactly `<preload-file>`; `sha256sum` = `<pinned>`; `stat -c '%U:%G %a %s'` = `root:root 600 <size>`; `python3 -I -c 'import os,sys; x=os.listxattr(sys.argv[1]); print(len(x)); sys.exit(0 if not x else 1)' <file>` exits 0 and prints `0` (a missing file or any error exits non-zero; the old file had no xattrs) | re-hash the file in the copy; if it differs, run A4e once more only after recording the state (the copy is still unreferenced) | — |
| A4f | Sync and unmount: `sync -f <mnt>`; `umount <mnt>`; `losetup -d <loop>` if `losetup -a` still lists it | `stat <mnt>` exit 0, then `findmnt <mnt>` exit 1 (not mounted); `stat <disk-n1>` exit 0, then `losetup -j <disk-n1>` exit 0 with no output | read `findmnt` and `losetup -a`; act only on the copy's own mount and loop | — |
| A4g | Check again: `e2fsck -fn <disk-n1>` | exit 0 | repeat (read-only) | — |
| A4h | Read back the copy without mounting: `debugfs -c -R "ls -l /var/lib/rancher/k3s/agent/images" <disk-n1>`; `debugfs -c -R "cat …/<preload-file>" <disk-n1> \| sha256sum`; `debugfs -c -R "stat …/<preload-file>"` and `ea_list`; the drop-in's sha256; `ls -l /etc/rancher/node`; `ls -l /var/lib/rancher/k3s/agent` | each under the debugfs rule: the images listing shows `.`, `..` and exactly `<preload-file>`; its sha256 `<pinned>`; `stat` shows owner 0:0, mode 0600, `File ACL: 0` and the expected size, and `ea_list` prints no attribute line, as the old file (section 4); drop-in sha256 `186f82d3…`; (rev. 2026-12-11, for D10) `debugfs -c -R "cat /usr/local/bin/k3s" <disk-n1> \| sha256sum` (on the host) equals the hash printed by `pct exec <k3s-ctid> -- sha256sum /usr/local/bin/k3s` (the K3s server guest's binary); the `/etc/rancher/node` listing shows exactly `.` and `..`; the `agent` listing shows exactly `.`, `..`, `images` and `etc`. `<disk-n>`: inode, size, mtime and sha256 unchanged from A4a; `pct config` unchanged; free space ≥ 10 GiB | repeat (read-only) | — |
| A5 | Pointer switch: `pct set <template-id> --rootfs <storage>:<template-id>/vm-<template-id>-disk-<n+1>.raw,size=16G` (intake paused, A0 read back; no clone in flight: plan 4.4 shows no running guest in the worker range and no `vzclone` task) | `pct config`: only the `rootfs` line changed, apart from the platform's own `meta:` line (rev. 2026-12-11: Proxmox VE 9.3 writes `meta: rtime=…` on `pct set`), `template: 1` still set; `<disk-n>` still present (no `unused` entry expected, as the lane observed); `pvesm list` shows both volumes | read `pct config`: the pointer is either the old or the new volume; never submit again without reading it | `pct set <template-id> --rootfs <storage>:<template-id>/vm-<template-id>-disk-<n>.raw,size=16G` (one submission, same read-back); intake stays paused: the rolled-back image fails every task at setup (0.8) |
| A6a | Save: `cp -p <config-dir>/controller-live.env <config-dir>/controller-live.env.before-<short-manifest>` | `cmp` of the two files exit 0; mode 0600 root | read back by `cmp` | — |
| A6b | Edit one line: `sed -i 's#^KUBERNETES_WORKER_IMAGE=.*#KUBERNETES_WORKER_IMAGE="localhost/codex-worker@<new-manifest>"#' <config-dir>/controller-live.env` (the file holds credentials: never print it) | key-name lists of both files (plan P3 method) are non-empty, have the recorded number of names and equal sha256; `cmp -s <saved> <file>` exits 1 (changed); `python3 -I -c 'import sys; a=open(sys.argv[1],"rb").read().split(b"\n"); b=open(sys.argv[2],"rb").read().split(b"\n"); d=sum(x!=y for x,y in zip(a,b))+abs(len(a)-len(b)); n=b.count(sys.argv[3].encode()); o=sum(sys.argv[4].encode() in l for l in b); print(d,n,o); sys.exit(0 if (d,n,o)==(1,1,0) else 1)' <saved> <file> 'KUBERNETES_WORKER_IMAGE="localhost/codex-worker@<new-manifest>"' <current-digest>` exits 0 and prints `1 1 0` (counts only; `<current-digest>` as read at A0, rev. 2026-12-11; the 2026-12-07 text used the then-current `ac71b2fc`) | read back by those counts | `cp -p <saved> <config-dir>/controller-live.env` |
| A6c | One `systemctl restart codex-controller-v3` | new `MainPID`; **effective value**: `python3 -I -c 'import sys; e=open(sys.argv[1],"rb").read().split(b"\0"); n=e.count(sys.argv[2].encode()); o=sum(sys.argv[3].encode() in x for x in e); print(n,o); sys.exit(0 if (n,o)==(1,0) else 1)' /proc/<pid>/environ 'KUBERNETES_WORKER_IMAGE=localhost/codex-worker@<new-manifest>' <current-digest>` exits 0 and prints `1 0` (an unreadable file exits non-zero; counts only, the environment is never printed; `systemctl show -p Environment` does not list environment-file values); then plan section 8's L12 read-back: binary hash, `GET /v1/health` `"intake":"paused"`, exactly one `controller intake PAUSED` journal line for this start, no row change (plan S0 snapshot) | read `systemctl show -p MainPID -p ActiveState -p NRestarts` and the journal; never restart again without that read-back | restore the saved file (A6b rollback) and one restart, same read-back with `<current-digest>` and the new digest swapped; intake stays paused (the drop-in is not touched), because `<current-digest>` fails every task at setup |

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
the new template disk by the Controller's token (rev. 2026-12-11: the
`vzclone` task is filed under the template's ID; find it by type, template ID
and time, and confirm the target by the new guest's configuration); the worker's K3s agent
importing the archive at first boot (the image listed by digest in that
node's containerd before the Job's Pod starts, readable from the K3s guest as
the node's image list); the Pod starting with `<new-manifest>` (the Pod's
`imageID`); the new `codex-agentd` serving the new worker protocol to the
new Controller; and release of the worker. Any failure before the Job is
created leaves no Job; a Pod in `ImagePullBackOff` means the image or its
digest name is missing on the node (check A2c's index and A4h's file).
Rev. 2026-12-11: up to two refused pulls from `localhost` before the K3s
agent's import line, followed by "already present on machine", are known
behaviour (0.7), not a failure. S9 now also requires the first turn's
receipt not to be `setup_failed`; gate G makes that the expected outcome.

## 8. Rollback summary

- Rev. 2026-12-11: **a rollback does not restore a working system.** It
  returns to `<current-digest>` (0.8), whose image fails every task at
  setup. Intake is paused before A2a (A0) and **stays paused** after a
  rollback; turning it on again is an OWNER decision (D13).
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

Rev. 2026-12-11: D7 and D9-D13 (section 3) are open (D8 decided); the
helper v5 change (0.5) needs implementation and review; the agentd self-test
(0.6) is under review and not yet in `main`. Rev. 2026-12-12: the owner
approved D7 and D9-D13 as recommended; the v5 helpers are implemented in
this repository (0.5) and need their review and merge before BL; the
self-test is in `main` (`13245e8` builds agentd `dbc52e58…`). Not yet tested: bwrap on the
build guest itself (BG-1 is the first step and stops on failure) and gate G
on a real derived archive made by the v5 helpers (G's first run is part of
the procedure; a difference from the prototype results stops). Containerd's
unpack of the opaque markers is proven by the mandatory A2d/A2e on the K3s server
only (residual for the nested worker nodes, D10); gate G pins one CPU, which
approximates but is not the Pod's CPU quota. The earlier items follow.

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
- The image helpers were reviewed only inside the revival lane (four
  reviews, the last an APPROVE of the exact hashes in 1.2). Rev.
  2026-12-12: they are in this repository with tests (0.5); the v5 change
  awaits its review.
