# Single ops.env change procedure (source only)

This is the W12 PR-D2 source contract, not an installation or acceptance receipt.
Every live step needs the owner's separate exact confirmation. Profiles contain
no ops secrets: all five entries use sudo and the fixed root-owned launcher in
the [launcher README](../../cmd/homelab-ops-launch/README.md), with `env: {}`.
The [sudoers file](../../deploy/hermes/ops-launch.sudoers.example) is an example,
not installed. One root:root `0600` `/etc/homelab-ops/ops.env` supplies all launches.

## Stopped-issuer changes and rotation

`ops.env` changes only when **zero ops processes exist**, shown by a process
census and the sudo log, and every issuer is stopped. Each change is accepted
independently by the owner plus the verifier comparing the launcher's root-only
`check` summary with the approved change sheet. No integrity mechanism exists
across launches; adding one needs a separate reviewed proposal. A running ops
process cannot notice a replacement and keeps its old token, limits and paths
until exit. The next start accepts a valid replacement; FH-3 only detects
changes visible during the launcher's own read. The offline validator supplies
no process census, issuer fence or change approval.

For an authorized routine token rotation, also require no UNKNOWN outcome and
no open lifecycle task. Whether a new token can read the old token's tasks
remains unverified. Mint the new token, privately stage with FH-5/6 ownership
and mode, then replace by rename with no reader running. Never source the file
or put its contents in argv or logs. Before launch, run from the repository root:

```sh
python3 -B tests/profiles/validate_ops_env.py /etc/homelab-ops/ops.env
```

The only output is `ops.env: ok` or `ops.env: refused <fixed category>` (exit
0 or 1). Stop on refusal. Root:root ownership is checked only when run as root;
otherwise report that check as **skipped** in the verification record. The
fixed CLI result carries no extra ownership-status line. This check is read-only,
bounded to 64 KiB, and validates the leaf and values, not trusted ancestry or
equality with the launcher's compiled policy. The launcher performs those checks.

The owner then runs the launcher directly as root with the sole argument `check`.
It never execs ops or drops privilege; its summary contains non-secret digests,
token presence only, and launcher-key booleans. Compare it with the approved
change sheet independently with the verifier. Design 4.8 also requires
`check-config` and one census read, then owner/verifier acceptance before revoking
the old token. These are separate authorized operator steps, never arguments
added to Hermes' no-argument sudo rule. Emergency revocation and stopping issuers
do not wait for routine quiescence; see design 4.8 for their separate scope.

## S0-R boundary still open

Sudo `env_reset`/`!setenv` is the required startup boundary. Go runtime variables
are applied before `main`; rehearsal must verify the effective launcher policy,
including `env_keep`, removes inherited `GO*`/`LD_*` variables. The production
rule permits only the no-argument launcher; Hermes cannot pass `check` or run
`env`. S0-R must separately prove that restriction, installed hashes, process
identity/capabilities, secret isolation and exit propagation. Nothing in the
source validator or these templates closes those live acceptance cells.
