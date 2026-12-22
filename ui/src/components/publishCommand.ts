// A pull-request link is shown, and a change called published, only for https.
export function safeHTTPSURL(raw?: string): string | undefined {
  if (!raw) return undefined;
  try {
    const url = new URL(raw);
    return url.protocol === "https:" ? url.toString() : undefined;
  } catch {
    return undefined;
  }
}

export function dryRunCommand(taskID: string): string {
  return `codex-publish --db <controller-db> --execution-config <execution-config> --task ${taskID}`;
}

export function confirmCommand(taskID: string): string {
  return `codex-publish --db <controller-db> --execution-config <execution-config> --task ${taskID} --confirm`;
}

// The same key as _derive_retry_key in tools/ops/hermes-failure-retry-card.py.
export function deriveRetryIdempotencyKey(sourceKey: string): string {
  const match = sourceKey.trim().match(/^(.+)-retry-(\d+)$/);
  if (match) {
    return `${match[1]}-retry-${Number(match[2]) + 1}`;
  }
  return `${sourceKey.trim()}-retry-1`;
}

export function retryCardCommand(taskID: string): string {
  return `python3 homelab-create-retry-card.py --task-json <${taskID}.json> --attempts-json <${taskID}-attempts.json>`;
}
