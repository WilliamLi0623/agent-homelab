# WP-01B T6 integration checkpoint, 2026-10-07

This is an implementation checkpoint, not T6/T8 acceptance. Base integration
contains T5 issuance and the separately reviewed Linux admission primitives.
The canonical board remains owned by its carrier; this file reports local facts.

## Implemented

- Controller takes the retained Linux instance lock before opening SQLite for
  writing. Store close does not release it. Other operating systems fail closed.
- Before serving requests, startup records sticky foreign-write quarantine,
  converts unresolved thread intents and pending bindings to UNKNOWN, preserves
  issuance/UPID/tail fields, projects Sessions transactionally, and converts
  bootstrap INTENT to UNKNOWN without external effects.
- One admission registry is injected into Manager, account and thread services.
  Operations return busy immediately. Login holds its lease through child cleanup;
  failed cleanup retains the lease. Thread/account child close errors propagate.
- Login writes a tuple-exact durable fence before opening its child. Only the
  closure created by that admission can record a clean-end clearance. Restart
  cannot recreate it. Pinned epochs cannot start login.
- Replacement and deletion reject a durable login fence before external effects;
  Stop remains admitted once the live admission lease is free.
- Thread operations reject an unverified account identity before opening a child.
  Test adapters explicitly model verified identity; production has no trusted
  fingerprint mapping and therefore returns account_identity_unverified.
- Race CI includes account, thread, admission, runtime and store packages.

## Verification and limitations

Windows full `go test ./...` passed (store 54.331s, runtime 33.101s);
`go build ./...`, `go vet ./...`, diff check and public hygiene passed.
Real regression controls exercised login cleanup/restart, cross-service busy
admission, login identity pinning, startup tuple preservation/quarantine ordering,
and replacement admission before successor mutation. The replacement regression
failed before the guard because the old path submitted successor mutations and
only failed later at the SQL destroy fence; it passes with the guard.

The Linux Controller lifetime-lock integration test is included for hosted CI;
Windows execution is not evidence for it. Exact new-SHA Linux/race and independent
review remain mandatory. Literal schema17 SQL is unchanged.

## Remaining acceptance work

- Implement genuine sender-revocation authority for E5, including positive,
  negative and E4/E5 race tests. The public tuple constructor remains invalid;
  E5 is disabled rather than self-attested.
- Implement fenced_stop clearance from actual child-death ownership recorded
  before Stop and an exact settled stop revision. An unresolved restart login
  fence must not be silently cleared.
- Connect a trusted account fingerprint registry; do not substitute parsed JWT,
  email, operator identity_id or stripped account metadata.
- Complete the remaining operation admission matrix. Follow-up adds atomic
  Replace admission against a pinned/fenced/quarantined/superseded epoch in
  the REPLACING transaction. The pinned-thread regression failed before this
  guard (replacement succeeded) and passes afterward. Delete's existing
  literal issuance trigger already refuses unresolved network checkpoints
  before destroy; a new preflight maps that refusal to a typed HTTP 409
  conflict. Its negative control failed with an untyped SQLite error first.
- Non-author review of the complete T2-T7 exact SHA and explicit owner acceptance
  are still T8 gates. Existing bounded Muse excerpts do not satisfy whole-range
  review. No PR merge, branch removal, deployment or live PVE action is implied.
