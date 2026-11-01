# homelab-ops-launch

Source-only W12 PR-D1a implementation of design sections 4.2 and 4.3. Nothing
is installed by this package. Templates, sudoers, manifests and build recipes
remain separate slices. The only production arguments are no arguments (launch)
and `check` (both real and effective UID zero). Other arguments exit 2 with
`arguments`; every pre-exec failure exits 1 with a fixed category. A successful
exec replaces the launcher, preserving the child's exit status.

Build with `CGO_ENABLED=0 go build ./cmd/homelab-ops-launch`. Native process
operations support Linux amd64 and arm64 with `close_range` (Linux 5.9 or later).
Other platforms build and refuse. No dependency was added.

The constants in `main.go` define the entire installation policy: config at
`/etc/homelab-ops/ops.env`, binary at `/usr/local/libexec/homelab-ops-mcp`, private
temporary directory at `/var/lib/homelab-ops/tmp`, and dedicated `homelab-ops`
UID/GID 991. These are source defaults, not evidence that an account or layout
exists or is approved on a target. Installation must verify that this numeric
identity belongs exclusively to the dedicated service account, with no shell,
sudo or supplementary groups. A different layout or identity requires a reviewed
source build; there is no runtime override or account lookup.

`ops.env` must contain exactly the nineteen W8 inputs plus
`HOMELAB_OPS_LAUNCH_USER`, `HOMELAB_OPS_LAUNCH_BINARY` and
`HOMELAB_OPS_LAUNCH_TMPDIR`. The latter three must equal the compiled policy and
are never forwarded. The task's prohibition on file-selected paths takes
precedence over interpreting these keys as selectors. In particular, S0-R's
synthetic child requires a rehearsal-only source build with its binary constant
pinned to the child, and a matching rehearsal `ops.env`.

The env file is root:root 0600 and bounded to 64 KiB. The executable is
root:root 0755, single-linked, and bounded to 64 MiB. Every ancestor, including
`/`, must be root-owned with no group/other write bits or special mode bits;
there is no sticky-directory exception. The temporary directory itself must
belong to the compiled service UID/GID with mode 0700. Files are read through
one checked descriptor, followed by metadata and directory-entry revalidation;
the binary descriptor is retained until `execveat`.

Where FH-4 is silent, parsing refuses empty values and leading whitespace.
One terminal LF is optional; blank lines are not. Values may contain literal
`=` and internal spaces, but no quotes, backslashes, dollar signs, backquotes,
comments, controls or non-ASCII bytes. Values are never evaluated. Semantic W8
validation remains the ops server's responsibility.

The child receives exactly the nineteen inputs, `HOMELAB_OPS_MCP_VM101_MAX_RUNS=0`,
`PATH=/usr/bin:/bin`, `LANG=C` and the compiled `TMPDIR`. Its only argv element
is `homelab-ops-mcp`. `check` reports input names, non-secret value SHA-256
digests, token presence and launcher-key check booleans. It never hashes the
token or prints a configuration value or path.

Preparation closes inherited descriptors above stderr, sets umask 077 and
changes directory to `/`. Ignored signals are restored to default. Go's caught
runtime handlers stay installed until exec (the kernel resets caught handlers
on exec); this is necessary for Go's thread-coordinated credential setters.
The launcher locks its OS thread after argument classification, uses the
standard-library process-wide credential setters, checks all three UIDs/GIDs
and supplementary groups, applies and verifies no-new-privileges, and checks
capget's effective, permitted and inheritable sets. Empty permitted and
inheritable sets also imply an empty ambient set. The final exec clears the
calling thread's signal mask.

Tests exercise real file/parser paths in an isolated descriptor-rooted tree,
with current-user ownership and fake irreversible process operations. The Go
test binary also exercises that path in a separate process. A separately built
static production binary exercises argument refusals. Production has no test
mode, environment override or alternate exec implementation.

Real privilege changes, real `execveat`, sudo argument enforcement, child exit
1/78 propagation, installed hashes and `/proc` identity/capability inspection
remain OPEN for S0-R with a root-installed synthetic child. The test subprocess
does not establish those properties. A running ops process cannot detect later
`ops.env` replacement: the stopped-issuer change contract still applies. The
launcher does not implement file publication, enrollment, FH-5–9 effects or a
scheduler.
