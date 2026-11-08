# S0-L A33 — named firewall group window (owner-run)

**Source procedure only.** Running it needs the owner's exact confirmation for
the window; this page authorizes nothing. It closes the rehearsal cell "attached
named firewall group actually enforced" (A33) that the earlier rehearsal left
partial: that round measured direct per-guest rules, not a named group. It does
not test the production worker policy (C02).

## Scope and impact — read first

The script turns on the **cluster** firewall option for the duration of the
window. That option is cluster-wide, not scoped to the rehearsal guest. The host
file written on this node (`enable: 0`) exempts only this node's host filtering.
The script therefore refuses unless all of these hold, and the owner must also
have out-of-band console access to the host before the window:

- the host is a single-node cluster (more than one node directory is a refusal);
- the firewall is disabled and the firewall directory is empty, so no other
  guest has any firewall policy that the cluster option could activate;
- the target is a non-worker guest outside the reserved ranges, carrying exactly
  the rehearsal tag, in no pool, with no network interface and tcp/22 listening;
- the isolated bridge exists, is a bridge, has no ports, no address and no route
  for the test subnet.

## What it does

[`tools/provisioning/s0l-firewall-window.sh`](../../tools/provisioning/s0l-firewall-window.sh),
run as root on the PVE host:

1. Reads every precondition and refuses on any observation it cannot read,
   before any change and before the evidence directory exists.
2. Writes a rollback script, arms a five-minute rollback timer and installs an
   exit hook that rolls back on any abnormal exit.
3. Attaches the interface, gives the bridge a documentation address and starts a
   second listener (tcp/2222) in the guest; checks that both listeners answer
   **before** the firewall is enabled.
4. Writes and reads back the host file (`enable: 0`), the cluster file (enabled,
   one group that allows only the host source on tcp/22) and the guest file
   (`policy_in: DROP`, whose only rule is `GROUP <name>`), restarts the firewall
   and confirms it reports enabled.
5. Probes from the host: tcp/22 must answer (the group allows it); tcp/2222 must
   be blocked (no rule). It then changes the group's source to another address,
   restarts the firewall and tcp/22 must be blocked, so the group, not a direct
   rule, is the enforcer.
6. Runs the rollback and verifies by readback that the firewall is disabled, the
   directory is empty, the interface and the bridge address are gone and the
   listener is stopped. The timer is stopped only after that verification; if it
   fails the timer stays armed.

Only documentation addresses are used. Output on screen and in the private
evidence file is booleans only.

## Run

```sh
set +H
bash tools/provisioning/s0l-firewall-window.sh <rehearsal-vmid>
```

Exit codes: `0` verified pass; `1` the probes did not show enforcement (the host
is verified clean); `2` refused before any change; `3` a failure was rolled back
and verified clean; `4` UNKNOWN — rollback could not be verified, the timer stays
armed, inspect the host (firewall status, the firewall directory, the guest
network interface, the bridge address) and do not re-run until reconciled.

## What it does not prove

- Enforcement on real workers, ops-source allow and other-source deny, or
  approved egress (C02).
- Behaviour on a multi-node cluster or with the host filter enabled.
- Anything about a different PVE version.
