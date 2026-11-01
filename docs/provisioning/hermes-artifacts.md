# Hermes v0.22.4 offline artifact records (W10B)

The [manifest](../../artifacts/manifest.hermes-v0.22.4.json) contains **recorded
digests of locally built files** supplied by the orchestrator from an isolated
build on 2026-10-25. They are reported receipts, not newly measured artifact
identities. The bundle, tarballs and three lockfiles were not supplied to this
task and are not committed. This task did not re-extract bundle or tarball
contents, install Hermes, run it, or verify an upstream signature.

Upstream is the **NousResearch hermes-agent** project, tag **v0.22.4**. The
supplied `LICENSE.hermes` is the MIT licence, copyright 2025 Nous Research.
Preserve its full text when distributing the corresponding source; dependency
licences still require inspection. The licence record alone does not establish
licence coverage of everything inside either archive.

## Reported production recipe and missing inputs

The supplied task describes this preparation sequence:

1. Bundle upstream source at tag v0.22.4 as `hermes-agent-v0.22.4.bundle`.
2. Prepare locked offline dependency sets for Linux/amd64, associated with
   `uv.lock`, `package-lock.json` and `pm-lock.json`. Package tools and cache
   material as the two named tarballs below.
3. Record file digests in `SHA256SUMS.txt` and byte counts in `sizes.txt`, retaining
   `LICENSE.hermes` and `build.log` as supporting evidence.

This is the reported recipe outline, not a recovered command transcript. The
supplied log does not identify exact build commands, interpreter/package-manager
versions, selected dependency groups, cache layout or archive contents. Lockfile
digests pin the reported files; without their bytes they do not prove complete
transitive pins or cache closure. Do not infer a package-manager identity from
`pm-lock.json` alone. A reproducible build recipe still needs those exact inputs
and commands, the full source revision, platform verification and dependency
notices. No replacement lockfiles or guessed tool versions are supplied here.

The intended installation contract is **no network at install time**: a later
clean, disposable environment must consume only the verified local source,
tools, caches and unchanged locks, with network access disabled and package
resolution/download fallback refused. This task supplies no installation command
and does not establish that the recorded material is sufficient for that test.

The log contains the exact line:

```text
error: need a repository to verify a bundle
```

Thus bundle self-verification **did NOT succeed** in that run. It must be rerun
inside a repository. A later `done` line is not success evidence. No signature of
the upstream tag was verified.

There is also a receipt discrepancy: the supplied `build.log` copy is **97 bytes**,
while `sizes.txt` records **71 bytes**, and its bytes do not match its recorded
SHA-256. The supplied licence copy does match its recorded size and digest.
The manifest preserves the original reported log digest and the size sidecar
preserves 71; neither is silently replaced by the supplied copy's identity.
Obtain the original matching log or a separately reviewed correction before
claiming receipt consistency. The error line above describes the supplied copy;
its binding to the recorded log digest remains unproven.

## Manifest representation

The closed [revision 1 schema](../../artifacts/manifest.schema.json) allows only
`resolved` and `unresolved`. Every entry here stays **`unresolved`**: there is no
status for recorded but unverified material. Known filenames, digests and the
archive release version are retained. `revision`, `build_recipe` and `provenance`
remain null because no full source commit or complete build recipe was verified.
The artifact digest must never be substituted for the source revision.

The one `hermes-environment` entry records the tools tarball. Its `requires`
graph includes the cache tarball, source bundle, all three locks, licence and
log as `dependency` entries. These are declared evidence inputs, not proof that
the archives contain them or that the dependency set is complete. Lock, licence
and log versions are null; the release tag does not identify their tools' versions.

For Hermes, preflight's supported provenance form requires an upstream locator;
a project name or tag is not an accepted substitute. This record deliberately
contains no locator, so `provenance` remains null. The project and licence
attribution above and the separate hashed licence dependency retain what is
known without inventing provenance fields or changing validation semantics.

The records contain **no Hermes launcher bytes**. `hermes-launcher` retains null file, digest,
version, revision, recipe and provenance, and requires `hermes-environment`.
The other five required consumers also remain unresolved, including the newly
declared `homelab-ops-launch`. The [binary recipe](reproducible-binaries.md) now
builds that separate ops launcher; this receipt manifest invents no bytes or
provenance for it. The site block is
synthetic schema scaffolding with documentation ranges and a fictional private
state path, not live inventory or configuration to apply. Ubuntu 24.04/amd64 is
the schema's target assumption; actual archive compatibility is unverified.
The [example manifest](../../artifacts/manifest.example.json) remains synthetic
and unresolved, including the ops launcher.

The schema has **no size field** and rejects additional properties. Exact byte
counts from `sizes.txt` therefore live in the accompanying
[size sidecar](../../artifacts/hermes-v0.22.4.sizes.json), keyed by manifest
filename. This is receipt data, not another preflight manifest or a build recipe.
It includes the original sizes for the eight files recorded in `SHA256SUMS.txt`;
the bookkeeping files' own sizes are not artifact records. The regression tests
pin both digests and positive integer sizes to the supplied receipts.

Preflight does **not hash unresolved entries**. Even matching bytes cannot make
this manifest ready; use the explicit check below to compare the receipts.
In the prerequisite contract, **`ready` never means install readiness**. It only
means declared prerequisites and local bytes are internally consistent, without
proving upstream authenticity, execution, compatibility or clean-guest acceptance.

## Offline operator verification, without installation

These commands are a future operator plan, not probes performed on the real
artifacts by this task. Use Linux, Git and Python 3.12 or newer (for explicit
tar extraction filtering), as an ordinary user in a disposable offline sandbox.
Start at the repository root containing the reviewed manifest and sidecar.
Supply the eight declared files in one local directory. Keep them unchanged
during the checks. Replace the path placeholder before running this shell block;
stop on any nonzero exit. The known log discrepancy must be reconciled first.

```sh
set -eu
umask 077
ARTIFACT_DIR=$(realpath -- '<locally-supplied-artifact-directory>')
MANIFEST=artifacts/manifest.hermes-v0.22.4.json
SIZES=artifacts/hermes-v0.22.4.sizes.json

# Read every recorded file, including unresolved entries, without executing it.
python3 - "$ARTIFACT_DIR" "$MANIFEST" "$SIZES" <<'PY'
import json
import os
import sys
from tools.provisioning import preflight

manifest = json.loads(open(sys.argv[2]).read())
sizes = json.loads(open(sys.argv[3]).read())
diagnostics = []
preflight._validate(manifest, preflight.SCHEMA, "", diagnostics)
if diagnostics:
    raise SystemExit("invalid manifest")
records = [a for a in manifest["artifacts"] if a["file"] is not None]
if len(records) != len(sizes) or {a["file"] for a in records} != set(sizes):
    raise SystemExit("receipt file sets differ")
root = preflight._directory(preflight._artifact_directory_path(sys.argv[1]))
try:
    for record in records:
        name = record["file"]
        if not preflight._local_path(name) or "/" in name:
            raise SystemExit("expected a flat local receipt filename")
        size = sizes[name]
        if type(size) is not int or size <= 0:
            raise SystemExit("invalid recorded size")
        if preflight._verify_file(root, record, "/receipt", diagnostics) != "verified":
            raise SystemExit("recorded file missing, unsafe or digest mismatch")
        if os.stat(name, dir_fd=root, follow_symlinks=False).st_size != size:
            raise SystemExit("recorded size mismatch")
finally:
    os.close(root)
print("recorded local digests and sizes match; install readiness unproven")
PY

# Verification runs INSIDE a new repository, with no checkout or installation.
SCRATCH=$(mktemp -d "${TMPDIR:-/tmp}/hermes-inspect.XXXXXXXX")
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null
export GIT_NO_LAZY_FETCH=1 GIT_NO_REPLACE_OBJECTS=1 GIT_ALLOW_PROTOCOL=
git init --bare --template= "$SCRATCH/bundle-check.git"
git -C "$SCRATCH/bundle-check.git" bundle verify \
  "$ARTIFACT_DIR/hermes-agent-v0.22.4.bundle"
git -C "$SCRATCH/bundle-check.git" bundle list-heads \
  "$ARTIFACT_DIR/hermes-agent-v0.22.4.bundle" refs/tags/hermes-v0.22.4-pin

# Extract only into fresh scratch subdirectories; no archived program is run.
python3 - "$ARTIFACT_DIR" "$SCRATCH" <<'PY'
from pathlib import Path
import sys
import tarfile

root, scratch = map(Path, sys.argv[1:])
for kind in ("tools", "cache"):
    destination = scratch / kind
    destination.mkdir(mode=0o700)
    with tarfile.open(root / ("hermes-" + kind + "-v0.22.4-linux-amd64.tar.gz"), "r:gz") as archive:
        archive.extractall(destination, filter="data")
print("archives extracted for inspection only")
PY
```

Retain the scratch directory and command results for review. Bundle verification
checks bundle format and prerequisites against that empty repository. If it
requires missing prerequisite commits, stop: the bundle is not self-contained
for this plan. Confirm that `list-heads` actually lists the exact tag, record
its object identity, and resolve its full source commit during subsequent source
review; a successful command with no matching ref is insufficient. Bundle
verification does not authenticate the upstream tag or establish a trusted
signature. Extraction filtering refuses unsafe members; an extraction failure
leaves validation open. Neither success proves complete dependency contents.

Inspect the extracted layouts and compare any included lockfiles with the
separately recorded locks before designing an install recipe. Do not run package
scripts, launchers, dependency installers or bundled executables during this
inspection. With an existing artifact directory, the shipped preflight remains
an independent blocked check (expected **exit 3**, not a shell success):

```sh
python3 tools/provisioning/preflight.py --offline \
  --manifest artifacts/manifest.hermes-v0.22.4.json \
  --artifact-dir "$ARTIFACT_DIR"
```

## Observations from an isolated trial (2026-10-27, orchestrator-reported)

These are operator-reported results of one trial in an isolated guest. They are
not independently reverified here and are not acceptance evidence.

- **Bundle:** inside a repository, `git bundle verify` passed (the output
  said the bundle records a complete history) and the bundle lists exactly one ref,
  `refs/tags/hermes-v0.22.4-pin` (not `refs/tags/v0.22.4`). Fetching that tag
  into a new repository worked. A plain `git clone` of the bundle failed once in
  that trial (cause not investigated); `fetch` of the tag worked. The `build.log` error above
  is therefore consistent with running the check outside a repository; the
  receipt-size discrepancy above is unchanged.
- **Offline start:** the scratch tree (the extracted cache and tool tarballs and
  the checkout of the fetched tag, as listed in the trial record) was
  bind-mounted over the original absolute paths in a new network and mount
  namespace. There `hermes --version` ran (it reported Python 3.14.4) and
  `hermes config check` printed configuration version 51; the latter's exit status
  (120) was taken from a command piped into `head`, so it is not used as pass
  evidence. The network was confirmed blocked inside the namespace. Only start and
  configuration reading were exercised.
- **Kanban probe:** offline, one `hermes kanban dispatch` pass spawned a worker
  for a task created with a loopback fake provider selected. The worker exited
  with code 1 after logging "Kanban owner refused: Kanban execution unknown;
  retained by owner", and the fake provider received no request. The cause of
  that refusal was not investigated. Whether a correctly configured gateway and
  owner path runs a worker against a provider is **not** established.

## Acceptance still open

- Real bundle verification, archive extraction, full source revision and lockfile
  inspection, receipt reconciliation, dependency closure and reproducible rebuild.
- A clean **offline re-install**, working owner-selected launcher, and target
  platform compatibility, using only reviewed local inputs with network disabled.
- A behavioral Kanban test with a **fake provider** that reaches the model
  call through a configured gateway and owner, covering the launcher and
  ops/forced-command integration without real credentials or live mutations
  (the 2026-10-27 probe above stopped at the owner refusal, cause not investigated).
- Trusted **upstream signature** verification and complete dependency notices.
- The owner’s **live upgrade decision**, deployment acceptance and release gates.

The [offline prerequisites](prerequisites.md) and
[in-repository binary recipe](reproducible-binaries.md) remain separate contracts.
This record closes no C-07 or live acceptance gate and grants no deployment authority.
