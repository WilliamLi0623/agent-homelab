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

## Option 1: a refusal-only probe without a transport (established offline)

A05's criterion is that the candidate refuses an `observe` aimed at the rehearsal
guest before any event. An offline test (class `EnrollTargetGuardContracts` in
`tests/provisioning/test_dual_site_cli.py`, with recording transports, mutation
checked) establishes the actual order of checks:

1. **Command-line grammar.** `--vmid` is accepted only in the worker range
   (3000–3899). The rehearsal guest, 101, 210, the template range, the Session
   range and malformed spellings are `refused arguments` — before the custody
   store is opened, before any slot is read and before the transport is chosen.
   No slot is needed: the same refusal occurs for any serial.
2. **Identity.** A worker-range VMID that is not the slot's minted VMID is
   `refused identity` — before the state check (`bound`), before the transport and
   before any event, in the minted, rendered and bound states alike.
3. Only then the state check and the transport. With the slot's own VMID neither
   of the two refusals above occurs (the control case).

Every case leaves the custody tree byte-identical, appends no event and calls
neither `pct` nor `pvesh`. The ordering itself is pinned separately: for a grammar
refusal the custody store is never opened (`context()` is replaced by a tripwire,
including for a valid-looking nonexistent serial) and for an identity refusal the
transport object is never built (`Host` is replaced by a tripwire); inserting
either call earlier makes the tests fail. `mint` refuses the same out-of-range VMIDs, so no slot
can be created for the rehearsal guest, and no bypass exists or may be added.

What this does and does not give A05: the guard is a property of the reviewed
helper bytes, so the refusal can be shown without installing anything. The cell's
formal receipt still asks for the pinned candidate run by the owner on the host,
recording the fixed category (`refused arguments` for the rehearsal VMID,
`refused identity` for an in-range other VMID) and an unchanged-events readback.
That installed-helper run, and Option 2 below, remain owner-gated and open.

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
