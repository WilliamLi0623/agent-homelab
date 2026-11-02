# homelab-ops-launch

Source-only W12 PR-D1a implementation of design sections 4.2 and 4.3. Nothing
is installed by this package. The Hermes templates and sudoers example are source-only PR-D2;
manifests and build recipes are separate slices. The only production arguments are no arguments (launch)
and `check` (both real and effective UID zero). Other arguments exit 2 with
`arguments`; every launcher-controlled pre-exec refusal exits 1 with a fixed
category. A successful exec replaces the launcher, preserving the child's exit
status.

The launcher ignores its inherited environment for its own logic and for the
child envp. Go runtime variables are applied before `main` and cannot be
suppressed in-process: for example, a direct invocation with
`GODEBUG=inittrace=1` prints initialization diagnostics before a fixed refusal.
The sudo rule's `env_reset`/`!setenv` is the required startup boundary; S0-R
must verify its effective environment policy removes inherited `GO*`/`LD_*`
variables. This source change does not establish installed sudo acceptance.

Build with `CGO_ENABLED=0 go build ./cmd/homelab-ops-launch`. Native process
operations support Linux amd64 and arm64. Descriptor preparation uses
`close_range(CLOSE_RANGE_CLOEXEC)` or, if the syscall/flag is unsupported,
enumerates `/proc/self/fd` and sets `FD_CLOEXEC`; failure refuses with `process`.
Other platforms build and refuse. No dependency was added.

The fixed root-owned launcher installation path used by the Hermes templates is
`/usr/local/libexec/homelab-ops-launch`, alongside the ops executable. The
[placeholder sudoers example](../../deploy/hermes/ops-launch.sudoers.example)
permits only this launcher with no arguments; it is not installed.

The constants in `main.go` define the entire installation policy: config at
`/etc/homelab-ops/ops.env`, binary at `/usr/local/libexec/homelab-ops-mcp`, private
temporary directory at `/var/lib/homelab-ops/tmp`, and dedicated `homelab-ops`
UID/GID 4991, distinct from the worker run account's 4992. S0-R measured stock
Ubuntu 24.04 collisions with `systemd-resolve` at UID/GID 992 and `crontab` at
GID 991. The new IDs avoid the stock system range and the default first-user
ID while fitting within a 16-bit unprivileged-container map. These are source
defaults, not evidence that an account or layout exists or is approved on a
target. Installation must verify that this numeric identity belongs exclusively
to the dedicated service account, with no shell,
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
one checked descriptor, followed by a second fstat of that same handle comparing
dev, ino, size, mode, uid, gid, nlink, mtime and ctime, and retained-ancestor
revalidation. The leaf is never reopened by name; bytes and the binary descriptor
retained until `execveat` come from the original handle.
The second fstat detects any change visible in the compared fields; a same-size
rewrite within one kernel timestamp tick is invisible to metadata if those fields
stay unchanged. This limitation is accepted because the files are root-owned in
a root-only trusted tree and the bytes/exec descriptor come from the original handle.

Where FH-4 is silent, parsing refuses empty values and leading whitespace.
One terminal LF is optional; blank lines are not. Values may contain literal
`=` and internal spaces, but no quotes, backslashes, dollar signs, backquotes,
comments, controls or non-ASCII bytes. Values are never evaluated. Semantic W8
validation remains the ops server's responsibility; the offline
[ops.env validator](../../tests/profiles/validate_ops_env.py) reuses the existing
Python value checks before an owner-authorized launch. It does not replace the
launcher's trusted-ancestry, compiled-policy or privilege checks.

The child receives exactly the nineteen inputs, `HOMELAB_OPS_MCP_VM101_MAX_RUNS=0`,
`PATH=/usr/bin:/bin`, `LANG=C` and the compiled `TMPDIR`. Its only argv element
is `homelab-ops-mcp`. `check` reports input names, non-secret value SHA-256
digests, token presence and launcher-key check booleans. It never hashes the
token or prints a configuration value or path.

Preparation marks every descriptor above 2 close-on-exec so none survives exec,
while Go's runtime descriptors remain usable until then. Later file opens also
use close-on-exec. Before reading `ops.env`, preparation sets both soft and hard
`RLIMIT_CORE` to 0 and `PR_SET_DUMPABLE` to 0, refusing if either fails. It sets
umask 077 and changes directory to `/`. Ignored signals are restored to default.
Go's caught runtime handlers stay installed until exec (the kernel resets caught handlers
on exec); this is necessary for Go's thread-coordinated credential setters.
The launcher locks its OS thread after argument classification, uses the
standard-library process-wide credential setters, checks all three UIDs/GIDs
and supplementary groups, applies and verifies no-new-privileges, and checks
capget's effective, permitted and inheritable sets. Empty permitted and
inheritable sets also imply an empty ambient set. The final exec clears the
calling thread's signal mask.

Tests exercise real file/parser paths in an isolated descriptor-rooted tree,
with current-user ownership and fake irreversible process operations. The Go
test binary also exercises that path in a separate process. Static builds test
hostile startup environments: the production binary covers argument refusals;
the test executable covers exact child envp and every application refusal
category with synthetic files and fake drop/exec. Both explicitly assert the
pre-main diagnostic limitation. Separate subprocesses cover nonblocking stdout
through real preparation, file walking and scheduling, descriptor fallback,
core limits/dumpability, and real unprivileged `execveat` of the test executable
with exact argv/envp and inherited-descriptor exclusion. Production has no test
mode, environment override or alternate exec implementation.

Real privilege changes, privileged `execveat`, sudo argument/environment
enforcement, child exit 1/78 propagation, installed hashes and `/proc`
identity/capability inspection
remain OPEN for S0-R with a root-installed synthetic child. The test subprocess
does not establish those properties. A running ops process cannot detect later
`ops.env` replacement: the stopped-issuer change contract still applies. The
launcher does not implement file publication, enrollment, FH-5–9 effects or a
scheduler.
