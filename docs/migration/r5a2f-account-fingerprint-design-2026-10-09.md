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
| D-3 | Registry is additive: migration 20, four new tables (registry, revocations, epoch receipts, enrollment attempts) and one partial unique index, plus two read-only views (round 4), no change to an existing table. Registry rows, revocations and receipts are append-only. |
| D-4 | Enrollment is an owner-run interactive tool using a throwaway staging CODEX_HOME on a non-guest host, native binary invoked directly. An agent never runs it. |
| D-5 | The compare, a per-attempt receipt and the E1 intent are one `BEGIN IMMEDIATE` transaction. A second E1 after E5/E5r verifies afresh and writes a new receipt. A failed compare writes a separate deduplicated event whose id uses the complete decision tuple. |
| D-6 | Revocation blocks new thread start and new work. Read-only reconciliation of an UNKNOWN thread start stays admitted. |
| D-7 | Out of scope: `spark-glm`, per-turn re-verification, same-identity re-auth, the staged-login-and-swap design. |
| D-8 | At most one enrollment attempt is incomplete at any time (global fence, enforced by `BEFORE INSERT` guard triggers with a partial unique index as backstop). Every external effect has a state written before it; the pre-login abort has its own guarded `INTENT -> CLOSED` transition. |
| D-9 | Enrollment decides per key id between reuse of an identical row, insertion of a missing row, and abort on a conflict, all in one transaction, so key rotation cannot trip the uniqueness triggers. E1 requires every loaded-key row of the label to match. |
| D-10 | Every added table follows one write rule: append-only, no REPLACE/IGNORE/UPSERT overwrite, collision = abort by a `BEFORE INSERT` guard (3.6). Guards do not rely on delete triggers or `recursive_triggers`. All four tables are `WITHOUT ROWID`. |
| D-11 | Account lineage (round 4). Every registry row carries an immutable `lineage_id`: the set of rows that one owner enrollment chain verified to be the same account (rotation reuses a matching row and joins its lineage). A `key_rotated` revocation names its successor row explicitly (same lineage, one-to-one). A terminal revocation (any reason other than `key_rotated`) of any row ends the **whole lineage**: receipts naming any of its rows, including rows retired earlier by rotation, are refused for good. Re-enrolling a label, for the same or another account, starts a fresh lineage and never restores an ended one. |

## 1. Trust boundary

### 1.1 Who produces what

| Value | Produced by | Trusted? |
| --- | --- | --- |
| `identity_id` of an epoch | the operator, at epoch create (`internal/api/session_runtime_operator.go`), a free-text label stored in `session_epochs.identity_id` | No. A label. Today nothing ties it to an account. |
| Registry row (identity_id to fingerprint) | the owner, once per account, by the enrollment tool (3.3). Written by the Controller store. | Yes, as far as the owner's enrollment act and the staging host are trusted. This is the only trusted statement that "this label is this account". |
| Observed account (email, type, plan) | the App Server process on the guest, over the pinned SSH stdio channel | Only as honest as the guest at that moment (1.2). |
| Fingerprint of an observation | the Controller process, in memory, from the observed identifier and the Controller-only key | Yes. The guest never sees the key or the digest. |
| Comparison and receipt | the Controller store, inside one transaction | Yes. |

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
  owner re-runs enrollment for every identity (one staging login each, one at a time under the
  global enrollment fence, 3.3), which computes digests under **all** loaded key ids. For each
  key id the single enrollment transaction either **reuses** the identical existing row or
  **inserts** the missing one, and aborts on any conflicting row (the exact rules and
  uniqueness keys are in 3.3.1, so rotation does not collide with the uniqueness triggers of
  3.1); (3) once every identity has a row under the new id, the owner revokes each old row
  with reason `key_rotated`, **naming the successor row it was rotated into** (same lineage,
  3.1; the revocation is refused otherwise), and only then removes the old key. Removing a
  key while an ENABLED row under it exists makes the next enrollment of that label abort
  with `label_has_unverifiable_row` (3.3.1), so the order matters. During overlap E1 requires **every**
  ENABLED row of the epoch's label whose key id is loaded to match the observed digest for
  that id, and at least one such row to exist (4.2 S5). A disagreement between two rows of one
  label is therefore a refusal, not a pass.
- **Key compromise** (key and database both exposed): an attacker can confirm guessed
  emails against the digests. It does not let anyone forge guest evidence, and it exposes no
  credential. Response: rotate as above and record `compromise_suspected` on the old rows.
- **Key loss**: every registry row becomes unverifiable and E1 is refused until the owner
  re-enrolls. Epochs with a valid receipt are not affected, because the post-E1 gate (5.2) reads
  registry and receipt state, not the key. An offline copy of the key (owner custody) avoids a
  full re-enrollment.

## 3. The identity registry

### 3.1 Schema: additive migration 20

Migration 19 is the latest at `f8418b1`. Migration 20 is forward-only like the others
(`schema_migrations`), creates tables, indexes, triggers and two read-only views only, and **changes no existing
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
  lineage_id TEXT NOT NULL CHECK (length(lineage_id) = 32 AND lineage_id NOT GLOB '*[^0-9a-f]*'),
                                            -- immutable: rows of one lineage are one account as verified by the
                                            -- enrollment chain that created them (3.3.1); one label and kind per lineage
  attempt_id TEXT NOT NULL REFERENCES account_enrollment_attempts(id),   -- the enrollment event that inserted this row
  enrolled_at TEXT NOT NULL
) WITHOUT ROWID;

-- append-only revocation. `key_rotated` is the only NON-terminal reason and names the successor row
-- (the explicit rotation edge, one-to-one); every other reason is terminal for the whole lineage
CREATE TABLE account_identity_revocations (
  registry_id TEXT PRIMARY KEY REFERENCES account_identity_registry(id),   -- the predecessor / the revoked row
  reason_code TEXT NOT NULL CHECK (reason_code IN
    ('owner_revoked', 'b5_withdrawn', 'key_rotated', 'account_changed', 'compromise_suspected')),
  successor_id TEXT REFERENCES account_identity_registry(id),
  authorization_ref TEXT NOT NULL CHECK (authorization_ref <> ''),
  revoked_at TEXT NOT NULL,
  CHECK ((reason_code = 'key_rotated') = (successor_id IS NOT NULL))
) WITHOUT ROWID;

-- a lineage is DEAD once any of its rows carries a revocation other than key_rotated
CREATE VIEW account_identity_lineage_dead AS
  SELECT DISTINCT r.lineage_id AS lineage_id
    FROM account_identity_registry r JOIN account_identity_revocations v ON v.registry_id = r.id
   WHERE v.reason_code <> 'key_rotated';
-- ENABLED = not revoked itself AND its lineage is not dead. This is the only definition of
-- "enabled" used by U1, U2, the lineage guards, E1 and the gate.
CREATE VIEW account_identity_enabled AS
  SELECT r.* FROM account_identity_registry r
   WHERE NOT EXISTS (SELECT 1 FROM account_identity_revocations v WHERE v.registry_id = r.id)
     AND r.lineage_id NOT IN (SELECT lineage_id FROM account_identity_lineage_dead);

-- append-only receipt of ONE admitted E1 attempt: the identity verification that the
-- intent written at epoch revision `intent_revision` relied on. One epoch can have several
-- receipts over its life (a definite refusal or an authorized intent clearance returns it to
-- STARTING and a later E1 verifies afresh); only the receipt that matches the epoch's
-- CURRENT intent is valid (5.2).
CREATE TABLE session_epoch_identity_pins (
  epoch_id TEXT NOT NULL REFERENCES session_epochs(id),
  intent_revision INTEGER NOT NULL CHECK (intent_revision >= 1),  -- epoch.revision produced by that intent write
  intent_at TEXT NOT NULL,                  -- the exact thread_start_intent_at that write stored
  registry_id TEXT NOT NULL REFERENCES account_identity_registry(id),
  pinned_at TEXT NOT NULL,
  PRIMARY KEY (epoch_id, intent_revision)
) WITHOUT ROWID;

-- durable intent for an enrollment's external effect (the staging login); at most one
-- attempt is incomplete at any time (global fence, 3.3)
CREATE TABLE account_enrollment_attempts (
  id TEXT PRIMARY KEY CHECK (length(id) = 32 AND id NOT GLOB '*[^0-9a-f]*'),
  backend TEXT NOT NULL CHECK (backend IN ('codex-a', 'codex-b')),
  identity_id TEXT NOT NULL CHECK (identity_id <> ''),
  authorization_ref TEXT NOT NULL CHECK (authorization_ref <> ''),
  state TEXT NOT NULL CHECK (state IN ('INTENT', 'LOGIN_ISSUED', 'BOUND', 'UNKNOWN', 'CLOSED')),
  staging_token TEXT NOT NULL CHECK (length(staging_token) = 32 AND staging_token NOT GLOB '*[^0-9a-f]*'),
                                            -- names the staging directory under the configured staging root
  cleanup_confirmed INTEGER NOT NULL DEFAULT 0 CHECK (cleanup_confirmed IN (0, 1)),
  owner_ack INTEGER NOT NULL DEFAULT 0 CHECK (owner_ack IN (0, 1)),
  closed_reason TEXT CHECK (closed_reason IS NULL OR closed_reason IN
    ('aborted_before_login', 'completed', 'login_failed', 'reconciled')),
  rows_inserted INTEGER NOT NULL DEFAULT 0, rows_reused INTEGER NOT NULL DEFAULT 0,
  started_at TEXT NOT NULL, updated_at TEXT NOT NULL,
  CHECK ((state = 'CLOSED') = (closed_reason IS NOT NULL))
) WITHOUT ROWID;                            -- no implicit rowid: `id` is the only row key
-- global enrollment fence, second line of defence: a constant-expression partial unique index
-- admits at most one row that is not CLOSED. It is NOT the guard: under INSERT OR REPLACE
-- SQLite resolves a conflict on this index by DELETING the old row, silently. The guard is
-- the BEFORE INSERT trigger set of 3.6, which runs before any conflict is resolved.
CREATE UNIQUE INDEX account_enrollment_one_incomplete
  ON account_enrollment_attempts ((1)) WHERE state <> 'CLOSED';
```

Constraints enforced by triggers. The **table-by-table write rule and the exact guard set
are in 3.6**; the summary here is only what each guard is for:

- **Uniqueness keys of the registry** (both over ENABLED rows only, see the view above; a
  partial unique index cannot see the revocation table, hence `BEFORE INSERT` triggers):
  - **U1 label key** `(backend, identity_id, key_id)`.
  - **U2 account key** `(identifier_kind, key_id, fingerprint)`, across all backends and
    identities. This is the enrollment-time A/B distinctness check: the owner cannot enroll
    one account as both `codex-a` and `codex-b`.
  - U1 and U2 are conflicts between **different** ids. They do not protect an existing id
    from being overwritten; the primary-key collision guard of 3.6 does. The enrollment
    transaction decides, per key id, between reuse and insert (3.3.1) so that rotation never
    trips U1 or U2.
- **Enrollment attempt transition table**: 3.3.2, with the insert guards of 3.6.
- **Receipts** (`session_epoch_identity_pins`, name kept from the first version): on insert,
  `registry_id` must name an **ENABLED** row (round 4: a revoked row, or a row of a dead
  lineage, cannot be named by a new receipt) whose `backend` and `identity_id` equal the epoch's,
  the epoch must be STARTING, and `intent_revision` must be greater than any earlier receipt
  of that epoch. A receipt is inserted **before** the intent `UPDATE`, in the same transaction, with
  `intent_revision = epoch.revision + 1` (the revision the intent write produces); if the
  `UPDATE` does not apply, the transaction rolls back and no receipt remains.
- **Lineage** (round 4, review of `f155a95`). A reusable label is not an account lineage, so
  the lineage is stored. The guards (SQL in 3.6.2) are structural and do not need the
  keyring:
  - **L1** a `lineage_id` belongs to one `(backend, identity_id, identifier_kind)`;
  - **L2** if the label has an ENABLED row, a new row must carry **its** `lineage_id`
    (enrollment into a live label joins it, never forks it);
  - **L3** if the label has no ENABLED row, the new row's `lineage_id` must not exist in the
    registry at all (a fresh lineage; an ended lineage id can never be reused, so no
    enrollment can restore authorization to receipts of an earlier enrollment).
  That the rows of one lineage are really one account is established by the Go enrollment
  method (3.3.1: a new row joins a lineage only after at least one existing row of that
  lineage matched the observed account under its own key), not by the trigger, because a
  trigger cannot compute a keyed digest. A raw writer can claim a lineage; that is the same
  "a raw insert of a valid-looking row" limit as in 3.6.1, not a new one.
- **`key_rotated` revocation names an explicit successor** (3.5): the revocation row carries
  `successor_id`, required exactly for that reason (CHECK). The insert is refused unless the
  successor is an ENABLED row of the **same lineage**, another row, under a **different key
  id** (so it cannot name itself, a row of another label or lineage, a revoked row, or a
  row of a dead lineage), and **no earlier revocation names the same successor** (one
  predecessor per successor; the predecessor side is one-to-one by the revocation primary
  key). The successor's `attempt_id` identifies the enrollment event of the rotation. A
  merge of two old keys into one new key therefore needs two new key ids (or two rotations in
  sequence); that cost is accepted for an unambiguous chain.
- **Terminal revocation is lineage-wide.** Any revocation whose reason is not `key_rotated`
  makes every row of the lineage non-ENABLED (view `account_identity_lineage_dead`), including
  rows that were retired earlier by `key_rotated` and whose revocation can never be rewritten
  (append-only). This is what keeps a rotated-out receipt dead after `account_changed`,
  `owner_revoked`, `b5_withdrawn` or `compromise_suspected` (5.2).
- Optional hardening, not required for slice 1 (Q10): `BEFORE UPDATE OF
  thread_start_intent_at ON session_epochs` aborts when the column goes from NULL to a value
  and no receipt exists with `(epoch_id, intent_revision = NEW.revision, intent_at =
  NEW.thread_start_intent_at)`. It makes a writer that skips the service unable to record an
  intent, and it would require the eight existing call sites of
  `RecordLifecycleEpochThreadIntent` in tests to seed a receipt first.

`spark-glm` has no ChatGPT account and is not representable in the registry
(`backend` check). `RequireSessionThreadIdentity` keeps refusing it (`backend_unsupported`)
until its own design exists.

### 3.2 Upgrade and rollback test plan for migration 20

Pattern: `migration19_test.go` (build a database at version N by applying the migration list
up to N through a raw handle, then `Open`).

| Test | Proves |
| --- | --- |
| Registered at 20 | `Open` on an empty path creates the four tables, the partial unique index and the two views and `MAX(version) = 20`. The existing `TestMigration19ConfirmationLedgerRegistered` asserts `version == 19` and must become `>= 19` (named in the change list). |
| Upgrade from 19 with data | A v19 database with sessions, epochs (STARTING, ACTIVE, with intents and a thread), bindings and events keeps every row byte-identical (row counts and a checksum over each existing table before and after), `PRAGMA foreign_key_check` is empty, and the new tables are empty. |
| Epoch tuple unchanged | `ReadLifecycleTuple` over the upgraded database equals the pre-upgrade tuple for every epoch. |
| Fail closed after upgrade | On the upgraded, empty registry, `RequireSessionThreadIdentity` returns `ErrSessionThreadIdentityUnverified` for every epoch. |
| Atomicity | A forced failure of the last statement of migration 20 (fault injection through the migration statement list) leaves the database at 19 with no partial table, because the runner applies one migration in one transaction. |
| Rollback by older binary | The v19 migration list opened against a v20 database applies nothing and does not error (the runner only applies versions missing from `schema_migrations`; the test proves it) and existing session operations still pass. The new tables are inert. |
| Rollback of the feature | Reverting the Store method to the unconditional refusal (the `f8418b1` behavior) with the v20 tables present leaves E1 refused. Dropping tables is not part of any rollback. |
| Write rules and replacement attacks | The per-table matrix of 3.6.3, run against the migrated database: every statement form (`INSERT OR REPLACE`, `REPLACE INTO`, `INSERT OR IGNORE`, `INSERT ... ON CONFLICT DO UPDATE`, plain duplicate insert, `UPDATE`, `UPDATE OR REPLACE`, `DELETE`) on every table, every existing-row state, with a before/after comparison of all four tables. |
| Global enrollment fence | A second attempt inserted while any row is `INTENT`, `LOGIN_ISSUED`, `BOUND` or `UNKNOWN` is rejected, for the same and for a different backend and identity, **with plain `INSERT`, `INSERT OR REPLACE`, `REPLACE INTO`, `INSERT OR IGNORE` and `ON CONFLICT DO UPDATE`**; after `CLOSED` the next insert succeeds. Run on the SQLite build the Go driver embeds. The `BEFORE INSERT` trigger is the guard; the partial unique index is a backstop. |
| Attempt transition table | Every pair of states is exercised: each listed transition succeeds with its guard satisfied and aborts with it unsatisfied; every unlisted pair, every `DELETE` and every identity-column `UPDATE` aborts (3.3.2). |
| Rotation rows | The reuse/insert/abort cases of 3.3.1 against real triggers (3.3.1 table). |
| Lineage and rotation edge | The lineage sequences of 6.1 (reviewer's revival sequence, same-account re-enrollment, successive rotations, overlap) and the guards L1 to L3, the successor edge and the `ENABLED` receipt check, against the migrated database; the same sequences run on a database built **without** the lineage guards and without the lineage-dead view must fail (negative controls). |
| Receipts over time | Receipts for several intents of one epoch coexist; a non-increasing `intent_revision` aborts; a receipt inserted without the matching `UPDATE` leaves nothing after rollback. |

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

Sequence, with the durable intent first. The attempt row is the tool's durable record; every
external effect has its own state written **before** the effect:

1. **Fence and intent.** Insert `account_enrollment_attempts` with `state = INTENT`,
   `backend`, `identity_id`, `authorization_ref`, a random `staging_token`, and the start
   time. The global fence (the `BEFORE INSERT` guards of 3.6.2; the partial unique index of 3.1 is only a backstop) makes this insert fail
   while **any** attempt is not `CLOSED`, whatever its backend or identity and whatever
   state it stopped in (`INTENT`, `LOGIN_ISSUED`, `BOUND` or `UNKNOWN`). A failed insert
   sends the tool to reconciliation (3.4), not to a retry. The fence is global rather than
   per account because enrollment is rare, owner-run and sequential, one lock is simpler to
   prove than a family of them, and two staging homes on one host are never needed.
   INTENT is local only: nothing external has been done, so no provider-side effect can exist.
2. Create the staging home (named by `staging_token` under the configured staging root,
   mode `0700`) and open the App Server in it. `account/read` must return the logged-out
   shape (`account` null) and `initialize` must report that exact home. Anything else aborts:
   the tool removes the home and closes the attempt with `INTENT -> CLOSED`
   (`aborted_before_login`, guard in 3.3.2). It may do so only because LOGIN_ISSUED was never
   written, so no login request was ever sent.
3. **Login intent.** Update the attempt `INTENT -> LOGIN_ISSUED`. Only then start the
   device-code login with the existing client method. The user code and URL are shown only
   on the owner's terminal, not logged, not stored, not passed to any agent.
4. On success, `account/read`; compute digests for **every loaded key id** in process.
5. Print only: `type`, `planType`, the short form of the new fingerprint, and any existing
   enrollment it collides with (by registry id). Not the email. The owner confirms by typing
   the `identity_id` back. This confirmation is the binding act: **the owner is stating that
   the account they just logged in is the account that label means.**
6. `EnrollAccountIdentity`, one `BEGIN IMMEDIATE` transaction: apply the per-key
   reuse/insert/abort rules (3.3.1), record `rows_inserted` and `rows_reused`, and move the
   attempt `LOGIN_ISSUED -> BOUND`. A conflict aborts the whole transaction (nothing is
   written) and the attempt stays `LOGIN_ISSUED` for cleanup.
7. **Cleanup.** Ask the App Server to log out, stop it and confirm it exited, remove the
   staging home, and set `cleanup_confirmed = 1`. Then the owner acknowledges (`owner_ack = 1`)
   that the provider-side session is ended (logout may delete only local state; 6.3 R8).
   Only then does the attempt move `BOUND -> CLOSED` (`completed`). Until it is `CLOSED` the
   global fence holds.

**What a crash does.** A crash, power loss or kill at any step leaves the attempt in the last
state written, and that state is by construction not `CLOSED`, so no new enrollment can
start (the case the review found: a crash after step 6 left `BOUND` and previously allowed
the next attempt while cleanup was unconfirmed). The registry rows written at step 6 are
already valid and usable by E1; the fence protects the **staging home and provider session**,
not the rows. Revocation (3.5) is not blocked by the fence: it has no external effect.

#### 3.3.1 Rotation and re-enrollment: reuse, insert, abort

Step 6 runs, for the observed identifier and the label `(backend, identity_id)`, inside one
transaction. "Non-revoked" below always means **ENABLED** (3.1: not revoked and lineage not
dead). Let `E` be **all** ENABLED rows of the label, whatever their key id or identifier kind.

**Step 0 (round 4): the label must be fully verifiable.** If `E` contains a row whose key id
is not in the keyring or whose `identifier_kind` is not the observed kind, the transaction
aborts with `label_has_unverifiable_row` before anything is written. Reason: the method can
only prove "same account" for a row whose key it holds, and a new row must not join (or
silently sit next to) a lineage that was not fully re-verified. The owner resolves it by
revoking the unverifiable row (terminal reason, or `key_rotated` naming its successor) and
enrolling again, or by loading the missing key.

**Lineage of the rows this transaction inserts.** If `E` is non-empty, all rows of `E` share one
lineage (guard L2 makes that an invariant) and every inserted row **joins it**; each row of `E`
was either reused (its fingerprint equals the observed one under its own key, so the observed
account is the account that lineage was enrolled for) or the whole transaction aborted
(`label_bound_to_other_account`). If `E` is empty the transaction generates a **fresh random
`lineage_id`** and every inserted row carries it; a new lineage is never derived from, or
equal to, an ended one (guard L3). The Go method checks the observed account against every row
of `E` before inserting any row; the triggers enforce the shape (L1 to L3) for every other
writer.

Then, once per loaded key id `k`: let `L(k)` be the ENABLED row with label key
`(backend, identity_id, k)` (uniqueness key U1) and `A(k)` the ENABLED row with account
key `(identifier_kind, k, fingerprint_k)` (U2), if any.

| Case for key id `k` | Action |
| --- | --- |
| `L(k)` exists and its fingerprint equals `fingerprint_k` | **Reuse.** Insert nothing, count `rows_reused`. The row is immutable and already says the right thing. |
| `L(k)` exists and its fingerprint differs | **Abort the whole transaction** with `label_bound_to_other_account`. The label is enrolled for a different account under this key. The owner must revoke it first (`account_changed`) and then enroll. |
| `L(k)` does not exist, `A(k)` exists | **Abort the whole transaction** with `duplicate_account`: this account is already enrolled under another label. |
| `L(k)` does not exist, `A(k)` does not exist | **Insert** a row, count `rows_inserted`. |

Rules around the table:

- All key ids are decided in one transaction: either every key id ends with exactly one
  ENABLED row for the label whose fingerprint equals the observed one, or nothing is
  written. A partial result (one key reused, another conflicting) cannot commit.
- U1 and U2 are not weakened. Reuse never inserts, so it cannot collide; an insert happens
  only when no ENABLED row exists under that key's U1 and U2 key, so it cannot collide
  either. The triggers stay as the backstop for any writer that skips this method.
- **Key rotation**: key `A` is already enrolled and key `B` was added. The owner logs in
  once; for `A` the row exists and matches (reuse), for `B` no row exists (insert). Result:
  `rows_reused = 1`, `rows_inserted = 1`. If the owner logs in as a different account by
  mistake, `A` is a `label_bound_to_other_account` abort, not a second row.
- **Repeat after success**: a re-run for the same account and label reuses every row
  (`rows_inserted = 0`); the attempt still goes through the full state machine, because the
  staging login still happened.
- **Account changed** (and every terminal revocation, same account or not): revoke the label
  (`account_changed`, `owner_revoked`, ...), then enroll. The lineage is dead, so `E` is empty,
  `L(k)` and `A(k)` are absent and the insert proceeds with a **fresh lineage**. The old rows
  stay as history and their receipts stay blocked **for good**: a dead lineage is never
  joined, so enrolling a different account, or even the same account again, cannot restore
  authorization to the old receipts (3.5, matrix rows 28 to 31). New epochs use the new
  rows.
- **Rotation chain**: key `A` -> `B` -> `C` over time keeps one lineage; each retirement is a
  `key_rotated` revocation naming the next row. A terminal revocation anywhere in the chain
  ends all of it.
- E1 uses the stricter reading described in 2.5 and 4.2 S5, so a label that ever holds two
  ENABLED rows that disagree is refused rather than passed.

#### 3.3.2 Attempt state machine and transition table

States: `INTENT` (local only), `LOGIN_ISSUED` (a provider login may exist), `BOUND`
(registry rows written, cleanup pending), `UNKNOWN` (the tool lost track of an effect),
`CLOSED` (terminal). Every state except `CLOSED` holds the global fence.

| From | To | Written by | Guard enforced by the trigger |
| --- | --- | --- | --- |
| `INTENT` | `LOGIN_ISSUED` | enrollment tool, immediately before the login request | none beyond the table |
| `INTENT` | `CLOSED` | enrollment tool, or reconciliation | `closed_reason = 'aborted_before_login'` **and** `cleanup_confirmed = 1`. `owner_ack` is not required: the OLD state `INTENT` proves no login request was ever issued, because `LOGIN_ISSUED` is written first. The staging home is removed (`cleanup_confirmed`). **This is the transition the first version forbade; it is needed because a failed step 2 would otherwise leave the fence held forever by an attempt that never touched the provider.** |
| `INTENT` | `UNKNOWN` | reconciliation | the tool died and the staging home state is not confirmed |
| `LOGIN_ISSUED` | `BOUND` | `EnrollAccountIdentity`, same transaction as the registry rows | trigger: `rows_inserted + rows_reused >= 1`. That the sum equals the number of loaded key ids is checked by `EnrollAccountIdentity` in Go, because a trigger cannot see the keyring |
| `LOGIN_ISSUED` | `CLOSED` | enrollment tool or reconciliation | `closed_reason = 'login_failed'`, `cleanup_confirmed = 1` **and** `owner_ack = 1` (the owner attests that no provider session remains or that it was ended by hand) |
| `LOGIN_ISSUED` | `UNKNOWN` | reconciliation, or the tool on a failed cleanup | none |
| `BOUND` | `CLOSED` | enrollment tool | `closed_reason = 'completed'`, `cleanup_confirmed = 1` **and** `owner_ack = 1` |
| `BOUND` | `UNKNOWN` | the tool on a failed cleanup | none |
| `UNKNOWN` | `CLOSED` | reconciliation (3.4) | `closed_reason = 'reconciled'`, `cleanup_confirmed = 1` **and** `owner_ack = 1` |

Every other pair aborts (including any move out of `CLOSED`, any backward move, any
`UNKNOWN -> INTENT` or `-> LOGIN_ISSUED` or `-> BOUND`), and so does every `DELETE`. The
`CHECK ((state = 'CLOSED') = (closed_reason IS NOT NULL))` in 3.1 keeps the reason and the
terminal state in step. `cleanup_confirmed` and `owner_ack` only go `0 -> 1`.

Why `LOGIN_ISSUED -> BOUND` rather than a direct `INTENT -> BOUND`: the extra state is the
durable intent for the one external effect (the provider login), written before it, so a
crash between "login requested" and "bind committed" is distinguishable from a crash before
any login.

Re-running a completed enrollment is not a shortcut around the fence: it is a new attempt
and needs the previous one `CLOSED`.

### 3.4 Reconciling an incomplete enrollment attempt

An incomplete attempt (`INTENT`, `LOGIN_ISSUED`, `BOUND` or `UNKNOWN`) means a staging
directory, a staging App Server process or a provider-side OAuth session may still exist.
At startup the tool looks for such an attempt **before** anything else and, if one exists,
runs only reconciliation:

1. Show the attempt (backend, identity_id, state, start time, `staging_token`; never an
   identifier or code).
2. Clean up idempotently: stop any process still running in the staging home, remove the
   directory named by `staging_token` if present, and record `cleanup_confirmed = 1` when it
   is verified absent. A directory that cannot be removed leaves the attempt as it is (or
   `UNKNOWN`).
3. For an attempt that reached `LOGIN_ISSUED`, `BOUND` or `UNKNOWN`, the owner ends any
   provider-side session by hand and acknowledges (`owner_ack = 1`).
4. Close it with the guarded transition for its state (3.3.2). For `BOUND`, the registry rows
   are read back and reported (`rows_inserted`/`rows_reused` against the registry); they are
   not rewritten.

A new enrollment is refused until the fence is clear. This follows AGENTS.md "an unknown
outcome is never permission to retry".

### 3.5 Revocation and B5

**Revocation** is an insert into `account_identity_revocations` by an owner-run command, with
a reason code and an `authorization_ref`. Effects:

| Situation | Effect |
| --- | --- |
| New epoch, STARTING, no intent | `RequireSessionThreadIdentity` refuses (`registry_revoked`); E1 not taken. |
| Epoch with a valid receipt (its current intent or thread exists) | New work is refused: `StartThread` return of a bound thread, `VerifyThread` and any future turn admission call the full gate and get `registry_revoked`. |
| Pinned epoch, thread start outcome UNKNOWN | `Reconcile` (observation-only: lists threads, sends nothing to the model) stays admitted through the valid-receipt gate, so an UNKNOWN epoch is never stuck forever behind a revocation. |
| Referenced row revoked with `key_rotated` (found in round 3, made lineage-bound in round 4) | Does **not** block **while the row's lineage is alive**. Without this, step (3) of key rotation (2.5) would have blocked every running epoch whose receipt names the old-key row, although the account is unchanged. Round 3 accepted *any* ENABLED row of the label as the successor, which the second review broke: rotation, then a terminal revocation of the successor, then another account enrolled under the label made the old receipt valid again. The gate now asks about the **lineage**: the receipt is valid only if no row of the lineage carries a terminal revocation (`account_identity_lineage_dead`) and at least one row of the lineage is ENABLED. The revocation insert is refused unless it names an ENABLED successor of the same lineage under another key (3.6.2), and the lineage only ever grows by an enrollment that matched the same account (3.3.1), so the exception cannot be used to retire the only row of a label, or to hand a receipt to another account. |
| Terminal revocation of any row of a lineage (`owner_revoked`, `b5_withdrawn`, `account_changed`, `compromise_suspected`) | Ends the **whole lineage**, also its rows that rotation retired earlier. The revoked row's own `key_rotated` revocation cannot be rewritten (append-only; the primary-key guard refuses a second revocation), so the lineage is what carries the verdict. The command revokes every ENABLED row of the lineage in one transaction for tidiness; correctness does not depend on it (a still-unrevoked sibling is no longer ENABLED either). |
| Same label, new account or the same account again | Owner revokes (terminal), enrolls again: a new registry id in a **fresh lineage**. Old receipts keep naming the old lineage and stay blocked, whatever is enrolled later under the label (reviewer's revival sequence, matrix rows 28 to 31). New epochs, and a later E1 of an epoch whose intent was cleared, use the new row. |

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
  each enrollment attempt records its own `authorization_ref` at step 1 (3.3).
- `codex-a` enrollment records the owner instruction it relies on, in the same field.
- Withdrawing B5 means revoking the `codex-b` entries with `b5_withdrawn`.
- This design does not close B5. Using the enrolled B entry for a real Session turn is still
  P28-T6 work behind B5, G-LIFECYCLE and D23.

### 3.6 Write rules per table: append-only, no REPLACE, collision means abort

Both reviews found the same class of defect: a guard written for `UPDATE` and `DELETE` (or for
an ordinary duplicate `INSERT`) that a replacement-style statement walks around. The production
Store does not enable `recursive_triggers`, so the implicit delete performed by `INSERT OR
REPLACE`, `REPLACE INTO` or `UPDATE OR REPLACE` **does not fire `BEFORE DELETE` triggers**, and
SQLite resolves a unique-index conflict by deleting the old row before the new one is written.
Round 3 states one rule for every table this design adds and checks it with an executable
probe on the repository's SQLite driver (3.6.2).

#### 3.6.1 The rule

1. **Append-only.** A row, once inserted, is never changed or removed, except the listed
   state transitions of `account_enrollment_attempts` (3.3.2). `UPDATE` and `DELETE` abort.
2. **No REPLACE, no IGNORE, no UPSERT overwrite.** No statement form may overwrite an
   existing row or silently skip a conflicting one: `INSERT OR REPLACE`, `REPLACE INTO`,
   `UPDATE OR REPLACE`, `INSERT OR IGNORE` and `INSERT ... ON CONFLICT DO UPDATE` all end in
   an error and leave every table unchanged. A silently ignored enrollment insert would
   look like success to the caller.
3. **Collision means abort, decided by a `BEFORE INSERT` trigger.** Every table has a
   `BEFORE INSERT` guard that tests for an existing row with the same key and raises
   `ABORT`. `BEFORE INSERT` triggers run before SQLite resolves any conflict, for every
   statement form above, so the guard does not depend on delete triggers or on turning
   `recursive_triggers` on. Primary keys are guarded explicitly; a unique index is never
   the guard (it only chooses *how* the old row is deleted).
4. **One key space per table.** The four tables are `WITHOUT ROWID` (round 3 changes
   `account_enrollment_attempts`, which still had an implicit rowid), so there is no second
   key to collide on and no explicit-`rowid` attack.
5. **Rows enter the table in their initial shape.** An attempt can only be inserted as
   `INTENT` with flags 0, no `closed_reason` and zero row counters, so a `CLOSED` or `BOUND`
   row cannot be forged by insert to open the fence or fake history.
6. **Guards live in the schema, not in the Go code.** A raw SQL writer, a repair script or a
   second code path meets the same triggers. The Go methods apply the same checks first so
   that the error is typed, not so that the guard exists.
7. **Referents survive.** Because registry ids can never be overwritten (rule 3), a
   receipt's `registry_id` always resolves to the row it was written for. The gate still
   cross-checks the referent's label against the epoch's (5.2), as a second line.
8. **Lineage is immutable and terminal revocation is final** (round 4). A row's `lineage_id`
   is set at insert and never changes (rule 1); a lineage id that has existed is never reused
   for a new row once the label has no ENABLED row (L3); a revocation other than `key_rotated`
   ends the lineage and nothing in the schema can un-end it. A label is a reusable name; a
   lineage is the identity of one enrollment chain, and receipts are judged by the lineage.

Not covered, and not claimed: schema tampering (`DROP TRIGGER`, `PRAGMA writable_schema`),
file-level edits, restoring an older database copy, and a writer with database access who
**inserts a new, valid-looking row** for a label that has none, or a row that claims a live
lineage without the Go enrollment having verified the account (nothing in SQL can tell an
owner's enrollment from a raw insert, and a trigger cannot compute the keyed digest; the registry is only as trustworthy as the set of
processes that can write the database file, which is the same trust the lifecycle tables
already rest on). Inherited and unchanged: `session_events` has no immutability triggers at
`f8418b1`; this design writes `epoch.identity_mismatch` with `ON CONFLICT(id) DO NOTHING` and
no admission decision reads an event, so a forged or deleted event cannot change E1.

#### 3.6.2 The guard set, checked on the repository's driver

The SQL below is the guard set for the four tables of 3.1 (the DDL of 3.1 is authoritative
for the tables; the receipts' extra check that the epoch is STARTING and carries the same label
needs the `session_epochs` columns and is described in 3.1 rather than reproduced). It is a
design sketch, not the migration literal.

```sql
-- registry: append-only
CREATE TRIGGER air_no_update BEFORE UPDATE ON account_identity_registry BEGIN SELECT RAISE(ABORT,'registry is append-only'); END;
CREATE TRIGGER air_no_delete BEFORE DELETE ON account_identity_registry BEGIN SELECT RAISE(ABORT,'registry is append-only'); END;
CREATE TRIGGER air_pk_collision BEFORE INSERT ON account_identity_registry
  WHEN EXISTS (SELECT 1 FROM account_identity_registry r WHERE r.id = NEW.id)
  BEGIN SELECT RAISE(ABORT,'registry id collision'); END;
CREATE TRIGGER air_u1 BEFORE INSERT ON account_identity_registry
  WHEN EXISTS (SELECT 1 FROM account_identity_enabled r WHERE r.backend=NEW.backend AND r.identity_id=NEW.identity_id AND r.key_id=NEW.key_id)
  BEGIN SELECT RAISE(ABORT,'U1 label key'); END;
CREATE TRIGGER air_u2 BEFORE INSERT ON account_identity_registry
  WHEN EXISTS (SELECT 1 FROM account_identity_enabled r WHERE r.identifier_kind=NEW.identifier_kind AND r.key_id=NEW.key_id AND r.fingerprint=NEW.fingerprint)
  BEGIN SELECT RAISE(ABORT,'U2 account key'); END;
-- lineage (round 4): one label and kind per lineage; a label with an ENABLED row is joined, never forked;
-- a lineage id that exists is never reused for a label that has no ENABLED row
CREATE TRIGGER air_lineage_label BEFORE INSERT ON account_identity_registry
  WHEN EXISTS (SELECT 1 FROM account_identity_registry r WHERE r.lineage_id=NEW.lineage_id
               AND (r.backend<>NEW.backend OR r.identity_id<>NEW.identity_id OR r.identifier_kind<>NEW.identifier_kind))
  BEGIN SELECT RAISE(ABORT,'a lineage belongs to one label and one identifier kind'); END;
CREATE TRIGGER air_lineage_join BEFORE INSERT ON account_identity_registry
  WHEN EXISTS (SELECT 1 FROM account_identity_enabled r WHERE r.backend=NEW.backend AND r.identity_id=NEW.identity_id AND r.lineage_id<>NEW.lineage_id)
  BEGIN SELECT RAISE(ABORT,'the label has an enabled lineage: a new row must join it'); END;
CREATE TRIGGER air_lineage_fresh BEFORE INSERT ON account_identity_registry
  WHEN NOT EXISTS (SELECT 1 FROM account_identity_enabled r WHERE r.backend=NEW.backend AND r.identity_id=NEW.identity_id)
   AND EXISTS (SELECT 1 FROM account_identity_registry r WHERE r.lineage_id=NEW.lineage_id)
  BEGIN SELECT RAISE(ABORT,'the label has no enabled row: the lineage must be new'); END;
-- revocations: append-only, one per registry row
CREATE TRIGGER aiv_no_update BEFORE UPDATE ON account_identity_revocations BEGIN SELECT RAISE(ABORT,'revocations are append-only'); END;
CREATE TRIGGER aiv_no_delete BEFORE DELETE ON account_identity_revocations BEGIN SELECT RAISE(ABORT,'revocations are append-only'); END;
CREATE TRIGGER aiv_pk_collision BEFORE INSERT ON account_identity_revocations
  WHEN EXISTS (SELECT 1 FROM account_identity_revocations v WHERE v.registry_id = NEW.registry_id)
  BEGIN SELECT RAISE(ABORT,'revocation collision'); END;
-- a successor row succeeds exactly one predecessor (a unique index would DELETE the other revocation under REPLACE, so it is a guard)
CREATE TRIGGER aiv_successor_unique BEFORE INSERT ON account_identity_revocations
  WHEN NEW.successor_id IS NOT NULL AND EXISTS (SELECT 1 FROM account_identity_revocations v WHERE v.successor_id = NEW.successor_id)
  BEGIN SELECT RAISE(ABORT,'a successor row succeeds exactly one predecessor'); END;
-- receipts: append-only, monotonic, ENABLED referent
CREATE TRIGGER seip_no_update BEFORE UPDATE ON session_epoch_identity_pins BEGIN SELECT RAISE(ABORT,'receipts are append-only'); END;
CREATE TRIGGER seip_no_delete BEFORE DELETE ON session_epoch_identity_pins BEGIN SELECT RAISE(ABORT,'receipts are append-only'); END;
CREATE TRIGGER seip_pk_collision BEFORE INSERT ON session_epoch_identity_pins
  WHEN EXISTS (SELECT 1 FROM session_epoch_identity_pins p WHERE p.epoch_id = NEW.epoch_id AND p.intent_revision = NEW.intent_revision)
  BEGIN SELECT RAISE(ABORT,'receipt collision'); END;
CREATE TRIGGER seip_enabled BEFORE INSERT ON session_epoch_identity_pins
  WHEN NOT EXISTS (SELECT 1 FROM account_identity_enabled r WHERE r.id = NEW.registry_id)
  BEGIN SELECT RAISE(ABORT,'a receipt can only name an ENABLED registry row'); END;
CREATE TRIGGER seip_monotonic BEFORE INSERT ON session_epoch_identity_pins
  WHEN EXISTS (SELECT 1 FROM session_epoch_identity_pins p WHERE p.epoch_id = NEW.epoch_id AND p.intent_revision >= NEW.intent_revision)
  BEGIN SELECT RAISE(ABORT,'receipt revision must increase'); END;
-- attempts: insert guards (run before SQLite resolves any uniqueness conflict, so REPLACE/IGNORE/UPSERT never get to delete or skip)
CREATE TRIGGER aea_insert_fence BEFORE INSERT ON account_enrollment_attempts
  WHEN EXISTS (SELECT 1 FROM account_enrollment_attempts a WHERE a.state <> 'CLOSED')
  BEGIN SELECT RAISE(ABORT,'an enrollment attempt is incomplete'); END;
CREATE TRIGGER aea_insert_id BEFORE INSERT ON account_enrollment_attempts
  WHEN EXISTS (SELECT 1 FROM account_enrollment_attempts a WHERE a.id = NEW.id)
  BEGIN SELECT RAISE(ABORT,'attempt id collision'); END;
CREATE TRIGGER aea_insert_start BEFORE INSERT ON account_enrollment_attempts
  WHEN NOT (NEW.state='INTENT' AND NEW.cleanup_confirmed=0 AND NEW.owner_ack=0 AND NEW.closed_reason IS NULL AND NEW.rows_inserted=0 AND NEW.rows_reused=0)
  BEGIN SELECT RAISE(ABORT,'an attempt starts as INTENT'); END;
CREATE TRIGGER aea_no_delete BEFORE DELETE ON account_enrollment_attempts BEGIN SELECT RAISE(ABORT,'attempts are never deleted'); END;
CREATE TRIGGER aea_update_identity BEFORE UPDATE ON account_enrollment_attempts
  WHEN NEW.id<>OLD.id OR NEW.backend<>OLD.backend OR NEW.identity_id<>OLD.identity_id OR NEW.authorization_ref<>OLD.authorization_ref
    OR NEW.staging_token<>OLD.staging_token OR NEW.started_at<>OLD.started_at
    OR NEW.cleanup_confirmed<OLD.cleanup_confirmed OR NEW.owner_ack<OLD.owner_ack
  BEGIN SELECT RAISE(ABORT,'attempt identity columns and flags are monotonic'); END;
CREATE TRIGGER aea_update_transition BEFORE UPDATE ON account_enrollment_attempts
  WHEN NEW.state<>OLD.state AND NOT (
       (OLD.state='INTENT' AND NEW.state IN ('LOGIN_ISSUED','UNKNOWN'))
    OR (OLD.state='LOGIN_ISSUED' AND NEW.state IN ('BOUND','UNKNOWN'))
    OR (OLD.state='BOUND' AND NEW.state='UNKNOWN')
    OR (OLD.state='INTENT' AND NEW.state='CLOSED' AND NEW.closed_reason='aborted_before_login' AND NEW.cleanup_confirmed=1)
    OR (OLD.state='LOGIN_ISSUED' AND NEW.state='CLOSED' AND NEW.closed_reason='login_failed' AND NEW.cleanup_confirmed=1 AND NEW.owner_ack=1)
    OR (OLD.state='BOUND' AND NEW.state='CLOSED' AND NEW.closed_reason='completed' AND NEW.cleanup_confirmed=1 AND NEW.owner_ack=1)
    OR (OLD.state='UNKNOWN' AND NEW.state='CLOSED' AND NEW.closed_reason='reconciled' AND NEW.cleanup_confirmed=1 AND NEW.owner_ack=1))
  BEGIN SELECT RAISE(ABORT,'transition not allowed'); END;
CREATE TRIGGER aea_update_closed BEFORE UPDATE ON account_enrollment_attempts
  WHEN OLD.state='CLOSED'
  BEGIN SELECT RAISE(ABORT,'CLOSED is terminal'); END;
CREATE TRIGGER aea_update_bound BEFORE UPDATE ON account_enrollment_attempts
  WHEN NEW.state='BOUND' AND OLD.state<>'BOUND' AND NEW.rows_inserted + NEW.rows_reused < 1
  BEGIN SELECT RAISE(ABORT,'BOUND needs at least one registry row'); END;
-- a key_rotated revocation names its successor: an ENABLED row of the SAME lineage, another row, under another key id
CREATE TRIGGER aiv_key_rotated BEFORE INSERT ON account_identity_revocations
  WHEN NEW.reason_code = 'key_rotated' AND NOT EXISTS (
    SELECT 1 FROM account_identity_registry old JOIN account_identity_enabled succ ON succ.id = NEW.successor_id
     WHERE old.id = NEW.registry_id AND succ.id <> old.id AND succ.lineage_id = old.lineage_id AND succ.key_id <> old.key_id)
  BEGIN SELECT RAISE(ABORT,'key_rotated needs an enabled successor row of the same lineage'); END;
```

How it was checked (round 3, a scratch program outside the repository; the sources and logs
are kept next to `RESULT.md` in `probe-r3/`, not in the repository):

- Driver `modernc.org/sqlite v1.34.5` (the version in `go.mod`), SQLite 3.46.0, in-memory
  database, `foreign_keys=ON`, `recursive_triggers=0` (the Store's settings), one connection.
- 98 checks, all passing: for each of the four tables, each statement form of rule 2 plus
  plain duplicate `INSERT`, `UPDATE`, `UPDATE OR REPLACE` of the key, and `DELETE`, against an
  existing attempt in each of `INTENT`, `LOGIN_ISSUED`, `BOUND`, `UNKNOWN`, `CLOSED`, against
  a referenced, an unreferenced and a revoked registry row, and against existing revocation
  and receipt rows. After **every** rejected statement the probe compares the complete
  contents of all four tables with a snapshot taken before it (so "unchanged" means the
  original row is byte-identical, and a receipt's join to the registry still returns the
  original key id and fingerprint). Controls confirm that a plain insert is admitted after
  `CLOSED`, that a higher-revision receipt for the same epoch is admitted, and that a
  `key_rotated` revocation is admitted once a successor row exists.
- Negative control: with the six insert-time guards removed (`air_pk_collision`,
  `aea_insert_fence`, `aea_insert_id`, `aiv_pk_collision`, `seip_pk_collision`,
  `seip_monotonic`) the same probe fails 88 checks, including both review counterexamples
  (the second attempt's `INSERT OR REPLACE` deleting a `LOGIN_ISSUED` attempt, and the
  registry row behind an existing receipt being replaced by a different key id and
  fingerprint). So the probe detects the defect it is meant to prevent.
- What this proves: the SQL sketch behaves as stated on this driver and version for the
  enumerated statements. What it does not prove: the final migration literal, file-backed or
  concurrent connections, statement forms not listed, or anything about production data.

Round 4 probe (lineage, same driver and settings; sources and logs in
`_inputs/claude-r5a2f-20261009/probe-r4/`, outside the repository):

- **RED first on the candidate.** The reviewer's schema (byte-identical to the round 3 sketch,
  SHA-256 `882b9e40...888c57`) with the same scenarios, asserting the *desired* behavior:
  5 failures of 19 checks: the revival after rotation -> terminal successor revocation ->
  different account under the label (the review's sequence), the same sequence with the same
  account re-enrolled, and the same after two successive rotations. The reviewer's own
  counterexample program prints the same revival (copied to `reviewer-independent-probe.log`).
- **GREEN on the round 4 sketch**: 54 checks, 0 failures. They cover the sequences above (old
  receipts refused, a fresh epoch admitted on the new enrollment), the lineage guards L1 to
  L3 with raw inserts (fresh lineage into a live label, a lineage claimed by another label,
  kind or backend, reuse of an ended lineage id), the successor edge (no successor, itself,
  another lineage, missing, revoked, already named; `INSERT OR REPLACE`, `REPLACE INTO`,
  `INSERT OR IGNORE`, `ON CONFLICT DO UPDATE`, `UPDATE`, `DELETE` and an attempted upgrade of a
  `key_rotated` revocation to a terminal reason), the overlap case (terminal revocation of
  one of two ENABLED rows), receipts on non-ENABLED rows, and the enrollment rules around a
  live label (`label_bound_to_other_account`, `label_has_unverifiable_row`). Every rejected
  statement is followed by a byte comparison of all four tables.
- **Regression**: the round 3 probe (98 checks) was ported to the new column lists and passes
  unchanged in intent: 98 PASS, 0 failures.
- **Negative controls**: without the five new insert-time guards (`air_lineage_label`,
  `air_lineage_join`, `air_lineage_fresh`, `aiv_successor_unique`, `seip_enabled`) 17 of 53
  checks fail; with the dead-lineage view emptied (terminal revocation no longer reaches the
  lineage) 5 of 54 fail; with the new schema but the round 3 label-based gate query 7 of 54
  fail, including the review's revival. So the new tests can fail, and the gate query matters
  as much as the schema.
- Limits: the gate is modelled as a SQL query; the Go gate, the enrollment method and the
  per-epoch label check on receipts are not implemented, only sketched; in-memory, one
  connection.

#### 3.6.3 Matrix: one row per table (all become tests in the slice)

Every row asserts: the statement fails (an error, never a silent success); the complete
contents of the table, and of the tables that reference it, are byte-identical afterwards;
and no external effect was started (the enrollment tool's fake login counter and the fake
App Server's `thread/start` counter stay at their previous values).

| Table | Statement forms attacked | Existing-row states and variations | Extra assertions |
| --- | --- | --- | --- |
| `account_enrollment_attempts` | `INSERT OR REPLACE`, `REPLACE INTO`, `INSERT OR IGNORE`, `INSERT ... ON CONFLICT(id) DO UPDATE`, plain `INSERT`; `UPDATE OR REPLACE` of `id`; `UPDATE` of state backward or out of `CLOSED`; `DELETE` | existing attempt in each of `INTENT`, `LOGIN_ISSUED`, `BOUND`, `UNKNOWN`, `CLOSED`; the new row with a different id, with the **same** id as the existing row, and inserted directly as `CLOSED` or `BOUND`; a `CLOSED` history row plus a separate incomplete row, attacking the history row's id | the original row, including `updated_at`, flags and counters, is identical; the fence still refuses a plain insert afterwards; the tool does not submit a login; only the guarded reconciliation transition (3.4) releases the fence, after which a plain insert is admitted (control) |
| `account_identity_registry` | `INSERT OR REPLACE`, `REPLACE INTO`, `INSERT OR IGNORE`, `INSERT ... ON CONFLICT(id) DO UPDATE`, plain `INSERT`; `UPDATE OR REPLACE` of `id` onto another row; `UPDATE`; `DELETE` | existing row that is referenced by a receipt, unreferenced, and revoked; the attacking row with the **same id** and each of `key_id`, `fingerprint`, `identifier_kind`, `backend`, `identity_id` varied **independently** and all together, and with identical content; a different id that collides on U1 and, separately, on U2; **lineage (round 4)**: a new row for a live label with a fresh lineage id, with the lineage id of another label, backend or kind, and, for a label with no ENABLED row, with the id of an ended lineage (revival), each by every insert form; the control is a joining row, then a fresh lineage after the label has no ENABLED row | the registry rows are identical; every existing receipt still joins to its original `key_id`, `fingerprint`, label and kind (and `lineage_id`); the gate result for the epoch is unchanged |
| `account_identity_revocations` | same five insert forms on an existing `registry_id` (different reason); `UPDATE`; `UPDATE OR REPLACE` of the key; `DELETE` (un-revoke); insert for a `registry_id` that does not exist; `key_rotated` without a successor | existing revocation of each reason code; registry row revoked once and attacked twice; **round 4**: `key_rotated` with no successor, naming itself, a row of another lineage, a missing row, a revoked row or a row already named by another revocation; a terminal reason carrying a successor; an attempt to rewrite a `key_rotated` revocation into a terminal one (`INSERT OR REPLACE`, `UPDATE`) | the revoked row stays revoked with the original reason, successor and time; `key_rotated` naming an ENABLED same-lineage successor is admitted, and so is the next link of a chain (control); a terminal revocation of any row of a lineage makes the receipts of all its rows (including rotated-out ones) refuse |
| `session_epoch_identity_pins` | same five insert forms on an existing `(epoch_id, intent_revision)` retargeting `registry_id`; insert with a lower or an equal `intent_revision`; `UPDATE`; `UPDATE OR REPLACE`; `DELETE` | one epoch with receipts for several intents; a receipt for the current intent and one for an earlier intent; **round 4**: a new receipt naming a revoked row, and one naming an unrevoked row of a dead lineage | every receipt row identical; the receipt for the current intent still validates the epoch and the earlier one still does not; a higher-revision receipt is admitted (control); the two non-ENABLED receipts are refused |
| `session_events` (existing, inherited) | the design's only write is `INSERT ... ON CONFLICT(id) DO NOTHING` | the recurrence rows of 4.5 | no admission decision reads `session_events` (asserted by a test that deletes every identity event and re-runs the gate: same result); the missing immutability triggers are reported as an inherited gap, not fixed here |
| `session_epochs` (existing) | the intent `UPDATE` of `RecordLifecycleEpochThreadIntent`, which gains the receipt insert before it; existing R5-A2 triggers unchanged | an epoch replaced by `INSERT OR REPLACE` under the same id with another `identity_id` after a receipt exists | the gate's label cross-check (5.2) turns the receipt into `registry_missing`; this is the one place the design relies on a check instead of a guard, because `session_epochs` belongs to the lifecycle surface this design does not change |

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
| S5 | `RecordLifecycleEpochThreadIntent` with `Identity = observation`. One `BEGIN IMMEDIATE` transaction: re-read the tuple and require `== Expect`; read the epoch's `(backend, identity_id)`; find ENABLED registry rows for it; let `R` be the ENABLED rows whose `key_id` is among the observed ids; require `R` non-empty and **every** row of `R` to equal the observed digest for its key id (constant-time, in Go; a row whose key id is not loaded is ignored, and if none is loaded the result is `key_unavailable`); insert a **receipt** `(epoch_id, intent_revision = epoch.revision + 1, intent_at, registry_id)`; write the intent `UPDATE` (existing statement with its `login_fence_generation IS NULL` predicate); commit. The receipt belongs to this attempt only (4.2.1). | **yes, first and only mutation** | rollback; no intent; typed error; S9 |
| S6 | Only now `thread/start` on the same App Server connection, exactly as today. | external | existing UNKNOWN handling |
| S7 | `ResolveSessionEpochThreadStart` (existing). | yes | existing |
| S8 | Close the App Server (existing). | no | existing |
| S9 | On any S1, S3 or S5 identity refusal: `RecordSessionIdentityRefusal` inserts one deduplicated `epoch.identity_mismatch` event (4.4), in its own transaction, after re-reading the tuple. | event only | failure to insert changes nothing: the refusal already happened |

Why this order is safe:

- **Durable intent first.** The only external mutation of E1 is `thread/start`. Its intent
  (S5) is written before it, and S5 is the same transaction as the identity decision, so there
  is no committed state with an intent and no receipt for it, and none with a receipt on a revoked entry
  (the registry is read inside the transaction; revocation inserts take the same write lock).
- **No intent on refusal.** S5 aborts before the `UPDATE`. R5-A2-f requires "no intent, no
  `thread/start`"; both hold.
- **Read before write.** S3 changes nothing, so a retry after any S1 to S3 failure is safe
  (unlike a mutation). It is still bounded by the lease and by event deduplication.
- **Same connection.** S3 and S6 use one App Server process, so the account that was read
  is, absent a mid-process credential reload, the one `thread/start` runs under. Whether the
  App Server re-reads credentials mid-process is unknown (6.3, R7).

### 4.2.1 Receipts are per attempt: a second E1 verifies afresh

The first version made the epoch pin write-once per epoch. That blocks a legitimate second
E1: after a definite `thread/start` refusal (E5r) or an authorized fenced clearance (E5) the
epoch returns to STARTING with its intent cleared and the lifecycle allows a new E1, but a
one-row-per-epoch pin would already exist, so the second attempt could neither insert a pin
nor safely reuse the first. Decision: **attempt-specific receipts with fresh verification on
every E1.** Reuse of an old receipt is rejected, because the credentials in the guest may have
changed between the attempts (a refusal is exactly the moment an operator tends to log in
again), so a verdict about the first attempt says nothing about the second.

A receipt is identified by `(epoch_id, intent_revision)`, where `intent_revision` is the epoch
revision that the intent write produces. Revisions only increase, so two intents of one epoch
never share one. It is **valid** exactly while the epoch's current intent is the one it was
written for: `epoch.thread_start_intent_at` is not NULL and equals `receipt.intent_at`, and
`receipt.intent_revision` is the highest of the epoch's receipts. When E5 or E5r clears the
intent, no receipt is valid and the epoch is again "STARTING with no intent". Old receipts
stay as history (append-only).

```text
state                                   how it changes
PRE_E1   STARTING, no intent,           --S1..S5 succeed (receipt R_n + intent, one transaction)-->  VERIFIED(R_n)
         no valid receipt
VERIFIED(R_n)  STARTING, intent set     --thread/start succeeds, thread bound (E2)------------------>  BOUND(R_n)   ACTIVE
                                        --ambiguous outcome (E3)------------------------------------>  UNKNOWN(R_n)
                                        --definite refusal (E5r)------------------------------------>  PRE_E1  (intent cleared)
UNKNOWN(R_n)   intent set, no thread    --observation binds the thread (E4)------------------------>  BOUND(R_n)
                                        --zero threads and a stop fence (E5)------------------------>  PRE_E1  (intent cleared)
BOUND(R_n)                              R_n stays valid until the epoch ends
PRE_E1 after a clearance                R_n is history; the next E1 observes and compares again and writes R_{n+1}
```

Consequences, each tested (6.1):

- After E5r or E5 a second `StartThread` takes the full S1 to S5 path again: fresh
  `account/read`, fresh compare, a new receipt `R_{n+1}` with a higher `intent_revision`.
- If the guest was re-logged-in to another account between the attempts, the second attempt
  is refused (`mismatch`) even though the first passed. The first receipt gives it no credit.
- If the registry entry was revoked between the attempts, the second attempt is refused at S1
  (`registry_revoked`). The first receipt gives it no credit.
- A stale receipt never validates a different intent: the gate compares `intent_at` and
  highest `intent_revision` (5.2).
- The receipt records which registry entry was used, not an observation, so it holds no
  account data. It is not evidence of anything beyond "the compare passed in that
  transaction".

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
  without a confirmed intent. A later `StartThread` reads the tuple; if an intent and its valid receipt
  exist it goes to `reconcileLocked` (observation only), never to a second `thread/start`.
- UNKNOWN after `thread/start` (S6/S7) is the existing machinery (`epoch.thread_ambiguous`,
  `Reconcile`). Identity is not re-compared on `Reconcile`; the receipt written at S5 stands while its intent is the current one (4.2.1).
- Enrollment UNKNOWN is a separate state (3.4).

### 4.5 The `epoch.identity_mismatch` event

- Written with `insertSessionEventTx` (`INSERT ... ON CONFLICT(id) DO NOTHING`), no schema
  change (`session_events` has no event-type constraint at `f8418b1`).
- Observation event class (spec: "fingerprint = the decision tuple plus the canonical observed
  facts"). The first version of this design used only a few epoch and binding fields, which
  omitted the Session and replacement parts of the decision tuple and so could suppress a
  legitimate recurrence. The id is now built from the **complete** tuple:

  ```text
  id = SessionEventID("epoch.identity_mismatch", sessionID, epochID,
         decisionTupleFingerprint(current)...,        // the existing function, unchanged:
                                                      //   Session part  (id, state, revision, workspace-null, foreign_write)
                                                      //   Epoch part    (id, sequence, state, revision, thread/model/effort,
                                                      //                  intent, generation, binding revision, stray, login fence,
                                                      //                  foreign_write, higher-sequence flag)
                                                      //   Binding part  (has-binding, id, generation, vmid, state, revision,
                                                      //                  pending operation/op id/task UPID, foreign_write, stopped revision)
                                                      //   Replacement part (has-replacement, binding id, target generation,
                                                      //                  state, revision, phase, phase op id, target vmid, phase task UPID, ...)
         reason, registry_id, key_id, observed_digest)  // the observed facts, in this order
  ```

  `decisionTupleFingerprint(tuple)` is reused as is, so this event follows exactly the same
  recurrence rule as `epoch.thread_ambiguous` and `epoch.thread_start_unfenced`. `current` is
  the tuple re-read **inside the S9 transaction**, not the S4 tuple, so the id describes the
  rows the event was inserted against. Fields that do not apply are the empty string. A retry
  loop over unchanged rows (same tuple, same reason, same observed account) reproduces the
  same id and inserts nothing; a change in **any** part of the tuple (Session, epoch, binding
  or replacement) or a different observed account or reason yields one new event. The
  observed digest appears only inside the hash input.
- Payload (canonical JSON, a few fields): `{"reason":"mismatch","registry_id":"<id>",
  "key_id":"key-2026a"}`, plus `"observed_registry_id"` when present. Reason is one of
  `mismatch`, `not_authenticated`, `unverifiable`, `registry_missing`, `registry_revoked`,
  `key_unavailable`, `backend_unsupported`. No email, token, claim, digest, plan or error text.
- Optionally a success event `epoch.identity_verified` (payload: registry id, key id) in the
  S5 transaction, for audit. Not required; the receipt is the durable fact.

### 4.6 Failure matrix (extends R5-A2-f)

| # | Condition | Result at E1 | Intent | `thread/start` | Events | Notes |
| --- | --- | --- | --- | --- | --- | --- |
| 1 | Guest logged in to another **enrolled** account | refused `mismatch` | none | none | 1 (`observed_registry_id` set) | the R5-A2-f row |
| 2 | Guest logged in to an **unenrolled** account | refused `mismatch` | none | none | 1 | |
| 3 | `account/read` fails (transport, timeout, EOF, malformed, incomplete) | refused `unverifiable` | none | none | 1 | retry allowed, read-only |
| 4 | `account/read` ok, account null | refused `not_authenticated` | none | none | 1 | API still returns `ErrNotLoggedIn` |
| 5 | `account/read` ok, account present, `type` not `chatgpt` | refused `not_authenticated` | none | none | 1 | |
| 6 | Same failure repeated with an unchanged complete tuple | refused | none | none | 0 new | dedup by id; a change in any Session, epoch, binding or replacement part gives one new event (6.1 recurrence rows) |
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
| 19 | First E1 passed, `thread/start` got a definite JSON-RPC refusal (E5r), intent cleared; second `StartThread` with the guest unchanged | second attempt observes and compares afresh, passes | new intent, new receipt `R_{n+1}` | sent once for this intent | none | the case the first version blocked; the old receipt gives no credit (4.2.1) |
| 20 | As 19, but the guest was re-logged-in to another account between the attempts | second attempt refused `mismatch` | none (previous intent already cleared) | none | 1 (tuple changed, so not suppressed) | fresh verification each attempt |
| 21 | As 19, but the registry entry was revoked between the attempts | second attempt refused `registry_revoked` at S1 | none | none | 1 | |
| 22 | UNKNOWN epoch cleared by a fenced E5 (zero threads, stop fence), then `StartThread` | full S1 to S5 again, new receipt | new | sent once for the new intent | none | the same path as 19 |
| 23 | An ACTIVE or UNKNOWN epoch whose current intent has no matching receipt (pre-registry data, or a receipt for an earlier intent) | gate refuses `registry_missing` | n/a | none | 1 | fails closed; no stale receipt validates a newer intent |
| 24 | A raw writer runs `INSERT OR REPLACE` / `REPLACE INTO` / `OR IGNORE` / `ON CONFLICT DO UPDATE` over the registry row an epoch's receipt names, with a different key id and fingerprint | statement fails; registry unchanged | n/a | n/a | n/a | the second review's counterexample; the receipt still resolves to the original row, the gate result is unchanged (3.6.3) |
| 25 | The same statement forms over a receipt, a revocation, or an attempt row | statement fails; table unchanged | n/a | n/a | n/a | an unresolved `LOGIN_ISSUED` / `BOUND` / `UNKNOWN` attempt is never deleted by a second attempt (the first review's counterexample); no new login is submitted |
| 26 | A key rotation retires the old-key row with `key_rotated` (naming its successor) while an epoch holds a receipt for it | gate continues to admit the epoch | recorded | n/a | none | only while the receipt's **lineage** is alive: no terminal revocation in it and an ENABLED row in it (round 4; round 3 said "a successor of the same label", which was too weak) |
| 27 | `key_rotated` revocation with no ENABLED same-lineage successor (only row of a label, successor missing, itself, another lineage or label, revoked, already named) | revocation insert refused | n/a | n/a | n/a | guards `aiv_key_rotated` and `aiv_successor_unique` in 3.6.2 |
| 28 | The review's sequence: rotation X: key-a -> key-b (receipt for the key-a row), the key-b row revoked `account_changed`, a **different** account Y enrolled under the same label | Y's enrollment is admitted (fresh lineage); the old epoch stays refused `registry_revoked` | n/a | none | 1 on the next attempt | the ended lineage is never joined; a fresh epoch is admitted on Y's row |
| 29 | As 28, but the **same** account X is enrolled again after the terminal revocation | the old epoch stays refused | n/a | none | 1 | re-enrollment starts a new lineage; new epochs use it |
| 30 | Successive rotations a -> b -> c, then a terminal revocation of the c row, then re-enrollment | epochs whose receipts name the a row or the b row are refused | n/a | none | 1 | terminal revocation reaches rows retired earlier; their `key_rotated` revocations were never rewritten |
| 31 | Overlap: two ENABLED rows of one lineage, a terminal revocation of only one | the other row is no longer ENABLED; its receipts are refused; E1 for the label gives `registry_revoked` | n/a | none | 1 | lineage-wide; the command revokes both anyway |
| 32 | Enrollment of an account into a label whose ENABLED rows include one under an unloaded key or another identifier kind | `label_has_unverifiable_row`; nothing written | n/a | none | n/a | step 0 of 3.3.1; the owner revokes the row or loads the key |
| 33 | A raw writer inserts a registry row that claims a live lineage, a fresh lineage into a live label, or an ended lineage id | statement fails (guards L1 to L3), except a row that claims the live lineage of its own label, which no SQL guard can tell from an enrollment | n/a | n/a | n/a | limit stated in 3.1 and 3.6.1 |

Rows 16 to 18 are listed so no reviewer reads the matrix as closing them. Rows 19 to 23 were added in round 2 (receipts per attempt), rows 24 to 27 in round 3 (replacement statements and `key_rotated`), rows 28 to 33 and the rewrite of rows 26 and 27 in round 4 (lineage).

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
  if the epoch has a current intent (thread_start_intent_at not NULL), a thread or a stray:
        r := the epoch's receipt with the highest intent_revision
        if r is absent, or r.intent_at != epoch.thread_start_intent_at
                                                   -> unverified(registry_missing)   // fail closed; a receipt of an
                                                                                      // earlier intent never validates this one
        entry := registry row named by r
        if entry label != epoch (backend, identity_id) -> unverified(registry_missing)
        if entry.lineage_id is DEAD                -> unverified(registry_revoked)
              // DEAD = any row of that lineage carries a revocation whose reason is not
              // key_rotated. This covers the entry's own terminal revocation and the terminal
              // revocation of a successor, so a row rotated out earlier is refused too.
        if entry has a revocation row:             // by the line above its reason is key_rotated
              if no row of entry.lineage_id is ENABLED -> unverified(registry_revoked)
              // otherwise continue: same lineage = same account as the enrollment chain verified,
              // newer key. The gate never looks at other rows of the label: a label is reusable,
              // a lineage is not.
        return nil
  // STARTING with no intent (never started, or cleared by E5/E5r): the next E1 verifies afresh;
  // any receipt the epoch has is history and is not consulted
  rows := ENABLED registry rows for (backend, identity_id)
  if none                                          -> unverified(registry_missing), or registry_revoked if the label has rows but none is ENABLED
  return nil                                       // the compare and the new receipt happen at S5
```

Every refusal wraps `ErrSessionThreadIdentityUnverified` (so `errors.Is` and the existing
service and test behavior hold) with a typed reason the service uses for the S9 event.
`key_unavailable` is decided in the service (the keyring is a service-side object) before S3.

A second method, `RequireSessionThreadObservationIdentity`, is the same minus the revocation
check, and `Reconcile` uses it (D-6). It still requires the valid receipt of the current
intent, so a never-verified epoch cannot be reconciled into existence.

### 5.3 The compare and receipt (store)

`SessionEpochThreadIntentInput` gains `Identity *SessionIdentityObservation`
(`Digests map[string]string`, `Class`). `RecordLifecycleEpochThreadIntent` returns
`ErrSessionThreadIdentityUnverified` when it is nil. The production service always sets it, so
there is no unverified path to an intent through the service. When the compare passes, the
same transaction inserts the receipt first and then writes the intent (3.1, 4.2.1). Without the optional trigger
(3.1), a direct caller could still use an observation it fabricated; the trigger is what makes
the database, not the service, the enforcement point (Q10).

New exported store surface: `EnrollAccountIdentity`, `RevokeAccountIdentity`,
`BeginAccountEnrollment`, `SettleAccountEnrollment`, `ListAccountIdentities` (operator view:
registry id, backend, identity_id, kind, key id, short fingerprint, state, authorization ref;
never an identifier), `RecordSessionIdentityRefusal`. `EnrollAccountIdentity` implements the
reuse/insert/abort rules of 3.3.1; `BeginAccountEnrollment` fails on the global fence and
`SettleAccountEnrollment` applies only the transitions of 3.3.2.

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
| Registry | enroll once; first enrollment generates a fresh lineage and rotation joins the existing one; duplicate label (U1); duplicate fingerprint under another label and under the other backend (U2); same account enrolled under two key ids; revoke; re-enroll after `account_changed`; B5 reference required for `codex-b`. Every statement form against every table: **the per-table matrix 3.6.3** (replacement attacks on attempts, registry, revocations and receipts, with before/after comparison of all four tables and the receipt-referent assertions) |
| Write rules (3.6) | one test per row of 3.6.3 and per statement form of rule 2; the negative control (build a database without the insert-time guards, six in round 3 and five more in round 4, and require the same tests to fail, so a test that cannot fail is caught); `recursive_triggers` is **not** set by any test, to prove the guards do not depend on it; a raw-SQL writer helper that bypasses every Go method is used for all attacks; the gate result for a set of epochs is recorded before and after each attack and must be equal |
| `key_rotated` and lineage (rounds 3 and 4) | revocation refused with no successor, naming itself, a row of another lineage or label, a revoked row, a row already named by another revocation, or with a terminal reason plus a successor; admitted with an ENABLED same-lineage successor; a receipt naming the retired row keeps admitting its epoch while its lineage is alive. **Sequences, each ending with the old epoch refused and a fresh epoch admitted where a row is enrolled** (matrix rows 28 to 31): (a) the reviewer's: rotation X key-a -> key-b, key-b row `account_changed`, a different account enrolled under the label; (b) the same, with the same account enrolled again; (c) successive rotations a -> b -> c, terminal revocation of c, re-enrollment of another and of the same account; (d) overlap: two ENABLED rows, terminal revocation of one; (e) each terminal reason (`owner_revoked`, `b5_withdrawn`, `account_changed`, `compromise_suspected`) in place of `account_changed`. Plus: a new receipt on a revoked or dead-lineage row is refused; the gate result of every earlier epoch is recorded before and after each enrollment and must not change; `label_has_unverifiable_row` for an unloaded key and for another kind; the lineage guards L1 to L3 and the successor uniqueness by raw SQL in every insert form; the negative controls (without the five new guards, with an empty dead-lineage view, with the round 3 label-based gate) must fail these tests |
| Rotation (3.3.1) | key `A` enrolled, key `B` added, same account: `A` reused, `B` inserted (`rows_reused = 1`, `rows_inserted = 1`); repeat run: both reused, nothing inserted; different account under the same label: `label_bound_to_other_account`, nothing written (also when `B` would have been insertable); account enrolled under another label: `duplicate_account`, nothing written; conflict on the second key id rolls back the first key id's insert; after `account_changed` revocation the label inserts again; E1 with two rows that agree passes, with two rows that disagree is refused, with one row whose key is not loaded and one loaded passes on the loaded one, with none loaded gives `key_unavailable` |
| Gate | each reason of 5.2; `Reconcile` gate admits a revoked epoch whose current intent has a valid receipt; a pre-registry epoch with an intent is refused; a receipt of an earlier intent does not validate the current one; a cleared intent returns the gate to the pre-E1 path |
| Receipts (4.2.1) | matrix rows 19 to 23: E5r then second `StartThread` (fresh observation, new receipt with a higher `intent_revision`, old receipt kept, exactly one `thread/start` per intent); re-login to another account between attempts refused; revocation between attempts refused; fenced E5 then second `StartThread`; ACTIVE epoch keeps its receipt valid; a receipt inserted without its intent `UPDATE` leaves nothing after rollback; concurrent second attempts produce one receipt |
| E1 | the matrix rows 1 to 15 against real SQLite: no intent column set, no receipt row, zero `thread/start` calls, event count; revocation racing the intent (row 13); concurrent `StartThread`; commit-unknown path; login fence race in both orders |
| Event recurrence (4.5) | the same refusal with an unchanged complete tuple twice inserts exactly one event. Each part of the tuple is then changed **alone**, with the reason and observed account held constant, and each change inserts exactly one new event: **Session part** (session revision, session state, workspace-volume null flag, session `foreign_write`); **epoch part** (epoch revision, state, intent fields, stray, login fence fields, higher-sequence flag); **binding part** (binding id/generation, state, revision, pending operation, pending op id, stopped revision); **replacement part** (has-replacement flag, replacement binding id, target generation, state, revision, phase, phase op id, target VMID). Then the tail alone: reason, `registry_id`, `key_id`, observed digest. Each row asserts event count before and after. Finally the id equals `SessionEventID(..., decisionTupleFingerprint(current)..., tail...)` for the tuple re-read in the S9 transaction, and differs from the id computed with the S4 tuple when a row changed between S4 and S9 |
| No leakage | after the full suite on a populated database, a scan of every table and of captured logs for the test emails, the test key bytes and the digests (digests only allowed in the registry table) |
| Migration | 3.2 |
| Enrollment tool | happy path through `INTENT -> LOGIN_ISSUED -> BOUND -> CLOSED`; abort on non-null account in the staging home and abort when `initialize` reports another home, each closing `INTENT -> CLOSED (aborted_before_login)` with the staging home removed and **not** requiring `owner_ack`; the same abort attempted after `LOGIN_ISSUED` is refused by the trigger; duplicate fingerprint; owner types the wrong `identity_id`; cancel mid-login (`LOGIN_ISSUED -> CLOSED (login_failed)` only with `cleanup_confirmed` and `owner_ack`); the user code never appears in captured output |
| Enrollment fence and crash points | kill the tool at every step boundary (after INTENT; after staging home creation; after `LOGIN_ISSUED`; after login success; mid-transaction at step 6; after `BOUND`; after cleanup but before `owner_ack`), restart, and assert for each: the leftover attempt is in the last written state, a new enrollment for the same and for another backend is refused by the fence, reconciliation (3.4) cleans up idempotently and can close it only with the guarded transition, and only then does a new attempt start. Specifically the case the review found: crash after `BOUND` with the staging home still present blocks the next enrollment. Registry rows written before the crash stay usable by E1, and revocation is not blocked by the fence. |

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
| R10 | Restart: the receipt survives Controller restart and `VerifyThread` still admits | pass or fail | G-LIFECYCLE environment |

Until R1 to R5 are recorded, no document may describe this registry as proving
authentication, account isolation or readiness. D23 (thread start off until G-LIFECYCLE) is
unaffected by this design.

## 7. Effort, files, owner questions

### 7.1 Effort (worker days, one implementer, excluding review and owner time)

| Slice | Content | Estimate |
| --- | --- | --- |
| S-1 | `internal/codexsession`: normalization, fingerprinter, `ObserveAccount`, redaction, keyring loader, tests | 0.75 |
| S-2 | Migration 20, triggers (insert-time collision guards, uniqueness over ENABLED, lineage guards, transition table, receipts, `key_rotated` successor edge, fence index), two views, store methods incl. lineage-aware reuse/insert/abort enrollment, gate, E1 compare and per-attempt receipt, refusal event on the complete tuple, migration tests, the per-table replacement attack suite and the lineage sequences, each with negative controls | 3.5 |
| S-3 | `internal/sessionthread` wiring and fakes; update the eight intent call sites and the three store fakes | 0.75 |
| S-4 | Owner-run enrollment and revocation tool, five-state attempt machine with reconcile-first startup, crash-point tests, configuration, deploy notes | 1.5 |
| S-5 | Spec amendment text (R5-A3), invariants, matrix rows, review fixes | 0.75 |
| Total | | about 7.25 (range 6.25 to 8.25); round 2 added about 0.75 to the first estimate of 5.5, round 3 added 0.5 (the attack suite and guard set), round 4 added 0.5 (lineage column, views, edge, enrollment step 0, sequences) |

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
  compare and receipt inside `RecordLifecycleEpochThreadIntent`)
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
| Q8 | Revocation of an epoch that already has a valid receipt: block new work and keep reconciliation (this design), or also block reconciliation? | Policy trade-off (D-6). |
| Q9 | `spark-glm`: confirm it stays refused until it has its own identity design. | Scope decision. |
| Q10 | Land the database trigger that forbids an intent without a receipt in the same slice, or later? | Cost versus enforcement point (3.1, 5.3). |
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
The E1 compare, a per-attempt receipt and the intent are one transaction; a later E1 after a cleared intent verifies afresh." Rename the spec's event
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

## 10. Round 2 (answers to the codex-a review of `ccd967b`)

Review verdict was CHANGES_REQUESTED with four findings. All four are design changes in this
file; nothing else in the repository changed.

| Finding | Change | Where |
| --- | --- | --- |
| P1 write-once epoch pin blocks a legitimate second E1 | Per-attempt, append-only receipts keyed by `(epoch_id, intent_revision)` with the stored `intent_at`; valid only while it matches the epoch's current intent; a second E1 always observes and compares afresh (an old receipt gets no credit). State diagram, gate pseudocode, matrix rows 19 to 23 and test rows added. | 3.1, 4.2, 4.2.1, 4.6, 5.2, 5.3, 6.1 |
| P1 crash after `BOUND` allows another enrollment; pre-login abort needs a forbidden transition | Global fence by a partial unique index over all non-`CLOSED` attempts; new `LOGIN_ISSUED` state written before the provider login; full transition table with guards, including the new `INTENT -> CLOSED (aborted_before_login)` (guard: `cleanup_confirmed`, and the OLD state proves no login was issued); reconcile-first tool startup; crash-point tests. | 3.1, 3.3, 3.3.2, 3.4, 6.1 |
| P2 rotation conflicts with the uniqueness constraints | Per key id: reuse an identical row, insert a missing row, abort on a conflicting one, all in one transaction; U1 and U2 spelled out and unchanged; E1 requires every loaded-key row of the label to match. | 2.5, 3.1, 3.3.1, 4.2 S5, 6.1 |
| P2 event dedup omits Session, binding and replacement parts | Id uses the whole `decisionTupleFingerprint(current)` plus reason, registry id, key id and observed digest; tuple re-read in the S9 transaction; one recurrence test row per tuple part. | 4.5, 6.1 |

Corrections found while editing:

- The first version said "five new tables"; it listed four. Migration 20 is **four tables and
  one partial unique index**.
- The first version required `owner_ack` nowhere and let `BOUND` be a resting state with no
  fence. Both are fixed above.

What did not change, stated so round 2 is not read as strengthening the claim: the check is
still label-level (an email digest), still passes a lying guest (matrix row 16), still misses
a credential swap after E1 (row 17) and an expired token (row 18), and the real-runtime
checks R1 to R10 are all still open. The global fence and the transition table protect the
**enrollment staging effects** (a staging home and a provider-side session); they do not make
the registry's content more trustworthy than the owner's enrollment act. The receipts make a
retried E1 correct; they do not add evidence about the account.

Not verified in round 2:

- The constant-expression partial unique index (`ON t ((1)) WHERE state <> 'CLOSED'`) was
  tried only in a scratch in-memory database with the system `python3` `sqlite3` module
  (SQLite 3.45.1): the second incomplete row was rejected and a new row was accepted after
  `CLOSED`. It was **not** tried on the SQLite build the Go driver embeds. The test plan
  (3.2) runs it there; the fallback is a `BEFORE INSERT` trigger with the same predicate.
- `E4` and `E5`/`E5r` names and their meaning in the state diagram follow the spec's E-table
  (lines 259 to 266 of the P28 design); the lifecycle code paths were read for the intent
  clearance (`ClearSessionEpochThreadIntent` is a rejected legacy API that points to the
  full E5/E5r transaction), not run.
- The claim that a retried E1 after E5r/E5 is lifecycle-legal rests on the spec table and on
  `canRecordThreadIntent` requiring a NULL intent; no test was run.

## 11. Round 3 (answers to the second codex-a review, of `56da639`)

Verdict CHANGES_REQUESTED, two P1 findings, no others (the review's non-blocking section lists
none and confirms that the round 2 receipt flow, rotation rules and event tuple "address their
earlier stated cases at the design level"). The reviewer reproduced both counterexamples on the
repository's driver; round 3 reproduced them too and then checked the fix the same way (3.6.2).

| Finding | Change | Where |
| --- | --- | --- |
| P1 `INSERT OR REPLACE` bypasses the enrollment fence and deletes an unresolved attempt | `BEFORE INSERT` guards on `account_enrollment_attempts` that run before SQLite resolves any conflict: reject while any attempt is not `CLOSED`, reject an existing id (this also protects `CLOSED` history), reject any initial shape other than `INTENT`. The table becomes `WITHOUT ROWID` (no implicit rowid). The partial unique index is kept only as a backstop and the text no longer calls it the guard. Replacement-attack matrix over every statement form and every existing state; the assertion includes that no new login is submitted. | 3.1, 3.3.2, 3.6.1 to 3.6.3 |
| P1 the guards permit replacement of a registry row that a receipt references | `BEFORE INSERT` primary-key collision guards for `account_identity_registry` (id), `account_identity_revocations` (registry_id) and `session_epoch_identity_pins` (epoch_id, intent_revision, plus monotonic revision); U1 and U2 kept for distinct label/account conflicts; the attack row varies id, label, backend, key id, kind and fingerprint independently, over referenced, unreferenced and revoked rows, and asserts every receipt still resolves to its original referent. | 3.1, 3.6.2, 3.6.3 |
| Recurring theme (task instruction) | One section (3.6) states the table-by-table rule (append-only, no REPLACE, collision = abort) and the matrix has one row per table, including the two existing tables the design touches. Failure rows 24 to 27 added. | 3.6, 4.6 |

Self-found while editing, flagged because it changes behavior and was not requested:

- **Key rotation blocked live epochs.** Rotation (2.5) revokes old-key rows with
  `key_rotated`, and the round 2 gate answered `registry_revoked` for any receipt naming a
  revoked row, so a rotation would have stopped every running epoch although the account
  never changed. Fixed in 3.5 and 5.2: a `key_rotated` revocation is admitted only while a
  non-revoked successor row of the same label and kind exists, and a receipt naming such a
  row stays valid while that successor exists. The guard SQL for the revocation insert was
  checked in the same probe. **Superseded in round 4 (section 12):** "a successor of the same
  label" was too weak; the rule is now bound to the lineage.
- **A guard the SQL could not express.** 3.3.2 said the `LOGIN_ISSUED -> BOUND` trigger
  checks that the row counters equal the number of loaded key ids; a trigger cannot see the
  keyring. The trigger now checks `rows_inserted + rows_reused >= 1` and the Go method checks
  the equality.
- `session_events` has no immutability triggers at `f8418b1` (pre-existing). Recorded as an
  inherited gap in 3.6.1; no admission decision reads an event.

The round 2 "not verified" item about the constant-expression index (section 10) is now
closed for the repository's driver (modernc.org/sqlite v1.34.5, SQLite 3.46.0, in-memory), and
it is also shown to be insufficient on its own under `INSERT OR REPLACE`.

Effort: S-2 grows from 2.5 to 3.0 worker days; total about 6.75 (range 5.75 to 7.75).

What did not change: the check is still label-level, still passes a lying guest, still misses
a credential swap after E1 and an expired token; R1 to R10 are all open. The probe shows that
a SQL sketch behaves as stated on one driver and SQLite version for the listed statements.
It is not the migration, not a test of the Go methods, and not evidence about authentication
or A/B isolation. The probe sources are scratch work outside the repository
(`_inputs/claude-r5a2f-20261009/probe-r3/`); the implementation slice re-creates them as
repository tests.

## 12. Round 4 (answers to the third codex-a review, of `f155a95`)

Verdict CHANGES_REQUESTED, one P1, no non-blocking findings. The reviewer reproduced the defect
with an executable counterexample on the repository's driver and confirmed that the rest of
the range (build, vet, 29 test packages, hygiene, signatures, identity, the 98-check probe and
its negative control) is sound.

| Finding | Change | Where |
| --- | --- | --- |
| P1 the `key_rotated` exception accepts any enabled row of the label as a successor, so rotation -> terminal revocation of the successor -> another account enrolled under the label makes the old receipt valid again, and the original `key_rotated` revocation cannot be upgraded because revocations are append-only | A label is a reusable name, not an account lineage. Registry rows get an immutable `lineage_id`; enrollment into a live label joins its lineage, enrollment into a label with no ENABLED row starts a fresh one, and an ended lineage id is never reused (guards L1 to L3). A `key_rotated` revocation records its successor (`successor_id`: same lineage, another row, another key id, ENABLED, one predecessor per successor). A terminal revocation of any row ends the whole lineage (view `account_identity_lineage_dead`), including rows retired earlier by rotation. The gate judges the receipt by its lineage and never looks at other rows of the label. | 3.1, 3.3.1, 3.5, 3.6.1 rule 8, 3.6.2, 5.2 |
| Required negative cases: rotation -> terminal successor revocation -> re-enrollment of a different account and of the same account; successive rotations; the old epoch must remain refused; a fresh epoch may use the new enrollment; no comparison of digests across HMAC keys | Matrix rows 28 to 31 and test sequences (a) to (e) in 6.1; the probe asserts each, including that a fresh epoch is admitted on the new enrollment. No step compares digests across key ids: the same-account evidence for a rotation is a reused row **under its own key** (3.3.1). | 4.6, 6.1 |

Consequences and additions that were not requested (flagged for the reviewer):

- **Enrollment step 0** (`label_has_unverifiable_row`): an enrollment aborts when the label has
  an ENABLED row whose key is not loaded or whose identifier kind differs. Without it a lineage
  could be extended, or a second account enrolled next to an unverifiable row, without every
  existing row having been re-verified. It adds an ordering rule to rotation (revoke the old
  rows before removing the old key, 2.5).
- **Receipts can only name an ENABLED row** (guard `seip_enabled`).
- **Uniqueness U1 and U2 and "enabled" now use one definition** (the view), so a partially
  revoked lineage cannot leave an unrevoked sibling that blocks or confuses a later enrollment.
- **One-to-one rotation edge** has a cost: merging two old keys into one new key needs two new
  key ids or two rotations in sequence (3.1).
- Observation, not change: the terminal revocation command revokes every ENABLED row of the
  lineage, but correctness no longer depends on it.

Effort: S-2 grows from 3.0 to 3.5 worker days; total about 7.25 (range 6.25 to 8.25).

What did not change: the check is still label-level, passes a lying guest, misses a credential
swap after E1 and an expired token; R1 to R10 are open. Lineage records that the **owner's
enrollment chain** treated rows as one account on the basis of matching label-level
digests; it is not stronger evidence about the account than the digests themselves, and a raw
SQL writer can still claim a live lineage (3.6.1). The probe is a SQL sketch on one driver,
in memory; the gate is modelled as a query; the Go enrollment and gate are not written. The
probe sources and logs are scratch work outside the repository
(`_inputs/claude-r5a2f-20261009/probe-r4/`); the implementation slice re-creates them as
repository tests.
