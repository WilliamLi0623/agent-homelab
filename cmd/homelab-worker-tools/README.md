# homelab-worker-tools (W12 F1a, source only)

The static guest boundary receives enrollment bytes on stdin and starts the
verified run-agent from an sshd forced command. Nothing in this slice installs
the tool, provisions a template, updates a manifest or sudoers, or performs a
live operation. No configuration, flags, environment inputs or payload can
select a destination, owner, implementation or deadline. The sole inherited
application input is `SSH_ORIGINAL_COMMAND` for `exec`.

Accepted commands are exactly `exec`, `install <kind>` and `check <kind>`.
Invalid arguments exit 2 with `refused arguments`. Valid operations have no
additional arguments. The closed kinds are:

| Kind | Fixed destination | Owner / mode | Bound |
| --- | --- | --- | --- |
| host-key (secret) | `/etc/ssh/ssh_host_ed25519_key` | root:root 0600 | 4 KiB |
| host-key-pub | `/etc/ssh/ssh_host_ed25519_key.pub` | root:root 0644 | 1 KiB |
| authorized-key | `/etc/homelab-worker/authorized_keys` | root:root 0644 | 1 KiB |
| run-agent-pins | `/etc/homelab-worker/pins.env` | root:root 0644 | 4 KiB |
| harness-credential (secret) | `/etc/homelab-worker/credential.env` | root:992 0640 | 16 KiB |
| workload-bundle | `/var/lib/homelab-worker/inbox/workload.bundle` | root:root 0644 | 64 MiB |
| sshd-activate, worktree, objective | F1b, refused here | n/a | 0, 0, 16 KiB |

The inbox has one fixed bundle slot because F1a accepts no effect-id or path
argument. F1b preparation and its effect-id mapping remain separate work.
Parent directories must already exist with trusted FH-1 ancestry.

Every install/check reads exactly one frame: `HWT1 <kind> <length>` followed
by a single LF, exactly that many payload bytes, then EOF. The header is at
most 64 bytes including LF. Length is canonical unsigned decimal with no
leading zeros except `0`. The kind must equal argv and remain within its
bound. CR, other control bytes, truncation, extra bytes and an incomplete
frame after 30 seconds return `refused input`. The control kinds require zero
bytes. Structurally valid F1b frames return `refused kind` in both commands.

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
refused. Ordinary errors clean only the unpublished stage created by that
invocation; an interrupted process leaves its stage intact. A post-rename
failure returns refusal without undo or retry: the helper must hold the slot.

Install/check first become a child subreaper, before preparation or input.
F1a starts no child programs. Before emitting any operation result, the tool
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
  (exit 1); incomplete child exhaustion overrides the result.

Every check is read-only. FH-2/FH-3 refuse missing, inaccessible, changed,
wrong-type, wrong-owner/mode or multiply linked destinations. Read-only
filesystem access can update atime; check never writes content or metadata.

`exec` requires the compiled run identity UID/GID 992. It reads pins and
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
