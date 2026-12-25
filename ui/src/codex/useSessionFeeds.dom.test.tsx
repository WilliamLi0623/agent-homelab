// @vitest-environment jsdom
import { act, cleanup, renderHook } from "@testing-library/react";
import { useReducer } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { FakeEventSource, installBrowserFakes, type FetchQueue } from "../test/harness";
import { INITIAL_SESSIONS, reduceSessions } from "./sessionReducer";
import type { SessionSummary } from "./types";
import { useSessionFeeds } from "./useSessionFeeds";

const summary = (id: string): SessionSummary => ({ id, provider: "openai", model: "model-a", effort: "high", mode: "normal", generation: 1, created_at: "2026-12-11T00:00:00Z" });
const sessions = ["a", "b", "c", "d", "e", "f"].map(summary);
const probe = vi.fn();
let queue: FetchQueue;

async function flush() {
  await act(async () => { for (let i = 0; i < 5; i++) await Promise.resolve(); });
}
function start(selectedID?: string) {
  return renderHook(({ selected }: { selected?: string }) => {
    const [state, dispatch] = useReducer(reduceSessions, INITIAL_SESSIONS);
    return { state, dispatch, feeds: useSessionFeeds({ state, dispatch, selectedID: selected, sessions, probe }) };
  }, { initialProps: { selected: selectedID } });
}
const open = () => FakeEventSource.instances.filter((source) => !source.closed).map((source) => source.url.split("/")[3]);
const sourceOf = (id: string) => FakeEventSource.instances.filter((source) => !source.closed && source.url === `/api/sessions/${id}/events`)[0];
const emit = (id: string, value: object) => act(() => sourceOf(id).emit("message", { thread_id: id, turn_id: "t1", ...value }));

beforeEach(() => {
  sessionStorage.clear();
  probe.mockClear();
  queue = installBrowserFakes();
});
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

describe("session streams", () => {
  it("follows the open session and at most three running ones, and closes all on unmount", async () => {
    const view = start("a");
    for (const id of ["a", "b", "c", "d", "e"]) {
      view.rerender({ selected: id });
      emit(id, { type: "turn/started", status: "" });
    }
    expect(open().sort()).toEqual(["b", "c", "d", "e"]);
    expect(view.result.current.feeds.followed).not.toContain("a");
    view.unmount();
    expect(open()).toEqual([]);
  });

  it("closes an idle session's stream when another is opened", () => {
    const view = start("a");
    expect(open()).toEqual(["a"]);
    view.rerender({ selected: "b" });
    expect(open()).toEqual(["b"]);
  });

  it("receives an approval of a running session in the background", () => {
    const view = start("a");
    emit("a", { type: "turn/started", status: "" });
    view.rerender({ selected: "b" });
    emit("a", { type: "approval", supported: true, approval: { id: "r1", method: "item/commandExecution/requestApproval", threadId: "a", turnId: "t1", itemId: "i", decisions: ["decline"] } });
    expect(view.result.current.state.feeds.a.approvals).toHaveLength(1);
    expect(view.result.current.state.feeds.b.approvals).toHaveLength(0);
  });

  it("asks for the list once when a stream is given up, and creates no source after closing", () => {
    vi.useFakeTimers();
    const view = start("a");
    act(() => sourceOf("a").fail(true));
    expect(view.result.current.state.feeds.a.connection).toBe("disconnected");
    act(() => { vi.advanceTimersByTime(2_000); });
    act(() => sourceOf("a").fail(true));
    expect(probe).toHaveBeenCalledTimes(1);
    act(() => { vi.advanceTimersByTime(4_000); });
    act(() => sourceOf("a").open());
    expect(view.result.current.state.feeds.a.connection).toBe("connected");
    act(() => sourceOf("a").fail(true));
    const count = FakeEventSource.instances.length;
    view.unmount();
    vi.advanceTimersByTime(60_000);
    expect(FakeEventSource.instances).toHaveLength(count);
  });
});

describe("history reads", () => {
  it("keeps a failed read with its session and tries again when that session is opened again", async () => {
    const view = start("a");
    queue.reply("GET", "/api/sessions/a/history", {}, 502);
    await flush();
    expect(view.result.current.state.feeds.a.history).toBe("failed");
    view.rerender({ selected: "b" });
    expect(view.result.current.state.feeds.b.history).toBe("loading");
    queue.reply("GET", "/api/sessions/b/history", { messages: [], truncated: false });
    await flush();
    view.rerender({ selected: "a" });
    queue.reply("GET", "/api/sessions/a/history", { messages: [{ id: "h", role: "user", text: "hello" }], truncated: false });
    await flush();
    expect(view.result.current.state.feeds.a).toMatchObject({ history: "ready", entries: [{ body: "hello" }] });
    // A session that was read is not read again just because it is opened.
    view.rerender({ selected: "b" });
    await flush();
    expect(queue.pending("GET", "/api/sessions/b/history")).toHaveLength(0);
  });

  it("reads the history once more when a turn ends, and drops the older reply", async () => {
    const view = start("a");
    emit("a", { type: "turn/started", status: "" });
    emit("a", { type: "assistant_delta", item_id: "i1", delta: "hel" });
    emit("a", { type: "turn/completed", status: "completed" });
    const [before, after] = queue.pending("GET", "/api/sessions/a/history");
    const reply = (text: string) => new Response(JSON.stringify({ messages: [{ id: "i1", role: "assistant", text }], truncated: false }));
    after.resolve(reply("hello"));
    await flush();
    before.resolve(reply("hello, old reply"));
    await flush();
    expect(view.result.current.state.feeds.a.entries.map(({ body }) => body)).toEqual(["hello"]);
  });
});

// The service gives every new stream the state again: the end of the last turn,
// the running turn and the approvals that wait.
describe("the state that a new stream repeats", () => {
  const completed = { type: "turn/completed", status: "completed" };

  it("reads the history once for the end of a turn that is reported twice", async () => {
    const view = start("a");
    queue.reply("GET", "/api/sessions/a/history", { messages: [], truncated: false });
    await flush();
    emit("a", { type: "turn/started", status: "" });
    emit("a", completed);
    queue.reply("GET", "/api/sessions/a/history", { messages: [], truncated: false });
    await flush();
    act(() => view.result.current.feeds.reconnect("a"));
    emit("a", completed);
    expect(queue.pending("GET", "/api/sessions/a/history")).toHaveLength(0);
  });

  it("ends a turn whose end the last stream lost", async () => {
    const view = start("a");
    emit("a", { type: "turn/started", status: "" });
    act(() => view.result.current.feeds.reconnect("a"));
    emit("a", completed);
    expect(view.result.current.state.feeds.a.turn).toEqual({ kind: "idle" });
  });

  it("shows the running turn and its approval in a page that has never seen them", () => {
    const view = start("a");
    emit("a", { ...completed, turn_id: "t0" });
    emit("a", { type: "turn/started", status: "inProgress" });
    emit("a", { type: "approval", supported: true, approval: { id: "r1", method: "item/commandExecution/requestApproval", threadId: "a", turnId: "t1", itemId: "i", decisions: ["decline"] } });
    expect(view.result.current.state.feeds.a.turn).toEqual({ kind: "active", turnID: "t1" });
    expect(view.result.current.state.feeds.a.approvals).toHaveLength(1);
  });

  it("does not show a message that the service refused as sent in another tab's turn", async () => {
    const view = start("a");
    queue.reply("GET", "/api/sessions/a/history", { messages: [], truncated: false });
    await flush();
    act(() => { void view.result.current.feeds.send("a", "never delivered"); });
    queue.reply("POST", "/api/sessions/a/turns", {}, 502);
    await flush();
    act(() => view.result.current.feeds.reconnect("a"));
    emit("a", { type: "turn/started", status: "inProgress", replayed: true });
    expect(view.result.current.state.feeds.a).toMatchObject({ turn: { kind: "active", turnID: "t1" }, entries: [{ body: "never delivered", state: "unknown" }] });
    emit("a", completed);
    queue.reply("GET", "/api/sessions/a/history", { messages: [], truncated: false });
    await flush();
    // Sending stays locked until the user has checked the conversation.
    expect(view.result.current.state.feeds.a).toMatchObject({ turn: { kind: "unknown", reloaded: true }, entries: [{ body: "never delivered", state: "unknown" }] });
  });
});

describe("sending", () => {
  it.each([400, 401, 403, 404, 413])("treats %i as a refusal", async (status) => {
    const view = start("a");
    act(() => { void view.result.current.feeds.send("a", "hello"); });
    queue.reply("POST", "/api/sessions/a/turns", {}, status);
    await flush();
    expect(view.result.current.state.feeds.a).toMatchObject({ draft: "hello", turn: { kind: "idle" }, entries: [] });
  });

  it.each([408, 409, 429, 500, 502, 503])("treats %i as unknown and sends nothing again", async (status) => {
    const view = start("a");
    act(() => { void view.result.current.feeds.send("a", "hello"); });
    queue.reply("POST", "/api/sessions/a/turns", {}, status);
    await flush();
    expect(view.result.current.state.feeds.a.turn).toEqual({ kind: "unknown", reloaded: false });
    expect(queue.requests.filter(({ method }) => method === "POST")).toHaveLength(1);
  });

  it("treats a lost connection as unknown", async () => {
    const view = start("a");
    act(() => { void view.result.current.feeds.send("a", "hello"); });
    queue.take("POST", "/api/sessions/a/turns").reject(new TypeError("network"));
    await flush();
    expect(view.result.current.state.feeds.a.turn.kind).toBe("unknown");
  });
});
