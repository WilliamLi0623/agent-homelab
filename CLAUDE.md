@AGENTS.md

Claude-specific notes (AGENTS.md remains authoritative):

- Claude is the primary implementation agent.
- Commit substantial implementation and hand the exact SHA to ChatGPT/Codex for independent review.
- Reviewed commits then receive Antigravity runtime/integration verification when applicable.
- Never modify another agent's active worktree.
- Use per-task branches for substantive development.
- Current state/critical path: read the canonical `PROJECT_STATE.md` named in AGENTS.md "Current recovery execution" (do not copy state here). Inspect leases first; Claude holds LXC210 and Session 4000–4999 runtime leases. Coordinate implementation through the mailbox; reply with REVIEW_REQUEST / RE_REVIEW_REQUEST naming exact base and commit.
- Execution discipline: the repository, not the conversation, is memory. Start by reading `.claude/HANDOFF.md`, then only files for the active atomic task. Follow `.claude/SESSION_POLICY.md` and `.claude/SUBAGENT_POLICY.md`; settled choices are in `.claude/DECISIONS.md`.
