# Quota-exhaustion handoff: decisions (2026-10-31)

Scope: a design study compared an automatic context handoff when an agent's quota
runs out, for the product worker plane (Part A) and for the development workflow
(Part B), and evaluated the DeepSeek harness (dsh) as a replacement. The study is
design only; **no handoff code exists and no switching is enabled by this record.**
The orchestrator took these decisions under the owner's instruction of
2026-10-31 to complete the open items; each remains revisable by the owner.

| Item | Decision | Reason / condition |
| --- | --- | --- |
| Direction (OD-1) | Do **not** use dsh as a handoff or orchestration layer. Handoff is a platform feature (new attempt after the previous attempt settles, exactly one identity bound in the request) and orchestrator tooling. dsh may be reconsidered later only as a single-backend harness for API models. | dsh has no quota detection, no failover, no handoff bundle, no work-in-progress capture and no idempotency; its multi-backend choice is an in-run identity switch by a prompt, which the rules forbid. |
| Development routing authority (PRC-B0, OD-2) | **Adopted.** `AGENTS.md` now states the routing actually used; the stale Muse-primary text is superseded. | One authority is needed before any automation can rely on it. |
| Reviewer substitute (PRC-B2) | **Not adopted.** If codex-b is exhausted, the review gate stays pending. | It would re-enable an owner-retired path; waiting and re-probing is enough. |
| Automatic implementer re-dispatch (PRC-B1, OD-4) | **Deferred.** | It needs an owner-approved development chain of identities, which does not exist yet; until then a cross-identity move is a manual, recorded step. |
| Product worker-plane rules (PRC-A1..A6, OD-5..OD-9) | **Deferred; nothing enabled.** The existing rule stays: production automatic and cross-account switching are disabled; unknown, stale or malformed quota is not exhaustion; a thread is never resumed under another identity or provider. | Relaxing it before the gates G-H1..G-H7 (detection, quota-stop, work-in-progress capture, run contract v2 with an identity field, authorized cleanup, preparation of the next worker) exist would announce a capability that is not built. Revisit per phase. |
| Cross-pair switching (OD-10) | Same-provider account-to-account handoff (codex-a to codex-b) stays **disabled**, never automatic. | Highest risk, lowest benefit. |
| Muse and DeepSeek | A handoff between them is never a remedy (they share one quota window); identities served through a gateway that reports exhaustion as a generic overload error get no automatic handoff until an explicit signal exists. | Cannot be told apart from overload. |
| Development identity registry (OD-3) | **Open.** It needs the owner's facts (which account each lane uses, which quota pool). Labels only, no credentials. | Not discoverable from the repository. |

Not decided here: the run-contract v2 and journal v4 timing (OD-5), the isolated
container and artifact fetch (OD-6), shadow and live phases (OD-7..OD-9), and any dsh
experiment (OD-11). They follow the phases of the study and keep their own owner gates.
