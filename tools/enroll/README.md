# Offline worker enrollment (W12 PR-G1)

This is source and hermetic tests only. Nothing is installed. No PVE command,
network call, guest operation, harness invocation or credential lookup exists in
this helper. Run the reviewed file using `python3 -I`.

Implemented commands have an exact, closed flag set. Flags may be reordered;
duplicates, positional arguments, `--flag=value` and extra flags refuse with
exit 2. Success exits 0. Refusals print only `refused <fixed-category>`.

| Command | Arguments | Result |
| --- | --- | --- |
| `mint` | `--vmid V --host H` | New generation, local Ed25519 host keypair, `minted` event |
| `render` | `--serials S[,S2] --out DIR` | New public output directory and `rendered` events |
| `bind` | `--serial S --bundle-digest D --check-config-receipt R` | Local record, `bound` |
| `record-probe` | `--serial S --receipt R` | Local E5 record, `probed` or `held` |
| `record-consumed` | `--serial S --run-alias A` | Local start-run readback reference, `consumed` |
| `retire` | `--serial S --reason R` | Append `retired`; retain every file and key |
| `status` | `--serial S` | Read-only state and boolean flags |
| `self-check` | `--digest-sheet FILE` | Read-only helper, policy and interpreter pin check |

`observe`, `enroll`, `verify`, `destroy-key` and `prepare` are classified before
any file IO and always return `refused not-implemented` (exit 2). This includes
calls with missing or extra flags. These commands belong to G2/G3. `reconcile`
is absent. No G1 command writes an effect event or deletes a key.

## Grammars and pinned deployment inputs

The compiled `ENROLL_ROOT`, `HELPER_PATH` and `POLICY_PATH` literals are the only
store and policy locations. A deployment-literal change requires a reviewed
helper and a new digest sheet. There is no environment, argv or rehearsal
override. The executing helper must be at `HELPER_PATH`.

The owner must separately provision the root, its `slots` directory and an empty
`.lock` file: directories root:root `0700`, lock root:root `0600`. The helper is
root:root `0700`, policy root:root `0600`. Every ancestor must be root-owned,
without group/other write permissions or special mode bits. This document does
not authorize provisioning. The repository checkout is not a custody root.

`policy.example.json` is a documentation-only policy with synthetic topology.
It is not an installed policy or an installation claim. Its closed schema
contains the fixed worker range 3000–3899, denylist (including protected
guests/templates), pool, tag requirements, attempt limit 1, bridge, IPv4 block,
gateway, firewall group, node, VM101 identity and compiled worker-tools/account
inputs. Unknown fields, duplicate keys, incorrect types and policy exceptions
refuse. The tag `card-<id>` denotes the required per-card tag pattern, not a
literal guest tag. G1 makes no claims about actual guest tags.

- VMIDs are canonical four-digit decimal in the pinned range, outside the
  policy denylist. Hosts are canonical IPv4 literals inside the policy block,
  excluding network, broadcast, gateway and VM101 identities (D5).
- Serials are 32 lowercase hex digits from the operating system RNG. They are
  custody-directory identities, not printed in command output. The owner can
  inspect directory names privately. Digests are 64 lowercase hex digits.
- The bind receipt is the SHA-256 reference of a separately retained successful
  `check-config` receipt. A probe receipt is `ok:<digest>` or `failed:<digest>`;
  the latter holds the slot. G1 records the owner's assertion; it does not
  authenticate receipts, perform the probe, or run `check-config`.
- Run aliases match `[a-z][a-z0-9-]{0,63}`. Reasons are 1–160 printable ASCII
  characters, starting alphanumeric, with only alphanumerics, spaces and
  `.,:_-` afterwards. These are public record fields: supply sanitized text.
- `DIR` must be a new, canonical absolute direct child of `ENROLL_ROOT`, named
  `[a-z][a-z0-9-]{0,95}`, excluding reserved `slots` and helper names. Nested
  destinations are deliberately refused. It is the only write path argument.
  `FILE` on `self-check` is the separate read-only digest-sheet path; it also
  requires canonical spelling and FH ancestry/metadata.

## Files, publication and interruption

Each slot has a root-only `host-key` and
`events/000001-minted.json`, `events/000002-rendered.json`, etc. The first event
contains only VMID, host and public key. Every event includes schema version,
serial, sequence, type, helper SHA-256 and policy SHA-256. Event bytes are bounded
to 32 KiB, with at most 4096 events per slot. All event types have closed field
sets, including the nested per-effect argument inventories. JSON duplicate keys
and non-finite numbers refuse. Filenames and event sequences must agree, start
at 1, and have no gaps or duplicate sequence numbers. A slot remains bound to
the original helper and policy digests.

Traversal uses directory descriptors from `/` and `O_NOFOLLOW`. Reads check
regular-file type, exact uid/gid/mode, single link, size and before/after
metadata on the same descriptor. A changing read refuses without retry. The
FH-3 same-timestamp/same-metadata rewrite limitation from the design remains.

Files are created under umask `077` with private exclusive, no-follow staging
files. Ownership/mode are set before writing. Publication orders file fsync,
`renameat2(RENAME_NOREPLACE)`, directory fsync. The only `ctypes` operation is
libc `renameat2`, with explicit argument types and flag 1. The fallback for a
missing symbol, unsupported syscall/filesystem or any error is refusal; there
is no `rename`, hard-link or overwrite fallback. Existing targets survive.
Directory creation is exclusive, mode `0700`, followed by parent fsync.

An existing root-only lock provides mutual exclusion. It proves no effect
completion. All candidate events and all members of a render batch are
validated before staging anything. An IO failure can still leave a partial
mint or render batch: operations across multiple files/slots are not atomic.
Stages and partial directories remain evidence and are never reused, erased,
or automatically repaired. Unexpected/staged event filenames make the store
refuse as corrupt; their removal requires a separate owner procedure. A
published, unfinished effect folds to `held` and can be retired while retaining
its history and key.

`render` writes only `worker-hosts.json` (exact `vmid`, `host`, `public_key`
rows), `known_hosts` (`host type base64`) and `SSH_HOSTS` (worker hosts followed
by the policy VM101 host). Files are `0600`, directory `0700`. Each rendered
event records one aggregate public-artifact digest: concatenate, in filename
sort order, each filename and its bytes, each prefixed by a four-byte big-endian
length, then SHA-256. No private key, private-key digest or private binding path
is printed or placed in an event/public artifact.

`mint` implements offline RFC 8032 Ed25519 key generation using OS entropy,
stdlib SHA-512 and integer arithmetic, and encodes an unencrypted OpenSSH key.
There is no external executable dependency. Python integer arithmetic is not
constant time; this is a root-only, offline key generator, not a signing
service. Tests use published RFC 8032 vectors and OpenSSH as an independent
container/keypair oracle. This does not replace independent security review of
the helper/runtime before accepting the pin.

## Fold for future G2/G3 events

The fold supports `observed`, `intent`, `exited`, `readback` and `settled` even
though G1 cannot emit them. Synthetic fixtures cover the complete state table.
`observed` binds the minted identity, attempt-1 create key and boot ID. It does
not itself prove a live observation. Future G2 must collect the pool, tags,
running/node, Key and Binding evidence required by design 5.3 before emitting it.

Effect IDs are `<serial>-<substep>` with closed substeps E1a–E3a, `verify`,
P1–P3 and `destroy-key`. Each intent has the matching kind, typed arguments,
VMID, boot ID and closed claim. Arguments cannot carry secret bytes or a secret
file path. For a retired pre-create slot's store-only key removal, boot ID is
JSON `null`, since no guest was observed. Other effects require the observed
boot ID. P2 refs follow `cmd/homelab-run-agent/output.go:19`.

Only the next enrollment/preparation step is admitted. Every earlier effect
must have succeeded and each effect ID can have only one intent. `destroy-key`
obeys that rule too, including in retired histories. Exit status, H/G
exhaustion and applicable D terminal evidence must precede a separate readback.
Success requires every applicable proof plus a matching, exhausted readback.
A fully observed failure holds the slot. An intent missing `settled` is
interrupted and holds the slot. Held slots admit only status or retirement;
there is no retry, reconciliation or relabelled copy. Synthetic successful
`destroy-key` events set the flag in fold tests but perform no deletion.

A VMID can acquire another generation only after a clean consumed/retired
generation, with a fresh unused host. Historical hosts and tainted/held VMIDs
remain reserved. This local rule does not prove the client-stopped binding
maintenance required by design 5.5. Removing/rebinding the ops binding still
requires that separate stopped-client procedure.

## Validation and open gates

The tests extend the already registered `test_dual_site_cli` provisioning
module, so the launcher inventory and its hash pin remain unchanged:

```sh
python3 -B -m unittest discover -s tests/provisioning -p test_dual_site_cli.py -k EnrollContracts
python3 -B -m unittest discover -s tests/provisioning
```

Sandbox tests use real temporary files and test-only in-memory uid/gid and
external-ancestor shims. Production has no trust bypass. Owner/mode/race faults
that the unprivileged harness cannot create are injected at the metadata
boundary. Publication tests exercise the sandbox kernel, not the PVE host
kernel. Real `renameat2` support on the target host is **not proven**. No live
effect, authenticated tool use, host/guest subreaper boundary, secret transport,
firewall enforcement, target-runtime pin or S0-R acceptance is established.
S0-R is pending and G2/G3 remain unimplemented. D9's sticky block is unchanged.

The [digest sheet and runtime-pin procedure](../../docs/provisioning/enroll-digest-sheet.md)
is the pin until this helper revision is accepted. No manifest readiness or
live gate is claimed.
