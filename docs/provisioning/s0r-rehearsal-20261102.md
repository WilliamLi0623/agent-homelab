# S0-R rehearsal results and findings — 2026-11-02 and 2026-11-03

The owner-delegated S0-R rehearsal ran on 2026-11-02 in a throwaway,
unprivileged Ubuntu 24.04 container, `<rehearsal-guest>`, on an isolated
runtime-only bridge with no uplink. This page records the supplied measured
results; raw evidence remains private and is not reproduced here. All secret
probes used synthetic inputs. Round 1 ran on 2026-11-02 (see Measured results);
round 2 ran on 2026-11-03 in a second throwaway guest, created without a
network interface, with binaries built from the then-current `main`, after the
verifier's first review of round 1 listed missing cells. The round-1 guest was
disposed of on 2026-11-03 after the owner's explicit confirmation of that
disposal. The findings table combines both rounds.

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

Round 1 ran the successful P1–P2 path with the then-fixed bundle name; see F4.

## Round 2 results (2026-11-03)

Binaries were built `CGO_ENABLED=0` from the merged `main` that includes the run
account `4992`, ops service `4991` and per-effect bundle fixes. Same
conventions: `<rehearsal-guest>`, synthetic keys and markers, private raw
evidence.

### Identity and framing

- The run account `4992:4992` and ops service `4991:4991` were created on the
  stock Ubuntu 24.04 image with no collision; F1 and F2 are resolved for
  this image. The control guest image still needs the same check at L3.
- A sender killed mid-frame (header and part of the payload, then killed)
  returned `refused input`; no stage file or destination was created.

### Secret readback destinations

These cases used the `host-key` kind only; the same matrix was not run for
`harness-credential`. `check` never creates `provisioner.lock`: with the lock
missing every host-key check returned `refused destination`; the lock appears at
the first successful install. With the lock present: missing destination, wrong
mode and wrong owner each returned `refused destination` (exit 1); correct
bytes `match`; same-length wrong bytes `mismatch`. A key-body fragment appeared
zero times in the check output and in the host journal over a five-minute
window.

### SSH service activation, negative cases

After the stock `ssh.service.requires/ssh.socket` link was removed (F7) and with
both units masked (the design state), `install sshd-activate` returned `ok`
with the expected unit fields and `socket masked/inactive/job false`, and the
positive case repeated after resets. Negative cases: a broken sshd
configuration refused with `refused child` (service `failed`); a start job
still pending at the tool deadline refused with `refused child` (service
`activating`); a started, unmasked socket returned `refused predicate`; with
port 22 held on `[::]` by another unit the service failed to start and
`check sshd-activate` returned `refused predicate`.

**Open discrepancy:** the tool output carries `service_main_pid` but no
boolean that the port-22 listener belongs to that process, while the design's
E3a inventory lists one (`sshd.go` assigns listener binding to E4/I7 outside
the guest). Round 2 therefore provides no listener-ownership readback; the
source/design discrepancy and that proof remain open.

### Launcher, round 2

- `sudo -l` showed exactly one entry for the launcher with an empty argument;
  `env_reset`, `!use_pty`, `!setenv` were effective. An equivalent separately
  scoped `sudo -n env` probe removed hostile inherited names.
- With `env_keep` deliberately set to keep `GODEBUG`, `LD_PRELOAD` and
  `GOFLAGS`, sudo forwarded them to the launcher (the documented pre-main
  diagnostic limitation applied) but the child envp contained no `GO*` or
  `LD_*` name.
- Child exit codes 78 and 1 passed through sudo; a missing `ops.env` exited 1
  with `file`.
- Fixed refusal categories (exit 1 through sudo): `ops.env` mode `0644` or
  `0640`, link count 2, symlink, and a group-writable ancestor returned `file`;
  a symlinked service-tree ancestor returned `tmpdir`; a duplicate name, a value
  with a dollar sign, double quote, backquote or carriage return, and an
  unknown name returned `environment`. Arguments: sudo with an argument was
  refused by sudo; a direct non-root launch with an argument and a root
  `check` with extra arguments returned `arguments`, exit 2.
- A process started before an `ops.env` change kept the old values; the next
  launch read the new ones. Replacement during the read is covered only by
  hermetic tests.
- Root `check` executed no child (one exec event in the trace, no `execveat`)
  and printed only presence and digests. The launch trace showed the synthetic
  token marker only in one `execveat` envp, zero in argv, in the launch output,
  in guest and host logs, and in `/proc` command-line sampling during launch.
- The synthetic child must be a static binary: a script child cannot be executed
  by descriptor and returns the `exec` category. This is a rehearsal constraint.
- The real `homelab-ops-mcp` started through the launcher with the synthetic
  `ops.env` refused with `invalid tool arguments`: its configuration needs
  production-shaped trust inputs, so the MCP `initialize`/`tools/list` digest
  and `check-config` were not obtained.

### Worker `exec`

With a synthetic run-agent binary at the compiled path, installed pins and a
synthetic credential, `exec` as the run account started the child with uid and
gid `4992`, working directory `/`, one argv element and exactly the pin names,
`LANG`, `PATH`, the credential name and `SSH_ORIGINAL_COMMAND`, preserving shell
syntax byte for byte. The credential marker appeared only in the final
`execveat` envp: zero argv hits, zero in output, guest logs and host journal.
Root and a missing credential file each refused. `sshd -T` on the skeleton
policy with the run account substituted exited 0, showed
`forcecommand <worker-tools> exec`, public-key-only authentication and no PAM,
and contained zero marker hits.

## Open findings and consequences

| Finding | Observation | Consequence / status |
| --- | --- | --- |
| F1 | Stock image uid/gid 992 belongs to `systemd-resolve` and collides with the old compiled run account. | Resolved in source (run account `4992`) and confirmed on the stock image in round 2. |
| F2 | Stock gid 991 belongs to `crontab` and collided with the old compiled ops service id. | Resolved in source (ops service `4991`) and confirmed on the stock image in round 2; the control guest image remains to be checked at L3. |
| F3 | The stock image generates SSH host keys at first boot. | The template must ship no host keys; installation correctly refuses existing destinations. |
| F4 | `install workload-bundle` published to fixed `inbox/workload.bundle`, while `prepare worktree` reads `inbox/<bundle-effect>.bundle`. | Resolved in source: P1 now takes `--bundle-effect <id>` and publishes `inbox/<id>.bundle`. Not re-run live with an arbitrary effect id in round 2. |
| F5 | Operator shell git as root reports dubious ownership in the run-account worktree. | Root shell inspection encounters the ownership refusal; this finding concerns inspection only. |
| F7 | The stock image ships `/etc/systemd/system/ssh.service.requires/ssh.socket`, so with `ssh.socket` masked `ssh.service` cannot start and `install sshd-activate` returns `refused child`. | Template sanitation now also refuses `*.requires` and `*.upholds` entries naming `ssh.socket`; the template recipe must remove the stock link. |
| F6 | Git packages built for a newer libc were installed into the Ubuntu 24.04 guest: core git (init, commit, bundle) worked, but `liberror-perl` was left unconfigured. | The template must take git from its own release. |

## Still open after this rehearsal

- Host/cluster firewall behaviour without `host.fw enable=0`, and enforcement of
  the named firewall group.
- `check-config` with real trust inputs.
- MCP `initialize` and the `tools/list` digest.
- A live ops.env replacement-during-read race (covered by hermetic tests only).
- Secret-check destination matrix for `harness-credential`.
- Listener-ownership readback for E3a (see the discrepancy above).
- Hermetic G2/G3 receipts: host and guest subreaper exhaustion, lost or
  ambiguous `pct exec` results, the four outcomes, G2 typed readbacks and
  successor guards, closed guards on the frozen candidates.
- The live helper subcommands G2/G3 against a real guest.
- S0-R gate acceptance by the verifier.

These results leave the gate open. The verifier has not accepted this page.
