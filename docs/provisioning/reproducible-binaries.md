# Offline binary artifacts (W10A)

This source-only recipe builds `homelab-ops-mcp`, `homelab-run-agent` and
`homelab-ops-launch` for Linux/amd64 from a **clean, committed checkout**.
It supplies neither an installer
nor a Hermes environment. Nothing here enables production fences or runs the
binaries as services. The [prerequisite contract](prerequisites.md) still applies:
`ready` means matching declared local bytes, **not install readiness**, upstream
authenticity, authenticated tool use, or clean-guest acceptance.

## Fixed inputs and environment

Use an already installed **Go 1.27.5 on Linux/amd64**, Python 3.9 or newer,
Git, and a trusted pre-populated Go module cache. Go 1.27.5 is the Linux
policy recorded in [source bootstrap](../development/bootstrap.md) (it was
1.24.11 until `golang.org/x/net` v0.55.0 raised the module minimum on
2026-12-13); `go.mod` declares the 1.25.0 minimum, not an exact compiler pin.
Binaries built with 1.24.11 have different hashes; they are not comparable
with 1.27.5 builds. The tool refuses any other
compiler or host, module replacement/exclusion directives, missing cached inputs,
and module archives that disagree with `go.sum`. It never downloads dependencies
or edits `go.mod`, `go.sum`, workflows or `versions.lock`.

The [recipe/tool](../../tools/provisioning/build_binaries.py) has two modes:

```sh
# Replace these local path placeholders; use a new output directory each time.
python3 tools/provisioning/build_binaries.py build --offline \
  --source '<clean-checkout>' --module-cache '<prepared-module-cache>' \
  --output '<new-single-build-directory>'

python3 tools/provisioning/build_binaries.py reproduce --offline \
  --source '<clean-checkout>' --module-cache '<prepared-module-cache>' \
  --output '<new-artifact-directory>'
```

Both modes require explicit inputs and a new output outside the source checkout.
The existing output parent is resolved through symlinks before the containment
check; that resolved destination is used for staging and publication. An alias
into the source is refused before any build or staging write.
`--go` can select an installed executable; the default looks up `go`, resolves its
path, then verifies its exact version. The running recipe must byte-match the
recipe in the exported commit; older or different source recipes are refused. Run as an ordinary build user with no deployment credentials.
These commands are opt-in local builds; there is no scheduled or automatic run.

The source must have a self-contained local object store. Before reading objects,
the tool refuses partial-clone/promisor configuration (including local includes),
promisor pack markers and alternate stores. Missing commits, trees or blobs fail
closed with `source_incomplete`; no object is fetched. Replacement refs (loose or
packed) and grafts are refused with `source_history_override` even though object
replacement is also disabled. Prepare complete source inputs separately.

Every Git subprocess starts with a fresh environment: `GIT_NO_LAZY_FETCH=1`,
`GIT_NO_REPLACE_OBJECTS=1`, `GIT_TERMINAL_PROMPT=0`, an empty `GIT_ALLOW_PROTOCOL`
(all transports denied, including local file transports), and
`GIT_PROTOCOL_FROM_USER=0`. System/global config is empty, optional index writes
are disabled, and command-line settings disable fsmonitor/hooks, empty
`core.attributesFile` and set `protocol.allow=never`. The empty transport allowlist
also blocks fetching on Git versions that do not recognize `GIT_NO_LAZY_FETCH`.
Local config is read for repository layout and the refusal checks; ambient Git
overrides and credentials are not inherited.

The tool captures HEAD's full commit and tree IDs, enumerates entries using
`git ls-tree -r -z --full-tree <tree>`, and reads the commit and blobs with
`git cat-file`. These object-only operations never apply attributes, filters or
archive transformations. Local `.git/info/attributes`, committed `.gitattributes`,
filter settings and includes cannot omit or substitute bytes. Neither `git status`
nor `git archive` is used. Each object's ID is recomputed from its Git type/length
header and raw bytes, using the repository's SHA-1 or SHA-256 object format.

The recipe writes the blobs into private scratch storage, preserving regular
files, executable bits and symlink text. It refuses gitlinks/submodules, unusual
modes, unsafe paths, duplicate entries, and case/Unicode-normalization collisions
at any path component. Symlinks must resolve to existing entries inside the
snapshot: absolute, escaping, dangling and cyclic links are refused. It re-reads
every written blob and mode and recomputes the entire recursive Git tree hash;
that hash must equal the tree bound by the verified commit. No index or worktree
bytes supply build inputs. Empty-tree entries that cannot be reconstructed from
the recursive file listing also fail the tree comparison.

As a separate informational check, a raw filesystem comparison refuses a worktree
whose paths, bytes or Git executable bits differ from the commit with
`source_not_clean`. It ignores only the root `.git` metadata entry; untracked and
even ignored extras are refused. Attribute conversions such as CRLF checkout
conversion therefore require a checkout containing the literal committed bytes.
Index flags such as `assume-unchanged` cannot hide differences; staged index state
is not an input. A HEAD change during extraction is refused. This check is not
the source-integrity proof: only the verified object snapshot is ever built.

Outputs are published into the new directory only on success; failures return
exit 1 with a fixed category and no raw input or subprocess diagnostics. CLI
syntax errors return exit 2. Single-build mode emits only the three binaries and
does **not** claim reproducibility. Reproduce mode copies the verified tree twice,
preserving symlinks, and verifies each copy's tree hash before compilation. Each
build uses independent empty Go build caches and temporary directories. The tool
compares **both SHA-256 and byte size**, refusing mismatches or missing files.
It never executes any built binary.

Each build runs the equivalent of the following for all three command packages, with
`REVISION` replaced internally by the full captured commit:

```text
go build -trimpath -buildvcs=false -pgo=off \
  '-ldflags=-buildid= -X main.version=0.0.0+git.REVISION' \
  -o OUTPUT ./cmd/NAME
```

Per-binary settings (the flags above are identical for each):

| Binary | `CGO_ENABLED` | Build/link flags | Output validation |
| --- | --- | --- | --- |
| `homelab-ops-mcp` | `0` (unchanged) | Command above, unchanged | SHA-256 and byte size in reproduce mode |
| `homelab-run-agent` | `0` (unchanged) | Command above, unchanged | SHA-256 and byte size in reproduce mode |
| `homelab-ops-launch` | `0` | Same command | Static ELF check in both modes; SHA-256 and byte size in reproduce mode |

After each launcher build, the recipe parses its ELF64 little-endian amd64
headers using Python's standard library. It requires an executable with a load
segment and refuses `PT_INTERP`, `PT_DYNAMIC` or `SHT_DYNAMIC`, as well as
malformed/unsupported headers or out-of-bounds tables, with the fixed category
`launcher_not_static_elf` (exit 1). It also validates nonempty segment and
file-backed section ranges against the file size (exempting `SHT_NOBITS`),
requires `PT_LOAD` file size not to exceed memory size, and checks power-of-two
alignment and matching file/virtual-address alignment when `p_align` exceeds 1.
Nothing is published after that refusal.
The existing binaries retain their environment and flags; their byte output at
the same source revision and toolchain is unchanged.

The record version is `0.0.0+git.<full-commit>`; it is also injected into
`main.version` for the ops server and run agent. The launcher has no version
variable or information flags; its version is recorded only in the manifest and
recipe, bound to its digest. The fixed empty linker build ID,
trimmed paths, disabled automatic VCS stamping and PGO, fixed baseline amd64 ISA,
and disabled cgo exclude location/time/VCS/profile-dependent build inputs.
Normal development builds of the ops server and run agent report
`0.0.0+development` instead.

The recipe constructs the subprocess environment instead of inheriting it:

| Input | Value |
| --- | --- |
| `GOFLAGS` | `-mod=readonly` |
| `GOTOOLCHAIN`, `GOWORK`, `GOENV` | `local`, `off`, `off` |
| `GOPROXY`, `GOSUMDB`, `GOVCS` | `off`, `off`, `*:off` |
| `GOTELEMETRY`, `GOEXPERIMENT` | `off`, empty |
| `CGO_ENABLED` | `0` |
| `GOOS`, `GOARCH`, `GOAMD64` | `linux`, `amd64`, `v1` |
| `LC_ALL`, `TZ` | `C`, `UTC` |
| `GOMODCACHE` | Explicit prepared local cache |
| `GOCACHE`, `GOPATH`, `TMPDIR`, `GOTMPDIR` | Private directories for each build |
| `PATH` | Python's fixed system default; the Go executable is absolute |
| Child process umask | `022` |

The recorded environment includes the exact compiler version, hashes and sizes
of the `go`, `compile` and `link` executables, the verified `source_tree` and
`source_object_format`, module-file hashes, fixed flags and settings. The recipe
sidecar is revision 2; it replaces the former archive digest with the verified
Git tree identity. The artifact manifest schema remains revision 1. Temporary
directory paths, host inventory, timestamps and credential values are omitted. Cached module contents are checked
with `go mod verify` before and after the builds. No checksum is a substitute for
trusted provisioning of the toolchain/cache, independent review, or signatures.

## Records and licence notices

Reproduce mode writes the three binaries, `artifacts.json`, three `*.recipe.json`
files and `notices.json`. No generated digests or executable bytes are committed
as examples. `artifacts.json` is a sorted array of **exact revision-1 artifact
objects**, suitable for replacing the three matching entries in an operator's
private manifest copy. It is not a complete site manifest. The committed
`manifest.example.json` intentionally retains all seven unresolved entries.

The closed schema has no top-level `name`, `size` or environment fields. The
artifact's `id`/`consumer` carry its name; its hashed `build_recipe` sidecar carries
name, size, digest, version, environment, exact source identity and rebuild
instructions. `provenance.notice` hashes the shared notices file. The only
preflight semantic addition is the local `git:<revision>` provenance form,
accepted only for these three consumers and only when it equals `revision`.
HTTPS provenance validation for other consumers is unchanged.

Notices cover **all direct and indirect requirements in `go.mod`**, including
requirements unused by these three binaries. Cached zip contents must match their
full `h1` checksum in `go.sum`, and missing licence notices block generation.
Every matching LICENSE, LICENCE, COPYING, NOTICE, PATENTS, AUTHORS and COPYRIGHT
file, including nested copies, is retained, along with the project and Go licence.
Extra `go.sum` entries for unselected test/tool dependencies are not runtime
requirements and are not claimed as distributed dependencies. This is conservative
attribution of the declared module set, not legal review or a complete SBOM.

Generated JSON contains no URL or hostname strings. Module identities, notice
filenames and **unaltered full notice bytes** use explicitly labelled Base64
fields to retain attribution text (including any upstream links) losslessly.
Decode locally when reviewing or distributing notices; do not discard or edit
licence text. For example, this prints only decoded licence text from a supplied
notice object, without interpreting it as code or opening any referenced link:

```python
import base64
text = base64.b64decode(notice["text_b64"], validate=True)
```

`requires: []` means these executable records add no separately distributed
artifact dependency. Source, Go and the populated module cache remain explicit
**build-host prerequisites**, pinned in the recipe, not invented dependency-bundle
artifacts. This package does not supply a portable offline toolchain/cache bundle
or prove dependency completeness for Hermes or the worker templates.

## Disabled-by-default local verification plan

Only after review of the exact commit and generated records, an operator may
choose to run these read-only probes on a disposable Linux/amd64 machine. There
is no apply command, enabled service, CI job or automatic probe. Keep runtime
credentials absent. Only the ops server and run agent have information
flags; the launcher is checked by its bytes and ELF metadata here, never run.
Hashing and probes do not close any live deployment or clean-guest gate.

1. With `ARTIFACT_DIR` set to the generated local directory, compare each
   executable's byte size and SHA-256 with its recipe, and compare the recipe
   and notice hashes with `artifacts.json`. Verify the full source revision
   against the reviewed commit. The following read-only check verifies those
   local bindings; it executes no binary:

   ```sh
   python3 - "$ARTIFACT_DIR" <<'PY'
   import hashlib, json, pathlib, sys
   root = pathlib.Path(sys.argv[1])
   records = json.loads((root / 'artifacts.json').read_text())
   assert [r['consumer'] for r in records] == ['homelab-ops-launch', 'homelab-ops-mcp', 'homelab-run-agent']
   for r in records:
       for item in (r, r['build_recipe'], r['provenance']['notice']):
           assert hashlib.sha256((root / item['file']).read_bytes()).hexdigest() == item['sha256']
       recipe = json.loads((root / r['build_recipe']['file']).read_text())
       assert (root / r['file']).stat().st_size == recipe['artifact']['size']
       assert recipe['artifact']['sha256'] == r['sha256']
       assert recipe['artifact']['version'] == r['version'] == '0.0.0+git.' + r['revision']
       assert recipe['source_revision'] == r['revision']
   print('local byte bindings match; install readiness unproven')
   PY
   ```

2. Only if the byte checks and review succeed, run the ops server and run
   agent information flags with an empty environment. Expect exit 0, no stderr
   and the commit-derived version (or usage text). These flags return before configuration, journal,
   audit, SSH command, Store or transport initialization:

   ```sh
   env -i "$ARTIFACT_DIR/homelab-ops-mcp" --version
   env -i "$ARTIFACT_DIR/homelab-ops-mcp" --help
   env -i "$ARTIFACT_DIR/homelab-run-agent" --version
   env -i "$ARTIFACT_DIR/homelab-run-agent" --help
   ```

3. Replace only the three entries in a private copy of the manifest, preserving
   site policy and other unresolved entries, then run the existing preflight:

   ```sh
   python3 tools/provisioning/preflight.py --offline \
     --manifest '<private-manifest-copy>' --artifact-dir "$ARTIFACT_DIR"
   ```

   Expect **exit 3 / blocked** when the other four entries remain unresolved.
   Preflight hashes the binaries and sidecars; it does not interpret build
   recipes, validate binary compatibility or execute probes.

Of the seven required consumers, the three in-repository binaries can now have local
reproducibility evidence. `hermes-environment` still needs upstream source and
complete transitive pins/offline inputs; `hermes-launcher` needs its selected
source and that environment; `worker-template-standard` and
`worker-template-large` need owner-selected upstream inputs, target decisions
and exact template bytes/recipes. None is fabricated here. Their four entries
stay blocked even when generated binary records verify. All seven entries in the
committed example stay unresolved; actual acceptance of the three generated
records, clean-guest validation, signing and production/release gates remain
separate.
