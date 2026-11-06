# Worker enrollment custody (W12 G1/G2/G3, source only)

The helper uses Python's standard library. Run a reviewed, pinned revision with
`python3 -I`. This revision is tested only against temporary fake executables;
it installs nothing and authorizes no enrollment, token use or live operation.
The production `PCT_PATH` and `PVESH_PATH` are deliberately unset. There is no
argv, environment, PATH-search or rehearsal override: tests inject absolute
executable paths in memory. Real PVE transport is disabled.

The design's **S0-R merge gate for the helper (G2/G3) remains OPEN**. The
stdin/EOF forwarding and secret logging checks must pass before merge or live
use. This source-only candidate does not close that gate. The real `pct set`
task behavior, host and guest subreapers, secret readback, and SSH activation model also require S0-R
rehearsal. No token is read or used; tags and description are never edited.

Commands accept an exact flag set in any order. Duplicate, extra, positional
and `--flag=value` arguments refuse before store IO. Refusals exit 2 and print
only `refused <fixed-category>`. Completed invocations exit 0 and print a state;
a reported `state=held` is a failed effect, never permission to continue.
`reconcile` does not exist.

| Command | Arguments | Result |
| --- | --- | --- |
| `mint` | `--vmid V --host H` | New generation and local Ed25519 host keypair |
| `render` | `--serials S[,S2] --out DIR` | Public trust artifacts, `rendered` events |
| `bind` | `--serial S --bundle-digest D --check-config-receipt R` | Owner's local binding record |
| `observe` | `--serial S --vmid V --create-key K` | Read-only identity checks, boot pin, `created` |
| `enroll` | `--serial S --vmid V` | Exactly one next step E1a–E3a |
| `verify` | `--serial S --vmid V` | Read-only helper E4 checks, `verified` or `held` |
| `record-probe` | `--serial S --receipt R` | Owner's E5 record, `probed` or `held` |
| `prepare` | `--serial S --vmid V --base SHA --branch B --bundle F --objective O` | One next substep P1–P3; `preparing`, then `prepared`, or `held` |
| `record-consumed` | `--serial S --run-alias A` | Local start-run readback reference |
| `retire` | `--serial S --reason R` | Append retirement; preserve history |
| `destroy-key` | `--serial S` | Separate owner-confirmed key-removal effect |
| `status` | `--serial S` | Read-only folded state and boolean flags |
| `self-check` | `--digest-sheet FILE` | Read-only helper, policy and interpreter pin checks |

## Deployment pins and local files

`ENROLL_ROOT`, `HELPER_PATH`, `POLICY_PATH`, and any eventual command paths are
reviewed source pins. The executing helper must be at `HELPER_PATH`. There are
no deployment overrides. A source change requires a new reviewed digest sheet.
The [runtime-pin procedure](../../docs/provisioning/enroll-digest-sheet.md)
remains the pin; no prerequisite-manifest readiness is claimed.

The owner separately provisions the custody root, `slots`, and an empty `.lock`:
directories root:root `0700`, lock and policy root:root `0600`, helper root:root
`0700`. Every ancestor must be root-owned, without group/other write or special
mode bits. The checkout is not a custody root. The example policy contains only
synthetic documentation values and is not an installed policy.

A slot has its minted `host-key`, immutable `events`, and two owner-supplied
inputs: `authorized-key` (one `restrict ssh-ed25519 <base64>` line) and
`harness-credential` (strict env format, the compiled Codex names
`OPENAI_API_KEY` and/or `CODEX_API_KEY`). Both inputs are root:root `0600`,
read through FH-3 with bounds 1 KiB and 16 KiB. This helper supplies no command
for importing credentials. Public key, authorized-key, and pin payloads are
validated; the guest also validates private-key envelopes before publication.
Env payload preflight follows the guest's literal ASCII grammar, including
its optional final LF and refusal of comments and leading/trailing whitespace.
The helper and executable fake are checked against the Go parser's shared
byte corpus; malformed description encodings return a fixed refusal before intent.
Secret input bytes travel only on child stdin, never argv, environment, events,
output, exception messages, digests or length fields in records.

The closed policy pins worker range 3000–3899, the protected denylist, pool,
tags, attempt limit 1, bridge, IPv4 block, gateway, firewall group, node,
VM101 host, worker-tools path and run account. Unknown fields, duplicate keys,
wrong types and policy exceptions refuse. Slot addresses exclude network,
broadcast, gateway and VM101. Serials are 32 lowercase hex digits; digests are
64. Create keys follow the existing ops card grammar with `:attempt:1:create`.
A run alias is `[a-z][a-z0-9-]{0,63}`; retirement reasons are bounded sanitized
printable text. Bind/probe receipts are owner assertions, not authenticated
receipts or evidence that a probe ran.

`render` publishes `worker-hosts.json`, `known_hosts`, and `SSH_HOSTS` into a new
canonical direct child of the root, with a bounded identifier name. It records
SHA-256 of the filename-sorted concatenation of length-prefixed filenames and
contents. Private material is excluded. Offline key generation uses OS entropy,
RFC 8032 integer arithmetic and an OpenSSH envelope. Python arithmetic is not
constant time; this is not a signing service. Existing independent RFC vectors
and OpenSSH key derivation tests remain.

## Effects and completion

`observe` uses read-only `pvesh get` calls. It validates range/denylist, exact
VMID, running LXC, pool, node, worker/card tags, the ops description's Key and
Binding, and the boot ID. Every subsequent guest-associated effect rechecks
these facts and requires that same boot ID before writing intent. No alternate
create key, new effect label, or retry can escape a held history.

`prepare` admits only `probed` or `preparing` slots with every earlier effect
succeeded. Each invocation rechecks identity and the pinned boot ID. Before any
intent, both input paths are canonical, traversed under FH-1–3 and read through
one checked descriptor: root:root `0600`, regular, one link, unchanged metadata,
no symlinks. The bundle is at most 64 MiB with a v2/v3 Git bundle header; the
objective is nonempty UTF-8, at most 16 KiB, without NUL. Base is 40 or 64
lowercase hexadecimal digits; branch uses the exact run-agent `output.go`
grammar, with a test that checks drift against that source. Invalid input or
state refuses before an event. A different bundle after P1, or changed base or
branch after P2, also refuses before intent.

P1 sends `pct exec <V> -- <worker-tools> install workload-bundle --bundle-effect <id>`
as root, using the P1 intent's effect id (`<serial>-P1`) to publish
`inbox/<id>.bundle`. The id must match the worker-tools grammar
`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$` before any event is written; a test checks
drift against the Go source. P2 sends `prepare worktree` through
`runuser -u <run-account> --`, with `--bundle-effect <id> --base <sha> --branch <ref>`.
Its bundle id comes from the recorded P1 intent; a different id refuses before
any event. Its `worktree` frame has length zero. P3 sends `prepare
objective` through the same account boundary. Bundle and objective bytes travel
only on stdin; their digests and lengths may appear in intent, but objective
content never appears in events or helper output. Worker-tools and run-account
come from the pinned policy. Root never opens the worker's worktree.

Every substep uses the same H/G exhaustion and separate readback discipline.
P1 reads back with `check workload-bundle --bundle-effect <id>` using the same
P1 intent id, and checks exact root:root `0644` file metadata, length and digest.
P2 requires the guest's canonical-worktree, HEAD-match, branch-match, clean and
hooks-absent attestations. P3 compares objective length/digest with the helper's
own bytes and requires untracked/excluded/clean attestations. The `check`
frames all have length zero. Only P3 success produces
`prepared`; failures, missing evidence or an interrupted intent hold the slot.
No preparation invocation starts a run or removes the D9 sticky block.

E1a rebuilds current `net0`, preserving name, bridge, MAC and type, and changing
only policy/slot-derived ip, gw and firewall. Unknown or duplicate keys refuse.
E1b creates the sole firewall group rule; E1c enables guest firewall options.
Their separate typed readbacks require exact values, including integer enable
fields (booleans refuse), and no pending net0 change. An E1a UPID must come
from that submission's output and is retained in the exited event; only that
task's `stopped`/`OK` status is
accepted. Empty output models inline completion. No task listing is used.
Whether real `pct set` behaves this way remains OPEN.

E2a–E2e install host-key, host-key-pub, authorized-key, run-agent-pins and
harness-credential. E3a installs the zero-payload `sshd-activate` control kind.
Every `pct exec` uses the fixed worker-tools command and one stdin frame:
`HWT1 <kind> <canonical-length>`, a single LF, exact bytes, then EOF. Bounds,
kind matching, truncation, excess bytes and zero-payload controls follow design
5.3. Secret checks reread the expected bytes under FH-3 and send them in a new
frame. Other checks send zero bytes and compare exact non-secret digest and
file metadata. No check repairs a destination.

Before spawning any child the helper enables `PR_SET_CHILD_SUBREAPER` through
ctypes, refusing unsupported platforms, ignored/custom SIGCHLD, unavailable
`/proc`, and multithreaded execution. It runs one child at a time with fixed
`PATH`, `LANG` and `LC_CTYPE`, closed inherited descriptors, no shell and bounded
in-memory output. After direct-child exit, two consecutive kernel ECHILD
results, each preceded by a fresh empty direct-child census, are required.
A census, empty process group or lock is never completion proof. A delayed
setsid/double-fork descendant keeps the host boundary open. After the deadline,
H is `not-exhausted`; the slot is held and no readback starts. The helper does
not kill escaped work to manufacture success.

Each effect publishes fsynced `intent`, then submits once, records `exited`
(status, H, G/D and a validated value-free provisioner result), performs a
separate read-only readback only after the boundary holds, and writes
`settled`. Success requires exit 0, H exhaustion, guest exhaustion for every
pct exec, terminal delegate evidence when applicable, and matching exhausted
readback. Every other fully observed outcome fails. Death or reboot after an
intent leaves an interrupted effect. Both fold to `held`; only retirement is
available afterward. Key removal follows the same successor rule and cannot
delete a held or failed-history key, even after retirement. A clean retired
pre-create slot needs no guest observation; observed slots retain their boot
pin. Removal revalidates FH, unlinks the key, fsyncs its directory and reads
back absence. Key destruction always requires separate exact owner approval.

`verify` compares the minted key, description Binding fingerprint and installed
public-key digest; checks both secret payloads, authorized key, pins and the
E3a typed predicates. The service must be loaded/enabled, active/running,
successful, job-free, with a nonzero integer MainPID. The socket must be
masked/inactive/job-free; MainPID is never accepted on the socket. Worker-tools
does not report listener binding or foreign listeners. Listener binding stays
an E4/I7 evidence item outside the guest result protocol. The owner/verifier must
independently prove I7's effective `sshd -T` and listener-to-policy
binding, E5 authentication, and firewall enforcement. Helper checks alone do
not establish those live facts or remove the D9 create-to-start sticky block.

## Worker result protocol and remaining integration gates

The fakes model closed JSON for cluster resources (`vmid`, `type`, `node`,
`pool`, `status`), config (`tags`, `description`, `net0`), current status
(`status`, `boot_id`), pending config, firewall rules/options, and task status.
The description uses the existing ops `recordMetadata`/`WorkerBinding` field
names. Duplicate or unexpected fields and types refuse without echoing values.
This is an explicit fixture contract: **PVE boot-ID availability and its actual
JSON schemas are not established here**. A real read-only boot-ID adapter and
reviewed schema compatibility are prerequisites to enabling real transport.
No uptime sample is substituted for a boot ID.

The shipped Go worker-tools implements SSH activation and preparation. The
helper and executable fakes consume its real text protocol, checked against
the S0-R rehearsal literals and format strings extracted from the Go source.
Every result is exactly one LF-terminated line, with single spaces and the
fields in the order shown. Missing, extra, duplicate or reordered fields,
changed predicate values, CRLF, trailing text and multiple lines fail closed.

`install sshd-activate` and `check sshd-activate` both return:

```text
ok service_load=loaded service_file=enabled service_active=active service_sub=running service_result=success service_job=false service_main_pid=<positive-decimal> socket_load=masked socket_active=inactive socket_job=false
```

The PID must be a positive canonical decimal integer. There is no listener
field; E4/I7 listener evidence remains separate. `prepare worktree` and
`check worktree` both return:

```text
ok canonical=true head_match=true branch_match=true clean=true hooks_absent=true
```

`prepare objective` and `check objective` both return:

```text
ok sha256=<64-lowercase-hex> length=<decimal> untracked=true excluded=true clean=true
```

Both objective results must match the helper's own SHA-256 and byte length.
No result returns objective content. Secret file installation still returns
`ok stored`, and secret checks return `match` or `mismatch`. Non-secret file
installation returns `ok <sha256>` and its check returns
`ok uid=0 gid=0 mode=0644 nlink=1 size=<decimal> sha256=<64-lowercase-hex>`.
The closed `refused <category>` vocabulary is derived from the worker Go
source, with a drift test; every refusal fails the effect even at exit 0.
Unknown output supplies no guest-exhaustion evidence. Normalized exited events
retain `ok sshd-activate`, `ok worktree`, or `ok <sha256>` for these successes;
raw predicate lines are not persisted.

The fake validates account/argv/frame shape and models these results; it does
not run Git or prove guest filesystem canonicalization, safe objective
publication, the fixed Git environment or guest subreaper behavior. The guest
tool requires the per-effect bundle id for both P1 commands and for P2.
Recognized provisioner output attests G by that tool's contract; it does not
prove installed-tool compatibility or an actual guest subreaper. The R4-B1
frame/account checks and S0-R live gates remain OPEN here.

FH traversal, one-handle before/after metadata checks, `O_EXCL|O_NOFOLLOW`
staging, owner/mode before writing, file fsync, `renameat2(RENAME_NOREPLACE)`
and directory fsync remain in use. No replacement or retry fallback exists.
Stages and partial operations remain evidence. Events are closed, bounded,
contiguous and digest-pinned; the normalized provisioner field extends the
G1 exited schema while retained G1 records remain readable. The accepted FH-3
same-metadata rewrite limitation remains. Power-loss durability, real target
runtime pins, renameat2 support, account mapping and all S0-R live gates remain
unverified. Source/fake tests close no W12 live acceptance cell.

The fake tests cover the composed G2→G3 path, each preparation substep's four
outcome classes, escaped descendants, lost completion/readback evidence,
digest and typed-field mismatches, guest-side frame refusals and held-slot
successor refusals. They prove helper behavior against executables, not real
PVE stdin/logging, guest Git behavior or installed-runtime readiness.

The tests stay in the already registered `test_dual_site_cli` module, so neither
the launcher inventory nor its hash pin changes:

```sh
python3 -B -m unittest tests.provisioning.test_dual_site_cli.EnrollPrepareContracts
python3 -B -m unittest discover -s tests/provisioning -p test_dual_site_cli.py -k Enroll
python3 -B -m unittest discover -s tests/provisioning
bash scripts/test-check-scripts.sh
python3 scripts/check-ci-runner-policy.py .github/workflows/ci.yml
```
