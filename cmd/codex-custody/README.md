# codex-custody

`codex-custody` is an **operator-only** CLI on the Controller host for inspecting Controller custody storage quota usage and pruning old settled custody keys.

## Safety Rules

- Default invocation reports JSON status only (`total_bytes`, `usage_percent`, settled vs live keys) without deleting anything.
- `--prune` defaults to `--confirm=false` (dry-run) and lists eligible candidates without deleting files.
- Even with `--prune --confirm`, `codex-custody` acquires the shared exclusive `flock` on `custody_root`, **never** deletes unsettled/live keys or keys tied to non-terminal tasks, and always preserves the newest `--keep-latest` settled keys (default `5`) plus anything newer than `--older-than` (default `168h`).

## Example

```bash
# Inspect current quota usage
codex-custody \
  --db /var/lib/codex-controller/controller.sqlite \
  --execution-config /etc/codex-controller/execution.json

# Dry-run prune preview (> 7 days, keep newest 5 settled keys)
codex-custody \
  --db /var/lib/codex-controller/controller.sqlite \
  --execution-config /etc/codex-controller/execution.json \
  --prune --older-than 168h --keep-latest 5
```
