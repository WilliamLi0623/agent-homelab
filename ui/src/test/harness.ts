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
  }
  emit(type: string, data: unknown) {
    for (const listener of this.listeners.get(type) ?? []) listener({ data: JSON.stringify(data) });
  }
}

export function installBrowserFakes(): FetchQueue {
  const queue = new FetchQueue();
  FakeEventSource.instances = [];
  vi.stubGlobal("fetch", queue.fetch);
  vi.stubGlobal("EventSource", FakeEventSource);
  return queue;
}
