# Claude Code instructions

This file only points to the shared rules; do not add project rules here.

@AGENTS.md

Claude-specific notes:

- Read `docs/CURRENT_STATE.md` before acting; the board carrier and your row are named
  in its agent board.
- Subagents you start are read-only helpers (search, scans, checks) and never own a
  write surface or commit. Owner policy (2026-10-05): subagent model no higher than
  Sonnet with medium effort.
- Muse runs through `ccr code`, which loads this file; the same rules apply to it.
