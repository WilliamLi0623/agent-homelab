# Subagent Policy

Default: do the work in the main agent. Use a subagent only for clear parallel value.

Good: one subsystem, one diff, one failure, one log set, tests for one feature. Bad: "understand the repo", "find every bug", duplicating the main agent.

Fan-out: default ≤ 2, max 3 with justification, never recursive.

Every prompt states: exact question, file scope, edits allowed or not, output format (≤ 5 findings with file:line, recommendation, uncertainty), no background restatement.

Persist findings in the repo instead of re-spawning the same investigation.
