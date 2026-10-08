# WP-01B T6 thread lifecycle call-site cutover

The thread service now requires full lifecycle Store APIs. It records E1 intent
with the captured Session/epoch/binding/replacement tuple, settles direct start
results through the lifecycle transaction and captures a fresh full tuple
before the first thread/list page. Every returned source, timestamp and model is
counted; only a completed successful list is submitted for E4/E5 decisions.
Partial/error lists do not authorize writes. Provider/model/effort/CWD checks,
quarantine and revisions are enforced by Store's atomic transaction.

Only an actual structured ProtocolRPCError for thread/start authorizes E5r.
Transport errors, lost responses and invalid response metadata stay ambiguous.
An explicit refusal preserves the original typed error, clears only its captured
intent and sends no automatic retry. Observation CAS errors are retained rather
than hidden behind the original transport error. Admission remains held until
actual child cleanup; failed Close retains it. The production trusted-identity
gate is unchanged and still refuses before opening a child.

The test identity adapter deliberately models a trusted registry; its fixture
now contains a real READY binding. It is not production identity evidence.
The superseded-epoch-during-list regression failed on the old IDs-only service
because it activated the older epoch. It passes after full tuple cutover.
The definite RPC refusal regression failed before classification and passes
with E5r, preserving the typed error and clearing the intent without replay.

Windows full go test ./... passed (store 61.436s, runtime 38.429s, thread 1.802s).
Gemini 3.8 Flash High approved the supplied-source call-site review with no
blocking findings; it ran no tests. Hosted Linux/race and
whole-range non-author/owner T8 acceptance remain required.
