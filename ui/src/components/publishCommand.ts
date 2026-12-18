export function dryRunCommand(taskID: string): string {
  return `codex-publish --db <controller-db> --execution-config <execution-config> --task ${taskID}`;
}

export function confirmCommand(taskID: string): string {
  return `codex-publish --db <controller-db> --execution-config <execution-config> --task ${taskID} --confirm`;
}

export function deriveRetryIdempotencyKey(sourceKey: string): string {
  const match = sourceKey.trim().match(/^(.*)-retry-(\d+)$/);
  if (match) {
    return `${match[1]}-retry-${Number(match[2]) + 1}`;
  }
  return `${sourceKey.trim()}-retry-1`;
}

export function retryCardCommand(taskID: string): string {
  return `python3 homelab-create-retry-card.py --task-json <${taskID}.json> --attempts-json <${taskID}-attempts.json>`;
}
