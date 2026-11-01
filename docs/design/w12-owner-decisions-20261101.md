# W12 custody and enrollment: owner decision record (2026-11-01)

Status: DECISION RECORD, documentation only. The initial design approval below
authorizes no live action. A later delegation and the limited live changes it
led to are recorded in the section "Later the same day".

On 2026-11-01 the repository owner replied "全部批准" (approve all) to the
summary of section 7 of [the W12 custody and enrollment
design](w12-custody-enrollment.md) (D1-D16), which listed each recommendation.
This record states exactly what that approval covers and what it does not.

## What is approved

D1-D16 are approved at design level **as recommended in section 7 of the
design** (the "Recommendation" column), no alternative taken:

| ID | Approved design choice |
| --- | --- |
| D1 | Separate ops account, static launcher, no-argument sudo rule, stopped-issuer contract for `ops.env` (changes the W8 template contract) |
| D2 | Token ACL sheet with cluster-wide read-only `VM.Audit`, no pre-approved `Pool.Allocate`, expiry within 90 days |
| D3 | PVE enrollment helper with the section 5.3 effect model and the section 5.4 attestation reading (before-create / after-create-before-start split) |
| D4 | Template 3900: back up first, then rebuild (see "Not approved" below) |
| D5 | IPv4 literal per worker for W12; generation-serial names later |
| D6 | Custody root on the control guest rootfs for W12; dedicated volume before production |
| D7 | Dedicated worker-tier harness credential |
| D8 | The owner is the single runtime operator; a verifier is named later (resolved below) |
| D9 | Sticky-block hold between create and start |
| D10 | Custody quota archival policy designed before production |
| D11 | Evidence and private custody locations chosen by the owner (delegated and resolved below) |
| D12 | `destroy-key` as a separate confirmed effect after `verified` |
| D13 | Budgets: runtime 1800 s, file size 64 MiB |
| D14 | Isolated non-worker rehearsal guest contract (section 6) |
| D15 | Revise the closed prerequisite manifest for the launcher, worker tools and helper |
| D16 | W12 proceeds without a worker-containment procedure, relying only on token revocation, stopping issuers and provider revocation; the procedure is written before production. This is an explicit owner acceptance of that residual risk for W12 only. |

Consequence: the source-only slices of section 8 (PR-C onward) may be
implemented and reviewed under the normal rules. The prerequisite manifest
revision (D15) and the W8 template change (D1) are authorized as source
changes to be reviewed in their own PRs.

## What is NOT approved by this record

This is design approval, not authorization of any live action. Each of the
following still needs the owner's immediate, exact confirmation for that
specific action, with the exact target, credential reference and time window
(AGENTS.md, "Destructive and outward-facing actions"):

- backing up, rebuilding or converting template 3900 (D4 approves the plan,
  not the execution);
- creating the restricted Proxmox user, role, ACL or token, and any use of
  that token;
- any change on the control guest or the PVE host, any enrollment effect,
  any worker create, start, destroy or key destruction;
- starting the rehearsal guest or running any primitive on it (the later
  authorization covered creation only);
- any S0-L / S3 live stage;
- enabling any host-wide or cluster-wide firewall setting (needed only for the
  firewall-enforcement primitive; separately confirmed when reached).

Credentials, tokens and key material are never recorded in the repository.

## Later the same day: D8, D11 and D14 delegated

In a later message on 2026-11-01 the owner delegated the choice of D8 and D11 to
the orchestrator and authorized the orchestrator to create the rehearsal guest
(D14) (paraphrase of the owner's message). Result:

- **D8, verifier:** the Antigravity verifier role from `AGENTS.md`, read-only,
  on sanitized receipts and on private evidence the owner grants. If that role
  is unavailable, stages that need verification wait; no substitute is adopted.
- **D11, evidence locations:** sanitized receipts go to the repository as
  `docs/migration/w12-<stage>-receipt-<date>.md` under the public-hygiene
  rules. Private raw evidence goes to a root-only `0700` directory
  (`<private-custody>`) on the PVE host's large pool storage, outside Git. The
  real path is kept in the operator's private notes, not in the repository.
  This location does not change D6 (the control guest's runtime custody root).
- **D14, rehearsal guest, creation only:** created by the orchestrator under
  that authorization: an unprivileged Ubuntu 24.04 LXC, outside every reserved
  VMID range, in no pool, without worker tags, stopped, with no network
  device. The target was verified free and the intent was recorded before the
  single creation submission; the configuration was read back afterwards. The
  real VMID is `<rehearsal-guest>` here and is not recorded in the repository.
  The creation of this guest and of the private evidence directory were the
  only live changes made; nothing else on the PVE host was touched. These
  effects are reported by the orchestrator, not independently verified.
- **Not covered by that authorization:** starting the rehearsal guest, adding a
  network device to it, running any primitive on it, and disposing of it. Each
  needs the owner's immediate, exact confirmation of the target and the actions
  before it happens.

## Still to be supplied by the owner

- the exact W12 targets for each live stage, when that stage is reached.

## Follow-up

Source slices proceed one PR at a time in the section 8 order: PR-C
(`check-config`), PR-D1/D2, PR-E, PR-F1/F2, PR-G1/G2/G3, PR-H, PR-I. W12
acceptance cells stay OPEN until live evidence is recorded; no source merge
closes a live gate.
