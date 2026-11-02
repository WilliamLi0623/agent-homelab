# homelab-worker-tools (W12 F1a/F1b, source only)

The static guest boundary receives enrollment bytes on stdin and starts the
verified run-agent from an sshd forced command. Nothing in this slice installs
the tool, provisions a template, updates a manifest or sudoers, or performs a
live operation. Destinations, owners, implementations and deadlines are compiled
policy; no path argument is accepted. The sole inherited
application input is `SSH_ORIGINAL_COMMAND` for `exec`.

Accepted commands are `exec`, `install <file-kind|sshd-activate>`,
`prepare <worktree|objective>` and `check <kind>`. Invalid arguments exit 2
with `refused arguments`. Worktree prepare/check require exactly
`--bundle-effect <id> --base <sha> --branch <ref>` in that order.
`install workload-bundle` and `check workload-bundle` require exactly
`--bundle-effect <id>`. Missing, malformed or extra arguments are refused
before any I/O. No other operation accepts additional arguments. The closed kinds are:

| Kind | Destination | Owner / mode | Bound |
| --- | --- | --- | --- |
| host-key (secret) | `/etc/ssh/ssh_host_ed25519_key` | root:root 0600 | 4 KiB |
| host-key-pub | `/etc/ssh/ssh_host_ed25519_key.pub` | root:root 0644 | 1 KiB |
| authorized-key | `/etc/homelab-worker/authorized_keys` | root:root 0644 | 1 KiB |
| run-agent-pins | `/etc/homelab-worker/pins.env` | root:root 0644 | 4 KiB |
| harness-credential (secret) | `/etc/homelab-worker/credential.env` | root:4992 0640 | 16 KiB |
| workload-bundle | `/var/lib/homelab-worker/inbox/<effect-id>.bundle` | root:root 0644 | 64 MiB |
| sshd-activate | service-only systemd activation | root | 0 |
| worktree | `/var/lib/homelab-worker/worktrees/worktree` | 4992:4992 | 0 |
| objective | `.homelab-objective` inside that worktree | 4992:4992 0600 | 16 KiB |

P1 publishes the bundle at the inbox filename derived only from the validated
effect ID. Its check reads that same path under FH-3 and reports metadata and
SHA-256. P2 consumes that bundle using the same `--bundle-effect <id>`.
Parent directories must already exist with trusted FH-1 ancestry.

Every install/prepare/check reads exactly one frame: `HWT1 <kind> <length>` followed
by a single LF, exactly that many payload bytes, then EOF. The header is at
most 64 bytes including LF. Length is canonical unsigned decimal with no
leading zeros except `0`. The kind must equal argv and remain within its
bound. CR, other control bytes, truncation, extra bytes and an incomplete
frame after 30 seconds return `refused input`. The control kinds require zero
bytes. Objective prepare accepts at most 16 KiB; objective check requires zero bytes.

Installs validate in memory before touching destinations. Private keys require
an unencrypted Ed25519 OpenSSH envelope; public keys are canonical Ed25519
wire keys without comments; authorized keys additionally require exactly
`restrict`. Pins use the strict env parser and validate host syntax and a
canonical worker ID in 3000–3899. As with the run-agent pins, these are supplied
identity pins: the enrollment helper must bind them to the observed guest
VMID. This command cannot independently discover or attest the platform VMID.
The compiled harness selection is codex: credential files contain one or both
of `OPENAI_API_KEY` and `CODEX_API_KEY`, each exactly once. Other names are
refused. Bundle validation checks the v2/v3 header and bound; it does not prove
that Git can consume the bundle.

Publication uses trusted descriptor traversal, `.stage-<kind>` with
`O_EXCL|O_NOFOLLOW`, initial mode 0600, process umask 077, final ownership and
mode before writing, file fsync, `renameat2(RENAME_NOREPLACE)`, directory
fsync and FH-3 readback. Existing destinations and interrupted stages are
refused. The provisioner lock serializes publications across effect IDs, so
the shared `.stage-workload-bundle` name cannot race another install.
Ordinary errors clean only the unpublished stage created by that
invocation; an interrupted process leaves its stage intact. A post-rename
failure returns refusal without undo or retry: the helper must hold the slot.

Install/prepare/check first become a child subreaper, before process preparation
or input. File operations start no child programs. F1b starts only the compiled
absolute `/usr/bin/systemctl` and `/usr/bin/git` paths, with no inherited envp,
a bounded stdout sink, discarded stderr, a 15-second direct-child timeout and
a bounded pipe wait. Each child must exhaust before another child or readback
starts. Before emitting any operation result, the tool
reaps until two consecutive `ECHILD` passes, with a fixed five-second bound.
Otherwise it emits `not-exhausted` and exits 1. The fixed root-owned 0600
`/etc/homelab-worker/provisioner.lock` uses nonblocking flock for mutual
exclusion only. Install may create it after frame validation; check requires
it already present and never creates or repairs it. Acquiring it after a
process exits cannot change that process's result.

Results are one line:

- Install: `ok <sha256>` for non-secret bytes, `ok stored` for secrets.
- Non-secret check: a zero-byte frame yields
  `ok uid=<decimal> gid=<decimal> mode=<octal> nlink=<decimal> size=<decimal> sha256=<hex>`.
- Secret check: expected bytes in the frame yield exactly `match` (exit 0)
  or `mismatch` (exit 1). No content validation of expected bytes substitutes
  for comparison. No secret, digest or length is emitted.
- Refusals: `refused input`, `refused destination`, `refused identity`,
  `refused process`, `refused privilege`, `refused exec` or `refused kind`
  (exit 1); F1b also uses `refused child`, `refused predicate`,
  `refused bundle`, `refused repository`,
  `refused worktree` and `refused objective`; incomplete child exhaustion overrides the result.

Every check is read-only. FH-2/FH-3 refuse missing, inaccessible, changed,
wrong-type, wrong-owner/mode or multiply linked destinations. Read-only
filesystem access can update atime; check never writes content or metadata.

The compiled run identity is UID/GID 4992, distinct from the ops service's 4991.
S0-R measured stock Ubuntu 24.04 collisions with `systemd-resolve` at UID/GID
992 and `crontab` at GID 991. The new IDs avoid the stock system range and the
default first-user ID while fitting within a 16-bit unprivileged-container map.
Installation must still verify that the numeric identity belongs exclusively
to the dedicated run account. A different identity requires a reviewed source
build; there is no runtime override or account lookup.

`exec` requires the compiled run identity UID/GID 4992. It reads pins and
credentials through FH-1..4, keeps a verified descriptor for
`/usr/local/libexec/homelab-run-agent`, enables no-new-privileges, requires
empty capability sets, and calls the shared execveat interface with argv
containing only `homelab-run-agent`. The exact envp contains PATH, LANG, the
three compiled STATE/ROOTS/TMUX values, two pins, selected credentials and the
original SSH command as opaque data. Other ambient variables are absent.
The three static paths are defined in `main.go`. This build uses no fallback
to path-based execution. Unsupported platforms refuse native operations.

The source tests prove temp-tree policy and fake exec behavior on Linux,
including an isolated real orphaned setsid descendant. They do **not** prove
real root installation, power-loss durability, sshd policy/ForceCommand,
subreaper behavior in a real container PID namespace, authenticated tool use,
host-key matching, or real execveat. Real execveat and sshd ForceCommand are
accepted in S0-R; all live acceptance and publication gates remain open.


F1b activation runs `systemctl unmask ssh.service`, `enable ssh.service`, then
`start ssh.service` synchronously, without `--no-block`. It never mutates
`ssh.socket`. Install and check read separate closed `systemctl show` property
sets, capped at 4096 bytes. Missing, duplicate, unknown or malformed fields
refuse. Service evidence must be loaded, enabled, active, running, successful,
with no pending Job and a canonical nonzero MainPID. Socket evidence must be
masked and inactive with no pending Job; MainPID is never requested for it.
Success emits only those typed constant states, the numeric MainPID and boolean
job fields; no file metadata is attached to this control kind.

Rule D assigns the listener-to-policy/MainPID binding to E4/I7 and names no
in-guest listener command or readback shape. Following TASK.md, this slice does
not invent one or emit a listener boolean. The readback inventory's request
for such a boolean is not sufficient to define a protocol; the helper must
retain E4/I7 as a separate acceptance gate. A foreign listener is an E4/I7
failure, not something these unit predicates prove absent. Real systemd/sshd
activation and this listener gate remain OPEN until S0-R.

P2 and P3 require effective UID 4992, before any filesystem or child operation.
The run-owned compiled roots must already exist, with root-owned trusted
ancestors, and preparation uses a separate run-owned `.prepare.lock` there
(root's 0600 provisioner lock is inaccessible to the run account). Checks
require the existing lock and never create it. Preparation never runs as root
in production. Test-only injected identities and paths are not production
configuration inputs.

Effect IDs use `^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`, the run-agent's bounded
identifier alphabet. The design names a helper grammar without defining its
regex; the helper must use this alphabet at integration. Bases are exactly
40 or 64 lowercase hex digits. The branch regex is copied exactly from the
run-agent's unexported validator, with an AST-based test preventing drift;
Git can additionally reject invalid Git ref syntax within that alphabet.
P2 reads the named root-owned 0644 bundle with FH-1..3 and passes its retained
descriptor to Git, revalidating it after each child. It creates fresh
`repository.git`, `empty-template` and `worktree` directories under the roots.
Existing or partial preparation is refused and retained, without retry or
cleanup. Before creating the lock or preparation directories, P2 compares the
bundle header object format with the validated base width (40 digits for SHA-1,
64 for SHA-256). The single `git init` explicitly selects that format.

Git uses a new bare repository, an explicitly empty template, no system or
global config, no inherited alternates or Git environment, disabled hooks and
fsmonitor, `gc.auto=0`, `maintenance.auto=false`, and file transport only.
P2 verifies/imports the bundle and adds the requested branch at the base.
Readback checks the actual Git top-level, the linked worktree gitdir and its
forward/back links to the expected common repository. `core.worktree` must be
unset or equal to the policy worktree path. HEAD, branch and clean porcelain
status are checked with explicit `--git-dir`/`--work-tree` and
`--no-optional-locks`; redirection returns `refused worktree`. Hook directories
and alternate databases are refused. Its output consists of boolean match fields, never Git output.

P3 accepts nonempty UTF-8 without NUL. It writes `.homelab-objective` with
`O_EXCL|O_NOFOLLOW`, mode 0600, fsyncs it and the directory, and exclusively
creates the common repository's private `info/exclude` entry. That is Git's
`.git/info/exclude` facility for the linked worktree, not a tracked file.
It reads the file back through one checked handle, verifies that it is
untracked and excluded and status stays clean. Check only reads. Success
reports the objective's SHA-256 and length and boolean exclusion/cleanliness
fields. Objective content and arbitrary child output never reach stdout or
stderr. An existing objective or exclude file refuses; interrupted files
remain for the enrollment hold, never repair or replay.

Both objective operations require the existing P2 lock and apply the same
canonical worktree, repository linkage, top-level and `core.worktree` checks
as P2 readback before writing or reading the objective. Location/config probes
pin the linked gitdir while inspecting Git's own worktree view. Every later
state/objective probe explicitly binds both `--git-dir` and `--work-tree` to
that validated location; no production Git command relies on `-C` discovery
alone. A redirected objective operation returns `refused worktree`; prepare
writes neither the objective nor its exclusion, and check remains read-only.

Fresh F1b tests exercise absolute fake systemctl/git executables in temporary
directories, the fixed argv/envp, predicate failures, unsafe bundles, strict
frames, objective refusal/leak cases and read-only snapshots. An isolated
real orphan created by a systemctl stand-in proves `not-exhausted` precedes
any next command. Synthetic real-Git tests also verify SHA-1 and SHA-256 import,
branched worktree creation, objective exclusion, format mismatch refusal before
creation, and rejection of redirected working directories and linkage when Git
is available. Objective prepare/check regressions use a dirty policy worktree
and a clean redirected directory and check both refusal and unchanged trees.
These tests do not establish installed real-Git behavior on the template,
real systemd/sshd activation, container PID-namespace reaping, live listener
binding, power-loss durability or guest readiness. Those remain S0-R; the
sshd activation model is OPEN per the design. Nothing is installed or deployed.
