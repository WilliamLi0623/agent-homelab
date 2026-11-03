# Worker template sanitation (W12 PR-F2)

This is source, documentation and synthetic tests only. No template is built,
installed, booted or enrolled by this package. An offline pass is evidence about
the supplied files, not installation readiness or W12 acceptance. The
[W12 design](../design/w12-custody-enrollment.md) sections 4.2, 4.7, 5.3 and 6
remain authoritative; D14 requires the owner's isolated S0-R rehearsal and D15
still leaves the worker-tools and helper artifacts pending.

The [reviewed sshd skeleton](../../deploy/worker/sshd_config.d/10-homelab-worker.conf.example)
has only two placeholders: `<run-account>` and `<worker-tools>`. The latter is
an absolute path ending in `homelab-worker-tools`; its ancestry must consist of
real directories. The skeleton's single authorization destination is
`/etc/homelab-worker/authorized_keys`, compiled into this checker. It must agree
with PR-F1's compiled `authorized-key` destination before any template can be
accepted; PR-F1's implementation is absent from this source baseline. The
binding cannot change that destination or any directive. The checker pins the
reviewed skeleton's SHA-256 before substituting the two literal values.

Mask expectations are data in the skeleton comments, not install commands:

| Unit | Sanitary template state | Enrollment state |
| --- | --- | --- |
| `ssh.socket` | `/etc/systemd/system/ssh.socket` is a root-owned symlink with literal target `/dev/null`; no `*.wants`, `*.requires` or `*.upholds` directory references it. | Remains masked permanently. |
| `ssh.service` | `/etc/systemd/system/ssh.service` is a root-owned symlink with literal target `/dev/null`. | Remains masked until E3a, which uses service activation only. |

The checker never unmasks, enables or starts either unit. Offline links do not
prove the runtime unit states, a stopped listener, or the section 5.3 delegated
completion predicates. E3a must establish those independently.

## Inputs and read-only use

Run the stdlib-only [checker](../../tools/provisioning/check_worker_template.py)
with Python 3.9 or newer on Linux. There are no dependencies, downloads, ambient
configuration, guest connections, subprocesses, environment lookups or apply mode.
Supply all three inputs explicitly, outside the repository:

1. An already unpacked, quiescent template rootfs directory, preserving numeric
   ownership, modes and symlink text. Obtain it from the owner-selected artifact
   using a separately reviewed safe extraction procedure; this checker does not
   unpack archives or mount images. Do not supply a live rootfs, `/`, a tree with
   mounted subtrees, or a tree concurrently modified by another process. A
   read-only snapshot is preferable. Ordinary extraction as the checking user
   loses root ownership and will correctly fail. Permission to read a snapshot
   does not authorize building or changing a guest.
2. A private JSON binding file, stored outside source with restrictive
   permissions (for example `0600`). This is a closed revision-1 object; unknown
   or missing fields/placeholders, duplicate keys, non-finite numbers and unsafe
   values refuse. The example below is entirely synthetic. Replace its two
   values only in the owner's private file; no credential belongs in it.
3. A captured, complete `sshd -T` stdout file from the pinned sshd and the
   intended configuration, evaluated with the bound run account's connection
   context. The owner collects this as a read-only configuration inspection on
   the isolated S0-R guest, under that rehearsal's authorization. For example,
   the command shape is `'<pinned-sshd>' -T -f '<intended-sshd-config>' -C
   'user=<run-account>,host=example.invalid,addr=192.0.2.1'`. Use the actual
   deployment context privately; `-C` is essential for the `Match User`
   `ForceCommand`. Preserve stdout without filtering, and verify that the
   command succeeded. Do not run the binary in an untrusted unpacked tree,
   start sshd, generate template host keys, or change units to obtain this input.
   How the pinned version inspects a sanitized template without host keys is
   part of S0-R; use only the rehearsal's separately authorized synthetic inputs.

```json
{
  "schema_version": 1,
  "placeholders": {
    "<run-account>": "synthetic-run",
    "<worker-tools>": "/opt/synthetic/bin/homelab-worker-tools"
  }
}
```

```sh
python3 -B tools/provisioning/check_worker_template.py \
  --rootfs '<unpacked-template-rootfs>' \
  --binding '<private-binding-file>' \
  --sshd-capture '<captured-sshd-T-stdout>'
```

Paths must use their literal canonical spelling, with no symlink components,
`..`, `.`, repeated separators, trailing separator or control characters.
Relative paths are accepted without implicit home expansion. The checker opens
every supplied path component with `O_DIRECTORY|O_NOFOLLOW|O_CLOEXEC`, and file
leaves with `O_NOFOLLOW|O_NONBLOCK|O_CLOEXEC`. It checks and reads the same
descriptor, refusing non-regular or multiply linked files, special mode bits,
overlarge inputs, and changes visible in device, inode, size, mode, uid, gid,
link count, mtime or ctime. Every text input, including the drop-in and passwd,
is bounded at 1 MiB. The tool binary is inspected only for metadata; it is not
read, hashed or executed and is not subject to the text size limit.
Unrelated external ancestor metadata changes (for example sibling creation
under the temporary directory) do not invalidate evidence held by descriptor.

The tree is untrusted data. The census uses descriptor-relative no-follow
traversal, checks directory and entry metadata for changes, and refuses more
than 200,000 entries, more than 128 directory levels, unreadable directories,
or traversal onto another device. Ordinary unrelated symlinks are opaque
leaves; they never authorize traversal outside the rootfs. Entries named
`*.wants`, `*.requires` or `*.upholds` must be physical directories; symlinks
refuse because their contents cannot be inspected safely. Masks and dependency
link targets are read as link text only; `/dev/null` is never opened.
These metadata checks do not establish an atomic snapshot or protect against
every same-timestamp rewrite or mount alias; the owner must supply immutable,
unmounted offline evidence.

## Checked policy and output

The checker requires all of the following:

- Exact drop-in bytes at
  `/etc/ssh/sshd_config.d/10-homelab-worker.conf`, including the final
  `Match User` and `ForceCommand <worker-tools> exec`. The file is root-owned,
  singly linked and `0644`, with root-owned ancestry that has no group/other
  write permission or special mode bits. Even one extra directive refuses.
- Both masks described above. The census checks every physical `*.wants`,
  `*.requires` and `*.upholds` directory in the supplied tree for an entry named
  `ssh.socket` or a symlink whose target basename is `ssh.socket`, including
  aliases. All three use the existing `socket_wants` refusal category. The stock
  Ubuntu 24.04 image ships `/etc/systemd/system/ssh.service.requires/ssh.socket`;
  the template recipe must remove this link so that the permanently masked
  socket does not prevent service-only activation at E3a.
- No entry of any type named `/etc/ssh/ssh_host_*`, no `authorized_keys` or
  `authorized_keys2` anywhere under the run home, and no entry at the compiled
  authorization destination. No `credential.env` or `pins.env` under
  `/etc/homelab-worker`, and no `/etc/ssh/sshrc`. Forbidden contents are never
  opened, returned or hashed.
- A regular, singly linked, root-owned worker-tools file with exact mode
  `0755`, under root-owned directories without group/other write permission
  or special mode bits. Symlinked tools or ancestry refuse.
- A single non-root run account in the root-owned `0644` `/etc/passwd`, with
  canonical absolute home and shell `/bin/sh`; the home and its ancestry are
  root-owned directories without group/other write permission or special
  mode bits, and the home has no entries.
- The effective capture contains exactly one of every required policy keyword,
  with the values in the skeleton (including the bound `forcecommand`). This
  covers publickey-only authentication, explicit disabling of password,
  keyboard-interactive, hostbased, GSSAPI and Kerberos authentication, empty
  passwords and PAM, the single authorization path, disabled alternative key
  and principal sources, environment/rc restrictions, and all TTY, forwarding,
  tunnel, authentication-info and strict-mode requirements.

The capture parser accepts only lowercase keyword lines, one space followed by
the value, printable ASCII and LF termination. `acceptenv` and `setenv` are
forbidden, including values that purport to mean empty. Policy values must match
exactly. A finite optional keyword/shape table in the checker accommodates
unrelated fields in a complete capture; only `hostkey`, `listenaddress` and
`subsystem` can repeat, with distinct rows. Optional values are syntactically
checked but do not establish additional policy. Unknown keywords, missing
values, duplicate singleton keys, unexpected whitespace, control bytes or
malformed lines refuse. New pinned-version shapes need source review; do not
filter unknown lines out to obtain a pass.

Output is one deterministic JSON line, always with alias `WORKER-TEMPLATE-A`,
a boolean `ok` and zero or one fixed `categories`. It never includes input
values, names, paths, digests, sizes, exception details, timestamps or host
inventory. There is no stderr diagnostic or traceback from handled errors.

| Exit | Meaning |
| --- | --- |
| 0 | All offline checks passed for the supplied evidence. |
| 1 | Refused evidence, policy mismatch, unsupported platform, or internal failure. |
| 2 | Invalid CLI usage (including missing, repeated or unknown options). |

Categories are `usage`, `unsupported_platform`, `input_file`, `input_size`,
`input_changed`, `binding`, `skeleton`, `tree_file`, `tree_changed`, `tree_limit`,
`socket_mask`, `service_mask`, `socket_wants`, `host_key`, `authorized_keys`,
`credential`, `tools`, `account`, `home`, `sshrc`, `dropin`, `capture_shape`,
`capture_policy` and `internal`. Only the first observed refusal is reported;
there is no repair or retry.

## OPEN acceptance and limits

Only the owner's S0-R rehearsal with the pinned artifacts can establish:

- The exact supported sshd keyword names, emitted values and complete capture
  shapes; recognition of every restrictive directive; configuration inspection
  while the template has no host keys.
- Drop-in include order and first-value behavior, the intended configuration
  and startup arguments, and the actual listener's binding to that sshd and
  policy. A supplied capture can be stale, fabricated or from another context.
- Whether masking fully makes Ubuntu's default socket activation inert;
  service-only activation and all of section 5.3's Service/Socket/job/listener
  predicates, including failure cases. Offline mask links alone prove none of
  those runtime facts.
- Agreement with PR-F1's compiled authorization destination, worker-tools
  runtime/artifact pins, static linkage, environment construction and
  `execveat`; actual uid mapping and root-owned ancestry after deployment.

This tool does not inspect binary authenticity, dependencies, package versions,
ACLs, xattrs, capabilities, NSS beyond passwd, all possible credential locations,
mount topology, other sshd configuration contents or alternate unit load paths.
It does not prove isolation, authenticated tool use, firewall enforcement,
custody, reboot/recovery behavior or clean-guest acceptance. Standard and large
template artifact entries remain unresolved under the
[prerequisite contract](prerequisites.md) and
[reproducible binary recipe](reproducible-binaries.md). No live action,
production fence opening, installation or publication is authorized here.
