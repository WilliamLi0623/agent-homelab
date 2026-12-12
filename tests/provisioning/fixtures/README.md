# Synthetic offline fixtures

All files here are documentation/test data. The text payloads are not runnable
artifacts, templates, credential files or actual upstream notices/recipes. Full
revision strings and version `1.0.0` are synthetic; digests are computed from these
exact text bytes. No fixture supplies a real Hermes dependency environment.

- `site-a.json` / `artifacts-a`: workers 3000–3099, limit 2, large limit 1.
- `site-b.json` / `artifacts-b`: workers 3200–3299, limit 4, large limit 2.
- `missing.json` / `artifacts-a`: declared environment file is absent.
- `mismatched.json` / `artifacts-a`: declared environment digest is deliberately wrong.
- `unresolved.json` / `artifacts-a`: environment, Hermes launcher and ops launcher are unresolved,
  and the runner entry is absent.

Both sites include distinct synthetic `homelab-ops-launch.txt` bytes with the
same artifact/recipe/notice structure as the ops server and run agent. The
launcher missing, mismatched, duplicate and unresolved cases are also derived
in the tests; cross-site launcher substitution alone must block readiness.

The first two yield exit 0; the last three yield exit 3. Other negative cases are
derived in memory by `test_preflight.py`, including private-state paths that are
never opened. Temporary filesystem probes use only synthetic bytes.

`worker_image_check_reference.py` is the exception to "not runnable": it is the
worker image procedure's reviewed inline `check_image.py` (revision 3), byte for
byte (its sha256 is pinned in `test_worker_image.py`). The test runs it beside
`tools/provisioning/worker_image_check.py` on synthetic archives only, to show
that the committed check behaves as the reviewed one; nothing else uses it.
