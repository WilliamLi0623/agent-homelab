// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { StrictMode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { FakeEventSource, installBrowserFakes, stubMatchMedia, type FetchQueue } from "../test/harness";
import SessionApp from "./App";
import { formatSessionHash, isSessionHash, parseSessionHash } from "./hash";
import type { SessionSummary } from "./types";

const summary = (id: string, over: Partial<SessionSummary> = {}): SessionSummary => ({ id, provider: "openai", model: "model-a", effort: "medium", mode: "normal", generation: 3, created_at: "2026-12-11T00:00:00Z", ...over });
const routing = { mode: "normal", observed_mode: "normal", observed_at: "2026-12-11T00:00:00Z", generation: 3, fresh: true, published: true, can_start: true, fallback_enabled: false };
const COMMAND = "go test ./... -run Store";
let queue: FetchQueue;

async function flush() {
  await act(async () => { for (let i = 0; i < 8; i++) await Promise.resolve(); });
}
async function show(sessions: SessionSummary[] = [summary("thread-a"), summary("thread-b")], hash = "", wrapper?: typeof StrictMode) {
  window.history.replaceState(null, "", hash || window.location.pathname);
  const view = render(<SessionApp />, { wrapper });
  // Strict mode sends each first read twice and uses the second one.
  for (let read = wrapper ? 2 : 1; read > 0; read--) {
    queue.reply("GET", "/api/status", routing);
    queue.reply("GET", "/api/sessions", { sessions });
  }
  await flush();
  for (const request of queue.requests) if (!request.settled && request.url.endsWith("/history")) request.resolve(new Response(JSON.stringify({ messages: [], truncated: false })));
  await flush();
  return view;
}
const sourceOf = (id: string) => FakeEventSource.instances.filter((source) => !source.closed && source.url === `/api/sessions/${id}/events`)[0];
const emit = (id: string, value: object) => act(() => sourceOf(id).emit("message", { thread_id: id, turn_id: "turn-1", ...value }));
const startTurn = (id: string) => emit(id, { type: "turn/started", status: "" });
const ask = (id: string, over: object = {}, approvalID = "request-1") => emit(id, { type: "approval", supported: true, approval: { id: approvalID, method: "item/commandExecution/requestApproval", threadId: id, turnId: "turn-1", itemId: "item-1", command: COMMAND, cwd: "C:\\src\\project", reason: "Needs the tests", decisions: ["accept", "decline", "cancel"], ...over } });
const wait = (ms: number) => act(async () => { await vi.advanceTimersByTimeAsync(ms); });
const button = (name: string | RegExp) => screen.getByRole("button", { name });
const composer = (id = "thread-a") => screen.getByLabelText(`Message to ${id}`) as HTMLTextAreaElement;
const type = (field: HTMLElement, value: string) => fireEvent.change(field, { target: { value } });
const posts = (url: string) => queue.requests.filter((request) => request.method === "POST" && request.url === url);
const spoken = () => [...document.querySelectorAll("[data-announcer]")].map((node) => node.textContent).join("");
const live = (urgency: "polite" | "assertive") => [...document.querySelector(`[data-announcer="${urgency}"]`)!.children].map((node) => node.textContent);

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval", "Date", "performance"] });
  localStorage.clear();
  sessionStorage.clear();
  queue = installBrowserFakes();
});
afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  window.history.replaceState(null, "", window.location.pathname);
});

describe("page location", () => {
  it("reads and writes its own keys only", () => {
    expect(parseSessionHash("#session=thread%2F1&view=new")).toEqual({ session: "thread/1", view: "new" });
    expect(parseSessionHash("#view=other&task=x")).toEqual({});
    expect(formatSessionHash({ session: "thread/1" })).toBe("#session=thread%2F1");
    expect(formatSessionHash({})).toBe("");
    expect([isSessionHash(""), isSessionHash("#session=a"), isSessionHash("#main-content")]).toEqual([true, true, false]);
  });

  it("opens the newest session once beside an empty pane", async () => {
    await show();
    expect(window.location.hash).toBe("#session=thread-a");
    expect(screen.getByRole("heading", { name: "thread-a" })).toBeTruthy();
    expect(document.activeElement).toBe(document.body);
  });

  it("says that a linked session does not exist and opens no other one", async () => {
    await show(undefined, "#session=missing");
    expect(screen.getByRole("heading", { name: "This local session is no longer available." })).toBeTruthy();
    expect(FakeEventSource.instances).toHaveLength(0);
    expect(window.location.hash).toBe("#session=missing");
  });

  it.each([
    ["the page loads", true, undefined],
    ["the list failed to load", true, 503],
    ["a linked session loads on a narrow page", false, undefined],
  ])("skips to the main element while %s and no pane has a heading", async (_name, wide, status) => {
    stubMatchMedia(wide);
    window.history.replaceState(null, "", "#session=thread-a");
    render(<SessionApp />);
    if (status) queue.reply("GET", "/api/sessions", {}, status);
    await flush();
    const link = screen.getByRole("link", { name: "Skip to main content" });
    link.focus();
    fireEvent.click(link);
    expect(document.activeElement).toBe(screen.getByRole("main"));
    expect(window.location.hash).toBe("#session=thread-a");
  });

  it("skips to the heading of the pane when it has one", async () => {
    await show();
    fireEvent.click(screen.getByRole("link", { name: "Skip to main content" }));
    expect(document.activeElement).toBe(screen.getByRole("heading", { name: "thread-a" }));
  });

  it("skips to the heading of the list on a narrow page that shows it", async () => {
    stubMatchMedia(false);
    await show();
    fireEvent.click(screen.getByRole("link", { name: "Skip to main content" }));
    expect(document.activeElement).toBe(screen.getByRole("heading", { level: 1 }));
  });

  it("shows one pane on a narrow page, and returns to the row that was opened", async () => {
    stubMatchMedia(false);
    await show();
    expect(FakeEventSource.instances).toHaveLength(0);
    fireEvent.click(screen.getByRole("link", { name: /thread-b/ }));
    await flush();
    expect(document.activeElement).toBe(screen.getByRole("heading", { name: "thread-b" }));
    expect(screen.getAllByRole("heading", { level: 1 }).map((item) => item.textContent)).toEqual(["thread-b"]);
    fireEvent.click(button("All sessions"));
    vi.useRealTimers();
    await vi.waitFor(() => expect(screen.queryByRole("heading", { name: "thread-b" })).toBeNull());
    expect(screen.getAllByRole("heading", { level: 1 })).toHaveLength(1);
    expect((document.activeElement as HTMLElement).dataset.row).toBe("thread-b");
  });

  it("moves focus out of a pane that the narrower layout hides", async () => {
    const media = stubMatchMedia(true);
    await show();
    screen.getByRole("link", { name: /thread-a/ }).focus();
    act(() => media.set(false));
    expect(document.activeElement).toBe(screen.getByRole("heading", { name: "thread-a" }));
    expect(screen.queryByRole("link", { name: /thread-a/ })).toBeNull();
  });

  it("stays on the page when a deep link goes back to the list", async () => {
    stubMatchMedia(false);
    await show(undefined, "#session=thread-b");
    fireEvent.click(button("All sessions"));
    expect(screen.getByRole("heading", { level: 1 })).toBeTruthy();
    expect(window.location.hash).toBe("");
    expect((document.activeElement as HTMLElement).dataset.row).toBe("thread-b");
  });

  it("has no link to the task console", async () => {
    await show();
    expect(screen.getAllByRole("link").map((link) => link.getAttribute("href")).filter((href) => !href?.startsWith("#"))).toEqual([]);
  });
});

describe("approvals", () => {
  it("arrives without moving focus or text, and is announced and in the title", async () => {
    await show();
    startTurn("thread-a");
    const field = composer();
    field.focus();
    type(field, "half a thought");
    ask("thread-a");
    expect(document.activeElement).toBe(field);
    expect(composer()).toBe(field);
    expect(field.value).toBe("half a thought");
    expect(document.querySelector('[data-announcer="assertive"]')?.textContent).toBe("Approval needed in session thread-a.");
    expect(document.title).toBe("Approval needed (1) · Codex Local Sessions");
    expect(screen.getByText(COMMAND)).toBeTruthy();
    expect(screen.getByText("The turn is waiting for your answer above.")).toBeTruthy();
    const names = within(document.querySelector<HTMLElement>(".approval__actions")!).getAllByRole("button");
    expect(names.map((item) => item.textContent)).toEqual(["Decline", "Decline and stop the turn", "Allow once"]);
    expect(names.every((item) => item.classList.contains("btn--secondary"))).toBe(true);
  });

  it("ignores a press within 600 ms of appearing, for the next card too", async () => {
    await show();
    startTurn("thread-a");
    ask("thread-a");
    ask("thread-a", { command: "second command" }, "request-2");
    expect(screen.getByText("Request 1 of 2")).toBeTruthy();
    fireEvent.click(button("Allow once"));
    await wait(599);
    fireEvent.click(button("Allow once"));
    expect(posts("/api/approvals")).toHaveLength(0);
    await wait(1);
    fireEvent.click(button("Allow once"));
    expect(posts("/api/approvals").map(({ body }) => JSON.parse(body!))).toEqual([{ thread_id: "thread-a", id: "request-1", decision: "accept" }]);
    posts("/api/approvals")[0].resolve(new Response(null, { status: 204 }));
    await flush();
    expect(screen.getByText("second command")).toBeTruthy();
    expect(document.activeElement).toBe(screen.getByRole("heading", { name: "Codex is requesting approval" }));
    fireEvent.click(button("Allow once"));
    expect(posts("/api/approvals")).toHaveLength(1);
    await wait(600);
    fireEvent.click(button("Decline"));
    posts("/api/approvals")[1].resolve(new Response(null, { status: 204 }));
    await flush();
    expect(document.activeElement).toBe(composer());
    expect(document.title).toBe("Codex Local Sessions");
  });

  it.each([
    ["a file change", { method: "item/fileChange/requestApproval", command: undefined }, "Codex did not say which files it will change."],
    ["a command request without its command", { command: undefined }, "Codex did not say which command it will run."],
  ])("needs a second press to allow %s", async (_name, over, text) => {
    await show();
    ask("thread-a", over);
    expect(screen.getByText(new RegExp(text))).toBeTruthy();
    await wait(600);
    fireEvent.click(button("Allow without details…"));
    fireEvent.click(button("Yes, allow it unseen"));
    expect(posts("/api/approvals")).toHaveLength(0);
    await wait(600);
    fireEvent.click(button("Yes, allow it unseen"));
    expect(posts("/api/approvals")).toHaveLength(1);
  });

  it("does not claim an answer was applied after 409", async () => {
    await show();
    ask("thread-a");
    await wait(600);
    fireEvent.click(button("Allow once"));
    queue.reply("POST", "/api/approvals", {}, 409);
    await flush();
    expect(screen.queryByText(COMMAND)).toBeNull();
    const notice = screen.getByText(/do not assume it was applied/);
    expect(document.activeElement?.contains(notice)).toBe(true);
    await wait(600);
    fireEvent.click(button("Dismiss"));
    expect(screen.queryByText(/do not assume it was applied/)).toBeNull();
  });

  it("says once that the session is gone when an answer gets 404", async () => {
    await show();
    ask("thread-a");
    await wait(6_000);
    button("Decline").focus();
    fireEvent.click(button("Decline"));
    queue.reply("POST", "/api/approvals", {}, 404);
    await flush();
    const gone = "This local session is no longer available.";
    expect(screen.getAllByText(gone, { selector: ".notice__text" })).toHaveLength(1);
    expect(live("polite")).toEqual([gone]);
    expect(screen.queryByText(COMMAND)).toBeNull();
    expect(document.activeElement).toBe(composer());
  });

  it.each([
    [400, "The request could not be completed."],
    [401, "The local session UI authorization expired. Reload this page."],
    [403, "The local session UI authorization expired. Reload this page."],
    [413, "The request is too large to send."],
  ])("lets a first answer that got %i be given again, and says so once", async (status, text) => {
    await show();
    ask("thread-a");
    await wait(600);
    fireEvent.click(button("Allow once"));
    queue.reply("POST", "/api/approvals", {}, status);
    await flush();
    expect([...document.querySelectorAll(".notice__text")].map((node) => node.textContent)).toEqual([text]);
    expect(screen.getByText(COMMAND)).toBeTruthy();
    await wait(600);
    fireEvent.click(button("Decline"));
    expect(posts("/api/approvals").map(({ body }) => JSON.parse(body!).decision)).toEqual(["accept", "decline"]);
  });

  it("announces a notice that comes from the stream, once, and names no approval beside it", async () => {
    await show();
    composer().focus();
    ask("thread-a", {}, "request-9");
    expect(screen.getByRole("region", { name: "Codex is requesting approval" })).toBeTruthy();
    emit("thread-a", { type: "turn/completed", status: "completed" });
    const ended = "The turn ended, so its approval request was removed.";
    expect(live("polite")).toEqual([ended]);
    expect(document.activeElement).toBe(composer());
    expect(screen.queryByRole("region", { name: "Codex is requesting approval" })).toBeNull();
    // Coming back to the session is not news.
    await wait(6_000);
    fireEvent.click(screen.getByRole("link", { name: /thread-b/ }));
    await flush();
    emit("thread-b", { type: "assistant_delta", item_id: "i", delta: "one" });
    fireEvent.click(screen.getByRole("link", { name: /thread-a/ }));
    await flush();
    expect(screen.getByText(ended)).toBeTruthy();
    expect(spoken()).toBe("Codex is replying.");
  });

  it("announces a request that Codex had rejected", async () => {
    await show();
    emit("thread-a", { type: "approval", supported: false, approval: { id: "request-u", method: "item/tool/call", threadId: "thread-a", turnId: "turn-1", itemId: "item-1", decisions: [] } });
    const notice = document.querySelector(".approval-dock .notice__text")!.textContent;
    expect(notice).toBeTruthy();
    expect(spoken()).toBe(notice);
  });

  it("does not announce a notice that takes the focus of the card that left", async () => {
    await show();
    startTurn("thread-a");
    ask("thread-a");
    button("Decline").focus();
    emit("thread-a", { type: "turn/completed", status: "completed" });
    expect(document.activeElement?.textContent).toContain("The turn ended, so its approval request was removed.");
    expect(spoken()).not.toContain("The turn ended");
  });

  it("offers only the same answer after a lost reply, and keeps Interrupt", async () => {
    await show();
    startTurn("thread-a");
    ask("thread-a");
    await wait(600);
    fireEvent.click(button("Decline"));
    queue.reply("POST", "/api/approvals", {}, 502);
    await flush();
    expect(document.activeElement?.textContent).toContain("may or may not have been received");
    expect(screen.queryByRole("button", { name: "Allow once" })).toBeNull();
    expect(button("Interrupt")).toBeTruthy();
    fireEvent.click(button("Send the same answer again: Decline"));
    expect(posts("/api/approvals").map(({ body }) => JSON.parse(body!).decision)).toEqual(["decline", "decline"]);
    // A refusal now says nothing about the first try.
    queue.reply("POST", "/api/approvals", {}, 400);
    await flush();
    expect(button("Send the same answer again: Decline")).toBeTruthy();
  });

  it("marks an approval of another session and opens it from there", async () => {
    await show();
    startTurn("thread-a");
    fireEvent.click(screen.getByRole("link", { name: /thread-b/ }));
    await flush();
    ask("thread-a");
    expect(screen.queryByText(COMMAND)).toBeNull();
    expect(within(screen.getByRole("link", { name: /thread-a/ })).getByText("Approval waiting")).toBeTruthy();
    expect(screen.getByText("Approval waiting in thread-a")).toBeTruthy();
    fireEvent.click(button("Open"));
    expect(screen.getByText(COMMAND)).toBeTruthy();
    expect(document.activeElement).toBe(screen.getByRole("heading", { name: "thread-a" }));
  });

  it("brings a card back after a reload without its details; one press declines, two allow", async () => {
    const first = await show();
    startTurn("thread-a");
    ask("thread-a");
    type(composer(), "a private draft");
    const stored = JSON.stringify(Object.entries(sessionStorage));
    expect(stored).toContain("request-1");
    for (const text of ["go test", "project", "Needs the tests", "private draft"]) expect(stored).not.toContain(text);
    first.unmount();
    await show(undefined, "#session=thread-a");
    expect(screen.queryByText(COMMAND)).toBeNull();
    expect(screen.getByText(/Restored after a page reload/)).toBeTruthy();
    expect(screen.getByText("Allow this command to run?")).toBeTruthy();
    fireEvent.click(button("Interrupt"));
    expect(JSON.parse(posts("/api/sessions/thread-a/interrupt")[0].body!)).toEqual({ turn_id: "turn-1" });
    await wait(600);
    fireEvent.click(button("Allow without details…"));
    expect(posts("/api/approvals")).toHaveLength(0);
    // The full request replaces the card, and asks from the start.
    ask("thread-a");
    expect(screen.getByText(COMMAND)).toBeTruthy();
    fireEvent.click(button("Allow once"));
    expect(posts("/api/approvals")).toHaveLength(0);
    await wait(600);
    fireEvent.click(button("Decline"));
    expect(posts("/api/approvals")).toHaveLength(1);
  });

  it("declines a restored card with one press", async () => {
    sessionStorage.setItem("homelab.codex.v1:thread-a", JSON.stringify({ turnID: "turn-1", approvals: [{ id: "request-1", kind: "fileChange", decisions: ["accept", "decline"] }] }));
    await show();
    expect(screen.getByText("Allow this file change?")).toBeTruthy();
    await wait(600);
    fireEvent.click(button("Decline"));
    expect(posts("/api/approvals")).toHaveLength(1);
  });
});

describe("notices above the approval card", () => {
  const UNSUPPORTED = /needs a permission change/;
  const CONFLICT = /do not assume it was applied/;
  const ENDED = "The turn ended, so its approval request was removed.";
  const streamError = (detail: string) => `The session stream reported an error: ${detail}`;
  const refuse = (id: string, requestID = "request-u") => emit(id, { type: "approval", supported: false, approval: { id: requestID, method: "item/tool/call", threadId: id, turnId: "turn-1", itemId: "item-1", decisions: [] } });
  const fail = (id: string, message: string) => emit(id, { type: "stream_error", message });
  const shown = () => [...document.querySelectorAll(".approval-dock .notice__text")].map((node) => node.textContent);
  const dismiss = (index: number) => fireEvent.click(screen.getAllByRole("button", { name: "Dismiss" })[index]);
  const focused = () => document.activeElement!;
  const heading = () => screen.getByRole("heading", { name: "Codex is requesting approval" });
  async function answer(name: string, status: number) {
    fireEvent.click(button(name));
    queue.take("POST", "/api/approvals").resolve(new Response(status === 204 ? null : "{}", { status }));
    await flush();
  }

  it("shows and focuses the warning of a 409 while an older notice is undismissed", async () => {
    await show();
    refuse("thread-a");
    ask("thread-a");
    await wait(600);
    await answer("Decline", 409);
    expect(shown()).toEqual([expect.stringMatching(CONFLICT), expect.stringMatching(UNSUPPORTED)]);
    expect(focused().className).toBe("notice");
    expect(focused().textContent).toMatch(CONFLICT);
    // What takes focus is read there, and not a second time.
    expect(spoken()).not.toMatch(CONFLICT);
  });

  // The development build runs every effect of a new element twice.
  it("keeps the focus on the warning of a 409 in strict mode", async () => {
    await show(undefined, "", StrictMode);
    ask("thread-a");
    ask("thread-a", {}, "request-2");
    await wait(600);
    await answer("Decline", 409);
    const warning = focused();
    expect(warning.textContent).toMatch(CONFLICT);
    emit("thread-a", { type: "assistant_delta", item_id: "i", delta: "one" });
    expect(focused()).toBe(warning);
    // The next real loss still counts.
    await wait(600);
    dismiss(0);
    expect(focused()).toBe(heading());
  });

  it("focuses the newest of two warnings that come as the card leaves, and announces the other", async () => {
    await show();
    startTurn("thread-a");
    ask("thread-a");
    button("Decline").focus();
    act(() => {
      sourceOf("thread-a").emit("message", { thread_id: "thread-a", turn_id: "turn-1", type: "turn/completed", status: "completed" });
      sourceOf("thread-a").emit("message", { thread_id: "thread-a", turn_id: "turn-1", type: "stream_error", message: "first failure" });
    });
    expect(shown()).toEqual([streamError("first failure"), ENDED]);
    expect(focused().className).toBe("notice");
    expect(focused().textContent).toContain("first failure");
    expect(live("polite")).toContain(ENDED);
    expect(spoken()).not.toContain("first failure");
  });

  it("says that an answer got no reply when its request has left meanwhile", async () => {
    await show();
    startTurn("thread-a");
    ask("thread-a");
    await wait(600);
    fireEvent.click(button("Decline"));
    emit("thread-a", { type: "turn/completed", status: "completed" });
    queue.reply("POST", "/api/approvals", {}, 502);
    await flush();
    const lost = "No reply: your answer may or may not have been received.";
    expect(shown()).toEqual([lost, ENDED]);
    expect(live("polite")).toContain(lost);
    expect(posts("/api/approvals")).toHaveLength(1);
  });

  it("scrolls the list back to a new notice, unless focus is in the list", async () => {
    await show();
    refuse("thread-a");
    const list = document.querySelector(".approval-notices")!;
    list.scrollTop = 50;
    startTurn("thread-a");
    expect(list.scrollTop).toBe(50);
    fail("thread-a", "first failure");
    expect(list.scrollTop).toBe(0);
    screen.getAllByRole("button", { name: "Dismiss" })[1].focus();
    list.scrollTop = 50;
    ask("thread-a");
    emit("thread-a", { type: "turn/completed", status: "completed" });
    expect(shown()).toHaveLength(3);
    expect(list.scrollTop).toBe(50);
  });

  it("shows a second 409 as a new notice that takes focus again", async () => {
    await show();
    ask("thread-a");
    ask("thread-a", {}, "request-2");
    await wait(600);
    await answer("Decline", 409);
    const first = focused();
    expect(first.textContent).toMatch(CONFLICT);
    await wait(600);
    await answer("Decline", 409);
    expect(shown()).toEqual([expect.stringMatching(CONFLICT)]);
    expect(first.isConnected).toBe(false);
    expect(focused().className).toBe("notice");
    expect(focused().textContent).toMatch(CONFLICT);
  });

  it("shows every notice, the newest first, and announces each when it comes", async () => {
    await show();
    composer().focus();
    refuse("thread-a");
    fail("thread-a", "first failure");
    ask("thread-a");
    emit("thread-a", { type: "turn/completed", status: "completed" });
    expect(shown()).toEqual([ENDED, streamError("first failure"), expect.stringMatching(UNSUPPORTED)]);
    expect(screen.getAllByRole("button", { name: "Dismiss" })).toHaveLength(3);
    expect(live("polite")).toEqual([expect.stringMatching(UNSUPPORTED), streamError("first failure"), ENDED]);
    expect(focused()).toBe(composer());
  });

  it("dismisses one notice at a time and moves focus to its neighbour, without a word", async () => {
    await show();
    refuse("thread-a");
    fail("thread-a", "first failure");
    ask("thread-a");
    emit("thread-a", { type: "turn/completed", status: "completed" });
    expect(shown()).toHaveLength(3);
    await wait(6_000);
    const before = live("polite");
    // The middle one: the next older takes its place.
    dismiss(1);
    expect(shown()).toEqual([ENDED, expect.stringMatching(UNSUPPORTED)]);
    expect(focused().textContent).toMatch(UNSUPPORTED);
    // The oldest one: only a newer one is left. Removing starts no guard.
    dismiss(1);
    expect(shown()).toEqual([ENDED]);
    expect(focused().className).toBe("notice");
    expect(focused().textContent).toContain(ENDED);
    dismiss(0);
    expect(shown()).toEqual([]);
    expect(focused()).toBe(composer());
    expect(live("polite")).toEqual(before);
  });

  it("goes from the last dismissed notice to the heading of the waiting request", async () => {
    await show();
    refuse("thread-a");
    ask("thread-a");
    await wait(600);
    dismiss(0);
    expect(focused()).toBe(heading());
  });

  it("does not go back to an old notice when a card is answered", async () => {
    await show();
    refuse("thread-a");
    ask("thread-a");
    ask("thread-a", {}, "request-2");
    await wait(600);
    await answer("Decline", 204);
    expect(shown()).toEqual([expect.stringMatching(UNSUPPORTED)]);
    expect(focused()).toBe(heading());
    await wait(600);
    await answer("Decline", 204);
    expect(shown()).toEqual([expect.stringMatching(UNSUPPORTED)]);
    expect(focused()).toBe(composer());
  });

  it("ignores Dismiss for 600 ms after a notice arrived", async () => {
    await show();
    refuse("thread-a");
    await wait(599);
    dismiss(0);
    expect(shown()).toHaveLength(1);
    await wait(1);
    fail("thread-a", "first failure");
    await wait(599);
    dismiss(0);
    dismiss(1);
    expect(shown()).toHaveLength(2);
    await wait(1);
    dismiss(0);
    expect(shown()).toEqual([expect.stringMatching(UNSUPPORTED)]);
  });

  it("announces a notice once, also after a language change, a re-render and a return to its session", async () => {
    await show();
    startTurn("thread-a");
    fireEvent.click(screen.getByRole("link", { name: /thread-b/ }));
    await flush();
    refuse("thread-a");
    fail("thread-a", "first failure");
    expect(live("polite")).toEqual([]);
    fireEvent.click(screen.getByRole("link", { name: /thread-a/ }));
    await flush();
    const texts = [expect.stringMatching(UNSUPPORTED), streamError("first failure")];
    expect(live("polite")).toEqual(texts);
    // The guard also covers a session that was just opened.
    dismiss(0);
    expect(shown()).toHaveLength(2);
    const nodes = [...document.querySelectorAll('[data-announcer="polite"] > *')];
    await wait(6_000);
    type(composer(), "a re-render");
    fireEvent.click(screen.getByRole("link", { name: /thread-b/ }));
    await flush();
    fireEvent.click(screen.getByRole("link", { name: /thread-a/ }));
    await flush();
    fireEvent.change(screen.getByRole("combobox"), { target: { value: "ja" } });
    await flush();
    expect(document.documentElement.lang).toBe("ja");
    expect(shown()).toHaveLength(2);
    expect(nodes.every((node) => node.isConnected)).toBe(true);
    expect(live("polite")).toEqual(texts);
  });

  it("does not drop focus when the notice that has it is replaced by a repeat", async () => {
    await show();
    fail("thread-a", "first failure");
    await wait(600);
    button("Dismiss").focus();
    fail("thread-a", "second failure");
    expect(shown()).toEqual([streamError("second failure")]);
    expect(focused().className).toBe("notice");
    expect(focused().textContent).toContain("second failure");
  });

  it("does not carry the focus of a card into another session", async () => {
    await show();
    startTurn("thread-a");
    ask("thread-a");
    button("Decline").focus();
    window.history.replaceState(null, "", "#session=thread-b");
    act(() => { window.dispatchEvent(new PopStateEvent("popstate")); });
    await flush();
    expect(composer("thread-b")).toBeTruthy();
    expect(focused()).toBe(document.body);
  });
});

describe("announcements of one moment", () => {
  const ENDED = "The turn ended, so its approval request was removed.";

  it("keeps the removed request beside the request of the next turn", async () => {
    await show();
    composer().focus();
    ask("thread-a");
    await wait(6_000);
    emit("thread-a", { type: "approval", turn_id: "turn-2", supported: true, approval: { id: "request-2", method: "item/commandExecution/requestApproval", threadId: "thread-a", turnId: "turn-2", itemId: "item-2", command: "ls", decisions: ["accept", "decline"] } });
    expect(live("polite")).toEqual([ENDED]);
    expect(live("assertive")).toEqual(["Approval needed in session thread-a."]);
  });

  it("keeps the end of the reply beside the removed request", async () => {
    await show();
    composer().focus();
    startTurn("thread-a");
    emit("thread-a", { type: "assistant_delta", item_id: "i", delta: "one" });
    ask("thread-a");
    await wait(6_000);
    emit("thread-a", { type: "turn/completed", status: "completed" });
    expect(live("polite")).toEqual(["Codex finished replying.", ENDED]);
  });
});

describe("composer", () => {
  it("names its session and keeps one draft for each", async () => {
    await show();
    type(composer(), "for a");
    fireEvent.click(screen.getByRole("link", { name: /thread-b/ }));
    await flush();
    expect(composer("thread-b").value).toBe("");
    expect(within(screen.getByRole("link", { name: /thread-a/ })).getByText("Unsent draft")).toBeTruthy();
    fireEvent.click(screen.getByRole("link", { name: /thread-a/ }));
    expect(composer().value).toBe("for a");
  });

  it("stays mounted and editable during a turn; only Send waits", async () => {
    await show();
    const field = composer();
    type(field, "hello");
    fireEvent.keyDown(field, { key: "Enter", isComposing: true, ctrlKey: true });
    expect(posts("/api/sessions/thread-a/turns")).toHaveLength(0);
    fireEvent.keyDown(field, { key: "Enter", ctrlKey: true });
    queue.reply("POST", "/api/sessions/thread-a/turns", { turn_id: "turn-1" }, 202);
    await flush();
    expect(composer()).toBe(field);
    expect(field.disabled || field.readOnly).toBe(false);
    type(field, "next");
    expect(button("Send").getAttribute("aria-disabled")).toBe("true");
    fireEvent.click(button("Send"));
    fireEvent.keyDown(field, { key: "Enter", ctrlKey: true });
    expect(posts("/api/sessions/thread-a/turns")).toHaveLength(1);
    expect(field.value).toBe("next");
  });

  it("gives a refused text back and unlocks", async () => {
    await show();
    type(composer(), "too long");
    fireEvent.click(button("Send"));
    queue.reply("POST", "/api/sessions/thread-a/turns", {}, 413);
    await flush();
    expect(composer().value).toBe("too long");
    expect(document.activeElement?.textContent).toContain("Not sent.");
    expect(button("Send").getAttribute("aria-disabled")).toBeNull();
  });

  it("locks after 502 until a reload succeeded and the user says so", async () => {
    await show();
    type(composer(), "hello");
    fireEvent.click(button("Send"));
    queue.reply("POST", "/api/sessions/thread-a/turns", {}, 502);
    await flush();
    expect(document.activeElement?.textContent).toContain("It is not known whether your last message started a turn");
    expect(screen.queryByRole("button", { name: /I checked/ })).toBeNull();
    fireEvent.click(button("Reload conversation"));
    queue.reply("GET", "/api/sessions/thread-a/history", {}, 502);
    await flush();
    expect(screen.queryByRole("button", { name: /I checked/ })).toBeNull();
    fireEvent.click(button("Reload conversation"));
    queue.reply("GET", "/api/sessions/thread-a/history", { messages: [], truncated: false });
    await flush();
    fireEvent.click(button(/I checked/));
    expect(button("Send").getAttribute("aria-disabled")).toBeNull();
    expect(screen.getByText(/the service has locked this session/)).toBeTruthy();
    expect(posts("/api/sessions/thread-a/turns")).toHaveLength(1);
  });

  it("asks once before it sends on an unknown route", async () => {
    await show([summary("thread-a", { mode: "" })]);
    type(composer(), "hello");
    fireEvent.click(button("Send"));
    expect(posts("/api/sessions/thread-a/turns")).toHaveLength(0);
    expect(document.activeElement?.textContent).toContain("The route of this session is unknown");
    fireEvent.click(button("Send on the unknown route"));
    expect(posts("/api/sessions/thread-a/turns")).toHaveLength(1);
    queue.reply("POST", "/api/sessions/thread-a/turns", { turn_id: "turn-1" }, 202);
    await flush();
    emit("thread-a", { type: "turn/completed", status: "completed" });
    type(composer(), "again");
    fireEvent.click(button("Send"));
    expect(posts("/api/sessions/thread-a/turns")).toHaveLength(2);
  });

  it("sends no empty text from the question about an unknown route, and asks again", async () => {
    await show([summary("thread-a", { mode: "" })]);
    type(composer(), "hello");
    fireEvent.click(button("Send"));
    type(composer(), "  ");
    fireEvent.click(button("Send on the unknown route"));
    expect(posts("/api/sessions/thread-a/turns")).toHaveLength(0);
    expect(document.activeElement).toBe(composer());
    // Nothing was sent, so the route is not accepted either.
    type(composer(), "hello again");
    fireEvent.click(button("Send"));
    expect(posts("/api/sessions/thread-a/turns")).toHaveLength(0);
    fireEvent.click(button("Send on the unknown route"));
    expect(posts("/api/sessions/thread-a/turns").map(({ body }) => JSON.parse(body!).text)).toEqual(["hello again"]);
  });

  it("keeps the text of a session that is gone, without a way to send it", async () => {
    await show();
    type(composer(), "keep me");
    await wait(30_000);
    queue.reply("GET", "/api/sessions", { sessions: [summary("thread-b")] });
    await flush();
    expect(composer().value).toBe("keep me");
    expect(composer().readOnly).toBe(true);
    expect(spoken()).toBe(screen.getByText(/session/i, { selector: ".turn-composer .notice__text" }).textContent);
    expect(screen.queryByRole("button", { name: "Send" })).toBeNull();
    expect(window.location.hash).toBe("#session=thread-a");
    expect(sourceOf("thread-a")).toBeUndefined();
  });
});

describe("conversation", () => {
  it("contains a failed history read and still takes messages", async () => {
    window.history.replaceState(null, "", "#session=thread-a");
    render(<SessionApp />);
    queue.reply("GET", "/api/sessions", { sessions: [summary("thread-a")] });
    await flush();
    queue.reply("GET", "/api/sessions/thread-a/history", {}, 502);
    await flush();
    const log = screen.getByRole("log");
    expect(within(log).getByText("The history of this session could not be loaded.")).toBeTruthy();
    type(composer(), "still works");
    emit("thread-a", { type: "assistant_delta", item_id: "i", delta: "live text" });
    expect(within(log).getByText("live text")).toBeTruthy();
    expect(spoken()).toBe("Codex is replying.");
    expect(button("Send").getAttribute("aria-disabled")).toBeNull();
  });

  it("follows a reply only while the reader is at the end", async () => {
    await show();
    const log = screen.getByRole("log");
    let height = 1_000;
    Object.defineProperty(log, "scrollHeight", { configurable: true, get: () => height });
    Object.defineProperty(log, "clientHeight", { configurable: true, value: 200 });
    emit("thread-a", { type: "assistant_delta", item_id: "i", delta: "one" });
    expect(log.scrollTop).toBe(1_000);
    log.scrollTop = 100;
    fireEvent.scroll(log);
    height = 1_100;
    emit("thread-a", { type: "assistant_delta", item_id: "i", delta: "two" });
    expect(log.scrollTop).toBe(100);
    fireEvent.click(button("Newer messages"));
    expect(log.scrollTop).toBe(1_100);
    expect(document.activeElement).toBe(log);
    expect(screen.queryByRole("button", { name: "Newer messages" })).toBeNull();
  });

  it("goes to the end for a message being sent, but not when it is accepted", async () => {
    await show();
    const log = screen.getByRole("log");
    let height = 1_000;
    Object.defineProperty(log, "scrollHeight", { configurable: true, get: () => height });
    Object.defineProperty(log, "clientHeight", { configurable: true, value: 200 });
    type(composer(), "hello");
    fireEvent.click(button("Send"));
    await flush();
    expect(log.scrollTop).toBe(1_000);
    log.scrollTop = 100;
    fireEvent.scroll(log);
    height = 1_100;
    queue.requests.filter((request) => request.method === "POST" && !request.settled)[0].resolve(new Response(JSON.stringify({ turn_id: "turn-1" }), { status: 202 }));
    await flush();
    expect(button("Interrupt")).toBeTruthy();
    expect(log.scrollTop).toBe(100);
  });

  it("offers newer messages for new text only, not for a new state of a message", async () => {
    await show();
    const log = screen.getByRole("log");
    Object.defineProperty(log, "scrollHeight", { configurable: true, value: 1_000 });
    Object.defineProperty(log, "clientHeight", { configurable: true, value: 200 });
    const newer = () => screen.queryByRole("button", { name: "Newer messages" });
    type(composer(), "hello");
    fireEvent.click(button("Send"));
    await flush();
    log.scrollTop = 100;
    fireEvent.scroll(log);
    queue.reply("POST", "/api/sessions/thread-a/turns", { turn_id: "turn-1" }, 202);
    await flush();
    expect(newer()).toBeNull();
    emit("thread-a", { type: "turn/completed", status: "completed" });
    // The read replaces the local message by the same one from the server.
    queue.reply("GET", "/api/sessions/thread-a/history", { messages: [{ id: "h1", role: "user", text: "hello" }], truncated: false });
    await flush();
    expect(within(log).getAllByText("hello")).toHaveLength(1);
    expect(newer()).toBeNull();
    emit("thread-a", { type: "assistant_delta", item_id: "i", delta: "one" });
    expect(newer()).toBeTruthy();
  });

  it("does not offer newer messages when a refused message leaves", async () => {
    await show();
    const log = screen.getByRole("log");
    Object.defineProperty(log, "scrollHeight", { configurable: true, value: 1_000 });
    Object.defineProperty(log, "clientHeight", { configurable: true, value: 200 });
    type(composer(), "hello");
    fireEvent.click(button("Send"));
    log.scrollTop = 100;
    fireEvent.scroll(log);
    queue.reply("POST", "/api/sessions/thread-a/turns", {}, 413);
    await flush();
    expect(screen.queryByRole("button", { name: "Newer messages" })).toBeNull();
  });

  it("says why a second tab is not live, and tries again by itself", async () => {
    await show();
    act(() => sourceOf("thread-a").fail(true));
    expect(screen.getByText("Not live")).toBeTruthy();
    expect(screen.getByText(/open in another tab. Next try: in 2 seconds/)).toBeTruthy();
    await wait(2_000);
    act(() => sourceOf("thread-a").open());
    expect(screen.getByText("Live")).toBeTruthy();
    expect(screen.queryByText(/open in another tab/)).toBeNull();
  });
});

describe("new session", () => {
  async function submit(status: number, body: object) {
    fireEvent.click(button("New"));
    expect(document.activeElement).toBe(screen.getByRole("heading", { name: "New session" }));
    expect((screen.getByLabelText("Working directory") as HTMLInputElement).placeholder).toBe("C:\\src\\project");
    type(screen.getByLabelText("Working directory"), "C:\\none");
    type(screen.getByLabelText("First prompt"), "hello");
    fireEvent.click(button("Start session"));
    queue.reply("POST", "/api/sessions", body, status);
    await flush();
  }

  it("reports a bad directory on its field", async () => {
    await show();
    await submit(400, { error: "working directory must be an existing local directory" });
    const field = screen.getByLabelText("Working directory");
    expect(document.activeElement).toBe(field);
    expect(field.getAttribute("aria-invalid")).toBe("true");
    expect(screen.getByText("The working directory must be the full path of an existing folder.")).toBeTruthy();
  });

  it("does not blame the directory for another refusal", async () => {
    await show();
    await submit(400, { error: "request body is invalid" });
    expect(screen.getByLabelText("Working directory").getAttribute("aria-invalid")).toBeNull();
    expect(document.activeElement?.className).toBe("notice");
  });

  it("opens nothing after 502, keeps the form and marks what appeared since", async () => {
    await show([summary("thread-a")]);
    await submit(502, { error: "initial turn failed" });
    queue.reply("GET", "/api/sessions", { sessions: [summary("thread-c"), summary("thread-a")] });
    await flush();
    expect(document.activeElement?.textContent).toContain("a session may have been started");
    expect((screen.getByLabelText("First prompt") as HTMLTextAreaElement).value).toBe("hello");
    expect(within(screen.getByRole("link", { name: /thread-c/ })).getByText("Appeared after your request")).toBeTruthy();
    expect(within(screen.getByRole("link", { name: /thread-a/ })).queryByText("Appeared after your request")).toBeNull();
    expect(screen.queryByRole("heading", { name: "thread-c" })).toBeNull();
    expect(posts("/api/sessions")).toHaveLength(1);
  });

  it("opens the session it created with its turn running", async () => {
    await show([]);
    await submit(201, { session: summary("thread-n"), turn_id: "turn-n" });
    expect(document.activeElement).toBe(screen.getByRole("heading", { name: "thread-n" }));
    expect(window.location.hash).toBe("#session=thread-n");
    expect(within(screen.getByRole("log")).getByText("hello")).toBeTruthy();
    expect(button("Interrupt")).toBeTruthy();
    expect(queue.pending("GET", "/api/sessions/thread-n/history")).toHaveLength(0);
  });
});

describe("new session before the list was read", () => {
  const NEEDS_LIST = "A session can be started once the session list has loaded.";
  const start = () => screen.queryByRole("button", { name: "Start session" });
  const cwd = () => screen.getByLabelText("Working directory") as HTMLInputElement;
  const prompt = () => screen.getByLabelText("First prompt") as HTMLTextAreaElement;
  const formHeading = () => screen.getByRole("heading", { name: "New session" });
  const answerList = async (sessions: SessionSummary[]) => {
    queue.reply("GET", "/api/sessions", { sessions });
    await flush();
  };
  const failList = async (status = 503) => {
    queue.reply("GET", "/api/sessions", {}, status);
    await flush();
  };
  async function open(hash = "#view=new") {
    window.history.replaceState(null, "", hash || window.location.pathname);
    render(<SessionApp />);
    queue.reply("GET", "/api/status", routing);
    await flush();
  }
  function fill() {
    type(cwd(), "C:\\none");
    type(prompt(), "hello");
  }

  it("offers no start while the first read runs or after it failed, beside the one list error", async () => {
    await open();
    expect(start()).toBeNull();
    expect(screen.getByText(NEEDS_LIST).closest("[aria-live], [role=status], [role=alert]")).toBeNull();
    expect(screen.queryByRole("alert")).toBeNull();
    await failList();
    expect(start()).toBeNull();
    expect(screen.getByText(NEEDS_LIST)).toBeTruthy();
    expect(screen.getAllByRole("alert")).toHaveLength(1);
    expect(screen.getAllByRole("button", { name: "Try again" })).toHaveLength(1);
    expect(screen.getByRole("alert").closest("form")).toBeNull();
    fill();
    expect([cwd().value, prompt().value]).toEqual(["C:\\none", "hello"]);
  });

  it.each([[503, "Try again"], [401, "Reload page"]])("shows the list error in the form on a narrow page (%i)", async (status, recovery) => {
    stubMatchMedia(false);
    await open();
    expect(screen.queryByRole("alert")).toBeNull();
    await failList(status);
    const alerts = screen.getAllByRole("alert");
    expect(alerts).toHaveLength(1);
    expect(alerts[0].closest("form")).toBeTruthy();
    expect(alerts[0].textContent).toContain("Sessions could not be loaded");
    expect(alerts[0].textContent).toContain(String(status));
    expect(within(alerts[0]).getByRole("button", { name: recovery })).toBeTruthy();
    expect(screen.getByText(NEEDS_LIST)).toBeTruthy();
    expect(start()).toBeNull();
  });

  it.each(["loading", "failed"])("sends nothing and says why when the form is submitted (%s)", async (phase) => {
    await open();
    if (phase === "failed") await failList();
    fill();
    fireEvent.keyDown(prompt(), { key: "Enter", ctrlKey: true });
    await flush();
    expect(posts("/api/sessions")).toHaveLength(0);
    expect(live("polite")).toEqual([NEEDS_LIST]);
    await wait(6_000);
    const first = document.querySelector('[data-announcer="polite"] > *');
    fireEvent.submit(cwd().form!);
    await flush();
    expect(posts("/api/sessions")).toHaveLength(0);
    expect(live("polite")).toEqual([NEEDS_LIST]);
    expect(document.querySelector('[data-announcer="polite"] > *')).not.toBe(first);
    // Nor is it sent later.
    if (phase === "failed") await wait(24_000);
    await answerList([]);
    expect(start()).toBeTruthy();
    await wait(30_000);
    expect(posts("/api/sessions")).toHaveLength(0);
  });

  it("keeps a draft and its focus when the first read fails", async () => {
    await open("");
    fireEvent.click(button("New"));
    const field = prompt();
    field.focus();
    type(field, "half");
    await failList();
    expect(prompt()).toBe(field);
    expect(field.value).toBe("half");
    expect(document.activeElement).toBe(field);
    expect(start()).toBeNull();
  });

  it("offers the start by itself after a poll, and moves nothing", async () => {
    stubMatchMedia(false);
    await open();
    await failList();
    fill();
    const field = prompt();
    field.focus();
    await wait(30_000);
    expect(start()).toBeNull();
    await answerList([summary("thread-a")]);
    expect(start()).toBeTruthy();
    expect(screen.queryByText(NEEDS_LIST)).toBeNull();
    expect(screen.queryByRole("alert")).toBeNull();
    expect(prompt()).toBe(field);
    expect([cwd().value, field.value]).toEqual(["C:\\none", "hello"]);
    expect(document.activeElement).toBe(field);
  });

  it("moves focus from the error that goes to the heading, never to the start button", async () => {
    stubMatchMedia(false);
    await open();
    await failList();
    const again = button("Try again");
    again.focus();
    fireEvent.click(again);
    await answerList([]);
    expect(start()).toBeTruthy();
    expect(start()).not.toBe(again);
    expect(again.isConnected).toBe(false);
    expect(document.activeElement).toBe(formHeading());
  });

  it("moves focus to the heading when a wider page takes the error away", async () => {
    const media = stubMatchMedia(false);
    await open();
    await failList();
    button("Try again").focus();
    act(() => media.set(true));
    expect(screen.getAllByRole("alert")).toHaveLength(1);
    expect(document.activeElement).toBe(formHeading());
  });

  it("marks exactly what appeared since, when a start after the recovery stays unknown", async () => {
    await open();
    await failList();
    fill();
    await wait(30_000);
    await answerList([summary("thread-a"), summary("thread-b")]);
    fireEvent.click(start()!);
    queue.reply("POST", "/api/sessions", { error: "initial turn failed" }, 502);
    await flush();
    await answerList([summary("thread-c"), summary("thread-a"), summary("thread-b")]);
    expect(screen.getAllByText("Appeared after your request").map((node) => node.closest<HTMLElement>("[data-row]")?.dataset.row)).toEqual(["thread-c"]);
  });

  it("keeps the start button and the draft when a later read fails", async () => {
    await open("");
    await answerList([]);
    fireEvent.click(button("New"));
    type(prompt(), "half");
    for (let i = 0; i < 2; i++) {
      await wait(30_000);
      await failList();
    }
    expect(start()).toBeTruthy();
    expect(screen.queryByText(NEEDS_LIST)).toBeNull();
    expect(prompt().value).toBe("half");
    // The list that was read still serves as the baseline.
    type(cwd(), "C:\\none");
    fireEvent.click(start()!);
    expect(posts("/api/sessions").map(({ body }) => JSON.parse(body!))).toEqual([{ cwd: "C:\\none", prompt: "half" }]);
  });
});

describe("failed reads of the list", () => {
  it("shows one error and no start button while nothing is known", async () => {
    render(<SessionApp />);
    queue.reply("GET", "/api/status", routing);
    queue.reply("GET", "/api/sessions", {}, 503);
    await flush();
    expect(screen.getAllByRole("alert")).toHaveLength(1);
    expect(screen.getByRole("alert").textContent).toContain("Sessions could not be loaded");
    expect(screen.queryByRole("button", { name: "New session" })).toBeNull();
    expect(screen.queryByRole("button", { name: "New" })).toBeNull();
    expect(screen.queryByText(/No local sessions yet/)).toBeNull();
    fireEvent.click(button("Try again"));
    queue.reply("GET", "/api/sessions", { sessions: [] });
    await flush();
    expect(screen.queryByRole("alert")).toBeNull();
    expect(button("New session")).toBeTruthy();
    expect(button("New")).toBeTruthy();
    // Old data is no reason to take the button away.
    await wait(30_000);
    queue.reply("GET", "/api/sessions", {}, 503);
    await flush();
    expect(button("New")).toBeTruthy();
  });

  it("keeps the sessions when only the route status fails", async () => {
    render(<SessionApp />);
    queue.reply("GET", "/api/status", {}, 503);
    queue.reply("GET", "/api/sessions", { sessions: [summary("thread-a")] });
    await flush();
    expect(screen.getByRole("link", { name: /thread-a/ })).toBeTruthy();
    expect(screen.getByText("Route status could not be refreshed.")).toBeTruthy();
  });

  it("keeps rows under one bar after two failures, and asks for a reload after a refusal", async () => {
    await show();
    for (let i = 0; i < 2; i++) {
      await wait(30_000);
      queue.take("GET", "/api/sessions").resolve(new Response("{}", { status: 503 }));
      await flush();
    }
    expect(screen.getByRole("region", { name: "Not live: the local session service cannot be reached" })).toBeTruthy();
    expect(screen.getByRole("link", { name: /thread-b/ })).toBeTruthy();
    await wait(30_000);
    queue.reply("GET", "/api/sessions", {}, 401);
    await flush();
    expect(screen.getAllByRole("button", { name: "Reload page" })).toHaveLength(1);
    expect(screen.queryByRole("region", { name: "Not live: the local session service cannot be reached" })).toBeNull();
  });
});

describe("list keyboard", () => {
  it("is one tab stop, and arrows also select beside the conversation", async () => {
    await show([summary("thread-a"), summary("thread-b"), summary("thread-c")]);
    const [a, b, c] = ["a", "b", "c"].map((id) => screen.getByRole("link", { name: new RegExp(`thread-${id}`) }));
    expect([a.tabIndex, b.tabIndex, c.tabIndex]).toEqual([0, -1, -1]);
    a.focus();
    fireEvent.keyDown(a, { key: "ArrowDown" });
    expect(window.location.hash).toBe("#session=thread-b");
    expect(document.activeElement).toBe(b);
    fireEvent.keyDown(b, { key: "ArrowDown", repeat: true });
    expect(document.activeElement).toBe(c);
    expect(window.location.hash).toBe("#session=thread-b");
    await wait(150);
    expect(window.location.hash).toBe("#session=thread-c");
    expect(document.querySelectorAll("[style]")).toHaveLength(0);
  });
});
