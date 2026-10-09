# WP-01B T6 login clearance

This slice implements C8 `fenced_stop` cleanup. It does not enable thread E5,
provide trusted account identity, or complete T8 acceptance.

The Store retains a private login owner only in the process that wrote the
durable fence. Account cleanup marks it reaped only after the actual child
Close returns nil. A fresh Stop captures that ownership before its first write;
the successful exact Stop settlement and STOPPED tail clear the fence and insert
the clearance in one SQLite transaction. Restart has no private owner and keeps
the fence, including after a successful Stop. Stop and Resume remain admitted
under a durable fence, as the accepted C8 recovery contract requires.

Review exposed a replay defect in the earlier clean-end closure: an old closure
could clear a newer login with the same binding generation, VMID and revision.
`TestSessionLoginOldClearanceCannotConsumeNewFence` failed before the fix with a
nil result from the old closure. Clean-end now checks original pointer identity
under the private owner mutex and consumes it only after commit. New owner
publication is protected through fence commit. Database paths acquire their
transaction before the owner mutex. A copied owner cannot authorize cleanup;
rollback preserves the original capability for retry.

Tests cover sender death before versus after Stop's first write, direct and tail
settlement, copied owners, old closure replay, restart, atomic rollback and the
real account-to-runtime uncertain-login recovery path. Windows full
`go test ./... -count=1` passed (store 55.232s, runtime 33.064s); build, vet and
public hygiene passed. Windows race execution was unavailable because this
environment has CGO disabled; hosted Linux race remains required for this SHA.

Reviewer routing is now `agy --model gemini-3.8-flash-high --effort high`.
The model identifier was confirmed by `agy models`. Reviews use bounded supplied
source, prohibit tools and edits, and do not constitute execution evidence or
whole-range T8 review. Gemini verdicts are recorded separately after completion.

Gemini's account-wiring/test review returned APPROVE with no blocking findings.
Its excerpt assumptions were checked locally: err is declared by admission,
the fixture is file-backed, and the actual Store cannot return a nil owner with
a nil error. Both pointer receiver methods also handle nil receivers. Existing
build/vet/full tests are execution evidence; the review itself ran no tests.
The separate owner/transaction-source review initially requested changes. Its
two blockers were independently checked and rejected: tupleQuarantined already
includes the epoch's foreign-write flag, and an absent exact successful Stop
ledger must fail closed rather than establish success from observed VM state.
Admission under a login fence does not exempt mixed-writer quarantine or the
settlement contract. Tail completion already writes stopped_revision=revision+1;
the production account service uses the owned API, and thread admission checks
the identity guard separately. Actual tests cover tail, reaped ordering, restart
and stale capabilities. After that bounded clarification, Gemini withdrew the
context-based findings and returned APPROVE with no remaining blockers. These
two approvals cover the supplied login-cleanup sources, not whole-range T8.
