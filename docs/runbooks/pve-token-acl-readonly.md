# Owner-run PVE ACL evidence collection (W12 I3/I4, S0-L L1)

**Source procedure only: nothing is installed, minted or run.** This page
authorizes no PVE action. The owner creates the identity/token themselves only
under separate exact authorization. Use [design 4.4, 4.8 and S0-L
L1](../design/w12-custody-enrollment.md) and the
[candidate contract and exact schemas](../provisioning/pve-token-acl.md).
All privilege names and JSON shapes remain candidates until proven on the
pinned PVE. The checker makes no network calls and needs no credential.

1. Under the owner's read-only I3/I4 scope, pin the installed PVE version in
   private notes. Keep the complete raw evidence and binding in owner-controlled
   `0700` private custody outside Git, with files `0600` and `umask 077`.
   Stop configuration changes while collecting; these exports are not an atomic
   snapshot. Do not record identifiers, paths or command output in public logs.
2. On the PVE console, redirect each of these read-only exports into a separate
   private file: `pveum user token permissions <user> <token> --output-format
   json`, `pveum user token list <user> --output-format json`, `pveum user list
   --output-format json`, `pveum acl list --output-format json`, and `pveum role
   list --output-format json`. The placeholders are the dedicated identity and
   token name, never the token secret. Capture command failures privately;
   incomplete or failed exports are not evidence. Keep the raw JSON unchanged.
   The cluster-wide user list may include unrelated well-formed users. The
   checker validates every row and requires the bound user exactly once;
   malformed additional rows and duplicate IDs refuse. Unrelated users do not
   contribute grants to this check. The owner reviews their grants separately
   for I3; the receipt may record only their count, never their IDs.
3. For I3, use `pvesh usage <api-path> -v` for the source calls listed in the
   contract: census, clone-with-pool, tags/description config, start, destroy,
   pool readback and task status. Reading usage for a mutation endpoint does
   not invoke the mutation. Record whether the pinned version supports the
   candidate rights, propagation semantics, tag policy and exact export shapes.
   Check pool membership and template identity privately; ACL JSON alone cannot
   prove the pool contains only allowed workers. Do not add `Pool.Allocate`,
   `Sys.*`, `SDN.Use` or any other privilege to make a probe pass.
4. For I4, the owner may collect the separately authorized census/config/pool
   GET evidence and status of an **already existing original** task. Use the
   approved credential path without exposing secrets in argv, shell history or
   output. Do not create a task, mint a token or run clone/config/start/destroy
   as a probe. If there is no task to read, leave task visibility OPEN. New-token
   access to old-token tasks remains OPEN until specifically demonstrated.
   Record separate evidence that the dedicated PVE user has no password login;
   the user-list export does not establish that fact.
5. Populate the private binding using the contract's exact schema; keep
   `<bridge>` null. Run the offline checker on the private copies, substituting
   only private filenames and a trusted current Unix timestamp below:

   ```sh
   python3 -B tools/provisioning/check_pve_acl.py \
     --sheet artifacts/pve-token-acl.sheet.json \
     --binding '<private-binding-json>' \
     --permissions '<private-permissions-json>' \
     --tokens '<private-token-list-json>' \
     --users '<private-user-list-json>' \
     --acls '<private-acl-list-json>' \
     --roles '<private-role-list-json>' \
     --now '<trusted-unix-seconds>'
   ```

   Exit 0 is only an offline candidate match; exit 1 is refusal and exit 2 is
   usage. A schema refusal keeps I3/L1 OPEN. Retain the private evidence and
   request a reviewed source change; never strip unknown fields or weaken the
   sheet. Raw evidence, including stderr from PVE tools, stays private.
6. L1's private evidence includes **per-path booleans, privsep=1 and the actual
   expiry date**, checked by the owner and the named verifier. The publishable
   checker receipt contains only booleans/counts and fixed refusal categories
   under `PVE-TOKEN-A`: no user/token IDs, paths, VMIDs, pool/storage names,
   secrets or secret-bearing-file digests. The actual expiry date and reminder
   stay in private notes; the public receipt carries only the expiry-window
   boolean. Do not hash private evidence into a receipt. Keep all live cells
   OPEN until the real I3/I4/L1 evidence is accepted.
   On a successful checker receipt, `unrelated_users` counts validated rows
   other than the bound user. Both it and `effective_paths` stay zero on any
   refusal; those zeros do not establish absence or a completed grant review.

For routine rotation, design 4.8 triggers 14 days before expiry or on a
privilege change. Its separately authorized owner sequence requires zero ops
processes, all issuers stopped, no UNKNOWN and no open lifecycle task before
minting/replacing anything. The owner then performs the reviewed replacement,
`check`, `check-config`, census and I3/I4 readback, obtains owner/verifier
acceptance, and revokes the old token with zero old-token log lines afterward.
This page covers only read-only evidence collection. In an emergency follow
4.8's immediate token revocation, issuer stop and provider revocation rules;
in-flight outcomes may become UNKNOWN and are never replayed. Worker
containment remains a separately reviewed procedure, outside this checker.
