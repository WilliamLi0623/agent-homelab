// Web storage that never throws: a private window, disabled storage, a full
// quota or a sandboxed frame may throw on any access, and the page still works.
export interface SafeStorage {
  get(key: string): string | undefined;
  set(key: string, value: string): void;
  remove(key: string): void;
}

function guarded(storage: () => Storage | undefined): SafeStorage {
  return {
    get(key) {
      try { return storage()?.getItem(key) ?? undefined; } catch { return undefined; }
    },
    set(key, value) {
      try { storage()?.setItem(key, value); } catch { /* The caller keeps what it needs in memory. */ }
    },
    remove(key) {
      try { storage()?.removeItem(key); } catch { /* Nothing to remove. */ }
    },
  };
}

export const safeSession: SafeStorage = guarded(() => globalThis.sessionStorage);
export const safeLocal: SafeStorage = guarded(() => globalThis.localStorage);
