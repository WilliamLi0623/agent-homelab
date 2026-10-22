# Offline binary artifacts (W10A)

This source-only recipe builds `homelab-ops-mcp` and `homelab-run-agent` for
Linux/amd64 from a **clean, committed checkout**. It supplies neither an installer
nor a Hermes environment. Nothing here enables production fences or runs the
binaries as services. The [prerequisite contract](prerequisites.md) still applies:
`ready` means matching declared local bytes, **not install readiness**, upstream
authenticity, authenticated tool use, or clean-guest acceptance.

## Fixed inputs and environment

Use an already installed **Go 1.24.11 on Linux/amd64**, Python 3.9 or newer,
Git, and a trusted pre-populated Go module cache. Go 1.24.11 is the existing Linux
policy recorded in [source bootstrap](../development/bootstrap.md); `go.mod`
declares the 1.22 minimum, not an exact compiler pin. The tool refuses any other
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

Before source inspection/export, the tool refuses partial-clone/promisor config
(including local includes), promisor pack markers and alternate object stores.
It also refuses every effective `filter.<name>.clean`, `.smudge`, `.process` or
`.required` setting, including included and worktree config, before traversing
content or checking status. The fixed diagnostic is `source_filter_config`;
empty commands and `required = false` are refused too. This check does not depend
on which paths currently select a filter: `.gitattributes`, `.git/info/attributes`
and `core.attributesFile` cannot activate an external driver in an accepted
checkout. Filters can otherwise execute arbitrary helpers outside Git's transport
controls, even during a cleanliness check. Use a complete checkout without these
filter settings, prepared separately; the tool never runs a filter to prepare it.
Inputs must have a self-contained local object store. It checks that the entire
selected commit tree is present, including blobs excluded by archive attributes;
`source_incomplete` blocks these inputs. Supply a complete checkout prepared
separately; this tool never repairs it by fetching objects.

Every Git subprocess starts with a fresh environment: `GIT_NO_LAZY_FETCH=1`,
`GIT_TERMINAL_PROMPT=0`, an empty `GIT_ALLOW_PROTOCOL` (all transports denied,
including local file transports), and `GIT_PROTOCOL_FROM_USER=0`. System/global
config is disabled, replacement objects and optional index writes are disabled,
and command-line settings disable fsmonitor/hooks and set `protocol.allow=never`.
The empty transport allowlist also blocks fetching on Git versions that do not
recognize `GIT_NO_LAZY_FETCH`. Local config is read for repository layout and
the refusal checks; ambient Git overrides and credentials are not inherited.

The tool captures the full HEAD commit, refuses staged/unstaged/untracked changes,
rejects symlinks and submodules in the source tree, then exports that immutable
commit with `git archive`. Ignored/untracked files cannot enter the archive.
Outputs are published into the new directory only on success; failures return
exit 1 with a fixed category and no raw input or subprocess diagnostics. CLI
syntax errors return exit 2. Single-build mode emits only the two binaries and
does **not** claim reproducibility. Reproduce mode makes two fresh copies of the
exported source with independent empty Go build caches and temporary directories,
compares **both SHA-256 and byte size**, and refuses any mismatch or missing file.
It never executes either built binary.

Each build runs the equivalent of the following for both command packages, with
`REVISION` replaced internally by the full captured commit:

```text
go build -trimpath -buildvcs=false -pgo=off \
  '-ldflags=-buildid= -X main.version=0.0.0+git.REVISION' \
  -o OUTPUT ./cmd/NAME
```

The injected version is `0.0.0+git.<full-commit>`. The fixed empty linker build ID,
trimmed paths, disabled automatic VCS stamping and PGO, fixed baseline amd64 ISA,
and disabled cgo exclude location/time/VCS/profile-dependent build inputs.
A normal development build reports `0.0.0+development` instead.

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
of the `go`, `compile` and `link` executables, source archive and module-file
hashes, fixed flags and settings. Temporary directory paths, host inventory,
timestamps and credential values are omitted. Cached module contents are checked
with `go mod verify` before and after the builds. No checksum is a substitute for
trusted provisioning of the toolchain/cache, independent review, or signatures.

## Records and licence notices

Reproduce mode writes the two binaries, `artifacts.json`, two `*.recipe.json`
files and `notices.json`. No generated digests or executable bytes are committed
as examples. `artifacts.json` is a sorted array of **exact revision-1 artifact
objects**, suitable for replacing the two matching entries in an operator's
private manifest copy. It is not a complete site manifest. The committed
`manifest.example.json` intentionally retains all six unresolved entries.

The closed schema has no top-level `name`, `size` or environment fields. The
artifact's `id`/`consumer` carry its name; its hashed `build_recipe` sidecar carries
name, size, digest, version, environment, exact source identity and rebuild
instructions. `provenance.notice` hashes the shared notices file. The only
preflight semantic addition is the local `git:<revision>` provenance form,
accepted only for these two consumers and only when it equals `revision`.
HTTPS provenance validation for other consumers is unchanged.

Notices cover **all direct and indirect requirements in `go.mod`**, including
requirements unused by these two binaries. Cached zip contents must match their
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
credentials absent and do not invoke either executable without an information
flag. Hashing and probes do not close any live deployment or clean-guest gate.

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
   assert [r['consumer'] for r in records] == ['homelab-ops-mcp', 'homelab-run-agent']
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

2. Only if the byte checks and review succeed, run explicit information flags
   with an empty environment. Expect exit 0, no stderr and the commit-derived
   version (or usage text). These flags return before configuration, journal,
   audit, SSH command, Store or transport initialization:

   ```sh
   env -i "$ARTIFACT_DIR/homelab-ops-mcp" --version
   env -i "$ARTIFACT_DIR/homelab-ops-mcp" --help
   env -i "$ARTIFACT_DIR/homelab-run-agent" --version
   env -i "$ARTIFACT_DIR/homelab-run-agent" --help
   ```

3. Replace only the two entries in a private copy of the manifest, preserving
   site policy and other unresolved entries, then run the existing preflight:

   ```sh
   python3 tools/provisioning/preflight.py --offline \
     --manifest '<private-manifest-copy>' --artifact-dir "$ARTIFACT_DIR"
   ```

   Expect **exit 3 / blocked** when the other four entries remain unresolved.
   Preflight hashes the binaries and sidecars; it does not interpret build
   recipes, validate binary compatibility or execute probes.

Of the six required consumers, the two in-repository binaries can now have local
reproducibility evidence. `hermes-environment` still needs upstream source and
complete transitive pins/offline inputs; `hermes-launcher` needs its selected
source and that environment; `worker-template-standard` and
`worker-template-large` need owner-selected upstream inputs, target decisions
and exact template bytes/recipes. None is fabricated here. Their four entries
stay blocked even when generated binary records verify. All six entries in the
committed example stay unresolved; actual acceptance of the two generated
records, clean-guest validation, signing and production/release gates remain
separate.
