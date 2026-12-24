// Shared helpers for DOM-level component tests (jsdom). Every fetch is held
// until the test resolves it, so a test can deliver replies in any order.
import { vi } from "vitest";

export interface HeldRequest {
  method: string;
  url: string;
  body?: string;
  resolve(response: Response): void;
  reject(cause: unknown): void;
  settled: boolean;
}

export function jsonResponse(value: unknown, status = 200): Response {
  return new Response(JSON.stringify(value), { status, headers: { "Content-Type": "application/json" } });
}

export class FetchQueue {
  readonly requests: HeldRequest[] = [];
  readonly fetch = vi.fn((input: string, init?: RequestInit) => {
    return new Promise<Response>((resolve, reject) => {
      const held: HeldRequest = {
        method: init?.method ?? "GET",
        url: input,
        body: typeof init?.body === "string" ? init.body : undefined,
        settled: false,
        resolve: (response) => { held.settled = true; resolve(response); },
        reject: (cause) => { held.settled = true; reject(cause); },
      };
      this.requests.push(held);
    });
  });

  pending(method: string, url: string): HeldRequest[] {
    return this.requests.filter((request) => !request.settled && request.method === method && request.url === url);
  }

  // Settle the oldest open request that matches. The test fails loudly when
  // the component did not send the expected request.
  take(method: string, url: string): HeldRequest {
    const match = this.pending(method, url)[0];
    if (!match) throw new Error(`no open request ${method} ${url}; open: ${this.requests.filter((r) => !r.settled).map((r) => `${r.method} ${r.url}`).join(", ")}`);
    return match;
  }

  reply(method: string, url: string, value: unknown, status = 200) {
    this.take(method, url).resolve(jsonResponse(value, status));
  }
}

// A minimal EventSource stand-in: jsdom has none. Tests can push events.
export class FakeEventSource {
  static instances: FakeEventSource[] = [];
  onerror: (() => void) | null = null;
  onopen: (() => void) | null = null;
  // As in a browser: 0 connecting, 1 open, 2 closed.
  readyState = 0;
  closed = false;
  private listeners = new Map<string, ((event: { data: string; lastEventId?: string }) => void)[]>();
  constructor(readonly url: string) {
    FakeEventSource.instances.push(this);
  }
  addEventListener(type: string, listener: (event: { data: string; lastEventId?: string }) => void) {
    this.listeners.set(type, [...(this.listeners.get(type) ?? []), listener]);
  }
  close() {
    this.closed = true;
    this.readyState = 2;
  }
  open() {
    this.readyState = 1;
    this.onopen?.();
  }
  // A lost connection: the browser reconnects by itself (readyState 0), or has
  // given up for good (readyState 2), as after an HTTP error.
  fail(givenUp = false) {
    this.readyState = givenUp ? 2 : 0;
    this.onerror?.();
  }
  emit(type: string, data: unknown) {
    for (const listener of this.listeners.get(type) ?? []) listener({ data: JSON.stringify(data) });
  }
}

// jsdom has no matchMedia, and the UI then behaves as a wide page. This stub
// answers every min-width query with `wide` and every other query with false;
// set() changes the width and notifies the page (wrap it in act()). Undone by
// vi.unstubAllGlobals().
export function stubMatchMedia(wide: boolean): { set(wide: boolean): void } {
  let current = wide;
  const listeners = new Set<() => void>();
  vi.stubGlobal("matchMedia", (query: string) => ({
    media: query,
    get matches() { return query.includes("min-width") && current; },
    addEventListener: (_type: string, listener: () => void) => { listeners.add(listener); },
    removeEventListener: (_type: string, listener: () => void) => { listeners.delete(listener); },
  }));
  return {
    set(next) {
      current = next;
      for (const listener of [...listeners]) listener();
    },
  };
}

export function installBrowserFakes(): FetchQueue {
  const queue = new FetchQueue();
  FakeEventSource.instances = [];
  vi.stubGlobal("fetch", queue.fetch);
  vi.stubGlobal("EventSource", FakeEventSource);
  return queue;
}
