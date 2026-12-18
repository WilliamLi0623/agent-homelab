export function dryRunCommand(taskID: string): string {
  return `codex-publish --db <controller-db> --execution-config <execution-config> --task ${taskID}`;
}

export function confirmCommand(taskID: string): string {
  return `codex-publish --db <controller-db> --execution-config <execution-config> --task ${taskID} --confirm`;
}
