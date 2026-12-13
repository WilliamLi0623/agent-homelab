# Source bootstrap without private infrastructure

This guide builds and tests the repository from `<repo-root>` using local,
synthetic fixtures. It does not install a homelab service. Read
[CONTRIBUTING.md](../../CONTRIBUTING.md) and [AGENTS.md](../../AGENTS.md) first.
Use a clean checkout of the assigned sanitized revision under an ordinary
contributor account with no inherited deployment credentials or personal CLI
profiles. No provider login, Proxmox access, SSH access to a guest, or model CLI
is required. Do not run archived deployment/bootstrap scripts for this setup.

## Prerequisites

These are standard external tools, not commands supplied by this repository:

| Tool | Source-check use |
| --- | --- |
| Go (`go`) | [go.mod](../../go.mod) declares Go 1.25.0; the checked-in [CI workflow](../../.github/workflows/ci.yml) selects 1.27.5. Record the version actually used; this is not evidence of a fresh pass on either version. |
| Git (`git`) | Checkout, diffs and synthetic repository tests. |
| Bash (`bash`) and standard Unix utilities | Repository shell checks and local process fixtures. |
| Python 3 (`python3`) | Required by the public hygiene checker and its regression suite. |
| Python venv/pip and `tests/requirements.txt` | The **Hermes profile structure and UI** and **Python and offline provisioning contracts** jobs each use a job-local venv with `PyYAML==6.0.3`. The pin has no hashes. The board retains that dependency residual. |
| OpenSSH client (`ssh-keygen`) | Local synthetic key fixtures in `internal/sessionruntime`; no real key or guest connection. |
| Node.js (`node`) and npm (`npm`), for UI changes | The checked-in CI selects Node.js 22; use the committed [UI lockfile](../../ui/package-lock.json). |

Linux is needed to validate Linux-only behavior; a Windows pass or skip is not
Linux evidence. A Bash environment on Windows can run shell checks, but keep
the default Go temp directory or choose a path without spaces. Go tests also
spawn local fixture processes and bind loopback sockets. A sandbox that denies
these operations cannot establish a full pass. List affected tests and the
actual errors, then leave verification pending for an allowed test environment;
do not label an observed permission denial as a product defect.

Toolchain and dependency installation is external to this repository. Obtain
them through your normal trusted development setup, not by copying a private
host's home, Git configuration, signing hooks or authentication files. No sudo
or permission change is required by the source commands below once prerequisites
are available. GPG and signing enrollment are needed for signed delivery, not
for compilation or synthetic tests; see [signing](git-signing.md).

## Dependencies and working directory

Start in the checkout root. Replace angle-bracket placeholders locally; they
are not literal paths or deployment settings.

```sh
cd "<repo-root>"
go version
git status --short
export GOFLAGS=-mod=readonly
```

With network access, Go can resolve the public modules pinned in `go.mod` and
`go.sum` during the build. With no network, a complete module cache and a
compatible toolchain must already be available; source alone does not supply
them. For an offline setup, the following optional settings prevent downloads.
Use existing writable cache/temp directories of your own, outside tracked source:

```sh
export GOPROXY=off GOSUMDB=off GOTOOLCHAIN=local
export GOMODCACHE="<home>/build-cache/go-mod"
export GOCACHE="<home>/build-cache/go-build"
export TMPDIR="<home>/build-cache/tmp"
export GOTMPDIR="$TMPDIR"
```

The module cache must be prepared from trusted dependency inputs beforehand;
offline settings do not verify its provenance. Do not edit `go.mod` or `go.sum`
to work around a missing cache or unavailable network. An offline UI run likewise
needs the locked npm dependencies already cached. Prefer adequately sized local
storage for caches and temp files; do not delete retained files to make room.
On Linux, Session SSH fixtures reject symlinks, owners other than the current user
or root, and group/other-writable ancestors, except permitted sticky directories. The
`codexsession` path check permits writable ancestors only at `/tmp` and `/var/tmp`
when sticky; `sessionruntime` permits other sticky ancestors with trusted ownership
too. A private leaf below an ordinary non-sticky writable parent still fails;
choose protected ancestry as well as sufficient disk space. Keep temp paths short
enough for the CI contract tests' Unix sockets.

## Required merge gate

Run each command from the repository root and retain its exit code. These are
the exact commands required by [AGENTS.md](../../AGENTS.md):

```sh
go build ./...
go vet ./...
go test ./... -count=1
git diff --check
bash scripts/check-public-hygiene.sh
```

For UI changes, also run from the same root:

```sh
npm --prefix ui ci --no-audit --no-fund
npm --prefix ui test -- --run
npm --prefix ui run build
```

For changes under `scripts/`, also run:

```sh
bash scripts/test-check-scripts.sh
```

## CI source contracts

The [CI guide](../ci.md) describes the GitHub-hosted jobs and the aggregate
**CI required result** check (the self-hosted setup is preserved in
[the runner hardening history](../ci-runner-hardening.md)).
Its race/umask scope is six ops, bridge and scorer packages; Store/Session race
coverage remains deferred. Python jobs exercise CI, profile, provisioning and
recovery contracts. To reproduce those Python checks in a disposable local venv
outside the repository:

```sh
python3 -m venv "<test-venv>"
"<test-venv>/bin/python" -m pip install --disable-pip-version-check -r tests/requirements.txt
"<test-venv>/bin/python" -m unittest discover -s tests/ci
"<test-venv>/bin/python" -m unittest discover -s tests/profiles
"<test-venv>/bin/python" -m unittest discover -s tests/provisioning
"<test-venv>/bin/python" -m unittest discover -s tests/contracts
"<test-venv>/bin/python" tests/profiles/validate_templates.py
```

The five ops entries carry no ops secret: they invoke the root launcher through
sudo with an empty environment mapping. The single private `ops.env` file is
checked separately using `python3 -B tests/profiles/validate_ops_env.py <ops-env-file>`
(standard library only). Output is a fixed result with no values or paths;
ownership is checked only as root, otherwise record it as skipped. The profile
suite tests this file validator and a shared Go/Python parser corpus. See the
[ops contract](../../deploy/hermes/README.md#single-opsenv-bundle-w12-pr-d2-source-only)
and [stopped-issuer runbook](../runbooks/hermes-ops-env.md). No installation,
sudo acceptance or live change is implied.

Profile validation includes both synthetic sites' offline preflights. It checks
structure and declared fixture bytes, not installed Hermes resolution or live
enforcement. Use a real Git checkout for the shell regression suite. Following
these commands does not establish actual CI outcomes or required-check enforcement.

## Proposed snapshot hygiene

The [hygiene checker](../../scripts/check-public-hygiene.sh) scans tracked content,
so a pass before adding new files does not cover them. Stage only the intended
files, then check the exact proposed snapshot:

```sh
git diff --cached --check
bash scripts/check-public-hygiene.sh --cached
```

The [script regression suite](../../scripts/test-check-scripts.sh) creates its
own disposable repositories and synthetic leak fixtures. Its fixture-only Git
settings do not authorize disabling signing or hooks in a contributor worktree.
Do not print matched sensitive values; retain category/location diagnostics only.
Automated hygiene is partial and complements manual review under
[SECURITY.md](../../SECURITY.md).

Record every failure, intentional skip and sandbox limitation with the exact
command, exit code, OS, tool versions and candidate identity. Existing failures
in frozen packages remain evidence gaps; do not repair or reactivate that code
outside your scope. A build does not run services, and passing source tests does
not prove authenticated tool use, account isolation, restart recovery or readiness.

## Deployment-local dependencies and later gates

The signing hooks, push/verification wrappers and reviewer launchers described
in [git-signing.md](git-signing.md) and
[codex-reviewer-profiles.md](codex-reviewer-profiles.md) are **DEPLOYMENT-LOCAL**
dependencies. Their implementations/installers are not supplied here; they are
not installable public commands and are not source-build prerequisites. Do not
invent replacements or copy private configuration to make them appear present.
Their absence leaves the associated signing, authenticated review or publication
gate open, without preventing the local checks above.

The [offline artifact contract](../provisioning/prerequisites.md) is a separate,
read-only check of explicitly supplied artifact bytes. Synthetic fixtures and an
offline `ready` result do not establish an installable Hermes environment or
installed enforcement. See the [release checklist](../release-checklist.md) for
independent review, actual CI and second-operator installation evidence; none is
established by following this source guide.
