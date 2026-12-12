# Continuous integration

CI is one workflow, [`.github/workflows/ci.yml`](../.github/workflows/ci.yml).
Every job runs on a GitHub-hosted runner with a pinned image label
(`ubuntu-24.04`). No job needs a secret, so the workflow is safe to run for
pull requests from forks. A single aggregate job, `CI required result`, is the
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
| `scope` | CI scope | Full-history checkout of the submitted head; decides whether the change is docs-only | - |
| `history` | Secrets, hygiene and commit identity | Pinned gitleaks over the submitted commit range, `scripts/check-public-hygiene.sh`, and on pull requests `scripts/check-commit-identity.sh` | - |
| `ui` | Hermes profiles and UI | Hermes template validation, `npm ci`, `npm test -- --run`, `npm run build` in `ui/` | - |
| `go` | Go build, vet and umask 077 packages | `go build ./...`, `go vet ./...`, the ops/bridge/scorer packages under umask 077 | `scope` |
| `go-test` | Go test (shard 1-3) | `go test -p 4 -count=1` under umask 022, packages split into three measured shards | `scope` |
| `race` | Go race detector (ops, bridge and scorer packages) | `go test -race` for the same six packages | `scope` |
| `python` | Python and offline contracts (group 1-4) | `scripts/run-python-contracts.py --group N`: the CI, provisioning, profile and recovery suites and the two offline site preflights | `scope` |
| `required` | CI required result | Fails unless every job above succeeded, or the heavy jobs were skipped by a docs-only decision | all |

At most 13 jobs run at once, which leaves room under the GitHub Free plan's 20
concurrent jobs per account for other workflows and repositories.

The Go test shards are explicit package lists in the workflow: shard 1 is
`internal/store`, shard 2 is `internal/orchestrator` and
`internal/sessionruntime`, and shard 3 runs every other package. A package
added later always lands in shard 3. A listed package that no longer exists
fails the shard instead of silently dropping tests. The Python groups are the
`CI_GROUPS` table in `scripts/run-python-contracts.py`; the runner refuses to
start unless the groups list every contract task exactly once.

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
(`go`, `go-test`, `race`, `python`) are skipped. For a push to `main`, they
are skipped only for a merge commit whose tree equals that of its second
parent, that is, a merged branch whose exact tree was already tested.
`history` and `ui` always run.
Anything unexpected (a failed lookup, an empty diff, a shallow clone, an
unknown event) runs the full suite. `tests/ci/test_inert_paths.py` fails if
code or tests start reading one of the docs-only paths.

### The required check

`CI required result` runs even when other jobs fail or are skipped, and reads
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
nothing to protect by skipping them, and `CI required result` reports the real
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
- Go is installed at the exact version `1.24.11` with `GOTOOLCHAIN=local`, so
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
   runs; a literal timeout of at most 60 minutes on every job; no containers,
   services, environments, reusable workflows or ignored failures.
2. The exact reviewed content of `ci.yml`. Any change to the workflow also
   needs the matching change in `scripts/check-ci-runner-policy.py`, so a
   workflow edit is always visible as a policy edit in review.

The directory may contain only `ci.yml` and the scanner's `.gitleaksignore`.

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
- **Actions > Runners:** no self-hosted runner registered.
- **Rules > Rulesets** for `main`: require the status check
  `CI required result` from GitHub Actions; block force pushes and deletion.
- **Code security:** secret scanning with push protection, private
  vulnerability reporting, Dependabot alerts and Dependabot security updates.
  Dependabot version updates for the `github-actions` ecosystem are also
  useful, because each action pin must be updated by hand together with the
  policy.
- **General:** automatically delete head branches after merge.

## Limits

Standard GitHub-hosted runners are free for public repositories, with no
monthly minutes quota; larger runners are billed even there. The Free plan's
limits still apply: 20 concurrent jobs per account (5 macOS), 6 hours per job,
35 days per workflow run, 256 jobs per matrix and 10 GB of cache per
repository. In a private repository, hosted minutes are billed per job and
rounded up to whole minutes.

## Running the checks locally

From the repository root, with Go 1.24.11, Node 22 and Python 3.12 or newer:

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

## Bringing a self-hosted runner back

This change does not enable a self-hosted runner, and nothing here should be
read as permission to attach one to this public repository. The runner code
in `deploy/runner/` remains product code and its tests keep running in CI.
The workflows that last ran on the self-hosted runner are kept, verbatim and
checked by the policy, in `deploy/runner/workflows/`; its
[README](../deploy/runner/workflows/README.md) explains how to use them.

If a self-hosted runner is ever wanted again, the safe patterns are:

- **A private repository or private mirror.** Register the runner there, and
  only there, never to an organization that also owns public repositories.
  Push the trusted commits you want tested to that mirror. This is the
  pattern the preserved workflows are written for.
- **On a public repository, only a manually dispatched workflow.** A separate
  `workflow_dispatch` workflow, never triggered by `pull_request`,
  `pull_request_target`, `push` from forks or comments, restricted to the
  default branch and to named maintainers, with approval required for all
  external contributors. This still relies on the workflow file on the default
  branch being reviewed, so every change to `.github/` must be read before it
  is merged.
- **One-time registration.** Use just-in-time or ephemeral registration so
  that no long-lived registration credential sits on the runner, and reset the
  runner after every job.
- **Isolation.** A container- or LXC-based runner shares the host's kernel;
  only a full virtual machine separates a job from the host. Restrict the
  runner's network egress to what jobs need.

Changing `.github/workflows/` to use a self-hosted label also requires a
reviewed change to the policy, which refuses it in this repository.
