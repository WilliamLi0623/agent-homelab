# Worker-enroll digest sheet and runtime pin (PR-G1)

Status: source-only procedure and sheet format. Nothing installed or run live.
The separate, reviewed digest sheet is the pin until the helper revision is
accepted. This change adds nothing to the prerequisite manifest and claims no
manifest readiness (D15). S0-R and target-host acceptance remain pending.

The helper is a single Python file, run with `python3 -I`, with stdlib imports
only. The owner pins the exact reviewed helper, the deployment policy bytes
and the interpreter before first use (design 5.2, L0b). Source examples contain
documentation topology only. A deployment-literal edit changes the helper
digest and must be reviewed and repinned. No environment/argv policy override
or rehearsal mode exists.

## Closed sheet format

Keep the actual sheet outside Git in root custody, root:root `0600`, with FH-1
ancestry. It is a UTF-8 JSON object, at most 8 KiB, with exactly these fields
and no duplicate keys. Replace all placeholders with the independently
measured/reviewed values; this example is intentionally not an accepted pin.

```json
{
  "schema": 1,
  "helper_sha256": "<64 lowercase hex digits>",
  "policy_sha256": "<64 lowercase hex digits>",
  "runtime": {
    "path": "<canonical resolved interpreter binary path>",
    "version": "<major.minor.micro>",
    "sha256": "<64 lowercase hex digits>"
  }
}
```

`runtime.path` is the resolved binary, not a symlink alias. The sheet records
the interpreter path, three-component Python version and SHA-256 as typed
fields. It is an attestation reference, not a signature or an automatically
trusted artifact. The owner/verifier review the sheet against the accepted
source bytes and the actual runtime; generating a sheet from arbitrary local
bytes does not make them trusted.

## Owner/verifier procedure (no authorization to execute)

1. Freeze the candidate SHA and record the exact helper and policy SHA-256
   from the reviewed bytes. Do not substitute a digest from another revision.
   Confirm the intended helper location equals its compiled `HELPER_PATH` and
   the policy location equals `POLICY_PATH`.
2. Independently inspect the interpreter's canonical resolved path, its
   `--version`, and binary SHA-256 on the target host. Record those values in
   `runtime`. Review that interpreter and its stdlib deployment. The binary
   hash alone does not pin shared libraries or the stdlib files.
3. Verify FH-1 for the helper, policy, sheet and store ancestry, then FH-3 for
   their leaves. Root/store and `slots` directories are root:root `0700`;
   helper root:root `0700`; policy, sheet and empty lock root:root `0600`.
   Do not weaken ancestry checks to use a development checkout as custody.
4. With no concurrent artifact/policy/runtime replacement, invoke the reviewed
   installed helper from its pinned location:

   ```text
   python3 -I homelab-worker-enroll self-check --digest-sheet FILE
   ```

   Here `FILE` is the canonical path of the private reviewed sheet, not a
   literal filename. The helper checks its own installed location and digest,
   the closed policy schema/digest, and the actual interpreter path, version
   and binary digest. It reads only; it writes no event or runtime receipt.
5. Retain the reviewed sheet and the exact exit code/output in private owner
   evidence. Only exit 0 with this fixed typed line establishes the local
   comparison result:

   ```text
   ok self-check helper=match policy=match runtime_path=match runtime_version=match runtime_sha256=match
   ```

   The runtime values are recorded in the sheet; the line records typed match
   results without echoing paths, digests or deployment values. A mismatch
   returns exit 2 (`refused digest-pin` or `refused runtime-pin`). Other unsafe
   inputs return a fixed refusal category. Never treat an exception, missing
   result or failed comparison as permission to proceed.
6. Keep the installed artifacts stable while commands execute. Repeat the
   review/pinning procedure after any helper, policy or runtime change. Events
   bind each slot to its original helper and policy digests; changing either
   cannot relabel an existing slot's history.

This check proves local byte comparisons only. It grants no live authority,
does not establish target-kernel `renameat2` support, and closes no S0-R or
W12 live cell. The [helper README](../../tools/enroll/README.md) records the G1
boundary and the retained failure/interruption behavior.
