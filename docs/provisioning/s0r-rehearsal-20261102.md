# S0-R rehearsal results and findings — 2026-11-02

The owner-delegated S0-R rehearsal ran on 2026-11-02 in a throwaway,
unprivileged Ubuntu 24.04 container, `<rehearsal-guest>`, on an isolated
runtime-only bridge with no uplink. This page records the supplied measured
results; raw evidence remains private and is not reproduced here. All secret
probes used synthetic inputs.

This page grants no approval, closes no gate, and has not been accepted by the
verifier. The acceptance contract remains in the design's
[S0-R criteria](../design/w12-custody-enrollment.md#s0-r--rehearsal-d14-r0)
and [section 5.3](../design/w12-custody-enrollment.md#53-enrollment-helper-effect-model-states-and-subcommands),
with the operator procedure at
[R0 / S0-R](../runbooks/w12-operator-runbook.md#r0--s0-r--isolated-primitive-rehearsal).

## Measured results

These cases passed within the rehearsal scope. They do not establish complete
S0-R acceptance or live G2/G3 helper acceptance.

### Framing, secret readback and file installation

- `pct exec` preserved HWT1 frame bytes and EOF: a complete frame succeeded;
  a truncated frame and a frame with one extra byte returned `refused input`.
- Secret readback returned `match` for the correct bytes, `mismatch` for
  same-length wrong bytes, and `refused input` for a truncated expected frame.
- A synthetic private-key fragment appeared zero times in the PVE syslog,
  journal and task logs during the measured 20-minute window.
- Host-key installation refused an existing destination without replacing it.

### SSH service activation and guest process completion

- Service-only activation succeeded with `ssh.socket` masked, inactive and
  without a job, and `ssh.service` loaded, enabled, active, running and reporting
  success. The listener belonged to the service's `MainPID`.
- An unmasked socket or a stopped service returned `refused predicate`.
- An orphaned `setsid` descendant produced `not-exhausted` from the guest
  subreaper.
- Killing the host `pct exec` while guest work ran produced host exit 137 and
  no success claim. The guest tool process was gone, but its descendant
  remained. This observation does not prove guest process exhaustion.

### Launcher boundary

Through sudo's no-argument rule, the child had the service uid and gid, empty
supplementary groups, `NoNewPrivs=1`, and zero effective, permitted, inheritable
and ambient capabilities. Its working directory was `/`, and argv contained
exactly one element.

Environment names were exactly the 19 W8 names plus
`HOMELAB_OPS_MCP_VM101_MAX_RUNS`, `LANG`, `PATH` and `TMPDIR`. No `GO*` or
`LD_*` names survived hostile inherited
`GODEBUG`, `LD_PRELOAD` and `GOFLAGS`. A synthetic child exit 78 passed through
sudo unchanged.

| Case | Measured result |
| --- | --- |
| Sudo invocation with the argument `check` | Refused by sudo. |
| Direct non-root launch | `file`, exit 1. |
| Direct non-root `check` | `arguments`, exit 2. |
| Group-writable or symlinked `ops.env` | `file`. |
| Unknown environment name | `environment`. |
| Root `check` | Presence information and digests of non-secret values only. |

The synthetic token marker appeared only in the final `execveat` envp, with
zero argv occurrences and zero hits in guest logs. The marker and raw trace
remain private.

### Real ops journal initialization

The first `homelab-ops-mcp initialize-journal` invocation returned
`journal_initialized`, exit 0. Repeating it returned
`admission_refused initialization_requires_empty_directory`, exit 78. The path
must be `<dir>/journal.json`, with `<dir>` owned by the service uid and mode
`0700`.

### Network configuration and firewall enforcement

`pct set --net0` on the running unprivileged guest applied inline in about
3 seconds, exit 0, with no pending change and **no task UPID created**. The
config readback was the only completion evidence. The unprivileged uid mapping
was guest uid 0 to host uid 100000, length 65536.

With `pve-firewall`, cluster firewall enabled and `host.fw enable=0`, existing
guests whose network interfaces carried `firewall=1` were unaffected. On the
isolated bridge the following cases were measured:

| Guest firewall configuration | Reachability |
| --- | --- |
| No guest firewall file | Reachable. |
| Guest firewall `enable=1`, default policy | Blocked. |
| ACCEPT rule for the host source | Open again. |
| Rule for another source only | Blocked again. |

The firewall settings were restored to disabled afterwards. Enabling the
cluster firewall without `host.fw enable=0` was **not tested**.

### P1–P3 preparation with guest git

- P1 `install workload-bundle` succeeded.
- P2 `prepare worktree` as `<run-account>` and `check worktree` succeeded.
- P3 `prepare objective` and `check objective` succeeded: SHA-256 and length
  matched, the objective was untracked and excluded, and the worktree was clean.
- Root preparation returned `refused identity`.
- Nonzero control length, mismatched kind and unknown kind each returned
  `refused input`, with nothing created.

The successful P1–P2 path is limited by F4 below.

## Open findings and consequences

| Finding | Observation | Consequence / status |
| --- | --- | --- |
| F1 | Stock image uid/gid 992 belongs to `systemd-resolve` and collides with the compiled run account. | The compiled run identity collides with a stock identity. A fix is in review as a separate source change; this page does not resolve it. |
| F2 | Stock gid 991 belongs to `crontab` and collides with the compiled ops service id. | The compiled ops service group collides with a stock group. A fix is in review in the same separate source change. |
| F3 | The stock image generates SSH host keys at first boot. | The template must ship no host keys; installation correctly refuses existing destinations. |
| F4 | `install workload-bundle` publishes to fixed `inbox/workload.bundle`, while `prepare worktree` reads `inbox/<bundle-effect>.bundle`. | P1 to P2 works only when the effect id is exactly `workload`. A source decision and separate change are needed. |
| F5 | Operator shell git as root reports dubious ownership in the run-account worktree. | Root shell inspection encounters the ownership refusal; this finding concerns inspection only. |
| F6 | Git packages built for a newer libc were installed into the Ubuntu 24.04 guest: core git (init, commit, bundle) worked, but `liberror-perl` was left unconfigured. | The template must take git from its own release. |

## Still open after this rehearsal

- Host/cluster firewall behaviour without `host.fw enable=0`.
- `check-config` with real trust inputs.
- MCP `initialize` and the `tools/list` digest.
- Sudo `env_keep` variants.
- The live helper subcommands G2/G3 against a real guest.
- S0-R gate acceptance by the verifier.

These results leave the gate open. The verifier has not accepted this page.
