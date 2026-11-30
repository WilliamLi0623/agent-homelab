# Offline prerequisites and artifact contract (WP-7)

C-07 is **partial**. This package makes missing prerequisites detectable; it
does not establish a reproducible Hermes installation or authorize deployment.
The [revision 1 schema](../../artifacts/manifest.schema.json) and
[unresolved example](../../artifacts/manifest.example.json) are the offline
artifact contract for the frozen D38 path. The example deliberately contains
no fabricated digests, complete Hermes dependency lock, or claims about
available binaries.

The root [versions.lock](../../versions.lock) is a **legacy V3/Controller
inventory**, not an authoritative D38 lock. Its mutable image names, unresolved
entries and version strings cannot establish artifact identity. The preflight
does not read it. Root `config.example.yaml` is also not operational input for
the frozen D38 ops server and is never consumed by this tool.

## Use and outcomes

Run with Linux and Python 3.9 or newer (standard library only), from the repository
root. All artifacts must already be supplied locally by their assigned owners.

```sh
python3 tools/provisioning/preflight.py --offline \
  --manifest tests/provisioning/fixtures/site-a.json \
  --artifact-dir tests/provisioning/fixtures/artifacts-a

python3 -m unittest discover -s tests/provisioning -p 'test_preflight.py'
```

`site-b.json` with `artifacts-b` exercises a second synthetic site policy.
`missing.json`, `mismatched.json`, and `unresolved.json` with `artifacts-a`
exercise blocked cases. The text artifacts are **test data, not software**;
their synthetic revisions/versions are not upstream pins. For the documentation
example, supply an existing local artifact directory: the result stays blocked
until its unresolved entries are replaced with verified owner-supplied records.

| Exit | Status | Meaning |
| --- | --- | --- |
| 0 | `ready` | Declared offline prerequisites are internally consistent and supplied local bytes match their declared digests. |
| 2 | `invalid` | Unsupported contract, malformed input, unknown/unused field or artifact, unsafe path/file type, or inaccessible artifact directory. |
| 3 | `blocked` | Missing/unresolved prerequisite, dependency cycle, unreadable/missing artifact, or digest mismatch. |

JSON output has scope `offline-prerequisites`, a dependency-ordered `plan`,
sorted/deduplicated `diagnostics`, and fixed `requirements`. Locations are JSON
pointers into the manifest (or `/arguments`, `/manifest`, `/artifact_directory`,
`/verifier`).
Diagnostic categories and plan consumer names are fixed vocabulary; input values,
unknown field names, paths, digests, URLs, exceptions and credentials are never
echoed. Array order supplies the stable tie break in the plan. Identical inputs
and unchanged files produce identical JSON, with no timestamps or host inventory.

`ready` is **not install readiness**: no binaries are run, no environment is
launched, and no upstream signature or provenance authenticity is verified. A
checksum checks consistency against the supplied manifest, not trust in its author.
The `clean_guest_validation: required-separately` requirement always remains.
`hermes_environment_unresolved`, `hermes_launcher_unresolved`, `runner_absent`
and `runner_unresolved` distinguish those missing prerequisites. Blocked
dependencies prevent consumers from receiving a verified plan entry.

There is no apply/install command. `--offline`, `--manifest` and `--artifact-dir`
are mandatory. The tool does not download, spawn subprocesses, install packages,
enroll credentials, start services, query guests, inspect existing inventory or
read real plan/state files. It does not read environment values, SSH configuration,
credential files, or home-directory defaults. Upstream URLs are metadata only.

## Revision 1 assumptions and ownership

These are deliberately narrow target assumptions, not detected host facts:

- Artifact userspace: Ubuntu 24.04, amd64. The verifier itself runs on Linux;
  other target operating systems or architectures are unsupported in revision 1.
- Storage contract: `local-directory`; shared/network storage, other backends,
  capacity, durability and live permissions require separate validation/design.
- Network contract: bridge attachment, restricted egress, HTTPS to Proxmox and
  SSH forced commands. Connectivity, certificates, firewall rules, pool/token
  restrictions and forced-command enforcement remain operator acceptance gates.
- Worker allocation is a declared subset of 3000–3899, with no automatic
  adoption or discovery. The active ops code fixes standard/large templates at
  3900/3901. Template range 3900–3902, key-source 3990 and persistent Sessions
  4000–4999 are reserved and cannot become worker ranges. VM101, LXC210 and
  guest `<hermes-guest>` are protected existing guests. No frozen or persistent guest is
  adopted, modified, deleted or converted by this contract.
- The `codex-workers` pool, `codex-worker`/card tags and the ops/forced-command
  runner boundary remain authoritative at runtime. Hermes Kanban owns scheduling.
  This tool neither schedules nor claims live enforcement of these protections.

There is no inventory overlap probe. Valid ranges only establish consistency
with the reserved ranges in source; the designated operator must independently
check actual target identity and ownership before any authorized mutation.
Static infrastructure ownership and a provisioner/IaC tool choice are separate
architectural decisions. This package makes neither decision.

## Manifest and artifacts

All objects reject additional properties. Every listed property is required;
unknown revisions, duplicate JSON keys, non-finite numbers and non-JSON input
are invalid. The bundled schema uses only local references. The stdlib verifier
implements its used schema vocabulary plus the semantic checks described here;
schema-only validation is insufficient for readiness.

Each artifact has a unique `id`, known `consumer`, `status`, exact `version`,
full 40- or 64-hex source `revision`, target `os`/`architecture`, `file`, `sha256`,
`build_recipe`, `provenance`, and `requires` (artifact IDs). Floating versions,
short commits, branches, and malformed digests are rejected. Required consumers:

| Consumer | Owner-supplied evidence still needed |
| --- | --- |
| `hermes-environment` | Reproducible dependency environment with exact transitive pins, offline dependencies and recipe. |
| `hermes-launcher` | Launcher for that environment, declaring its dependency on the environment. |
| `homelab-ops-mcp` | Build and compare the exact source using the [offline binary recipe](reproducible-binaries.md); review the generated records. |
| `homelab-run-agent` | Build and compare the exact source using the same offline recipe; absence still blocks. |
| `homelab-ops-launch` | Build the static launcher with the same offline recipe and compare its bytes; review its generated records. |
| `worker-template-standard` | Exact standard template artifact and recipe, associated with template 3900. |
| `worker-template-large` | Exact large template artifact and recipe, associated with template 3901. |

The source-only [worker template sanitation checker](worker-template-sanitation.md)
compares an explicitly supplied offline rootfs and captured sshd policy with the
reviewed skeleton. Its pass does not resolve either template artifact entry or
establish install readiness; pinned sshd and systemd acceptance remains OPEN for
the owner's S0-R rehearsal.

See the [S0-R rehearsal results and open findings (2026-11-02)](s0r-rehearsal-20261102.md).

For `homelab-ops-launch`, `ready` covers only the declared local artifact,
recipe and notice bytes matching their digests. Preflight does not inspect ELF
linkage, install or run the launcher, authenticate its provenance, or establish
authenticated tool use; the recipe checks static linkage separately. A missing
launcher entry reports `consumer_absent`; incomplete metadata reports
`unresolved_metadata`, just as for `homelab-ops-mcp`.

The closed revision-1 consumer set now requires these seven entries; older
manifests without the ops launcher are blocked. Worker tools and the enrollment
helper remain pending later D15 revisions and are not accepted consumers here.

One entry per required consumer is allowed. Additional entries use consumer
`dependency` and must be reachable from a required consumer's `requires` graph;
unused artifacts are invalid. Missing dependencies and cycles block readiness.
Recipes must enumerate their artifact inputs through `requires`, including pinned
toolchains and source/dependency bundles where needed. The tool checks graph
closure, not the contents or completeness of recipes and environment bundles.

Use `status: unresolved` and JSON `null` for unknown `version`, `revision`,
`file`, `sha256`, `build_recipe` or `provenance`. Known metadata can be retained,
but unresolved entries are not read or verified. Marking an incomplete record
`resolved` still blocks; omitting a required consumer also blocks. Do not insert
guessed digests or claim that the historical Hermes version is a dependency lock.

For a resolved artifact, the artifact bytes, recipe bytes and notice bytes are
all verified against SHA-256 digests. `build_recipe` is `{file, sha256}` for an
owner-reviewed build/retrieval recipe, including exact tools and instructions.
`provenance` is `{upstream, notice: {file, sha256}}`: `upstream` must be HTTPS
without user info, query or fragment. For the three in-repository binary consumers
only, `upstream` may instead be `git:` followed by the full source commit, exactly
matching `revision`. This local identity contains no locator and makes no
authenticity claim. `notice` carries upstream/license attribution. Neither recipe nor artifact is executed or unpacked. The artifact
owner must verify actual versions, upstream authenticity, licensing, recipe
completeness and dependency closure before supplying trusted records.

File references are relative to the explicit artifact directory. Absolute paths,
traversal, empty/hidden components and conventional credential names are refused.
The artifact directory may be absolute or relative to the current working
directory; `.` components and trailing slashes are accepted. Its original spelling
is checked before normalization: `..` components (including leading `../`), an
empty path, interior empty components, multiple leading slashes, backslashes and
ASCII control characters are invalid, producing exit 2 and an `/artifact_directory`
diagnostic. Thus neither `redirect/..` nor `nonexistent/..` can select another
directory by normalization. The directory and nested components cannot be
symlinks. Only regular files with one hard link are hashed, using descriptor-relative
opens with no symlink following; special files are refused before reading. Reads are streamed and
changes observed during hashing block verification. Do not change artifacts
during a run: this is an observation, not an atomic deployment snapshot. Manifests
are explicit regular-file inputs bounded to 1 MiB; no directories are scanned.

## Active ops inputs and private state

The names below come from [`LoadConfig`](../../internal/opsmcp/server.go) in the
D38 ops server. `site.ops_inputs` must declare precisely this set, once each.
It is a prerequisite checklist, not an environment file; values do not belong in
the manifest. Unknown names and omissions are invalid.

| Environment input | Requirement for the assigned deployment owner |
| --- | --- |
| `HOMELAB_OPS_MCP_PVE_BASE_URL` | Proxmox base URL; this contract requires HTTPS. |
| `HOMELAB_OPS_MCP_PVE_NODE` | Valid node identifier. |
| `HOMELAB_OPS_MCP_SSH_HOSTS` | Nonempty bare DNS/IP hosts including the VM101 host; no `<user>@host`. |
| `HOMELAB_OPS_MCP_MAX_WORKERS` | Nonnegative worker limit, within the declared range capacity. |
| `HOMELAB_OPS_MCP_RUN_RUNTIME_SECONDS` | Required deployment-owned run wall budget, 1–86400 seconds; no default. |
| `HOMELAB_OPS_MCP_RUN_FILE_SIZE_BYTES` | Required inherited hard per-file write limit, 1048576–1073741824 bytes; no default. |
| `HOMELAB_OPS_MCP_MAX_LARGE` | Nonnegative limit no larger than the worker limit. |
| `HOMELAB_OPS_MCP_VM101_MAX_RUNS` | 0 or 1. |
| `HOMELAB_OPS_MCP_STATE_PATH` | Absolute private state path. |
| `HOMELAB_OPS_MCP_CLIENT_GENERATION` | Canonical positive decimal uint64 witnessed by the client or Kanban snapshot; identical in every profile. Never auto-refresh it from a newer journal. |
| `HOMELAB_OPS_MCP_AUDIT_PATH` | Distinct absolute private audit path. |
| `HOMELAB_OPS_MCP_VM101_HOST` | Explicit allowlisted VM101 host; no adoption/mutation authority. |
| `HOMELAB_OPS_MCP_SSH_BINARY` | Absolute path to the deployment-supplied SSH executable. |
| `HOMELAB_OPS_MCP_WORKER_HOSTS_FILE` | Absolute path to a private JSON worker-slot binding file; format and key checks below. |
| `HOMELAB_OPS_MCP_SSH_KNOWN_HOSTS_FILE` | Absolute path to the sole pinned known_hosts file; exact bound worker hosts and keys only. |
| `HOMELAB_OPS_MCP_SSH_IDENTITY_FILE` | Absolute path to the dedicated SSH identity file; never the identity bytes or an agent reference. |
| `HOMELAB_OPS_MCP_SSH_LOGIN_FILE` | Absolute path to a file containing the SSH login name, optionally followed by one LF. |
| `HOMELAB_OPS_MCP_PVE_CA_FILE` | Absolute path to a PEM CA bundle; only these CA certificates are trusted, with no system-root or proxy fallback. |
| `HOMELAB_OPS_MCP_CUSTODY_ROOT` | Absolute path to an existing private 0700 directory disjoint from the journal and audit directories; configuration only, no transfer or settlement. |
| `HOMELAB_OPS_MCP_PVE_TOKEN` | Required runtime secret; enrollment and verification are separate owner gates. |

X1's six trust paths are declarations here: the offline verifier never opens
private deployment trust files or custody. The actual loader validates ownership,
0600 files, a disjoint 0700 custody directory, symlink-free paths, slot/key equality
and a pinned CA before serving. The [Hermes trust contract](../../deploy/hermes/README.md#direct-ssh-enrollment-and-prepared-worker-paths)
defines exact formats, supported public keys, SSH login grammar and path restrictions.
All profiles must use the same private bundle. No production execution, custody,
cancellation or settlement gate is opened by declaring or validating it.

`site.limits` declares the three integer limits for consistency checks; it does
not configure the server. The owner must map them and the declared state/audit
paths to these environment names in private deployment configuration. `LoadConfig`
and the Proxmox HTTP client both require HTTPS, matching the
`site.network.pve_transport` constant in the
[manifest schema](../../artifacts/manifest.schema.json) enforced by
[`preflight.py`'s `_validate`](../../tools/provisioning/preflight.py).
There is no HTTP exception for localhost, `127.0.0.0/8` or `::1`. The client checks
the request URL before attaching the deployment token, even when constructed
without `LoadConfig`, and refuses all redirects, including HTTPS-to-HTTP downgrades.

`site.private_state` requires a service-account-owned directory with mode `0700`
and state/audit files with mode `0600`. Paths must be canonical absolute POSIX
paths, with distinct direct-child state/audit files, outside and not containing
the repository or supplied artifact tree. The directory must be at least three
components below `/` (the example uses `/var/lib/example.invalid/ops`). The tool
does not create, chmod, stat, list or read these paths. Symlink-free ancestry,
actual ownership, ACLs, mount properties and permissions must be verified by the
assigned owner in the clean environment; a manifest declaration is not evidence.

## C-07 closure gate

The Hermes dependency environment and launcher must be supplied and tested by
their assigned owner on a **clean disposable guest**. That evidence must pin the
reviewed manifest/source and artifact hashes, prove an offline dependency setup
and working launcher, and cover the runner and active ops integration. No
reproducible Hermes environment or clean-guest execution evidence is supplied by
this package. Synthetic tests, source inspection and a successful offline report
cannot close C-07, authenticate tools, establish account isolation, prove restart
recovery or satisfy live deployment/release gates.
