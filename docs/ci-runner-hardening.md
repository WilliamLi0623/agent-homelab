# Self-hosted CI runner prerequisites

> **Superseded for this repository on 2026-12-12.** By the owner's decision of
> that day, this repository's CI runs only on GitHub-hosted runners, because
> the repository is public and a self-hosted runner must not be attached to a
> public repository ([CI layout](ci.md)). The runner code in `deploy/runner/`
> and its tests remain. The workflows described below are preserved verbatim
> in `deploy/runner/workflows/` for a private repository, and the checker keeps
> their contracts (`scripts/check-ci-runner-policy.sh --self-hosted`). The
> rest of this page is the historical record of the self-hosted setup.

On **2026-11-10**, the owner decided that **every job in every repository
workflow must run on a self-hosted runner**. The repository is private and the
account was billed: hosted usage rounds each job up to a whole minute, and six
hosted jobs ran on each of about 320 runs in October. All earlier hosted
exceptions are withdrawn, including WP1SFIX's aggregate, the Git-only scope
decision, PR-B's race summary and PR-C's light jobs.

CI has one combined job, `required` (`CI required result`), using
`[self-hosted, Linux, X64]`. The manual reset-acceptance
workflow also remains self-hosted. These workflow and offline policy changes
are source controls only. **A01/C-01 end-to-end acceptance remains OPEN.**
Nothing here is a live result or a measured hosted-minute saving. Reported live
results below do not independently verify runner isolation or required-check
enforcement; owner read-backs remain **UNVERIFIED**.

## Reported operational status

The [latest board checkpoint](CURRENT_STATE.md) records owner-reported settings:
`CI required result` required on main with GitHub Actions as the source, fork
workflows disabled, and successful trusted-actor CI after configuring
`CI_TRUSTED_ACTORS`. It also records owner-performed runner sudo removal,
in-guest nftables egress, clean snapshots and an enabled root-owned witness with
runner `BindsTo` dependencies. Witness fault injection on October 19 produced the
reported stop/DIRTY outcomes. These are attributed reports, not fresh probes here.

The October 19 DOCREFRESH task additionally reports owner-enabled **live host
reset**; this supersedes the board's older **dry-run only** statement. The
[reset/egress runbook](runbooks/runner-reset-egress.md) defines the acceptance
procedure, but **step 8 has not been executed**. Live enablement is not reset
acceptance. The earlier host-side dirty reading remains unexplained despite
later clean reads. A4 (forged busy signal), runner-owned binaries/self-update
and short-stall admission while DIRTY remain documented residuals.

The source service still defaults to `--dry-run`; an owner-installed live
override is deployment state. Required-check absent/skipped/failed/cancelled
enforcement, runner isolation and end-to-end hardening remain unverified. The
checklist below retains these acceptance obligations without marking reported
work as independently verified. No publication or production readiness is claimed.

### Bounded witness teardown retries (source only)

The witness now retries disappearing terminal tasks, Z/X-only state changes,
and a missing task-list leader whose own stat still confirms its pinned terminal
identity. It retains all leader/thread pins and the shared 0.5 s exit budget;
exit requires two equal complete terminal snapshots, corroborated singleton
records, or a vanished entry. For an exe-less leader, two validated stat records
must agree on terminal state (Z/X), PPID and starttime, and both must report
`num_threads == 1`. This path lists no task directories. It uses one open stat
descriptor and two bounded binary `pread` calls at offset zero, avoiding text
buffering, decoding of job-controlled comm bytes, repeated opens and alias reads.
A second state/count sample is retained conservatively; an incarnation-only
recheck would not corroborate these fields. Other groups retain the full two-snapshot
thread proof, including authentication through a live thread of a zombie leader.
Empty or changing task listings and Z/X transitions still retry through that
proof with the original leader/thread pins and the shared budget. Malformed
records, permission errors and changed pins refuse; exhausted retries stop the
witness. Observed Worker/deleted-Worker links never use the singleton shortcut.

The kernel argument relies on Linux's
[`do_task_stat`](https://github.com/torvalds/linux/blob/v6.12/fs/proc/array.c)
reporting task state and the signal's thread count, and
[`do_exit`, `exit_notify`, `__exit_signal`](https://github.com/torvalds/linux/blob/v6.12/kernel/exit.c)
releasing the address space before terminal exit notification and decrementing
the thread count on task release. A terminal sole task cannot exec or create
threads. These stat fields are not an atomic snapshot:
[`de_thread`](https://github.com/torvalds/linux/blob/v6.12/fs/exec.c)
can replace a zombie leader with a live thread inheriting its PID and starttime.
We do not rely on the precise synchronization between the separate
state/count/release paths to establish that one sample suffices. A second
state/count sample detects a live replacement even when its incarnation fields
match. Offset-zero reads rely on
[`seq_read_iter`/`traverse`](https://github.com/torvalds/linux/blob/v6.12/fs/seq_file.c)
restarting the sequence and
[`proc_single_show`](https://github.com/torvalds/linux/blob/v6.12/fs/proc/base.c)
looking up the task through the inode's retained PID object on each read. That
object does not become a new incarnation when the numeric PID is recycled;
reaping must make the next read fail, rather than serve cached terminal data.
A retained entry after incomplete evidence still refuses or takes the bounded
full proof with its original pin. As before, changes after the final sample
are outside the polling snapshot.

PPID is compared as an incarnation pin, never used to skip a non-Listener child.
A terminal leader can retain live threads; a Worker can lose its Listener by
reparenting. Those cases must still authenticate or refuse with unavailable
lineage. Comm, process names and job-supplied data establish no authority. The
single-stat and parent-only shortcuts were therefore not adopted. Two small
reads share one descriptor; a reusable userspace buffer would not eliminate the
second kernel sample and is not needed by this implementation.

The synthetic regression checks 5,000 terminal entries plus an authentic Worker
against a 500 ms median ceiling (over 2.6 times the observed 190 ms CI median).
The scan enumerates the complete proc directory with `os.listdir`, builds string
paths on the common path, and keeps both validated singleton pins as bytes.
Only the fallback converts the original pin to text and constructs a `Path`;
it never refreshes the pin. The parser splits only through starttime and the
ignored suffix. The same fields, two offset-zero reads, retained descriptor,
refusals and retry budgets remain required.

Run the existing scan-cost shard by itself after all other validation loads:
`HOMELAB_CI_SHARD=1 python3 scripts/run-python-contracts.py --ci-shard 16`.
The WSCAN validation runs this shard separately from all other shards, retaining
the full test inventory. The general contract scheduler currently permits this
shard to overlap other shards; changing that scheduler and its policy pins is
outside this scanner/test/documentation write surface. The isolated measurement
does not establish timing stability under concurrent CI load; that calibration
remains open. The opt-in
`tests/ci/probe_runner_terminal_scan.py` compares baseline/current full `/proc`
scans with up to 5,000 owned zombies (`--children 2000 --scans 30` for the minimum
round-3 load), reaps them all, and checks state refresh
and post-reap failure on the same descriptor. This offline source task did not
inspect the running kernel's source/build or exercise a real `de_thread` race;
the source references above identify relied-on contracts, not a verified match
to that kernel. Neither the synthetic ceiling nor the steady-zombie probe proves
5,000-entry burst timing, privileged visibility, or live deployment acceptance.
The 1 s observation limit, 0.5 s exit budget and 200 ms pause are unchanged.
Failed scan diagnostics include attempt number and monotonic duration.
This is **source only**: the installed witness is older and receives this change
only through a new owner-confirmed baseline with a coherent set of the other
runner files. The incident analysis could not establish whether this would have
avoided the 2026-11-10 job cancellations.

For transient attach-helper `EACCES` on proc exe links, the shared identity helper
now retries in 5 ms pauses within one 50 ms deadline per scan, covering both the
witness and `--probe`. This allows margin over the observed 0.6-1.0 ms unreadable
windows without multiplying the wait across entries. Prefilter, authentication,
live-thread and Listener reads, including strict exe resolution, retain incarnation
checks; disappearance still requires the existing exit proof, and persistent
denial fails closed. Readable and exited entries incur no extra syscalls. The
witness's three-attempt loop needs no extra pause because the helper already
waits: at most 150 ms of added retry waiting across three attempts, excluding
scheduling and I/O, with the existing gap check retained. LXC attach recovery and
live cadence remain unverified; this is source only.

## Worker admission

The managed runner's once-only `--check` waits up to 5 seconds for the admission
lock, comfortably beyond observed 0.5-1 second monitor runs and within the explicit
60 second unit start timeout and the host's 90 second start budget. It validates
under the lock without renewing the marker or extending its 2 second freshness:
expiration while waiting still persists VETO and exits 1 with
`REFUSE: admission marker stale; start denied`. A stuck lock exits 75 with
`lock-busy:no-submission`; observation calls retain their 0.25 second wait and
holds retain their 2 second wait and durable revocation request. The host still
latches an unsuccessful start as UNKNOWN and never resends it automatically.

Host `--status`, `--session` and `--bootstrap-status` observations now make at
most four attempts, retrying only exit 75 with the exact
`lock-busy:no-submission` receipt. Three 100 ms backoffs plus four guest lock
waits total at most 1.3 seconds, excluding transport/observation execution;
all attempts share the original 100 second transport budget. Exhaustion keeps
the existing refusal/UNKNOWN messages, or the timer's exit-75 observation
deferral. Any other failure stops retries immediately. Binding validation,
the marker's existing freshness checks and every durable intent remain in
place; hold, release and runner start are each submitted at most once.
This is a source fix, not evidence of deployment or live contention acceptance.

Set the repository Actions variable `CI_TRUSTED_ACTORS` to a comma-separated
list of explicitly trusted GitHub logins, with no spaces, quotes or wildcards.
For example, `synthetic-owner,synthetic-second` is synthetic documentation data.
Unset or empty admits nobody, including pushes and manual runs. Delimiter-bound
membership avoids substring matches; GitHub login matching is case-insensitive.
Both `github.actor` and `github.triggering_actor` must be allowlisted, including
reruns. An allowed rerun initiator cannot authorize an originally untrusted run.

For `pull_request`, the head repository must equal the base repository, the base
must equal `github.repository`, and the PR's `author_association` must be `OWNER`.
A same-repository member/collaborator PR fails admission. An allowlisted owner
triggering a fork PR also fails admission. Branch names do not grant PR trust.
Pushes are limited to `main` by the trigger and submitted-checkout guard. Allowlisted manual
runs can select a revision; review that revision before dispatching it.

Every code checkout uses `persist-credentials: false`. The CI workflow and its
combined `required` job explicitly declare `contents: read`; all other permissions
become none. The inline result step shares that job's read permission; it is no
longer a separate permissionless aggregate. The checker
rejects explicit secrets and token expressions. Checkout still needs its short-lived read token; these settings do not
make the runner credential-free or remove its ambient filesystem/network access.
Build/test/package-install commands retain their existing behavior, including
public dependency downloads. Network isolation must be enforced outside the job.

The shared checker accepts a narrow YAML subset with `on` as a string key.
It enumerates the complete job inventory, requires literal admitted self-hosted
label lists and compares guards as tokens, preserving quoted string contents.
Hosted labels, string selectors and expression/matrix routing are refused,
including on the combined job and the manual workflow. CI has a fixed step
layout without matrices. Unknown jobs, triggers, conditions,
expressions, permissions and action inputs fail closed.
Only the three existing pinned checkout/setup actions are admitted. Local actions,
composites, reusable workflows, containers and services are refused; none is an
unscanned exception. Adding such a path requires explicit policy review and tests.
All workflow YAML files are inventoried; only CI and the reviewed manual
reset-acceptance workflow are admitted. The shell
regression harness invokes the same Python tests rather than a weaker fork-only
policy. Unsupported YAML syntax is rejected, not interpreted optimistically.

## Execution contract and shell entry

The checker pins the sole job, timeout, step order, scripts, action inputs and
environment mappings (keys **and values**). The job has `if: always()`; the
submitted-head checkout has `always()` plus the full trust predicate. Each later
action or repository command requires successful trusted predecessor steps with
`always()`, so GitHub's implicit `success()` cannot suppress independent checks.
An untrusted event reaches only the inline failing result. Scope, history,
Hermes and UI checks run on every admitted event, including covered pushes and
docs-only PRs. Heavy steps (Python contracts, OpenSSH, Go and race) require their
trusted prerequisites and `steps.decide.outputs.full != 'false'`.
Actions compares this string case-insensitively, so `false` and variants such
as `FALSE` skip heavy-step selection. The scope producer emits lowercase
`true` or `false`. The inline result fails closed on missing or invalid output
and accepts a heavy skip only with exactly `false`; it also requires the
`decide` step and every other mandatory step to succeed.

The secret scan and PR identity check resolve the literal base branch through
its exact `refs/remotes/origin/<base_ref>` ref and resolve actual `HEAD` with
`git show-ref --verify --hash`, then verify commit IDs with `--end-of-options`.
Both consumers receive only verified object IDs, so colliding tags/branches
cannot narrow the range. Pushes require an existing full 40-hex before commit
matching its resolved ID; an all-zero before and manual dispatch scan all
history reachable from the verified HEAD ID. Invalid branch input, missing refs
or any failed lookup stop the step before the consumer, including commands that
print valid output before failing. Both steps clear every inherited `GIT_*`
variable, then export `GIT_NO_REPLACE_OBJECTS=1` before their first Git command,
including for the scanner and identity subprocesses, so local replacement refs
cannot reinterpret verified objects. They record whether `GIT_GRAFT_FILE` was
set before clearing it and reject that condition (even an empty value).
They also reject any `info/grafts` entry, including an empty
file or dangling symlink, at the path returned by `git rev-parse --git-path`.
Failed path probes are refused. The scan, identity and scope guards resolve the
current directory and `GITHUB_WORKSPACE` (falling back to `PWD`) to physical
directories and require both to equal Git's physical repository toplevel.
All three captures append a sentinel only after successful resolution and remove
only that sentinel. This preserves trailing path newlines (and the common output
newline) for byte-exact equality; ordinary command substitution would collapse
distinct checkout names differing only by trailing newlines.
Workspace or ancestor symlinks naming that same checkout are accepted; another
checkout, a nested cwd, a missing/inaccessible workspace or any resolver failure
is refused. Inherited repository selectors cannot redirect checks to another checkout.
They require a successful `git rev-parse --is-shallow-repository` result of
exactly `false`; shallow history, probe failure and unexpected output are
refused before selecting a range. Native synthetic Git tests cover these cases
and identity rejection; scanner range coverage does not attest gitleaks rules
or an actual GitHub run.

The job environment allows only `GOFLAGS=-mod=readonly` and `GOTOOLCHAIN=local`.
Step environments allow only scanner and identity inputs, scope event and
base inputs, and preceding step outcomes and scope output at the result step.
Workflow-wide environment and all other keys are refused, including
`SHELLOPTS`, `BASHOPTS`, `BASH_ENV`, `ENV`, `PS4`, `PROMPT_COMMAND`, `IFS`,
`PATH`, `LD_PRELOAD` and `LD_LIBRARY_PATH`. The checker pins the reviewed
conditions, shell, commands, timeouts and failure handling.

The policy is the **first validation step immediately after each of the two
pinned checkouts**, guarded by that checkout's successful outcome and with no
step environment. Both policy checks run from the workspace root before commands
using the respective checkout. The separate manual
reset-acceptance workflow retains its reviewed inline probe. Runner admission is enforced externally.

All run steps pin `/bin/bash --noprofile --norc -p -e -o pipefail {0}`. The
executable checker wrapper uses `#!/bin/bash -p`; explicit callers handling an
untrusted environment must also use `/bin/bash -p scripts/check-ci-runner-policy.sh`.
Bash `-p` ignores inherited startup files/options and exported functions; it does
not grant operating-system rights. The checker then refuses exported shell
startup variables and loader overrides, without printing their values. Python
uses `-I -S` to exclude ambient Python paths, user/site startup and environment
configuration. Native tests supply `SHELLOPTS=noexec` and a synthetic `BASH_ENV`
that would exit successfully, and require refusal without running that file.

An explicit **unprotected** `bash script` invocation can skip the entire body
before any in-script defense runs. A hostile parent shell, modified interpreter,
ambient executable search path or compromised runner is outside this source
checker boundary. Writes to `GITHUB_ENV`/`GITHUB_PATH` by repository code or
third-party actions are out of scope; pinning workflow scripts does not inspect
arbitrary build/test code. External isolation and admission remain necessary.

The OpenSSH prerequisite step checks only `/usr/bin/ssh` and `/usr/bin/ssh-keygen`, ignoring inherited
`PATH` entirely, without running either tool or installing packages. The runner
image must provide `/usr/bin/readlink` (GNU coreutils) for canonical resolution.
`GITHUB_WORKSPACE` must name an absolute, existing directory; both it and the tool
paths are resolved through symlinks. Each tool must resolve to an executable
regular file at an absolute path outside the resolved workspace. Missing,
non-executable, directory and workspace-linked tools fail with a runner-image
prerequisite message. This assumes trusted system binaries on the runner image;
it does not attest their package provenance or protect a compromised runner.
The check is defence in depth against a tampered system tool location; `/usr/bin`
integrity is the runner image's responsibility.
The policy pins this step's name and script, and rejects whole-word
`sudo`, `su`, `apt`, `apt-get` and `dpkg` tokens in every run script, including
case variants, quoted fragments, escapes, line continuations, wrappers, absolute
paths, comments and arguments. Exact script contracts also reject indirect or
encoded commands; the token check is not a general shell interpreter. Additional
workflow files remain forbidden. This is a source control, not proof of runner
privilege restrictions.

## Owner checklist: end-to-end verification remains open

- [ ] Use an ephemeral/just-in-time runner per job, or prove a clean snapshot
  reset before each job, including after failure, cancellation and lost contact.
  Remove prior-job workspace/cache residue, credentials and background processes
  through the reviewed reset. Restore only the audited clean baseline's baked
  toolchain/cache contents; do not erase its required Go toolcache entry.
  Deregistration alone does not restore an already contaminated guest.
- [ ] Use a dedicated unprivileged guest/account with no tailnet, private network
  route, infrastructure/provider credentials, SSH agent, host filesystem mounts,
  other-guest mounts, container socket or reusable developer profile. Enforce
  egress restrictions externally; allow only required public dependency/Actions
  endpoints. Verify denied private-network and metadata-service reachability.
- [ ] Verify the OpenSSH prerequisite and remove runner privilege: the workflow
  no longer uses sudo (**source control only**). The runner image must provide
  `openssh-client` at `/usr/bin/ssh` and `/usr/bin/ssh-keygen`, resolving to
  executable regular files outside the workspace, plus `/usr/bin/readlink` for
  resolution. Inherited `PATH` is not used for this prerequisite check. The board
  reports that the owner removed runner sudo and verified denial after restoring
  the clean snapshot. Retain exact-candidate evidence of that restriction;
  this document does not independently verify the guest or establish isolation.
- [ ] Restrict the runner group to this repository. Confirm actual group access,
  runner identity and labels in an authorized run; YAML is not evidence of these
  settings. Do not register self-hosted runners with GitHub-hosted label names.
- [ ] Configure approval for **all outside collaborators** and disable fork PR
  workflow execution in repository/organization Actions settings. Where the
  account plan cannot enforce a requested setting, leave that gate open.
- [ ] Protect the default branch, workflow/policy/test files and required-check
  configuration from unreviewed changes. A PR can modify its own workflow and
  checker before either runs: repository-local tests cannot serve as an external
  pre-scheduling security boundary. Apply an owner-controlled workflow admission
  control, or keep PR execution disabled until isolated-runner acceptance exists.
- [ ] Add **CI required result** to branch protection / required checks and verify
  the expected check source. If any entries name the retired Store/Session race
  check, replace them with **CI required result**. The board reports the required
  check and source setting, but enforcement remains **UNVERIFIED**. Exercise rejected
  actors, missing/skipped/failed/cancelled workers and cancellation of the entire
  workflow; a cancelled or absent aggregate must block merging. Required-check
  enforcement is an owner setting, not established by adding YAML.
- [ ] Read back the default-branch ruleset before relying on covered-push skips:
  require **CI required result** from GitHub Actions, **no bypass actors**, and
  protection against **non-fast-forward** updates. Record the settings and exact
  candidate SHA. These are prerequisites, not settings changed by this patch.
  If any is weakened, disable covered-push skipping before relying on it.
  Verify native GitHub outcomes for docs-only PRs, covered merges, stale-base
  merges, manual full runs and failed or skipped scope/trust steps. Check how step
  outcomes reach the inline result. This read-back is **UNVERIFIED**.
- [ ] Configure and verify `CI_TRUSTED_ACTORS`, including an empty-value negative
  and removal/revocation behavior. Keep runner registration credentials outside
  the repository and outside the job environment.
- [ ] Verify fork, same-repository untrusted actor, non-OWNER, empty-variable,
  untrusted-rerun, main-push and manual-run outcomes using synthetic changes.
  Record actual runner labels and required-check conclusions for the exact SHA.
  A skipped/cancelled/missing check is never acceptance evidence.

## Label migration order

The selector for every CI job is `[self-hosted, Linux, X64]` so this
patch does not require an unregistered label. The checker also admits the intended
`[self-hosted, homelab-selfhosted]` selector; no deployed label is inferred.

1. Prepare and verify the isolated replacement runners and repository-restricted
   group while retaining the current selector. If isolation is not ready, keep
   the allowlist empty and PR execution disabled.
2. Register `homelab-selfhosted` on those runners, retaining their existing labels.
   Verify matching capacity and isolation before changing workflow routing.
3. In a reviewed follow-up, change every self-hosted worker selector to
   `[self-hosted, homelab-selfhosted]`, rerun the policy tests and verify an
   authorized exact-SHA job reaches the intended runner.
4. Only after successful routing read-back, retire legacy/shadow labels and
   obsolete registrations through the owner's infrastructure workflow. Never
   remove a label still selected by an active workflow. For recovery, retain the
   old labels until the new route is proven; do not silently weaken admission.

## All jobs on the self-hosted runner

One self-hosted runner resets its guest after each job. CI now uses one combined
job instead of six, eliminating five internal acquisition/reset boundaries and
preventing steps from interleaving with another run on this slot. Initial
acquisition loss, queue fairness and active-job cancellations remain possible.
Concurrency uses workflow plus run ID with `cancel-in-progress: false`; it does
not group separate PR/main runs together or cancel them. Actual elapsed time
and cancellation rates require the
[reliability deployment acceptance](development/ci-reliability-deploy-plan-20261201.md).

The single `required` job has a 180-minute cap, above its step caps' 169-minute
sum. The steps retain every history, hygiene, PR identity, scope, Hermes, UI,
Go, restrictive-umask, race and Python/offline check. Python contracts run before
Go/UI work, with a 30-minute step cap; Go tests and umask tests have 20- and
11-minute caps, race has 30, and the final result has one minute. These execution
bounds do not establish a queue timeout or measured performance improvement.

`submitted` checks out the submitted PR head or event SHA with full history and
`persist-credentials: false`. After its immediate `trust` policy check, `decide`
uses Git and Bash builtins to produce the step output
`steps.decide.outputs.full`; there is no cross-job output. The script clears inherited Git
settings, checks the repository location, disables replacement objects, and
refuses grafts and shallow or indeterminate history. A failed precondition
emits no scope output and cannot authorize a heavy-step skip.

Scope, the scanner, public hygiene and PR identity use the submitted-head
checkout. `merge_checkout` then selects the default event ref in the same
workspace, with credentials persistence disabled, followed immediately by
`merge_trust`. On PRs this selects the synthetic merge commit, so Hermes and UI
check the combined tree even on docs-only PRs; full suites also use this tree.
Hermes installs its parser and reads its templates from the workspace root.
Node setup runs from that root and keys its cache on
`ui/package-lock.json`. The npm install, test and build steps run in `ui`.

Independent steps use `always()` with their own successful prerequisite.
The scanner and Hermes validation require their respective installs, and
UI tests and build both require successful npm dependency installation.
The shared Go setup requires a preflight proving the exact Go 1.24.11 toolcache
entry and completion marker; `GOTOOLCHAIN=local` prevents implicit toolchain
upgrades. Missing/wrong cache fails before setup-go. This requires the separately
verified new baseline in the deployment plan; it is not assumed installed.
Scope and mandatory check failures fail the job.

For PRs, it compares the checked-out commit with its merge base against the exact
`refs/remotes/origin/<base_ref>` ref. Base input must be a literal branch name:
invalid ref syntax, leading options, qualified `refs/` names, `HEAD` and `@` are
refused. Valid nested names and shell punctuation are passed as quoted data.
Both the base ref and actual `HEAD` are read with `git show-ref --verify --hash`
before verifying their commit IDs. This avoids abbreviated-name collisions and
revision lookup's fallback to tags when an exact ref (even `HEAD`) is missing.
Merge-base, diff, parent discovery and tree lookups then use full object IDs;
branch/tag names are never resolved again. Missing refs, invalid objects and
failed Git commands request full testing, including valid output followed by
a nonzero exit status.
A **nonempty** diff skips heavy work only when every changed path is inert:
`docs/**` except `docs/evals/**`, `docs/runbooks/**`, `docs/provisioning/**`, plus
root `README.md`, `AGENTS.md`, `CLAUDE.md`, `GEMINI.md`, `CONTRIBUTING.md`,
`REVIEW.md`, `SECURITY.md`, `LICENSE`. Everything else requests full testing.
Deletion and both rename paths count; NUL-delimited paths preserve newlines and
odd bytes. An empty diff requests full testing. The script waits for the diff
producer so even a partial diff followed by a Git error cannot emit a skip.
The diff explicitly uses `--ignore-submodules=none`, overriding `.gitmodules`
and local submodule/diff ignore settings so changed gitlinks remain visible.

For pushes, a **covered merge** skips heavy work only if HEAD has exactly two
parents, the first is an ancestor of the second, and HEAD's tree equals the
second parent's tree by object ID, independent of Git diff ignore settings.
Parent discovery and both tree-ID lookups must exit successfully; even valid
output followed by a command failure leaves `full=true`. Stale-base, octopus,
single-parent and root commits run full testing. Manual dispatch always requests
full testing; unknown events fail.
The covered-merge argument depends on the required-check ruleset, no bypass
actors and non-fast-forward protection: the already-tested PR head must contain
the base and the merge must preserve its tree. The owner read-back above remains
open. Skipping duplicate tests also loses a second opportunity to detect flaky
or time-dependent failures; this change does not add a schedule or strict-base rule.

Docs paths consumed by tests stay outside the inert set. The new
`tests/ci/test_inert_paths.py` guard scans all Go tests, Go embed directives,
Python tests, tools and scripts for inert path or prefix references, including
simple literal joins. Tracked and untracked source files are scanned; generated
`.pyc`/`.pyo` files and entries beneath `__pycache__`, `.pytest_cache`,
`.mypy_cache` and `.ruff_cache` are excluded. A new dependency must shrink the
inert set. Exact source lines and occurrence counts exempt only reviewed
diagnostics/comments, policy and synthetic Git fixtures, and the artifact
builder's supplied-source/toolchain notice handling (CI uses synthetic fixtures,
not this checkout's license).
No source file is exempt; new or duplicated references still fail. This is a
conservative static tripwire: dynamically assembled paths can evade it, and
changes to an exempt line or its surrounding data flow need reviewer scrutiny.

`CI required result` keeps its name and `if: always()`. Its last inline `result`
step also uses `always()` and receives all 24 preceding step outcomes through
pinned environment variables. It requires every mandatory step to succeed and
`FULL` to be exactly `true` or `false`. A heavy result may be `skipped` only when
`FULL=false`; PR identity may skip only on push or manual dispatch. Failures,
cancellations, missing/invalid outcomes and all other skips fail the check.
Workflow-level path filters and schedules remain forbidden.

When the runner is offline or held, **CI cannot produce a completed result**.
An absent or queued **CI required result** is not a pass and must block merging.
The inline result distinguishes failed, cancelled and not-started/prerequisite
outcomes only after acquisition. A job cancelled before acquisition cannot run
its own diagnostic step; classification requires external attempt/assignment
evidence. `always()` cannot make it execute without an available runner. Required-check
settings and this behavior need owner read-back and remain **UNVERIFIED**.

The runner guest's egress policy must allow the combined job to
reach their package sources. These include the pinned gitleaks release and
its Go dependencies, the npm registry and the pinned Python parser. This
source change cannot verify egress, installed tools, runner availability or
cold-install success. These owner read-backs remain **UNVERIFIED**.

History: the 2026-10-16 self-hosted decision was followed by WP1SFIX's hosted
status aggregate and the late-October scope, PR-B status and PR-C light-job
exceptions; all were withdrawn on 2026-11-10. The earlier budget estimate said
about 305 runs a month could not be claimed to stay under 2,000 hosted minutes;
October had about 320 runs. That estimate is historical, not a current budget.

All workflow text remains PR-controlled. A PR changing its workflow and checker
can bypass source policy; these jobs are not an external security boundary.
Runner-group restrictions, outside-collaborator approval, disabled fork
workflows, required-check enforcement and external admission/isolation still
need end-to-end evidence. Actual runner registration and shadow labels require
owner read-back. **A01/C-01 stays OPEN.** This source change performs no live
probe or mutation, changes no repository setting, and does not establish
GitHub's actual step-outcome and required-check behavior.

## In-job Python contract shards (PR-D)

The earlier PR-D sharding design now runs as the `python_contracts` step within
the combined job. It requires successful `profile_parser` setup, whose own
prerequisite is `merge_trust`, and full scope. The shared pinned parser venv
runs `scripts/run-python-contracts.py` once. GitHub steps
are sequential, so the three other suites and two offline preflights now appear
under their original names in the launcher's START/PASS/FAIL log records.
They share that step and its failure result.

The helper's explicit `CI_SHARDS` table lists every CI test module once, in a
measured order. Each module is a separate shard; the bounded queue fills slots
as earlier modules finish. This avoids making a long module wait behind another
long module in a fixed multi-module group. The same queue includes profiles,
provisioning, recovery and both offline sites. At most **six execution slots**
are occupied: hardening reserves two, and every other task reserves one.
The existing hardening fixture pools use two workers during a sharded run;
admission and identity-mutation pools use one. Their blocked coordinators do
not run additional tests. Standalone discovery retains its four-worker pools.
Native protocol subprocesses and Go compiler children still exist; six is the
suite/test-worker budget, not a claim that the OS sees only six processes.
The short concurrency regression also starts bounded synthetic subprocesses.

Both the checker and the launcher recursively compare the literal `CI_SHARDS`
and `SUITE_MODULES` inventories with every `test*.py` file under **all four**
directories: `tests/ci`, `tests/profiles`, `tests/provisioning` and
`tests/contracts`, including untracked additions and nested non-package
directories. Duplicates, empty shards, missing files and new unassigned modules
fail closed. A nested module needs an explicit supported inventory change; it
cannot silently disappear through `unittest discover`. The internal shard and
suite modes load only the declared modules. Empty or unimportable modules fail.
The runner also checks the source files of selected test cases, unique test IDs,
and the exact selected/executed test counters, including results replayed by the
fixture pools. Foreign, duplicated or omitted cases fail the shard.
The checker hashes the entire launcher before parsing its literal inventories
without executing it. Changing selection, concurrency, waiting or error handling
requires updating that reviewed hash as well as the tests. The workflow command
and **30-minute timeout** are pinned. Local policy remains PR-controlled and is
not an external security boundary.

Every process's exit status is collected individually. Nonzero statuses,
signals and launch errors fail the step; other tasks still finish and each
failed task's complete log is printed. A missing result cannot become success.
The launcher prints the retained log directory and writes per-task exit codes,
start offsets and elapsed seconds to `results.json` for a completed queue.
Each task has a **20-minute wall-clock watchdog**; expiry aborts the queue and
fails with the task's name. Cancellation or an exception also aborts the queue;
an aborted queue has retained logs but does not claim a complete result report.
No retry or ignored failure is part of this contract.

The supervising launcher requires **Linux**, readable `/proc` child lists and process records,
`prctl(PR_SET_CHILD_SUBREAPER)` and Python/kernel pidfd support. It enables child
subreaping before spawning any task and aborts before work if that setup fails;
there is no process-group fallback and no additional privilege. Signals latch
cancellation until the newly spawned handle is registered, so SIGTERM/SIGINT
cannot be swallowed as an ordinary executable launch error. Children do not
inherit blocked cancellation signals.

On every supervisor exit path (including success, failed tasks, watchdog expiry,
SIGTERM/SIGINT and exceptions), cleanup reads only the launcher's own
`/proc/<pid>/task/*/children` lists. It selects **direct children only** and
signals through pidfds, independent of process groups. After opening each pidfd,
it rechecks both the start time and current parent PID immediately before the
signal. There is no join of separately sampled numeric ancestry records: a
reused intermediate PID cannot connect an unrelated tree to the launcher.
The launcher is single-threaded, its cancellation handlers only latch a flag,
and it does not reap between selection and signalling. A direct child's PID
cannot be reused until this launcher reaps it; the pidfd pins the signal target
across the final identity check. These properties, together with the parent
recheck, prevent selection of an unrelated bystander.

Each cleanup pass sends SIGTERM to direct children, allows up to a half-second
grace, then sends SIGKILL to that pass's verified children. Orphans from
`setsid`, `setpgrp` and double forks are adopted by the subreaper; grandchildren
become direct children when their parents exit and are handled on the next
pass. Cleanup reaps with `waitpid(WNOHANG)` and succeeds only when a pass finds
**no direct children and `waitpid` returns `ECHILD`**. An empty list alone is
insufficient. A **10-second overall deadline and 256-pass limit** bound draining,
including continuous forking. Deadline checks also cover the signal and reap
loops. Exhaustion raises an explicit `cleanup incomplete` error and fails the
job without claiming a complete results report.
A successful shard that leaves a live background child makes the whole queue fail
with an explicit leak diagnostic and `leaked_descendants: true` in the report.
Already terminated orphans are reaped without a live-leak failure; a zombie
leader with live threads still counts as live. Cleanup never treats a zombie
as reaped or a missing Popen handle as proof of exit.

This is same-user fixture containment, not a sandbox for hostile privileged
code. Kernel-uninterruptible or inaccessible children cannot be claimed cleaned;
cleanup errors or bound exhaustion fail the job and may leave children behind.
The deadline bounds the polling algorithm; it cannot interrupt a blocked kernel
operation or guarantee CPU scheduling. Containment assumes the standalone
single-threaded launcher owns child reaping with normal SIGCHLD disposition;
it is not an embeddable supervisor with competing reapers.

The native probes' emergency reaper is independent of the launcher under test.
It requires successful subreaper setup before spawning, reads only its own direct
children, and sends SIGKILL through pidfds after rechecking both parent and start
time. Success requires an empty child list plus `ECHILD`; a 10-second deadline
and 256-pass limit raise on incomplete cleanup. Native stale-record and identity
boundary probes run before outer cleanup, and scratch mutations exercise numeric
recursion, missing identity/subreaper checks and missing drain bounds.
**SIGKILL of the launcher itself cannot run cleanup.** GitHub's own runner
process cleanup, the contract step's 30-minute cap and the combined job's
180-minute cap are separate mechanisms, not
evidence that this launcher drained its children. No live runner or reset
acceptance follows from these source tests.

Isolation audit: mutable scripts, fake host/guest state, Git clones, mutation
fixtures, command logs and Unix notification sockets already live in unique
`TemporaryDirectory` trees. Shared fixture source caches and their scoped mocks
are process-local. The provisioning cwd change is restored within its process;
no suite writes a shared source fixture. Each task now receives a distinct
`TMPDIR`/`TMP`/`TEMP`, a fixed repository cwd and umask `022`. Inherited `GIT_*`
settings are removed, global/system Git configuration is disabled, and bytecode
writes are disabled. The stdlib-only fake platform command uses isolated Python
startup (`-IS`); a native regression proves ambient `sitecustomize` is not run.
This also removes repeated site initialization from its protocol calls. Synthetic Git tests supply their own identities/config.
Go's existing module/build caches remain shared using Go's cache synchronization;
offline validation uses prepared caches with network module lookup disabled. No fixed
TCP port is introduced. The native Unix-datagram probe skips when the sandbox
denies sockets; that skip is not live notification acceptance.

Historically, the PR-D task supplied three cancellations at the old 20-minute limit and
reported 954 seconds for CI contracts plus 221 seconds for the other test
suites/preflights (about 19.6 minutes before setup). Its former 25-minute job limit
provided margin for setup, cold caches and host contention. The current contract
step cap is 30 minutes. The historical performance targets were **five minutes
for CI shards** and **nine minutes for the Python job**, not for today's combined
job with Go/UI work. Offline measurements exclude checkout,
venv installation and hosted/runner scheduling. Actual self-hosted job timing
and end-to-end acceptance require an authorized run.

The original PR-D validation (before the descendant/inventory fix round) on
2026-10-30 used Linux, Python 3.14.4, PyYAML 6.0.3,
Go 1.24.11 and 10 visible CPUs. Profiling ran each original CI module separately;
all 15 passed, with one sandbox Unix-socket skip. Largest modules were bootstrap
(233.45 s), drain (213.87 s), hardening (139.98 s), identity (129.45 s), admission
(99.60 s) and workflow policy (89.11 s). Repeated synthetic subprocesses and
mutation oracles dominate; history-range tests also perform real local Git clones.

| Measurement | Before (component sums, seconds) | After (five frozen runs, seconds) |
| --- | ---: | ---: |
| CI contracts | 1086.24 | 284.46-292.17 |
| All contract tests and both sites | 1288.45 | 402.55-411.11 |

After timings include queue wait and were measured end to end by the helper;
before totals sum the per-component profiling measurements. Neither includes
checkout or parser installation. The first frozen run overlapped the script
regression/mutation gates. All five runs returned zero for all 21 tasks, with
identical counts: 498 CI tests, 618 total unittest cases, both preflights and the
same single Unix-socket skip. Recorded occupancy never exceeded six slots.
Source hashes stayed fixed across the five runs. The workflow/helper mutation
sweep rejected all 8,863 cases, including each new sharding failure family.
The CI-shard target was met locally; complete queues took under seven minutes.
The actual whole-job nine-minute target remains unverified until runner read-back.

### Descendant and inventory fix-round validation

The follow-up used the same Linux sandbox/toolchain and five fresh invocations
of the parallel queue, with sequential invocations as in the original timing
protocol. All 21 tasks passed in every run: **512 CI tests, 632 total unittest
cases**, both preflights and the same single AF_UNIX sandbox skip. Every run
reported no live descendant leaks. Hashes of the launcher, checker, workflows
and relevant tests stayed fixed throughout the five runs.

| Run | CI completion (seconds) | Whole queue (seconds) | Slowest task (seconds) |
| --- | ---: | ---: | ---: |
| 1 | 265.24 | 384.22 | 265.23 |
| 2 | 291.66 | 410.81 | 291.65 |
| 3 | 292.27 | 409.34 | 292.26 |
| 4 | 291.33 | 410.26 | 291.32 |
| 5 | 292.02 | 410.85 | 292.01 |

The slowest task in each run was the runner-hardening shard. Whole-queue timing
includes queue wait and final descendant draining; checkout, parser installation
and GitHub scheduling are excluded. The first run overlapped the end of
preliminary validation. These measurements do not establish actual self-hosted
job timing or live cancellation acceptance.

All **24 launcher regressions** passed, including real SIGTERM/SIGINT, the actual
reset-acceptance cancel-first fixture, double forks, an interrupt immediately
after OS spawn, exceptions, watchdog expiry, two failing shards, terminated
orphan reaping and a child forked during cleanup. Recursive inventory probes
cover all four suite directories and reject omitted, duplicated or foreign
execution. The final script gate rejected **8,883/8,883** policy mutations; all
six required descendant/cancellation/inventory mutants were also caught by
native behavioral probes in separate scratch copies.

Go build and vet passed. Full Go tests remain incomplete in the sandbox:
listener denials and trust-input/SSH-material failures reproduced on the
unchanged imported baseline. None is claimed as passing acceptance. No
production deployment, GitHub change or release gate is closed by this evidence.

### Direct-child cleanup fix-round validation (B3)

On 2026-10-30 the stale-ancestor regression first reproduced an unrelated
bystander receiving SIGTERM on the original launcher. The replacement direct-child
algorithm passes all **31 native/inventory launcher regressions**, including the
previous cancellation and reset-acceptance fixture cases. New probes cover the
bystander, pidfd-boundary generation and parent checks, a seven-level chain whose
middle processes exit first, continuous forking, empty-list/ECHILD reconciliation,
and both cleanup bounds. Bound-exhaustion probes keep real children alive through
an injected unavailable signal path and verify a nonzero incomplete-cleanup error;
the test's separate backup subreaper then contains the probe.

The permanent script gate rejects **8,899/8,899** mutations with no survivors.
Eight new containment mutations are rejected both by policy and by native
behavioral probes in scratch copies, with passing unmodified controls: signalling
non-direct children, skipping both identity checks or either check individually,
omitting ECHILD, removing the deadline or pass limit, and restoring the ancestry
join. The behavioral probes do not use the full-file hash pin as their oracle.

Five fresh sequential invocations of the parallel queue passed all 21 tasks
on the same Linux sandbox/toolchain: **519 CI tests, 639 total unittest cases**,
both offline preflights, the same single AF_UNIX sandbox skip and no reported
live descendant leaks. All tracked source hashes stayed fixed through every run;
this documentation timing insertion followed the frozen series.

| Run | CI completion (seconds) | Whole queue (seconds) | Slowest shard (seconds) |
| --- | ---: | ---: | ---: |
| 1 | 240.85 | 364.06 | 231.12 |
| 2 | 288.62 | 406.21 | 288.62 |
| 3 | 292.38 | 411.53 | 292.38 |
| 4 | 292.59 | 411.08 | 292.58 |
| 5 | 292.11 | 411.11 | 292.10 |

The runner-hardening shard was slowest in every run. The first two runs overlapped
some script/Go validation. These local timings include queue wait and final cleanup
but exclude checkout, parser installation and GitHub scheduling; actual whole-job
performance and live cancellation acceptance remain unverified.

Go build/vet and hygiene passed. Full Go tests returned the same 30 failing tests
in the same 15 packages on this candidate and an untouched clone of the imported
baseline (20 packages passed; two had no tests). Socket denials and trust-input/SSH
failures remain environment limitations, not newly demonstrated product failures
or passing acceptance. No live change or release gate is established here.

## Supported source gates (WP-9, B18/C-09)

The required Linux race command is explicitly bounded and names all six
packages; a missing package is an error. The full Go test step explicitly
sets `umask 022` before `go test -p 4 ./... -count=1`, covering these packages too;
its build and vet steps are unchanged. Limiting package parallelism to four is a
mitigation for CPU contention with the runner's job witness during the full Go
test step; its effect is not yet measured. The `go_umask` step runs the same
six packages under umask `077` without the race detector. Successful merge trust,
Go setup and OpenSSH prerequisites with full scope let that step run even when
the earlier build, vet or full test fails.

```sh
go test -race ./internal/opsmcp ./cmd/homelab-ops-mcp ./internal/responsesbridge ./cmd/responses-bridge ./internal/evalscore ./cmd/homelab-eval-score -count=1 -timeout=25m
```

**Run bounded ops, bridge and scorer race suite** is the display name for
the `race` step that runs this command. The policy pins the names and exact
command and rejects claims of retired coverage in any check name.

The historical `Go race detector (store and session runtime)` check name was
retired because the WP-9 race command never covered those packages. The old
Store/Session race scope remains deferred and unsupported; re-enabling it is
future work requiring a supported-platform decision. No successful check
represents that scope. The frozen P18 known-defect skips are untouched. Full
`go build ./...`, `go vet ./...` and `go test ./... -count=1` remain compatibility
gates whenever full testing is requested. Runner integration/race expansion requires its separate acceptance.

The Hermes `profile` step checks all six YAML templates against
closed structural contracts for required nesting, exact MCP lists and
built-in exclusions, including prohibitions on hooks, script-cron and
plugin additions. It reuses the shipped offline preflight
to verify both synthetic sites' artifact, recipe and notice hashes. The
`python_contracts` step runs tests/ci, tests/profiles, tests/provisioning and
tests/contracts plus explicit offline preflights for both sites. Python steps
share a job-local venv and `tests/requirements.txt` (`PyYAML==6.0.3`); the stdlib
CI policy checks that exact pin before installation. The runner image must
provide Python 3 with venv/pip support. Mutation tests use temporary copies
and the actual validators; `python3 tests/ci/mutation_sweep.py` additionally
mutates the admitted fields, step guards, trust clauses and result contract. Real-clone
regressions cover distinct checkout names differing by one or multiple trailing
newlines, directly and through symlinks in both directions, across all history
events and scope decisions. Mismatches must stop before consumers or scope
output; aliases of the same newline-suffixed checkout remain accepted. Mutations
remove the sentinel append or strip from each capture independently in each of
the three guards, and the policy checker must reject every variant.

These are **schema/structure and synthetic artifact checks, NOT proof of an
installed Hermes resolver or installation readiness**. The new source gates
address B18/C-09's checked-in coverage gap. The board reports green CI for the
merged gates, without establishing installed Hermes or PVE/live acceptance.
Those run receipts are not independently verified here. No pinned ShellCheck/shfmt
tool is supplied offline, so no new shell lint gate is claimed or invented.

Operator-only acceptance remains open:

- [ ] Authorized exact-commit CI run, required-check enforcement and the runner
  isolation/admission checklist above.
- [ ] Real Hermes launcher/dependency environment, installed tool resolver and
  every served home's hook, script/no_agent cron and plugin inventory.
- [ ] Clean disposable installation and repeated-install convergence with real
  pinned artifacts; synthetic two-site fixtures do not establish this.
- [ ] Authorized PVE/forced-command enforcement, isolation and lifecycle
  acceptance. No live service or guest is contacted by these offline gates.
