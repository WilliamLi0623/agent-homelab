# DeepSeek harness — design proposal (2026-11-06)

**Status: proposal, source and documentation only.** Nothing here is installed,
enabled or run. It records the owner's 2026-11-03 request for a DeepSeek harness
as a separate harness (not a model inside another one), says what that changes,
and lists the owner inputs that are still missing. It authorizes no code change,
template content, credential or network path; each slice below needs its own
reviewed change and the usual confirmations.

## Why a design is needed first

Worker runs use a closed set of three harness kinds: `codex`, `claude-code` and
`opencode`. The set is repeated in several places that must stay in step, and the
run-agent isolates each harness's configuration and credentials per run. A fourth
kind is therefore a cross-cutting change, and the product to be wrapped is not
yet identified in the repository.

## The two shapes, and the owner's choice

| Shape | What changes | Status |
| --- | --- | --- |
| A. DeepSeek as a model/provider inside `opencode` | No new kind. A provider configuration, a credential name and an egress rule. | Not chosen; stays the fallback if no standalone CLI is adopted |
| B. A new harness kind, e.g. `deepseek` | New kind in every closed set below, a new binary in the template, new credential names, new egress. | Requested by the owner on 2026-11-03 |

The rest of this page designs shape B.

## Where the closed set lives today

All of these must accept the new kind together, or a run can be created that a
later hop refuses:

- the run request grammar (`internal/runcontract/request.go`);
- the run-agent output validation and the harness enumeration in its records
  (`cmd/homelab-run-agent/output.go`);
- the run-agent binary table, the per-harness argument vector and the per-run
  isolation directories and credential allowlist (`cmd/homelab-run-agent/runner.go`);
- the supervisor's allowed-harness map (`cmd/homelab-run-agent/supervisor_linux.go`);
- the ops server's allowed harnesses and the observation validator
  (`internal/opsmcp/server.go`, `internal/opsmcp/p3_observation.go`). The
  `start_run.harness` input in the tool table is a generic non-empty string with
  no enum, so widening these validators alone does not change the MCP
  `tools/list` result; see "Digests" below;
- the evaluation schema (`internal/evalscore/schema.go`);
- the worker tool's credential allowlist and its compiled harness selection
  (`cmd/homelab-worker-tools`), which today accepts only the Codex names;
- the enrollment helper's independent credential grammar
  (`tools/enroll/homelab-worker-enroll`: the credential-name tuple and the
  credential payload validation that runs before any submission), its
  documentation, and the existing test that compares it with the Go allowlist.
  Updating only the worker tool would leave enrollment refusing the new names.

Each place already has tests; a drift test that compares the sets across these
files should be added in the first slice so they cannot diverge again.

## Digests

Hermes profile templates carry tool-name include and exclude lists, not a
harness enum, and the W12 check pins a tool-**name-set** digest. Adding a
harness kind changes neither unless a change to a tool's input schema or to the
set of tools is separately proposed. If such a change is proposed, the slice
must name the digest it affects and make its pin update conditional.

## What the DeepSeek CLI must provide (owner input)

The design cannot be completed until the owner names the product. The run-agent
needs the same properties it relies on for the existing harnesses:

1. A pinned binary with a reproducible provenance (source, version, digest), able
   to be installed into the template from a verified source.
2. A non-interactive mode that takes the objective as one argument and exits when
   done, with a stable exit-code meaning.
3. Preferably a machine-readable event stream on stdout. This is a proposed
   requirement, not an existing dependency: today the run-agent feeds the
   harness's stdout and stderr to a bounded, count-only sink and deliberately
   discards even typed statuses, because no adapter has a pinned trusted status
   schema; lifecycle and exit information come from process supervision. H2
   therefore keeps the output opaque and bounded. Any event parsing would need
   its own trust and schema design and review.
4. Credential input through environment variable names at the final handoff to the
   CLI, with no interactive login, and a documented configuration directory that
   can be redirected into the per-run directory. The custody path before that
   handoff is unchanged: a protected credential file on the worker is read by the
   worker tool and passed through an allowlisted environment, so a
   secret-bearing file does exist upstream of the CLI.
5. As acceptance requirements for the product (not established for any existing
   CLI here): no network activity beyond the documented API endpoint, no
   auto-update, and no telemetry that cannot be disabled.
6. A way to print its version for the pin check, with a verifiable provenance.

## Slices and activation

The kind must stay **unavailable** until every hop agrees, then be exposed
atomically at an integration slice; accepting it earlier in some validators
would leave a request that a later hop refuses.

| Slice | Content | Gate |
| --- | --- | --- |
| H1 | Non-accepting scaffolding: the cross-file drift test, one shared constant for the set, fake-binary tests. The new kind is not yet accepted by any validator | Two reviews |
| H2 | run-agent adapter: argument vector, opaque bounded output handling, per-run configuration directory, credential names (still not accepted) | Two reviews |
| H3 | Worker tool credential allowlist and the enrollment helper's credential grammar generalised from "Codex only" to a per-kind table, with their documentation and the existing comparison test (still not accepted) | Two reviews |
| H4 | Integration: the request grammar, run-agent output and supervisor, ops server and observation validators, evaluation schema accept the kind together, with end-to-end fake tests; any tool-schema or digest effect named and pin update made conditional | Two reviews |
| H5 | Template recipe and sanitation checks for the binary; manifest entry | Owner-gated template rebuild (L2) |
| H6 | Egress rule for the API endpoint in the worker firewall group | Owner-confirmed firewall change (C02) |

H1–H4 are source-only. Review of them does not authorize installing or enabling
the binary, a Hermes profile or the credential. Before any live use the product
selection, the credential authorization and the L2 and C02 evidence are explicit
dependencies, each with its own owner confirmation.

## Invariants kept

Scheduling stays with Hermes Kanban; UNKNOWN is never a reason to replay; the
credential is never stored in the repository or printed; one credential per run
and worker; the closed sets stay closed (the new kind is added deliberately, not
by a wildcard); a run that names an unknown kind is refused before any effect.

## Open questions for the owner

1. Which product and version is the DeepSeek harness, and from which verified
   source is it installed?
2. Which credential name(s) and which account/quota? The repository notes record
   that DeepSeek and the Muse provider share one quota window; bulk runs should
   not compete with it.
3. Which API endpoint must the worker firewall allow?
4. Is the harness expected to replace `codex` as the default for some runs, or
   only to be selectable per run?
5. Shape A (opencode provider) as an interim path while the standalone product is
   chosen?
