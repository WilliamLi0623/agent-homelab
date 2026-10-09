# T6 admission and lock primitives, 2026-10-07

TASK: implement the shared epoch slot and Linux process-lifetime lock primitives.
BASE: `c0e389b5a95562ea5f4af3781f19bc8319dadca8`.
BRANCH: `agent/wp01b-t6-primitives-20261007`.

This prepares accepted R5 Operation admission without enabling its runtime use.
T5 coherent cutover is running on a separate isolated branch. Controller wiring,
login fencing, shared injection into all three services, genuine E5 proof and
full identity verification are still required. No capability is minted here;
the public self-attested revocation factory remains rejected.

The registry uses structured Session/epoch keys, refuses busy immediately and
retains one lease until explicit release after all effects and sender cleanup.
Stale, copied, zero or nil leases cannot release a successor. Cancellation and
failed cleanup do not themselves release slots.

Linux acquisition uses nonblocking exclusive flock on fixed `controller.lock`
beside the canonical database directory. A symlink or nonregular lock file is
refused. The close-on-exec descriptor is retained even if a caller drops its
handle; there is no Close or Unlock API. Kernel process exit releases it.
Unsupported hosts refuse acquisition. Filesystem/database paths must be trusted
deployment configuration, and the lock file must not be replaced while held.
This lock cannot settle a delayed PVE request.

Behavioral RED with stubs: duplicate slot acquisition, invalid keys and 32
concurrent winners; on Linux, second instance and symlink/directory were accepted.
GREEN: Windows package tests/vet and local WSL Ubuntu-26.04 execution of a Linux
test binary crosscompiled by Go 1.27 with CGO disabled. Tests cover nonblocking
busy, pair-key isolation, successor protection, one concurrent winner; exclusive
lock, exec descriptor isolation, successor after holder exit, symlink/nonfile
refusal. The child helper skips in direct top-level invocation but executes in
the subprocess tests. WSL had no Go installation; no native Linux build or race
is claimed. Hosted race is extended to cover sessionadmission.

Full Windows `go build ./...`, `go vet ./...`, `go test ./... -count=1`,
`git diff --check` and public hygiene pass on this isolated prerequisite tree.

Future Store proof acceptance must bind to the actually configured shared
registry and database lock, not any caller-created registry or unrelated lock.
Tuple equality alone never authorizes E5. Exact-SHA review, Controller integration,
cross-service races and detached failed-cleanup cases remain separate gates.

The exact f2e345e review approved this bounded prerequisite and raised two P2
follow-ups: dropped-handle coverage and database aliases choosing distinct side
locks. Both are addressed before integration. The hard-link regression fails on
the original primitive and passes with an additional retained exclusive flock on
the database inode, acquired after the fixed side lock and before SQLite opens.
Both descriptors are close-on-exec. If absent, the guarded database file is
created empty; existing bytes are never truncated or modified. The same-inode
guard does not depend on the alias's directory. No bind-mount operation was
performed or tested. Filesystem replacement of a live database/lock remains
outside the trusted deployment contract. Dropping the returned handle followed
by garbage collection is explicitly tested to retain exclusion.
