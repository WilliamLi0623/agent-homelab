# Continuous integration

CI is one workflow, [`.github/workflows/verify.yml`](../.github/workflows/verify.yml).
Every job runs on a GitHub-hosted runner with a pinned image label
(`ubuntu-24.04`). No job needs a secret, so the workflow is safe to run for
pull requests from forks. A single aggregate job, `Merge Gate`, is the
status check that branch protection requires.

## Triggers and concurrency

- `push` to `main`, `pull_request` (any base branch) and `workflow_dispatch`.
- Runs for the same pull request share one concurrency group (the pull
  request's merge ref), and a new push cancels the superseded run. Pushes and
  manual runs are never cancelled by later runs.
- The default token has `contents: read` only, at workflow level. No job asks
  for more.

## Job layout

| Job | Check name | Runs | Needs |
| --- | --- | --- | --- |
| `change-scope` | Change Scope | Full-history checkout of the submitted head; decides whether the change is docs-only | - |
| `tree-hygiene` | Tree & Commit Hygiene | Pinned gitleaks over the submitted commit range, `scripts/check-public-hygiene.sh`, and on pull requests `scripts/check-commit-identity.sh` | - |
| `web-ui` | Web UI & Templates | Hermes template validation, `npm ci`, `npm test -- --run`, `npm run build` in `ui/` | - |
| `go-build` | Go Build & Vet | `go build ./...`, `go vet ./...`, the ops/bridge/scorer packages under umask 077 | `change-scope` |
| `go-unit` | Go Unit Suite (1-4/4) | `go test -p 4 -count=1` under umask 022, packages split into four measured shards | `change-scope` |
| `go-race` | Go Race Suite (1-3/3) | `go test -race` for the same six packages across three shards | `change-scope` |
| `offline-contracts` | Offline Contracts (1-6/6) | Go 1.27.5, then `scripts/run-python-contracts.py --group N`: the CI, provisioning, profile and recovery suites and the two offline site preflights | `change-scope` |
| `merge-gate` | Merge Gate | Fails unless every job above succeeded, or the heavy jobs were skipped by a docs-only decision | all |

At most 14 heavy jobs run at once (18 total job instances), which leaves room under the GitHub Free plan's 20
concurrent jobs per account for other workflows and repositories.

The Go test shards are explicit package lists in the workflow: shard 1 is
`internal/store`, shard 2 is `internal/orchestrator` and
`internal/sessionruntime`, and shard 3 runs every other package. A package
added later always lands in shard 3. A listed package that no longer exists
fails the shard instead of silently dropping tests. The Python groups are the
`CI_GROUPS` table in `scripts/run-python-contracts.py`; the runner refuses to
start unless the groups list every contract task exactly once.

Every `go test` command has an explicit `-timeout` (Go's default is 10
minutes): 25 minutes per Go test shard, 10 for the umask 077 packages and 30
for the race job. `internal/store` alone took about 7 minutes on 4 cores and
about 17 minutes on 2 cores. Each Python contract task is bounded at 35
minutes and each group step at 40. The policy refuses a `go test` without
`-timeout`.

Expected wall time on the 4-vCPU public-repository runner, from local
measurements on four pinned cores (not yet measured on GitHub's runners):
about 12 to 15 minutes for a full run, bounded by the slowest Python group and
the race job, and about 4 minutes for a docs-only change.

### Docs-only changes

For a pull request, the `scope` job lists the files changed between the merge
base and the head. If every changed path is under `docs/`
(except `docs/evals/`, `docs/runbooks/` and `docs/provisioning/`, which tests
read), or is one of `README.md`, `README.zh-CN.md`, `README.zh-TW.md`,
`README.ja.md`, `README.ko.md`, `AGENTS.md`, `CLAUDE.md`, `GEMINI.md`,
`CONTRIBUTING.md`, `REVIEW.md`, `SECURITY.md` or `LICENSE`, the heavy jobs
(`go-build`, `go-unit`, `go-race`, `offline-contracts`) are skipped. For a push to `main`, they
are skipped only for a merge commit whose tree equals that of its second
parent, that is, a merged branch whose exact tree was already tested.
`tree-hygiene` and `web-ui` always run.
Anything unexpected (a failed lookup, an empty diff, a shallow clone, an
unknown event) runs the full suite. `tests/ci/test_inert_paths.py` fails if
code or tests start reading one of the docs-only paths.

### The required check

`Merge Gate` runs even when other jobs fail or are skipped, and reads
each job's result. Only an explicit docs-only decision from a successful
`scope` job allows the four heavy jobs to be `skipped`; any other `skipped`,
`failure` or `cancelled` result fails the check. Branch protection therefore
needs only this one check.

For a pull request from a fork, every check, including this one, comes from
the pull request's own copy of the workflow and scripts. A green check on a
pull request that changes `.github/`, `scripts/` or tests is only as
trustworthy as the review of those changes.

Commit identity applies to contributors too: `scripts/check-commit-identity.sh`
accepts only GitHub noreply addresses as author and committer.

## Pull requests from forks

A pull request from a fork runs exactly the same jobs as one from a branch of
this repository, once a maintainer has approved the run (see the settings
below). No step is gated on who opened the pull request: the jobs need no
secrets, the token is read-only, and the runners are disposable, so there is
nothing to protect by skipping them, and `Merge Gate` reports the real
results. (The former self-hosted workflow skipped every step for anyone but
the owner, which made the required check fail for every outside contributor.)

The secret scan and the commit identity check cover only
the pull request's own commits: the range from the tip of the base branch to
the pull request head. When the identity check refuses an address, its output
explains how to rewrite the commits with a GitHub noreply address.

## Supply chain

- Only GitHub-owned actions are used, each pinned by its full commit SHA with
  the release in a comment: `actions/checkout`, `actions/setup-go` and
  `actions/setup-node`.
- Go is installed at the exact version `1.27.5` with `GOTOOLCHAIN=local`, so
  no other toolchain is downloaded. Node is installed at `22.23.3`. Module and
  npm caches are keyed by `go.sum` and `ui/package-lock.json`; pull request runs
  cannot write the caches that `main` uses.
- gitleaks `8.30.1` is downloaded from its GitHub release and checked against
  a SHA-256 that is written in the workflow before anything is extracted.
- PyYAML, the only Python test dependency, is installed from wheels only, with
  hashes pinned in `tests/requirements.txt` (`--require-hashes`).
- No script pipes a download into a shell.

## The workflow policy

`scripts/check-ci-runner-policy.sh` runs first in every job and in
`scripts/test-check-scripts.sh`. It has two layers:

1. Rules that every file in `.github/workflows/` must follow: hosted runner
   labels only, as literals (no expression, no matrix, and the text
   `self-hosted` nowhere, not even in a comment); only `push`,
   `pull_request` and `workflow_dispatch` triggers (no `pull_request_target`
   or `workflow_run`); no secrets or token in a workflow that pull requests
   trigger; GitHub-owned actions pinned by full commit SHA with a version
   comment; `contents: read` at the top and nothing more in any job;
   `persist-credentials: false` on every checkout; no `${{ }}` expression
   inside a `run:` script (event data, refs and matrix values reach scripts
   through `env:`); a pull request concurrency group that cancels superseded
   runs; a literal timeout of at most 60 minutes on every job; an explicit
   `-timeout` on every `go test`; no condition on who opened or triggered the
   run; no containers, services, environments, reusable workflows or ignored
   failures.
2. The exact reviewed content of `verify.yml`. Any change to the workflow also
   needs the matching change in `scripts/check-ci-runner-policy.py`, so a
   workflow edit is always visible as a policy edit in review.

The directory may contain only `verify.yml` and the scanner's `.gitleaksignore`.

In every workflow file it checks, including the preserved self-hosted ones in
`deploy/runner/workflows/`, every job and step `if:` is judged on its whole
value as a YAML parser yields it (after block or folded processing and
chomping). The value is accepted only if it has no whitespace of any kind at
either end (no space, tab, line break, non-breaking space) and is either a
bare expression without `${{` or `}}`, or exactly one `${{ ... }}` spanning
the whole value. Anything else, such as the final line break a `|` or `>`
block keeps, a line of only spaces after the expression (YAML keeps it as
content), a comment-looking line inside the block, or a second expression,
makes GitHub treat the condition as a string template whose non-empty result
is always true (actionlint's `if-cond` rule reports the same), so the policy
refuses it. The reader itself keeps final line breaks and all-space lines as
YAML does, and refuses `|+`/`>+`, indentation indicators such as `|2`, tabs,
carriage returns inside a line, non-ASCII characters and comments without a
space before `#`.

## Why a public repository must not use a self-hosted runner

For a `pull_request` event from a fork, GitHub runs the workflow file from the
pull request's own merge commit. The author of the pull request can therefore
rewrite `runs-on`, every `if:` and every command. Conditions inside the
workflow file only guard against honest mistakes; they cannot stop a hostile
fork. The only real controls are outside the file: which runners are
registered to the repository, and the approval policy for fork runs.

A self-hosted runner registered to a public repository would let such a pull
request run arbitrary code on the runner host:

- the job can read the runner's own registration credential, so one job can
  steal the runner's identity and later receive trusted jobs, poison caches or
  report forged results, even after the runner is reset from a snapshot;
- the job can use the host's network and processor, and a container- or
  LXC-based runner shares the host's kernel, so a kernel exploit reaches the
  host;
- jobs on a self-hosted runner are not limited to GitHub's 6-hour job limit.

With hosted runners only, a hostile pull request can run code only inside
GitHub's disposable virtual machine with a read-only token and no secrets.
Even a modified workflow that asks for a self-hosted label finds no runner to
run on, because none is registered to the repository.

## Maintainer settings for the public repository

These are repository settings, not files, so they must be checked by hand:

- **Actions > General > Fork pull request workflows:** require approval for
  all external contributors. Read every change to `.github/`, `scripts/`,
  tests and build inputs before approving a run.
- **Actions > General > Actions permissions:** allow GitHub-owned actions
  only, and require actions to be pinned to a full-length commit SHA.
- **Actions > General > Workflow permissions:** read repository contents
  only; do not allow GitHub Actions to create or approve pull requests.
- **Actions > Runners:** no self-hosted runner registered. A runner that
  used to serve this repository must be **removed** (Settings > Actions >
  Runners > Remove, or `DELETE /repos/{owner}/{repo}/actions/runners/{id}`),
  not only stopped: a stopped runner keeps its registration, and anyone holding
  a copy of its registration credential could still poll for this
  repository's jobs. Delete the credential files from the runner host and its
  snapshots as well.
- **Rules > Rulesets** for `main`: require the status check
  `Merge Gate` from GitHub Actions; block force pushes and deletion.
- **Code security:** secret scanning with push protection, private
  vulnerability reporting and Dependabot alerts (required). Dependabot
  security updates are recommended: they open pull requests for vulnerable
  dependencies, which then go through the same review and CI. Dependabot
  version updates for the `github-actions` ecosystem are optional; each action
  pin bump also needs the matching change in the policy, so such a pull
  request fails CI until a maintainer updates the policy.
- **General:** automatically delete head branches after merge.
- **When reviewing a pull request that edits a workflow:** read any change
  to `concurrency:` too. An approved run of a hostile workflow can choose a
  group name that cancels another run of this repository (for example a run
  of `main`); that is denial of service only, but it is visible in review.

Known follow-up: `ui/package.json` names several dependencies as `latest`.
CI installs exactly what `ui/package-lock.json` records (`npm ci`), so CI is
reproducible, but any `npm install` re-resolves `latest`, so a lockfile
refresh could pull an unreviewed release. Pin exact versions there.

## Limits

Standard GitHub-hosted runners are free for public repositories, with no
monthly minutes quota; larger runners are billed even there. The Free plan's
limits still apply: 20 concurrent jobs per account (5 macOS), 6 hours per job,
35 days per workflow run, 256 jobs per matrix and 10 GB of cache per
repository. In a private repository, hosted minutes are billed per job and
rounded up to whole minutes.

## Running the checks locally

From the repository root, with Go 1.27.5, Node 22 and Python 3.12 or newer:

```sh
bash scripts/check-ci-runner-policy.sh
go build ./... && go vet ./...
go test ./... -count=1
python3 -m venv .venv && .venv/bin/pip install --require-hashes -r tests/requirements.txt
.venv/bin/python scripts/run-python-contracts.py            # all groups
.venv/bin/python scripts/run-python-contracts.py --group 2  # one group
npm --prefix ui ci --no-audit --no-fund && npm --prefix ui test -- --run && npm --prefix ui run build
bash scripts/check-public-hygiene.sh
bash scripts/test-check-scripts.sh
```

The Python contracts need Linux (`/proc` and pidfd support), `ssh-keygen`,
`git` and a umask of 022.

### Tools each job needs

| Job | Needs | Provided by |
| --- | --- | --- |
| `change-scope`, `tree-hygiene` | `git`, `bash`, `curl`, `tar`, `sha256sum`; gitleaks 8.30.1 | runner image; gitleaks downloaded and hash-checked |
| `web-ui` | Python 3 with `venv`; Node 22.23.3 and npm | runner image (Python); `actions/setup-node` |
| `go-build`, `go-unit`, `go-race` | Go 1.27.5; `ssh`, `ssh-keygen` | `actions/setup-go`; runner image (checked by the OpenSSH step) |
| `offline-contracts` | Python 3 with `venv`; Go 1.27.5 (group 4 builds Go binaries in `test_reproducible` and `test_worker_image`); `git`, `bash`, `flock`, `openssl`, `ssh`, `timeout` | runner image; `actions/setup-go` in every group |

The policy requires that every job which runs `go build`, `go vet`, `go test`,
`go run`, `go list` or `scripts/run-python-contracts.py` installs Go 1.27.5
with `actions/setup-go` before that step. Together with `GOTOOLCHAIN=local`,
a job therefore never uses the Go that the runner image happens to ship, and
fails instead of silently downloading another toolchain.

To run a check with only the tools its job provides, start from a `PATH`
without your own toolchains and add exactly what the job installs. For
example, for a Python group (the job adds Go 1.27.5 and a virtual
environment):

```sh
env -i HOME="$HOME" TMPDIR=/tmp LANG=C.UTF-8 GOTOOLCHAIN=local GOFLAGS=-mod=readonly \
  PATH=/path/to/go1.27.5/bin:/usr/sbin:/usr/bin:/sbin:/bin \
  bash -c 'umask 022; .venv/bin/python scripts/run-python-contracts.py --group 4'
```

With Go removed from that `PATH`, or with another Go release in its place,
group 4 must fail; that is how the requirement was confirmed.

### Not yet verified on GitHub's runners

Local runs cannot prove the following; check them on the first hosted run:

- that each job starts on `ubuntu-24.04` and the matrix, `needs` results,
  `!cancelled()` guards and the concurrency expression behave as written;
- the image's own tools: `python3` with `venv` (3.12), `git`, `flock`,
  `openssl`, `ssh`, `ssh-keygen`, `unshare` (some tests skip when user
  namespaces are unavailable), a root-owned `/tmp` and the default umask.
  Local runs were made on a machine that also has other tools installed, so a
  missing image tool could have been hidden in the same way that a
  preinstalled Go hid the Go requirement of the Python groups;
- that `actions/setup-go` and `actions/setup-node` resolve 1.27.5 and
  22.23.3, and how the pinned v4/v5 actions run under the current Node
  runtime of the hosted runner;
- the gitleaks download, and the cache restore and save of nine Go jobs
  sharing one cache key;
- run times on 4-vCPU (public) and 2-vCPU (private) runners against the step
  timeouts;
- a pull request from a fork: the head-SHA checkout with full history and the
  base branch ref used by the scope, scan and identity steps.

## Bringing a self-hosted runner back

Do not attach a self-hosted runner to this repository, or to any public
repository, for any workflow. A runner registered to a public repository is
reachable by every approved fork run: the pull request can add its own
workflow, or edit an existing one, to target the runner's labels, and a
user-owned repository has no runner groups that limit a runner to selected
workflows. Approval of fork runs is then the only gate, and one careless
approval gives the job the runner's registration credential, which stays
valid until the runner is removed.

The supported way to use the runner again, for example for owner-only tests
against a real deployment, is a **private repository or private mirror**:

- Register the runner to that private repository only, never to an
  organization that also owns public repositories. Push to it only the
  commits you want tested.
- Use the workflows preserved in `deploy/runner/workflows/`; its
  [README](../deploy/runner/workflows/README.md) explains how to enable them.
  The runner code in `deploy/runner/` stays product code here, and its tests
  keep running in this repository's CI.
- Prefer just-in-time or ephemeral registration, so that no long-lived
  registration credential sits on the runner, and reset the runner after
  every job.
- A container- or LXC-based runner shares the host's kernel; only a full
  virtual machine separates a job from the host. Restrict the runner's network
  egress to what jobs need.

The policy refuses a self-hosted label anywhere in `.github/workflows/` of
this repository.
