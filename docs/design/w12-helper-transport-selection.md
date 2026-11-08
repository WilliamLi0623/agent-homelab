# W12 helper: what it takes to run a read-only `observe` (analysis and proposal)

**Status: analysis and proposal, documentation only.** It changes nothing and
authorizes no installation or run. It scopes the S0-L cell A05 (a real
read-only `observe` refusal by the candidate helper, named in design section 6
for the isolated rehearsal guest) and separates what can be shown now from what
needs new, reviewed source.

## Facts in the merged helper (`tools/enroll/homelab-worker-enroll`)

- The command transports are unset: `PCT_PATH = None`, `PVESH_PATH = None`.
- The live subcommands are `observe`, `enroll`, `verify`, `destroy-key` and
  `prepare`. `destroy-key` has a local path for a clean retired slot that never
  reached PVE: it bypasses the transport and removes the local key, so the
  unset transport does not make every live subcommand inert.
- `mint` enforces the policy worker range (and the denylist), so the rehearsal
  guest, outside that range, cannot get a slot. There is no rehearsal bypass and
  none may be added.
- `observe` requires a slot in state `bound`, reached through `mint`, `render`
  and `bind`; a freshly minted slot refuses with a transition error before any
  transport use.
- The identity reads accept only the exact fake census/config/status schemas of
  the test executables; the code states that production transport awaits a
  reviewed real adapter, and it does not claim PVE provides a `boot_id`. The
  README lists reviewed real schemas and a read-only boot-ID adapter as
  prerequisites to enabling any real transport.

## Option 1: a refusal-only probe without a transport (preferred first step)

A05's criterion is that the candidate refuses an `observe` aimed at the
rehearsal guest before any event. The guard that does this does not need PVE:
`observe --vmid <rehearsal-vmid>` is compared with the slot's minted VMID and
the policy range. The first work item is an **offline test** that establishes
the exact order of checks in the dispatch (which refusal a call aimed at an
out-of-range VMID reaches, and whether it precedes transport selection). If the
order lets the identity or range refusal come first, A05 can be shown with the
original target by: minting, rendering and binding a slot for an in-range VMID
(local effects only), running `observe` against the rehearsal VMID, and recording
the fixed refusal category plus an unchanged-events readback. The record must
distinguish this refusal from a transport, schema or transition refusal. If the
order does not allow it, the helper's check order is a finding for the owner; the
range check and the worker range must not be weakened to obtain a pass. An
in-range absent-VMID check may be recorded only as additional evidence, not as a
replacement for A05's criterion; changing the criterion needs an explicit owner
decision.

## Option 2: a real read-only `observe` (a separate, larger design)

Needed before any real transport is selected:

1. **Dispatch allowlist.** A compiled set of live subcommands, checked before
   live dispatch, local input and effect handling and event publication, with
   only `observe` in it. Tests must cover otherwise-valid lifecycle states, in
   particular clean retired pre-create slots (the local `destroy-key` path), and
   prove unchanged keys and events for every disabled command with the
   transports both selected and unset.
2. **Real schema adapter** for the census, config and status reads, reviewed
   against the pinned PVE version, and a **read-only boot-ID adapter** with a
   documented source. No boot identity may be invented from uptime and no live
   schema compatibility claimed from fake-executable tests.
3. **Transport pins** as reviewed absolute paths, checked for root ownership,
   mode and canonical non-symlink spelling by the helper's existing file-handling
   rules; no argv, environment or policy override; a new digest sheet.
4. Two independent reviews of that source change, and the owner's exact
   confirmation for installing the helper at its pinned location and for each
   read-only run.

## Gates and open points

Nothing here enables a mutating subcommand, uses the restricted token, or makes
A05 or S0-R accepted. Open for the owner: whether the first read-only transport
would run the host's own `pvesh` as root or the new restricted identity; the
token's refused pool read is not an `observe` call, so which reads `observe`
needs from the token is unmeasured and owner-pending.
