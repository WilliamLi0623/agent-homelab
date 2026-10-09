# R5-A2-f design: trusted account fingerprint registry (2026-10-09)

Task: R5-A2-f design (DESIGN ONLY). Role: implementer. Branch
`agent/r5a2f-design-20261009`, base `origin/main` `f8418b1`. No production code, schema,
test, flag, board or spec file is changed by this document. Nothing here was run against
a runtime, and no credential, auth file, token, device code, account email or real login
was read, copied or used. Every example value is a documentation value
(`example.invalid`, `<user>`, `key-2026a`); a hex string in an example is illustrative and
not the digest of any real account.

Status: PROPOSED. A non-author reviewer must review the exact commit before WP work relies
on it. Code statements were read at `f8418b1`. This document owns no authority over the
spec: sections 3 to 5 would become an amendment (working name R5-A3) only after review and
an owner decision.

## 0. Summary and the three things to read first

1. **The repository does not establish a stable account identifier.** The only account
   identifier `account/read` is known to return (in the client code, in the fakes, and in
   the 2026-10-02 schema probe of Codex 0.155.0) is `account.email`. It also returns
   `planType`, `type` and `requiresOpenaiAuth`. No account or workspace ID is exposed by
   that RPC on 0.155.0. What the installed 0.161.0 returns for an authenticated account was
   never observed: the only native result on 0.161.0 is the logged-out shape (closeout
   section 3). So the fingerprint input is, today, **an email label**, and section 2 lists
   the alternatives. A fingerprint of an email proves "the account label matches", not
   "the credentials belong to that account".
2. **The check cannot be stronger than the guest's honesty at one moment.** The guest runs
   agent code with `danger-full-access` and `approval_policy: never`. Whatever answers
   `account/read` on the guest's stdio channel can report any value. Section 1 says exactly
   what the check detects (operator and configuration mistakes, a wrong account approved in
   the browser, an unregistered account) and what it does not (a lying or later-modified
   guest, a credential swap after E1, an expired token).
3. **`RequireSessionThreadIdentity(ctx, sessionID, epochID)` cannot do the whole job.** It
   receives no account data and runs before any guest is opened. The comparison has to
   happen where the observation and the intent write meet. The design splits it:
   the existing method becomes a registry-state precondition (no guest I/O), and the
   fingerprint comparison happens inside the E1 intent transaction (section 5).

Decisions this document makes (all open to the reviewer and the owner):

| # | Decision |
| --- | --- |
| D-1 | Keyed HMAC-SHA256 with a Controller-only key, domain separated, truncated to 128 bits. Plain hash rejected. |
| D-2 | Identifier is read inside `internal/codexsession` and never leaves it. Callers get digests per loaded key id. |
| D-3 | Registry is additive: migration 20, five new tables, no change to an existing table. Registry rows and revocations are append-only. |
| D-4 | Enrollment is an owner-run interactive tool using a throwaway staging CODEX_HOME on a non-guest host, native binary invoked directly. An agent never runs it. |
| D-5 | The compare, the pin row and the E1 intent are one `BEGIN IMMEDIATE` transaction. A failed compare writes a separate deduplicated event. |
| D-6 | Revocation blocks new thread start and new work. Read-only reconciliation of an UNKNOWN thread start stays admitted. |
| D-7 | Out of scope: `spark-glm`, per-turn re-verification, same-identity re-auth, the staged-login-and-swap design. |

## 1. Trust boundary

### 1.1 Who produces what

| Value | Produced by | Trusted? |
| --- | --- | --- |
| `identity_id` of an epoch | the operator, at epoch create (`internal/api/session_runtime_operator.go`), a free-text label stored in `session_epochs.identity_id` | No. A label. Today nothing ties it to an account. |
| Registry row (identity_id to fingerprint) | the owner, once per account, by the enrollment tool (3.3). Written by the Controller store. | Yes, as far as the owner's enrollment act and the staging host are trusted. This is the only trusted statement that "this label is this account". |
| Observed account (email, type, plan) | the App Server process on the guest, over the pinned SSH stdio channel | Only as honest as the guest at that moment (1.2). |
| Fingerprint of an observation | the Controller process, in memory, from the observed identifier and the Controller-only key | Yes. The guest never sees the key or the digest. |
| Comparison and pin | the Controller store, inside one transaction | Yes. |

### 1.2 What the guest is and is not trusted for

The guest runs agent code with unrestricted sandbox and no approvals
(`internal/sessionthread/service.go` sets `sandbox_mode: danger-full-access`,
`approval_policy: never`). From E1 on, that code can edit anything under the epoch's
CODEX_HOME, replace the `codex` binary or the App Server launcher, run `codex login`
itself, and make a fake `account/read` answer any value. The guest is therefore **not
trusted** to report its own account after E1, and the Controller cannot detect a lying guest
by reading `account/read`.

At the moment of E1 the position is better but not proven:

- The epoch is STARTING with no thread, no intent and no stray. No turn of this epoch has
  run, so no agent code of this epoch has executed.
- The Controller installed the Codex bundle itself and checkpointed `artifact_verified` and
  `transport_verified` (spec, bootstrap). The App Server that answers is the one the
  Controller put there.
- **Not verified by me:** whether a new epoch always gets a guest root filesystem that no
  earlier epoch's agent code could have modified. The workspace volume persists across
  epochs by design; whether the guest rootfs does is a lifecycle question (owner question
  Q14). If it does persist, this argument weakens to "the rootfs state left by earlier
  epochs".

So at E1 the guest is treated as **honest-but-possibly-misconfigured**, and after E1 as
**untrusted**.

### 1.3 What "account/read matches identity_id" means here

It means exactly this, and nothing wider:

> At E1, the process that answered `account/read` on this epoch's guest channel reported an
> authenticated `chatgpt` account whose identifier, after normalization, keyed-digests to the
> same value as the registry row that the owner enrolled for `(backend, identity_id)`, and
> that row was not revoked at the instant the intent was written.

### 1.4 What this design can detect

- A device login approved in the browser under the wrong account (the most likely real
  failure: the owner has two accounts open).
- An epoch created with an `identity_id` label that does not correspond to the login that
  was done in its guest (label typos, A and B swapped).
- A guest that is logged out, or logged in with an unsupported auth kind.
- An account that was never enrolled (including one enrolled by the owner under another
  label, which is reported as "other registered account").
- A mapping gap: no registry row, a revoked row, or a missing key all refuse E1.

### 1.5 What this design cannot prove

- That the credentials in CODEX_HOME belong to the reported account. A lying guest passes.
- That the token is valid. `account/read` with `refreshToken: false` returns a cached label
  (existing code comments say the same about `AccountEmailMatches`). An expired or revoked
  token still reads as an account.
- That later requests run under that account. A credential swap after the check (in-guest
  `codex login`, file replacement) is undetected until a later re-verification, which is out
  of scope (D-7).
- That the email is a stable identity (renames, recycled addresses, one email present in
  both a personal and a workspace account; Q3).
- A/B isolation, entitlement, quota attribution, tool use under the account. These need
  authenticated runs.
- Anything from parsed JWT claims. `CodexAuthIdentityMatches` decodes unverified claims
  (the code documents that Codex 0.155.0 does not verify them). It is **not** an input to
  this design, and no part of this design may call a parsed claim signature-verified.

### 1.6 What remains proven only by a real-runtime check

Section 6.3. In short: the field set of an authenticated `account/read` on the installed
build, identifier stability across logins, A/B distinctness, `requiresOpenaiAuth` meaning,
whether the App Server re-reads credentials mid-process, and staging cleanup behavior.
Until those run, this design is source and fake evidence only (the same limit the closeout
states in its section 4).

## 2. Fingerprint construction

### 2.1 Which identifier

| Option | Source | Verdict |
| --- | --- | --- |
| O1 `email_v1` | `account.email` from `account/read`. The only identifier the client parses and the fakes return. | **Interim choice.** Label-level assurance (1.5). Case-insensitive match is already the convention (`AccountEmailMatches` uses `EqualFold` after `TrimSpace`). |
| O2 `account_id_v1` | A stable account or workspace ID field in the `account/read` reply, **if the installed build returns one**. Not on 0.155.0. Unknown on 0.161.0. | Preferred if it exists. Needs a real authenticated run to learn (Q1). A credential-free first step may exist: if the installed build can emit its App Server protocol schema, the declared `account/read` response type shows whether such a field exists. Whether `codex` 0.161.0 offers that command was **not checked here**. |
| O3 JWT claims from `auth.json` (`chatgpt_account_id`, `chatgpt_user_id`, `organizations[].id`) | the guest's credential file | **Rejected for the production path.** It moves a credential file out of the guest into the Controller, the claims are unverified, and the file is guest-controlled. It also must not be used at enrollment: enrollment and check must derive the digest from the same field through the same code path, or the comparison is meaningless. |
| O4 Controller-observed login | The Controller itself runs the device login in a staging home it controls, then installs that credential in the guest after the check (the "staging home and atomic swap" idea the spec names for a future same-identity re-auth). | The only option that removes "the guest could lie" from the E1 check, because the Controller then knows which account it logged in. Costs credential transit through the Controller, B5 handling and a new review. Out of scope (D-7); listed so the owner can choose it instead of O1 (Q2). |

`identifier_kind` is part of the registry row and of the digest domain, so an upgrade from
O1 to O2 is a new enrollment, not a reinterpretation of old rows.

Normalization for `email_v1`: trim ASCII space, lowercase ASCII, reject empty, reject any
control character or NUL, reject longer than 320 bytes. No Unicode folding (not available in
the module's dependency set; false mismatches fail closed). The same function is used by
enrollment and by E1.

### 2.2 Keyed HMAC versus plain hash

A plain `sha256(email)` is rejected. An email is a guessable low-entropy input, and the
registry lives in a SQLite file that is backed up, copied for reviews and read by tooling.
With a plain hash anyone holding the file can confirm offline whether a given address is an
enrolled account. A keyed HMAC with a key that is **not** in the database or its backups
removes that. It buys nothing against a lying guest, and the design does not claim that: the
guest reports the identifier and the Controller digests it, so the guest never needs the
digest to lie successfully. The key's job is storage confidentiality and non-linkability.

### 2.3 Construction

```text
master     : 32 random bytes from crypto/rand, one per key id (2.5)
subkey     : HMAC-SHA256(master, "codex-homelab/account-fingerprint/subkey/v1\x00" || key_id)
message    : enc("codex-homelab/account-fingerprint/v1",
                 provider = "openai-chatgpt",
                 identifier_kind,           // "email_v1"
                 normalized_identifier)
tag        : HMAC-SHA256(subkey, message)
fingerprint: lowercase hex of tag[0:16]     // 128 bits, 32 hex characters
```

- `enc` is the length-prefixed form `SessionEventID` already uses (each field as an 8-byte
  big-endian length followed by its bytes), so no concatenation ambiguity. It is a new small
  function; `SessionEventID` itself is not changed.
- **Domain separation** is in three places: the fixed context string with a version, the
  provider and identifier kind inside the message, and the key id inside the subkey
  derivation. A digest from this scheme cannot collide in meaning with a digest of any other
  Controller HMAC use.
- `go.mod` says `go 1.22`, so `crypto/hkdf` (standard library from Go 1.24) is not assumed;
  one HMAC call as the key derivation is sufficient for a single-purpose derived key.
- **Truncation to 128 bits** is a storage and display decision, not a security one: at the
  registry's size (tens of rows) collision probability is negligible, the value is short
  enough to show as `fp:` plus eight hex characters in an operator view, and a minimum of
  128 bits is enforced by the column `CHECK`. Comparison uses `crypto/subtle`
  `ConstantTimeCompare` on equal-length values in Go, not SQL equality.
- The version string and kind are inputs, so a later change of construction is a new
  version and a re-enrollment, never a silent reinterpretation.

### 2.4 Where the identifier lives

- Computed inside `internal/codexsession` where `readAccount` already holds the email in a
  local. A new method takes an `AccountFingerprinter` (an interface or a function value
  bound to the keyring) and returns an `AccountObservation` with the existing non-identifying
  metadata plus `Digests map[keyID]string`. The identifier is never a return value, never in
  an error message, never in a log line, never in a struct field that outlives the call.
  (Go strings are immutable, so "zeroing" is not claimed.)
- `AccountObservation` gets a redacting `String`/`GoString` like `DeviceCodeChallenge`, so a
  stray `%v` cannot print digests.
- The store, the events, the API, the UI and the logs see only the registry id, the key id,
  the reason code and, optionally, an opaque id of another enrolled entry. **No email, token,
  device code, claim or digest is written to `session_events`.** The spec sentence "No
  email, token or fingerprint input is stored in the event" is read this way, and the
  reviewer should note the term collision: the spec's event "fingerprint" (the dedup tuple
  hashed into the event id by `SessionEventID`) and this document's account fingerprint are
  different things. The event id may include the observed account digest inside the hashed
  tuple (it is already a keyed digest, hashed again); the payload does not.

### 2.5 Key storage and rotation

- **Custody.** `SESSION_ACCOUNT_FINGERPRINT_KEY_FILE` (variable name proposed, value
  deployment configuration) points to a root-owned `0600` or `0400` file outside the
  repository, outside the SQLite file and outside the database backup set. The loader copies
  the pattern of the existing principals-file loaders: open with no-follow, check mode on
  the opened descriptor, bounded size, strict format (key id plus 64 hex characters per
  line), reject duplicate ids. `SESSION_ACCOUNT_FINGERPRINT_ACTIVE_KEY_ID` selects the id
  used for new enrollments. systemd `LoadCredential=` is an alternative to
  `EnvironmentFile=`; the owner picks (Q6).
- **Never to the guest.** The key is read by the Controller process only. The guest process
  environment is built from an allowlist already (the closeout lists env sanitization as
  covered); a test asserts the key variable and file are absent from it.
- **Missing, unreadable or malformed key**: the keyring is empty, the registry gate refuses
  with reason `key_unavailable`, E1 stays refused. Fail closed. The Controller still starts
  (thread start is gated off anyway).
- **Rotation.** The Controller does not keep the identifier, so it cannot re-derive a digest
  under a new key. Rotation is: (1) owner adds key id `key-2026b` to the key file; (2) the
  owner re-runs enrollment for every identity (one staging login each), which computes digests
  under **all** loaded key ids and writes a row for each id; (3) once every identity has a row
  under the new id, the owner revokes the old rows with reason `key_rotated` and removes the
  old key. During overlap, a registry row under any loaded id that matches is sufficient,
  because every such row was written by the same enrollment act for the same identity.
- **Key compromise** (key and database both exposed): an attacker can confirm guessed
  emails against the digests. It does not let anyone forge guest evidence, and it exposes no
  credential. Response: rotate as above and record `compromise_suspected` on the old rows.
- **Key loss**: every registry row becomes unverifiable and E1 is refused until the owner
  re-enrolls. Already pinned epochs are not affected, because the post-E1 gate (5.2) reads
  registry and pin state, not the key. An offline copy of the key (owner custody) avoids a
  full re-enrollment.

## 3. The identity registry

### 3.1 Schema: additive migration 20

Migration 19 is the latest at `f8418b1`. Migration 20 is forward-only like the others
(`schema_migrations`), creates tables, indexes and triggers only, and **changes no existing
table, column, index or trigger**, so no existing statement, tuple read (`LifecycleTuple`)
or schema17 literal is touched. No backfill: the registry starts empty, which keeps E1
refused until the owner enrolls. A justification for adding tables instead of columns:
`session_epochs` carries many triggers and a CAS tuple (`current != in.Expect`), and
`ALTER TABLE ... ADD COLUMN` there would change the tuple surface and several tests that
list columns explicitly; a side table keyed by `epoch_id` avoids both.

Sketch of the tables (final literals are written in the implementation slice and
probe-tested the way schema17 is; this is design text, not a literal set):

```sql
-- one row per owner-enrolled account binding; append-only
CREATE TABLE account_identity_registry (
  id TEXT PRIMARY KEY CHECK (length(id) = 32 AND id NOT GLOB '*[^0-9a-f]*'),   -- opaque, random
  backend TEXT NOT NULL CHECK (backend IN ('codex-a', 'codex-b')),
  identity_id TEXT NOT NULL CHECK (identity_id <> '' AND identity_id = trim(identity_id)),
  identifier_kind TEXT NOT NULL CHECK (identifier_kind IN ('email_v1', 'account_id_v1')),
  key_id TEXT NOT NULL CHECK (length(key_id) BETWEEN 1 AND 32 AND key_id NOT GLOB '*[^a-z0-9-]*'),
  fingerprint TEXT NOT NULL CHECK (length(fingerprint) = 32 AND fingerprint NOT GLOB '*[^0-9a-f]*'),
  authorization_ref TEXT NOT NULL CHECK (authorization_ref <> ''),   -- owner decision / B5 record id
  attempt_id TEXT NOT NULL REFERENCES account_enrollment_attempts(id),
  enrolled_at TEXT NOT NULL
) WITHOUT ROWID;

-- append-only revocation; an entry is ENABLED iff it has no row here
CREATE TABLE account_identity_revocations (
  registry_id TEXT PRIMARY KEY REFERENCES account_identity_registry(id),
  reason_code TEXT NOT NULL CHECK (reason_code IN
    ('owner_revoked', 'b5_withdrawn', 'key_rotated', 'account_changed', 'compromise_suspected')),
  authorization_ref TEXT NOT NULL CHECK (authorization_ref <> ''),
  revoked_at TEXT NOT NULL
) WITHOUT ROWID;

-- write-once record that E1 was admitted for this epoch against this registry entry
CREATE TABLE session_epoch_identity_pins (
  epoch_id TEXT PRIMARY KEY REFERENCES session_epochs(id),
  registry_id TEXT NOT NULL REFERENCES account_identity_registry(id),
  epoch_revision INTEGER NOT NULL,          -- revision the intent was written against
  pinned_at TEXT NOT NULL
) WITHOUT ROWID;

-- durable intent for an enrollment's external effect (the staging login)
CREATE TABLE account_enrollment_attempts (
  id TEXT PRIMARY KEY CHECK (length(id) = 32 AND id NOT GLOB '*[^0-9a-f]*'),
  backend TEXT NOT NULL CHECK (backend IN ('codex-a', 'codex-b')),
  identity_id TEXT NOT NULL CHECK (identity_id <> ''),
  authorization_ref TEXT NOT NULL CHECK (authorization_ref <> ''),
  state TEXT NOT NULL CHECK (state IN ('INTENT', 'BOUND', 'CLOSED', 'UNKNOWN')),
  started_at TEXT NOT NULL, updated_at TEXT NOT NULL
);
```

Constraints enforced by triggers (design requirement, drafted in the slice):

- `account_identity_registry`, `account_identity_revocations`,
  `session_epoch_identity_pins`: `BEFORE UPDATE` and `BEFORE DELETE` abort (house style:
  clearances, holds, binding history). Revocation is an insert, never an update.
- **One ENABLED row per `(backend, identity_id, key_id)`**: `BEFORE INSERT` aborts while a
  non-revoked row with the same triple exists. (A partial unique index cannot see the
  revocation table, hence a trigger.)
- **One account, one label**: `BEFORE INSERT` aborts while a non-revoked row with the same
  `(identifier_kind, key_id, fingerprint)` exists under any backend or identity. This is the
  enrollment-time A/B distinctness check: the owner cannot enroll one account as both
  `codex-a` and `codex-b`.
- `account_enrollment_attempts.state` only moves INTENT to BOUND or UNKNOWN, BOUND to
  CLOSED or UNKNOWN, UNKNOWN to CLOSED (owner reconciliation); no deletes.
- `session_epoch_identity_pins.registry_id` must name a row whose `backend` and
  `identity_id` equal the epoch's (trigger on insert), so a pin cannot be written against an
  entry of another label.
- Optional hardening, not required for slice 1 (Q10): `BEFORE UPDATE OF
  thread_start_intent_at ON session_epochs` aborts when the column goes from NULL to a value
  and no pin row exists. It makes a writer that skips the service unable to record an intent,
  and it would require the eight existing call sites of `RecordLifecycleEpochThreadIntent`
  in tests to seed a pin first.

`spark-glm` has no ChatGPT account and is not representable in the registry
(`backend` check). `RequireSessionThreadIdentity` keeps refusing it (`backend_unsupported`)
until its own design exists.

### 3.2 Upgrade and rollback test plan for migration 20

Pattern: `migration19_test.go` (build a database at version N by applying the migration list
up to N through a raw handle, then `Open`).

| Test | Proves |
| --- | --- |
| Registered at 20 | `Open` on an empty path creates the five tables and `MAX(version) = 20`. The existing `TestMigration19ConfirmationLedgerRegistered` asserts `version == 19` and must become `>= 19` (named in the change list). |
| Upgrade from 19 with data | A v19 database with sessions, epochs (STARTING, ACTIVE, with intents and a thread), bindings and events keeps every row byte-identical (row counts and a checksum over each existing table before and after), `PRAGMA foreign_key_check` is empty, and the new tables are empty. |
| Epoch tuple unchanged | `ReadLifecycleTuple` over the upgraded database equals the pre-upgrade tuple for every epoch. |
| Fail closed after upgrade | On the upgraded, empty registry, `RequireSessionThreadIdentity` returns `ErrSessionThreadIdentityUnverified` for every epoch. |
| Atomicity | A forced failure of the last statement of migration 20 (fault injection through the migration statement list) leaves the database at 19 with no partial table, because the runner applies one migration in one transaction. |
| Rollback by older binary | The v19 migration list opened against a v20 database applies nothing and does not error (the runner only applies versions missing from `schema_migrations`; the test proves it) and existing session operations still pass. The new tables are inert. |
| Rollback of the feature | Reverting the Store method to the unconditional refusal (the `f8418b1` behavior) with the v20 tables present leaves E1 refused. Dropping tables is not part of any rollback. |
| Immutability and uniqueness | Each trigger above has an attack test: update, delete, `INSERT OR REPLACE`, the duplicate-label insert, the duplicate-fingerprint insert across backends, and a pin against another label's entry, each aborting. `INSERT OR REPLACE` is named because earlier reviews found that path repeatedly. |

Operational rollback (owner action) is restoring the pre-upgrade database copy; the
migration is not reversed in place.

### 3.3 Enrollment flow (owner-run, one time per account)

An agent never runs this. It needs an interactive login, and AGENTS.md forbids using any
credential beyond the ones the task names.

Preconditions the tool checks before touching anything: the keyring has the active key id;
the operator supplied `--backend`, `--identity-id` and `--authorization-ref`; for
`codex-b`, see 3.5; the host is not a Session guest; the Codex binary path comes from
configuration and is invoked **directly**.

The direct invocation is a requirement, not a preference. The closeout records that this
host's `codex` and `codex-a` shims force `HOME` and override `CODEX_HOME` to a product
profile home, and that one probe run through a shim read an existing profile's account
metadata. The tool must (as the committed handshake probe does) spawn the native binary
with a scrubbed environment and a fresh private `CODEX_HOME` (mode `0700`, on tmpfs where
available), and abort unless the `initialize` result reports that exact home.

Sequence, with the durable intent first:

1. **Durable intent.** Insert `account_enrollment_attempts` (`state = INTENT`, backend,
   identity_id, authorization_ref, start time). This is written before the staging login
   exists, because the login creates an OAuth session at the provider that must be
   reconciled if the tool dies. If an earlier attempt for the same backend is `INTENT` or
   `UNKNOWN`, the tool refuses until the owner reconciles it (3.4).
2. Open the App Server in the staging home. `account/read` must return the logged-out shape
   (`account` null). Anything else aborts, and the attempt moves to `UNKNOWN` if a login
   might have been started, otherwise `CLOSED`.
3. Start the device-code login with the existing client method. The user code and URL are
   shown only on the owner's terminal, not logged, not stored, not passed to any agent.
4. On success, `account/read`; compute digests for **every loaded key id** in process.
5. Print only: `type`, `planType`, the short form of the new fingerprint, and any existing
   enrollment it collides with (by registry id). Not the email. The owner confirms by typing
   the `identity_id` back. This confirmation is the binding act: **the owner is stating that
   the account they just logged in is the account that label means.**
6. `EnrollAccountIdentity` in one `BEGIN IMMEDIATE` transaction: duplicate-label and
   duplicate-fingerprint triggers apply, rows are written for every key id, the attempt moves
   to `BOUND`. A duplicate fingerprint under another label aborts with `duplicate_account`.
7. **Cleanup.** Ask the App Server to log out, stop it and confirm it exited, then remove the
   staging home. Move the attempt to `CLOSED` only after both succeed. Whether a logout
   revokes the session at the provider, or only deletes local state, is not known (6.3);
   if cleanup is not confirmed the attempt is `UNKNOWN` and the owner is told to end the
   session at the provider by hand.

Re-running a completed enrollment for the same account and label is a no-op that reports the
existing registry id; the staging login is repeatable and discarded each time. An enrollment
whose bind outcome is unknown (crash after step 6 started) is resolved by reading the
registry, never by repeating step 6 blindly.

### 3.4 Reconciling an UNKNOWN enrollment attempt

`UNKNOWN` means a staging OAuth session or staging directory may still exist. The tool lists
the attempt and the staging path variable name; the owner confirms removal and ends the
provider session by hand, then marks the attempt `CLOSED` with a reason. A new enrollment
for that backend is refused until then. This follows AGENTS.md "an unknown outcome is never
permission to retry".

### 3.5 Revocation and B5

**Revocation** is an insert into `account_identity_revocations` by an owner-run command, with
a reason code and an `authorization_ref`. Effects:

| Situation | Effect |
| --- | --- |
| New epoch, STARTING, no intent | `RequireSessionThreadIdentity` refuses (`registry_revoked`); E1 not taken. |
| Pinned epoch (intent or thread exists) | New work is refused: `StartThread` return of a bound thread, `VerifyThread` and any future turn admission call the full gate and get `registry_revoked`. |
| Pinned epoch, thread start outcome UNKNOWN | `Reconcile` (observation-only: lists threads, sends nothing to the model) stays admitted through the pin-exists gate, so an UNKNOWN epoch is never stuck forever behind a revocation. |
| Same label, new account | Owner revokes with `account_changed`, enrolls again: a new registry id. Old pins keep pointing at the revoked id and stay blocked. New epochs use the new row. |

Revocation in the Controller is **not** revocation of the credential. Credentials in a
guest's CODEX_HOME and OAuth sessions at the provider are ended by the owner (log out,
provider side). The registry only stops the Controller from admitting work against them.

**B5.** B5 (`docs/CURRENT_STATE.md`): "Codex B credential use inside the product needs owner
authorization (separate from using the codex-b CLI as a development agent)." A staging device
login of Codex B creates a Codex B credential in the product's tooling, so this design treats
**enrolling `codex-b` as product credential use**. Gating:

- `EnrollAccountIdentity` refuses `backend = codex-b` unless `authorization_ref` has the form
  of a recorded B5 decision reference (format fixed by the owner; Q7). The Controller cannot
  verify that the decision exists or is genuine; the reference is an audit pointer, and the
  gate is the owner running the tool. The document says so rather than implying a
  cryptographic check.
- Each account is gated separately: an approval for one account does not cover another, and
  each enrollment attempt records its own `authorization_ref` at step 1.
- `codex-a` enrollment records the owner instruction it relies on, in the same field.
- Withdrawing B5 means revoking the `codex-b` entries with `b5_withdrawn`.
- This design does not close B5. Using the enrolled B entry for a real Session turn is still
  P28-T6 work behind B5, G-LIFECYCLE and D23.

## 4. The E1 check

### 4.1 Preconditions (all already enforced elsewhere)

Epoch STARTING; no intent, thread or stray; no login fence; binding READY with no pending
operation; no replacement; not quarantined (`canRecordThreadIntent`). Login admission and
`se_login_fence_pins` (R5-A2) already prevent a Controller-run login from overlapping the
intent, in both orders.

### 4.2 Exact sequence

| Step | Action | Mutates? | On failure |
| --- | --- | --- | --- |
| S1 | `admit`: take the per-epoch lease; `GuardSessionThreadAccess`; `RequireSessionThreadIdentity` (registry-state gate, 5.2). | no | refuse; for registry reasons the service records the event (S9) |
| S2 | Open the guest App Server on the epoch's binding (existing `openGuest`). | no (child process) | existing errors |
| S3 | `ObserveAccount`: `account/read` with `refreshToken: false`; build digests for all loaded key ids; classify (4.3). | no | refuse, S9 |
| S4 | `ReadLifecycleTuple` (the CAS basis `before`). | no | existing |
| S5 | `RecordLifecycleEpochThreadIntent` with `Identity = observation`. One `BEGIN IMMEDIATE` transaction: re-read the tuple and require `== Expect`; read the epoch's `(backend, identity_id)`; find ENABLED registry rows for it; require a row whose `key_id` is among the observed ids and whose fingerprint equals the observed digest for that id (constant-time, in Go); insert the pin row; write the intent `UPDATE` (existing statement with its `login_fence_generation IS NULL` predicate); commit. | **yes, first and only mutation** | rollback; no intent; typed error; S9 |
| S6 | Only now `thread/start` on the same App Server connection, exactly as today. | external | existing UNKNOWN handling |
| S7 | `ResolveSessionEpochThreadStart` (existing). | yes | existing |
| S8 | Close the App Server (existing). | no | existing |
| S9 | On any S1, S3 or S5 identity refusal: `RecordSessionIdentityRefusal` inserts one deduplicated `epoch.identity_mismatch` event (4.4), in its own transaction, after re-reading the tuple. | event only | failure to insert changes nothing: the refusal already happened |

Why this order is safe:

- **Durable intent first.** The only external mutation of E1 is `thread/start`. Its intent
  (S5) is written before it, and S5 is the same transaction as the identity decision, so there
  is no committed state with an intent and no pin, and none with a pin on a revoked entry
  (the registry is read inside the transaction; revocation inserts take the same write lock).
- **No intent on refusal.** S5 aborts before the `UPDATE`. R5-A2-f requires "no intent, no
  `thread/start`"; both hold.
- **Read before write.** S3 changes nothing, so a retry after any S1 to S3 failure is safe
  (unlike a mutation). It is still bounded by the lease and by event deduplication.
- **Same connection.** S3 and S6 use one App Server process, so the account that was read
  is, absent a mid-process credential reload, the one `thread/start` runs under. Whether the
  App Server re-reads credentials mid-process is unknown (6.3, R7).

### 4.3 Classification of the `account/read` result

| Observed | Class | `reason` | Notes |
| --- | --- | --- | --- |
| `account` null, `requiresOpenaiAuth` boolean | not authenticated | `not_authenticated` | Today `ErrAccountNotLoggedIn`, surfaced as `ErrNotLoggedIn`. That sentinel stays for the API; the event is added (Q11). |
| `account` present, `type` is not `chatgpt` | not authenticated (unsupported kind) | `not_authenticated` | The enrolled kind is `chatgpt`. |
| Call error, timeout, EOF, protocol error, missing or empty `email`/`planType`/`type`, missing `requiresOpenaiAuth` | unverifiable | `unverifiable` | Existing client returns a fixed non-sensitive error. The error text never reaches the event. |
| `account` present, `chatgpt`, digest equals no ENABLED entry of the epoch's label | mismatch | `mismatch` | Optional `observed_registry_id` when the digest equals another ENABLED entry. |
| Digest equals the label's entry | match | none | proceed to the intent write |

`requiresOpenaiAuth` with an account present: the repository does not establish what `true`
means there (the fake returns `false` with an account; the spec says "authenticated"). The
design does not use it to decide a match. If a real authenticated reply carries `true`, the
first real run will show it and the rule is settled then (Q4).

### 4.4 UNKNOWN handling

- The identity check creates no epoch UNKNOWN. It performs no external mutation, so a
  failed or timed-out observation is a refusal, not an unresolved effect, and E1 is simply
  not taken.
- An unknown outcome of the S5 commit (an SQLite error reported after the commit may have
  succeeded) is handled by the existing rule: the service does not send `thread/start`
  without a confirmed intent. A later `StartThread` reads the tuple; if an intent and a pin
  exist it goes to `reconcileLocked` (observation only), never to a second `thread/start`.
- UNKNOWN after `thread/start` (S6/S7) is the existing machinery (`epoch.thread_ambiguous`,
  `Reconcile`). Identity is not re-compared on `Reconcile`; the pin written at S5 stands.
- Enrollment UNKNOWN is a separate state (3.4).

### 4.5 The `epoch.identity_mismatch` event

- Written with `insertSessionEventTx` (`INSERT ... ON CONFLICT(id) DO NOTHING`), no schema
  change (`session_events` has no event-type constraint at `f8418b1`).
- Observation event class (spec: "fingerprint = the decision tuple plus the canonical observed
  facts"). Id = `SessionEventID("epoch.identity_mismatch", sessionID, epochID, reason,
  registry_id, key_id, observed_digest, decimal(epoch.revision), binding.generation)`. Fields
  that do not apply are the empty string. A retry loop over unchanged rows reproduces the same
  id and inserts nothing; any epoch row change or a different observed account yields one new
  event. The observed digest appears only inside the hash input.
- Payload (canonical JSON, a few fields): `{"reason":"mismatch","registry_id":"<id>",
  "key_id":"key-2026a"}`, plus `"observed_registry_id"` when present. Reason is one of
  `mismatch`, `not_authenticated`, `unverifiable`, `registry_missing`, `registry_revoked`,
  `key_unavailable`, `backend_unsupported`. No email, token, claim, digest, plan or error text.
- Optionally a success event `epoch.identity_verified` (payload: registry id, key id) in the
  S5 transaction, for audit. Not required; the pin row is the durable fact.

### 4.6 Failure matrix (extends R5-A2-f)

| # | Condition | Result at E1 | Intent | `thread/start` | Events | Notes |
| --- | --- | --- | --- | --- | --- | --- |
| 1 | Guest logged in to another **enrolled** account | refused `mismatch` | none | none | 1 (`observed_registry_id` set) | the R5-A2-f row |
| 2 | Guest logged in to an **unenrolled** account | refused `mismatch` | none | none | 1 | |
| 3 | `account/read` fails (transport, timeout, EOF, malformed, incomplete) | refused `unverifiable` | none | none | 1 | retry allowed, read-only |
| 4 | `account/read` ok, account null | refused `not_authenticated` | none | none | 1 | API still returns `ErrNotLoggedIn` |
| 5 | `account/read` ok, account present, `type` not `chatgpt` | refused `not_authenticated` | none | none | 1 | |
| 6 | Same failure repeated with unchanged rows | refused | none | none | 0 new | dedup by id |
| 7 | No registry row for `(backend, identity_id)` | refused `registry_missing` at S1 | none | none (guest not opened) | 1 | |
| 8 | Registry row revoked | refused `registry_revoked` | none | none | 1 | |
| 9 | Keyring empty or the row's key id not loaded | refused `key_unavailable` | none | none | 1 | |
| 10 | Backend `spark-glm` | refused `backend_unsupported` | none | none | 1 | |
| 11 | Epoch row changed between S4 and S5 | `ErrLifecycleConflict` | none | none | 0 | caller retries from S1 |
| 12 | Login fence set between S3 and S5 | existing predicate refuses the intent | none | none | 0 | no identity event: not an identity result |
| 13 | Registry entry revoked between S3 and S5 | refused at S5, `registry_revoked` | none | none | 1 | inside the transaction |
| 14 | Two concurrent `StartThread` | second gets the admission lease error | one at most | one at most | 0 | existing registry of leases |
| 15 | Match, then S5 commit outcome unknown | no `thread/start`; next call reconciles | read back | none until confirmed | 0 | 4.4 |
| 16 | Match, guest was lying | **passes** | recorded | sent | none | 1.5; not detectable here |
| 17 | Match, credential swapped in the guest after S5 | **undetected** | recorded | sent | none | needs re-verification (D-7) |
| 18 | Match, token expired or revoked at the provider | passes (cached label) | recorded | fails or succeeds per provider | none | needs an authenticated request |

Rows 16 to 18 are listed so no reviewer reads the matrix as closing them.

## 5. Implementing `RequireSessionThreadIdentity` and the test seams

### 5.1 Why the signature cannot carry the check

`Store.RequireSessionThreadIdentity(ctx, sessionID, epochID)` is called in `admit` before the
guest is opened. It sees neither the observed account nor the keyring. The spec's "refuse E1
unless the reported account is authenticated and matches" therefore cannot live in that
method. It stays as a **gate** that answers a different, answerable question: "could this
epoch's identity possibly be verified, and was it?"

### 5.2 Production semantics (no guest I/O, read-only)

```text
RequireSessionThreadIdentity(ctx, sessionID, epochID):
  tuple := ReadLifecycleTuple(sessionID)           // epoch must match, else ErrLifecycleConflict
  if backend not in {codex-a, codex-b}             -> unverified(backend_unsupported)
  if a pin row exists for epochID:
        entry := registry row named by the pin
        if entry has a revocation row              -> unverified(registry_revoked)
        if entry label != epoch (backend, identity_id) -> unverified(registry_missing)
        return nil
  if the epoch already has an intent, thread or stray (pre-registry state)
                                                   -> unverified(registry_missing)   // fail closed
  // STARTING with no intent: E1 not taken yet
  rows := ENABLED registry rows for (backend, identity_id)
  if none                                          -> unverified(registry_missing) or (registry_revoked if all revoked)
  return nil                                       // the compare happens at S5
```

Every refusal wraps `ErrSessionThreadIdentityUnverified` (so `errors.Is` and the existing
service and test behavior hold) with a typed reason the service uses for the S9 event.
`key_unavailable` is decided in the service (the keyring is a service-side object) before S3.

A second method, `RequireSessionThreadObservationIdentity`, is the same minus the revocation
check, and `Reconcile` uses it (D-6). It still requires the pin, so a never-verified epoch
cannot be reconciled into existence.

### 5.3 The compare and pin (store)

`SessionEpochThreadIntentInput` gains `Identity *SessionIdentityObservation`
(`Digests map[string]string`, `Class`). `RecordLifecycleEpochThreadIntent` returns
`ErrSessionThreadIdentityUnverified` when it is nil. The production service always sets it, so
there is no unverified path to an intent through the service. Without the optional trigger
(3.1), a direct caller could still use an observation it fabricated; the trigger is what makes
the database, not the service, the enforcement point (Q10).

New exported store surface: `EnrollAccountIdentity`, `RevokeAccountIdentity`,
`BeginAccountEnrollment`, `SettleAccountEnrollment`, `ListAccountIdentities` (operator view:
registry id, backend, identity_id, kind, key id, short fingerprint, state, authorization ref;
never an identifier), `RecordSessionIdentityRefusal`.

### 5.4 Test seams so tests never need a real account

| Seam | Where | How tests use it |
| --- | --- | --- |
| `AccountFingerprinter` | `internal/codexsession` | a fixed test key held in the test file (a labelled non-secret, for example 32 bytes of one repeated byte) and a one-key or two-key keyring; no key file |
| Fake App Server | `appserver_test.go` already returns `codex-a@example.invalid` over a pipe with the real wire shape | add `codex-b@example.invalid`, empty email, `type: apikey`, null account, error replies, hang |
| `AppServer.ObserveAccount` | `internal/sessionthread` interface (replacing the bare `ReadAccount` in the service's use) | `fakeGuest` returns a configured `AccountObservation`; counts calls |
| Store | real SQLite in `t.TempDir()` | `EnrollAccountIdentity` with test digests; no network |
| Enrollment tool | a function taking an `AppServerOpener` and a terminal I/O interface | the staging App Server is the fake; assertions on prompts, the cleanup order and the attempt states |
| Clock and id source | injected `now` and a deterministic id generator | stable event ids, no flake |
| Existing deny and ready fakes | `readyStore`, `p28DenyStore` | updated to the new methods; `readyStore` must not become a way to claim identity evidence (the closeout already says it proves nothing about trusted identity) |

No test reads any `auth.json`, runs `codex`, or uses a real email. The hygiene script covers
the repository; the test matrix adds a grep-style assertion over a populated test database.

## 6. Test matrix and real-runtime verification

### 6.1 Automated, fake and temporary-database (no real account)

| Area | Cases |
| --- | --- |
| Fingerprint | known-answer vector with the test key; normalization (case, padding, control characters, over-length, empty); domain separation (different kind, provider, key id, version each change the digest); two key ids give different digests; truncation length; constant-time compare path; the identifier never in the returned value, error text, `String()` or logs (assert by scanning captured output) |
| Keyring | loader accepts a good file; rejects wrong mode, symlink, oversize, malformed line, duplicate id, empty; absent file gives empty keyring and `key_unavailable`; key variable and file absent from the guest process environment |
| Registry | enroll once; duplicate label; duplicate fingerprint under another label and under the other backend; same account enrolled under two key ids; revoke; re-enroll after `account_changed`; every trigger attack incl. `INSERT OR REPLACE` and `UPDATE` and `DELETE`; B5 reference required for `codex-b` |
| Gate | each reason of 5.2; `Reconcile` gate admits a revoked pinned epoch; a pre-registry epoch with an intent is refused |
| E1 | the matrix rows 1 to 15 against real SQLite: no intent column set, no pin row, zero `thread/start` calls, event count; dedup (same id twice inserts one row; a changed epoch revision inserts a second); revocation racing the intent (rows 13); concurrent `StartThread`; commit-unknown path; login fence race in both orders |
| No leakage | after the full suite on a populated database, a scan of every table and of captured logs for the test emails, the test key bytes and the digests (digests only allowed in the registry table) |
| Migration | 3.2 |
| Enrollment tool | happy path; abort on non-null account in the staging home; abort when `initialize` reports another home; duplicate fingerprint; owner types the wrong `identity_id`; cleanup failure leaves `UNKNOWN` and blocks the next attempt; cancel mid-login; the user code never appears in captured output |

Merge gate for the implementation slice is the AGENTS.md gate (`go build`, `go vet`,
`go test ./... -count=1`, `git diff --check`, `scripts/check-public-hygiene.sh`), plus
`scripts/test-check-scripts.sh` if a script changes. `internal/sessionruntime` needs
`ssh-keygen`, and Linux-only behavior (tmpfs staging, file modes) needs a Linux run.

### 6.2 Review

Independent review of the implementation by the fixed reviewer policy in AGENTS.md (a
non-author, an exact SHA). This document is not an implementation and has no reviewer yet.

### 6.3 Real-runtime checks (not performed; who and under which gate)

These cannot be answered from the repository. They need an authenticated run and the owner's
interactive login, so they are the owner's to authorize and perform, with a verifier (usually
Antigravity, Linux and PVE access) recording evidence tied to the reviewed SHA, the Codex
binary hash and the artifact hashes. They follow the closeout's section 5: a separately
authorized Linux host run. `codex-b` cells are additionally behind B5.

| # | Check | Output recorded (booleans, field names, counts, never values) | Gate |
| --- | --- | --- | --- |
| R1 | Field set of an authenticated `account/read` on the installed build in a throwaway home: names and JSON types only, including whether any stable account or workspace ID exists | field-name list | owner approval (codex-a), no B5 |
| R2 | Identifier stability: two independent fresh logins of the same account give the same digest | equal or not | owner approval (codex-a) |
| R3 | Distinctness: codex-a and codex-b digests differ; enrollment refuses the duplicate | differ or not | B5 |
| R4 | End-to-end mismatch: epoch labelled A with the guest logged in as B is refused with no intent and one event | event count, intent null | B5 |
| R5 | `requiresOpenaiAuth` and `type` values with an account present, including a key-based login if the owner uses one | values of those two non-identifying fields | owner approval |
| R6 | Behavior of a non-refreshing `account/read` with an expired or revoked token (does it still return an account) | outcome class | owner approval; may need a deliberately expired state, which may not be practical |
| R7 | Does the App Server re-read credentials mid-process, and does `thread/start` use the account `account/read` reported on that connection | outcome | owner approval |
| R8 | Staging cleanup: does logout end the provider-side session, and does anything remain in the staging home | outcome, residue booleans | owner approval |
| R9 | Hygiene: scan the database, events, logs, shell history captured by the tool and the verifier's record for the email and the key | zero matches | verifier |
| R10 | Restart: the pin survives Controller restart and `VerifyThread` still admits | pass or fail | G-LIFECYCLE environment |

Until R1 to R5 are recorded, no document may describe this registry as proving
authentication, account isolation or readiness. D23 (thread start off until G-LIFECYCLE) is
unaffected by this design.

## 7. Effort, files, owner questions

### 7.1 Effort (worker days, one implementer, excluding review and owner time)

| Slice | Content | Estimate |
| --- | --- | --- |
| S-1 | `internal/codexsession`: normalization, fingerprinter, `ObserveAccount`, redaction, keyring loader, tests | 0.75 |
| S-2 | Migration 20, triggers, store methods, gate, E1 compare and pin, refusal event, migration and attack tests | 2.0 |
| S-3 | `internal/sessionthread` wiring and fakes; update the eight intent call sites and the three store fakes | 0.75 |
| S-4 | Owner-run enrollment and revocation tool, attempts state machine, configuration, deploy notes | 1.25 |
| S-5 | Spec amendment text (R5-A3), invariants, matrix rows, review fixes | 0.75 |
| Total | | about 5.5 (range 4.5 to 6.5) |

Real-runtime checks (6.3): about 0.5 to 1 day of elapsed verifier time, gated on owner
availability and B5; not part of the estimate above.

### 7.2 Files that would change

New:

- `internal/store/migration20.go`, `internal/store/migration20_test.go`
- `internal/store/account_identity_registry.go`, `..._test.go`
- `internal/codexsession/account_fingerprint.go`, `..._test.go`
- `internal/codexsession/account_keyring.go`, `..._test.go`
- the enrollment and revocation command and its package (location to be chosen with the
  orchestrator; a `cmd/` entry plus an internal package), with tests
- a deploy note for the key file and the new environment variables (no values)

Changed:

- `internal/store/sqlite.go` (register migration 20)
- `internal/store/session_login_fence.go` (`RequireSessionThreadIdentity` real implementation,
  second gate method)
- `internal/store/session_lifecycle_epochs.go` (`SessionEpochThreadIntentInput.Identity`,
  compare and pin inside `RecordLifecycleEpochThreadIntent`)
- `internal/store/session_lifecycle_events.go` (refusal event helper)
- `internal/store/migration19_test.go` (`version == 19` assertion becomes `>= 19`)
- `internal/store/session_lifecycle_epochs_test.go` (six call sites),
  `internal/sessionruntime/manager_stop_revocation_linux_test.go` (one call site)
- `internal/codexsession/appserver.go` (`ObserveAccount`; `readAccount` keeps the identifier
  local)
- `internal/sessionthread/service.go`, `service_test.go`, `p28_restart_probe_test.go`
  (interface, `StartThread` sequence, `Reconcile` gate, fakes)
- `internal/sessionaccount/service.go` only if its `AppServer` interface must expose
  `ObserveAccount`; its account read stays non-identifying
- `docs/superpowers/specs/2026-09-30-p28-...-design.md` (amendment text, I-number, matrix row
  R5-A2-f extended), by the orchestrator after review; not by this task

Not changed: `session_epochs`, any schema17 literal, `LifecycleTuple`, `SessionEventID`,
`CodexAuthIdentityMatches` (left unused by this path).

### 7.3 Owner questions that the repository cannot answer

| # | Question | Why it cannot be answered from the repository |
| --- | --- | --- |
| Q1 | Which fields does `account/read` return for an authenticated ChatGPT account on the installed Codex build (0.161.0)? Is there a stable account or workspace ID? | Only the logged-out shape is proven natively on 0.161.0. The 0.155.0 schema probe found no ID. Learned only from an authenticated run (R1), or possibly from the build's protocol schema if it offers one (not checked). |
| Q2 | Is an email-label fingerprint acceptable as the interim identifier, or should E1 wait for a stable ID (O2), or should the owner choose the Controller-observed login (O4)? | Architecture and risk decision. |
| Q3 | Do Codex A and B use distinct emails, and can one email belong to more than one workspace or plan (personal and team) in the owner's accounts? | Account facts known only to the owner. If so, an email digest cannot tell the two apart. |
| Q4 | What does `requiresOpenaiAuth: true` mean with an account present on this build? | Never observed with an account present. |
| Q5 | Which host may run the enrollment tool (not a Session guest, native Codex binary path, tmpfs available)? | Deployment facts; real hostnames and paths stay in configuration. |
| Q6 | Key custody: file or `LoadCredential=`, where it lives, who holds the offline copy, how it is excluded from backups. | Owner operations decision. |
| Q7 | B5: is a staging device login of Codex B covered by B5, and what record format is the `authorization_ref`? Does `codex-a` need a recorded approval of its own? | Owner authorization policy. |
| Q8 | Revocation of an already pinned epoch: block new work and keep reconciliation (this design), or also block reconciliation? | Policy trade-off (D-6). |
| Q9 | `spark-glm`: confirm it stays refused until it has its own identity design. | Scope decision. |
| Q10 | Land the database trigger that forbids an intent without a pin in the same slice, or later? | Cost versus enforcement point (3.1, 5.3). |
| Q11 | Should a plain logged-out guest also write an `epoch.identity_mismatch` event (this design: yes, deduplicated), or only the unexpected cases? | Spec wording says "unverifiable result"; operator preference. |
| Q12 | Is E1-only verification enough for this slice, or must resume and each turn re-verify before the product can use a thread? | Risk decision; re-verification costs one App Server open per check. |
| Q13 | Does this become spec amendment R5-A3 with its own independent review before implementation? | Process decision for the orchestrator and owner. |
| Q14 | Does a new epoch ever reuse a guest root filesystem that earlier epochs' agent code could have modified? | Lifecycle fact not verified here; it decides how strongly 1.2 can claim the guest is honest at E1. |
| Q15 | Does `codex login status` or logout in a staging home end the provider-side session? | Provider behavior; R8. |

## 8. Proposed spec wording (for the orchestrator, not applied)

Replace the sentence "How `identity_id` maps to a fingerprint is part of T2/T5; until it
exists, E1 stays refused" in R5-A2 C8 item 3 with a reference to this design, and add:
"The account fingerprint is a keyed digest of an identifier read by the Controller from the
guest's `account/read`; it is a label-level check at E1, not proof of the guest's
credentials. The registry is written only by an owner-run enrollment in a throwaway home.
The E1 compare, the pin row and the intent are one transaction." Rename the spec's event
"fingerprint" to "dedup tuple" in that paragraph to remove the term collision noted in 2.4.

## 9. What this document did and did not do

Read: `AGENTS.md`; the P28 design spec (R5-A2 C8, the R5-A2-f row, I27, credential and
identity boundary); `internal/store/session_login_fence.go`,
`session_lifecycle_epochs.go`, `session_lifecycle_events.go`, `sqlite.go` migration list and
runner; `internal/codexsession/appserver.go`, `auth_identity.go`, `appserver_test.go`;
`internal/sessionthread/service.go` and its tests; `internal/sessionaccount/service.go`;
`docs/migration/p28-linux-probe-closeout-2026-10-09.md` and the 2026-10-01/02 bootstrap
records; `docs/CURRENT_STATE.md` (B5, D23, G-LIFECYCLE); `SECURITY.md`.

Not done: no code, test, schema or spec edit; no `codex` execution; no credential, auth
file, token, device code or email read or used; no login; no Go build, vet or test (no Go
file changed). The statement that the `account/read` reply has no stable ID rests on the
2026-10-02 probe record of Codex 0.155.0 and on the client code; it is not re-measured on
0.161.0.
