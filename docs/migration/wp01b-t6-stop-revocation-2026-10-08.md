# WP-01B T6 genuine Stop revocation

E5 now has a private Store-bound evidence path. This does not establish trusted
account identity or complete T8 acceptance. Production identity remains closed.

Controller injects the actual retained Linux instance lock into Manager along
with that lock's single admission registry. Manager rejects a different registry.
Before Stop's first write it supplies its actual live epoch lease to Store.
Store verifies lock pointer provenance, database inode and exact Session/epoch
lease key, then privately captures the full lifecycle tuple and binding tuple.
The issuer checks live lease and exact captured tuple again before its first
write and binds the newly generated Stop op ID. A rolled-back issuance cannot
produce a qualifying successful settlement.

E5 requires the unchanged captured epoch, matching binding identity/generation/
VMID, complete successful zero-thread observation with full tuple CAS, and the
captured Stop's exact successful settlement. It never adopts historical stopped
revisions. Ledger settled_revision is the OLD revision before settlement, so
direct STOPPED has old+1 and a finalized Stop tail has old+2. Resume releases and
reacquires admission normally; the original lease need not remain live after
the genuine Stop has completed. The receipt is consumed only after E5 commits;
rollback retains it. Closing/reopening Store loses authority and requires a
fresh genuinely admitted Stop. Public tuple proof construction remains invalid.

The initial genuine Linux Stop/Resume/zero-observation regression failed before
this path existed. Linux test binaries were cross-compiled on Windows and then
actually executed under WSL's Linux kernel, without installing Go in WSL. Tests
passed for genuine direct and tail settlement, production Manager Stop/Resume,
foreign/copy/stale/wrong-key/wrong-database leases, release before issuance,
historical and later unowned Stops, reopened Store, failed fresh Stop with a
misleading older successful stop revision, pre-Resume observation, sequential
replay, E5/E5 and E4/E5 competing CAS decisions, and transactional rollback retry.
These are real Linux execution results; they are not race-detector evidence.

Gemini 3.8 Flash High supplied-source review approved the evidence path. Its
separate guard/test review approved with suggestions; failed Stop, pre-Resume,
repeat consumption and concurrent E5 suggestions were added and run on Linux.
A design-only attempt timed out without a verdict and is not approval evidence.
Whole-range review, exact new-SHA hosted race and owner acceptance remain open.
