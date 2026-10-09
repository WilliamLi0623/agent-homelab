# T6 authority provenance prerequisite

A genuinely acquired Linux instance lock now creates its own admission
registry. Production Controller uses that registry in all three services.
Zero or copied lock values cannot retrieve it. OwnsLeaseForDatabase checks
the actually retained lock pointer, database inode and the exact live lease
pointer in that registry; fake, copied, stale or wrong-database leases fail.

Windows negative control failed before this API existed and passes afterward.
New Linux tests cover genuine authority, same-inode aliases, wrong database,
foreign/copy/stale leases and copied locks. Their execution awaits hosted CI.
Existing lock acquisition/retention still has no Close or Unlock operation.

This is only provenance, not a Stop receipt or E5 proof. E5 remains disabled.
The next authority step must capture this genuine lease before Stop issuance,
then verify the exact successful Store settlement and stopped revision.
An old stopped revision after restart must never become authority just because
the new Controller holds a lock. Mint/consumption must be Store-bound and
generation-exact, with positive, negative and concurrent E4/E5 coverage.

Muse's source-only design critique agrees tuple-only minting must remain
invalid. Its proposed interfaces are not implementation or test evidence.
In particular, expiry of a completed Stop receipt after releasing its lease
needs care: revocation must remain verifiable through Resume and the later
complete observation, while new intent/generation/stop tuple changes must
invalidate its applicability. No caller boolean or public revision factory
may stand in for those facts.

Follow-up adds OwnsEpochLeaseForDatabase: genuine database and lease provenance
also has to match the requested Session/epoch key. The Windows missing-API
negative control failed first, then all admission package tests passed. Linux
tests include wrong Session and wrong epoch keys and compile successfully;
cross-compilation is not execution evidence. No E5 authority is minted here.
