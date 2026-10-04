# Claude Session Policy

The repository and Git are the memory; a Claude session is a short-lived executor.

Context budget: Green < 60k (normal) · Yellow 60–100k (targeted reads only, no exploratory subagents) · Orange 100–140k (finish the current atomic unit, write HANDOFF, start nothing major) · Red > 140k (stop expanding; persist state and hand off).

A session normally covers one of: investigation/plan, implementation, debugging, review/validation.

Rotate when: context > 140k; 90–120 min of model-heavy work; a task boundary is reached; debugging starts re-reading the same large context; > 3 subagent batches ran; or the session depends on old conversation instead of repo files.

Rotation: finish the atomic unit → `git diff --check` → relevant tests → commit → overwrite `.claude/HANDOFF.md` → stop.

Logs/tests: never paste whole logs; use `grep`/`tail`/`journalctl --since`; on success record only PASS; on failure read only the failing excerpt.

Never run the always-on review loop: one focused review of the diff, fix actionable findings, targeted regression test.
