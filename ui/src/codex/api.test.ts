import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { approveAction, createSession, getRoutingStatus, getSessionHistory, interruptTurn, listSessions, sendTurn, subscribeToSession } from "./api";

afterEach(() => vi.unstubAllGlobals());

describe("local Codex session API", () => {
  it("loads routing state and sessions only from the same-origin host", async () => {
    const fetchMock = vi.fn()
      .mockResolvedValueOnce(new Response(JSON.stringify({ mode: "normal", observed_mode: "normal", observed_at: "2026-09-29T00:00:00Z", generation: 3, fresh: true, published: true, can_start: true, fallback_enabled: false }), { status: 200 }))
      .mockResolvedValueOnce(new Response(JSON.stringify({ sessions: [{ id: "thread-1", provider: "openai", model: "gpt-6-luna", effort: "high", mode: "normal", generation: 3, created_at: "2026-09-29T00:00:00Z" }] }), { status: 200 }));
    vi.stubGlobal("fetch", fetchMock);

    await expect(getRoutingStatus()).resolves.toMatchObject({ mode: "normal", can_start: true });
    await expect(listSessions()).resolves.toHaveLength(1);
    expect(fetchMock.mock.calls.map(([url]) => url)).toEqual(["/api/status", "/api/sessions"]);
    expect(fetchMock.mock.calls.every(([, init]) => init?.credentials === "same-origin")).toBe(true);
  });

  it("creates a session with only the selected directory and user prompt", async () => {
    const fetchMock = vi.fn().mockResolvedValue(new Response(JSON.stringify({ session: { id: "thread-1", provider: "openai", model: "gpt-6-luna", effort: "high", mode: "normal", generation: 3, created_at: "2026-09-29T00:00:00Z" }, turn_id: "turn-1" }), { status: 201 }));
    vi.stubGlobal("fetch", fetchMock);

    await createSession("C:/src/project", "Inspect the repository");
    expect(fetchMock).toHaveBeenCalledWith("/api/sessions", expect.objectContaining({
      method: "POST",
      credentials: "same-origin",
      body: JSON.stringify({ cwd: "C:/src/project", prompt: "Inspect the repository" }),
    }));
  });

  it("loads bounded thread history from the same-origin local session host", async () => {
    const fetchMock = vi.fn().mockResolvedValue(new Response(JSON.stringify({ messages: [{ id: "item-1", role: "assistant", text: "visible" }], truncated: true }), { status: 200 }));
    vi.stubGlobal("fetch", fetchMock);

    await expect(getSessionHistory("thread/1")).resolves.toMatchObject({ truncated: true, messages: [{ id: "item-1", text: "visible" }] });
    expect(fetchMock).toHaveBeenCalledWith("/api/sessions/thread%2F1/history", expect.objectContaining({ credentials: "same-origin" }));
  });

  it("sends a continuation once and never retries an ambiguous response", async () => {
    const fetchMock = vi.fn().mockResolvedValue(new Response("", { status: 502 }));
    vi.stubGlobal("fetch", fetchMock);

    await expect(sendTurn("thread/1", "continue" )).rejects.toMatchObject({ status: 502 });
    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(fetchMock.mock.calls[0][0]).toBe("/api/sessions/thread%2F1/turns");
  });

  it("posts only an explicit one-shot approval decision", async () => {
    const fetchMock = vi.fn().mockResolvedValue(new Response(null, { status: 204 }));
    vi.stubGlobal("fetch", fetchMock);

    await approveAction("thread-1", "approval-id", "decline");
    expect(fetchMock).toHaveBeenCalledWith("/api/approvals", expect.objectContaining({
      method: "POST",
      body: JSON.stringify({ thread_id: "thread-1", id: "approval-id", decision: "decline" }),
    }));
  });

  it("rejects session-wide approval decisions without sending them", async () => {
    const fetchMock = vi.fn();
    vi.stubGlobal("fetch", fetchMock);

    await expect(approveAction("thread-1", "approval-id", "acceptForSession")).rejects.toMatchObject({ status: 400 });
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it("interrupts only the specified active turn", async () => {
    const fetchMock = vi.fn().mockResolvedValue(new Response(null, { status: 204 }));
    vi.stubGlobal("fetch", fetchMock);

    await interruptTurn("thread-1", "turn-9");
    expect(fetchMock.mock.calls[0][0]).toBe("/api/sessions/thread-1/interrupt");
    expect(JSON.parse(fetchMock.mock.calls[0][1].body as string)).toEqual({ turn_id: "turn-9" });
  });

  it("renders only same-thread events and leaves reconnect to EventSource without resending turns", () => {
    const handlers = new Map<string, (event: { data: string }) => void>();
    const source = { addEventListener: vi.fn((type: string, listener: (event: MessageEvent<string>) => void) => handlers.set(type, listener as (event: { data: string }) => void)), close: vi.fn(), onerror: null as ((event: Event) => void) | null, onopen: null as ((event: Event) => void) | null };
    const onNotice = vi.fn();
    const onConnection = vi.fn();
    const subscription = subscribeToSession("thread-1", onNotice, () => source, onConnection);
    handlers.get("message")?.({ data: JSON.stringify({ type: "assistant_delta", thread_id: "thread-1", turn_id: "turn-1", item_id: "item-1", delta: "hello" }) });
    handlers.get("message")?.({ data: JSON.stringify({ type: "assistant_delta", thread_id: "thread-2", turn_id: "turn-1", item_id: "item-2", delta: "must not render" }) });
    handlers.get("message")?.({ data: JSON.stringify({ type: "item/reasoning/summaryTextDelta", thread_id: "thread-1", delta: "hidden" }) });
    handlers.get("message")?.({ data: JSON.stringify({ type: "assistant_delta", thread_id: "thread-1", turn_id: "turn-1", item_id: "large", delta: "x".repeat(33 * 1024) }) });
    source.onerror?.(new Event("error"));

    expect(source.addEventListener).toHaveBeenCalledWith("message", expect.any(Function));
    expect(onNotice).toHaveBeenCalledWith({ type: "assistant_delta", thread_id: "thread-1", turn_id: "turn-1", item_id: "item-1", delta: "hello" });
    expect(onNotice).toHaveBeenCalledTimes(1);
    expect(onConnection).toHaveBeenLastCalledWith("reconnecting");
    expect(source.close).not.toHaveBeenCalled();
    expect(subscription.close).toBeTypeOf("function");
    expect(source.close).not.toHaveBeenCalled();
    subscription.close();
    expect(source.close).toHaveBeenCalledOnce();
  });

  it("does not expose an upstream error body in the UI error", async () => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response("secret prompt and token", { status: 503 })));
    await expect(getRoutingStatus()).rejects.toMatchObject({ messageKey: "error.session.unavailable" });
  });
});

describe("session API error classes (F4, F9)", () => {
  it("shows a paused intake and an oversized request as their own messages", async () => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(JSON.stringify({ error: "intake_paused" }), { status: 503 })));
    await expect(listSessions()).rejects.toMatchObject({ status: 503, messageKey: "error.intakePaused" });
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response("{}", { status: 413 })));
    await expect(listSessions()).rejects.toMatchObject({ status: 413, messageKey: "error.tooLarge" });
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response("{}", { status: 503 })));
    await expect(listSessions()).rejects.toMatchObject({ status: 503, messageKey: "error.session.unavailable" });
  });
});

describe("a stream the browser has given up", () => {
  class Source {
    static all: Source[] = [];
    readyState = 0;
    onopen: ((event: Event) => void) | null = null;
    onerror: ((event: Event) => void) | null = null;
    message?: (event: MessageEvent<string>) => void;
    close = vi.fn();
    constructor() { Source.all.push(this); }
    addEventListener(_type: string, listener: (event: MessageEvent<string>) => void) { this.message = listener; }
    giveUp() { this.readyState = 2; this.onerror?.(new Event("error")); }
    open() { this.readyState = 1; this.onopen?.(new Event("open")); }
  }
  beforeEach(() => { vi.useFakeTimers(); Source.all = []; });
  afterEach(() => vi.useRealTimers());

  it("is opened again after 2, 4, 8, 16 and then every 30 seconds, and starts over after a success", () => {
    const states: [string, number?][] = [];
    const subscription = subscribeToSession("thread-1", () => undefined, () => new Source(), (state, retryAt) => states.push([state, retryAt === undefined ? undefined : retryAt - Date.now()]));
    for (const seconds of [2, 4, 8, 16, 30, 30]) {
      const count = Source.all.length;
      Source.all.at(-1)!.giveUp();
      expect(states.at(-1)).toEqual(["disconnected", seconds * 1_000]);
      vi.advanceTimersByTime(seconds * 1_000 - 1);
      expect(Source.all).toHaveLength(count);
      vi.advanceTimersByTime(1);
      expect(Source.all).toHaveLength(count + 1);
    }
    Source.all.at(-1)!.open();
    expect(states.at(-1)?.[0]).toBe("connected");
    Source.all.at(-1)!.giveUp();
    expect(states.at(-1)).toEqual(["disconnected", 2_000]);
    subscription.close();
  });

  it("opens no source after close, and one at once on reconnect", () => {
    const subscription = subscribeToSession("thread-1", () => undefined, () => new Source());
    Source.all[0].giveUp();
    subscription.reconnect();
    expect(Source.all).toHaveLength(2);
    vi.advanceTimersByTime(60_000);
    expect(Source.all).toHaveLength(2);
    Source.all[1].giveUp();
    subscription.close();
    subscription.reconnect();
    vi.advanceTimersByTime(60_000);
    expect(Source.all).toHaveLength(2);
  });
});

describe("approval notices", () => {
  const receive = (value: Record<string, unknown>) => {
    let listener: ((event: MessageEvent<string>) => void) | undefined;
    const onNotice = vi.fn();
    subscribeToSession("thread-1", onNotice, () => ({ addEventListener: (_type, added) => { listener = added; }, close: () => undefined, onerror: null, onopen: null }));
    const approval = { id: "a", method: "item/permissions/requestApproval", threadId: "thread-1", turnId: "t", itemId: "i", ...value.approval as object };
    listener!({ data: JSON.stringify({ type: "approval", thread_id: "thread-1", turn_id: "t", ...value, approval }) } as MessageEvent<string>);
    return onNotice.mock.calls[0]?.[0] as unknown;
  };

  it.each([["null", null], ["absent", undefined], ["empty", []]])("reports an unsupported request whose decisions are %s", (_name, decisions) => {
    expect(receive({ supported: false, approval: { decisions } })).toMatchObject({ type: "approval", supported: false, approval: { decisions: [] } });
  });

  it("drops a supported request that offers nothing the page can answer", () => {
    expect(receive({ supported: true, approval: { decisions: null } })).toBeUndefined();
    expect(receive({ supported: true, approval: { decisions: ["acceptForSession", "decline"] } })).toMatchObject({ approval: { decisions: ["decline"] } });
  });
});

describe("a refused new session", () => {
  it.each([
    ["working directory must be an existing local directory", 400, "error.session.invalidCwd"],
    ["prompt must be between 1 byte and 64 KiB", 400, "error.request"],
    ["working directory must be an existing local directory", 502, "error.session.unavailable"],
  ])("%s (%i) becomes %s", async (error, status, messageKey) => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(JSON.stringify({ error }), { status })));
    await expect(createSession("C:/none", "hello")).rejects.toMatchObject({ status, messageKey });
  });
});
