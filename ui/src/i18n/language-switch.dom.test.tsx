// @vitest-environment jsdom
// A language switch is a context change only: it must not remount the task
// detail, send a request, or touch a pending continuation and its key.
// Catalogue text is rendered as text, never as markup. (Adopted from the
// review of 21072bb.)
import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import App from "../App";
import SessionApp from "../codex/App";
import { pendingContinuationFor, resetPendingContinuations } from "../components/TaskDetail";
import { installBrowserFakes, type FetchQueue } from "../test/harness";
import { catalogues, createTranslator } from "./translate";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  resetPendingContinuations();
  try { localStorage.clear(); } catch { /* storage may be unavailable */ }
});
const taskB = { id: "task-b", repository: "owner/b", base_ref: "main", objective: "Objective of task B", execution_class: "worker", state: "RUNNING" };
const attemptB = { id: "attempt-b1", number: 1, model_profile: "worker", state: "RUNNING" };
async function flush() { await act(async () => { for (let i = 0; i < 5; i++) await Promise.resolve(); }); }
function replyDetail(queue: FetchQueue) {
  queue.reply("GET", `/ui/api/tasks/task-b`, { task: taskB });
  queue.reply("GET", `/ui/api/tasks/task-b/attempts`, { attempts: [attemptB] });
  queue.reply("GET", `/ui/api/tasks/task-b/messages`, { messages: [] });
  queue.reply("GET", `/ui/api/tasks/task-b/events`, { events: [] });
}

describe("language switch mid-edit", () => {
  it("keeps an unsent draft, sends nothing, does not remount", async () => {
    const queue = installBrowserFakes();
    render(<App />);
    await flush();
    queue.reply("GET", "/ui/api/status", { controller: "ok", tasks: 1, intake_paused: false, read_only: false });
    queue.reply("GET", "/ui/api/tasks", { tasks: [taskB] });
    await flush();
    replyDetail(queue);
    await flush();
    fireEvent.change(screen.getByLabelText("Continue this attempt"), { target: { value: "draft text" } });
    const before = queue.requests.length;
    fireEvent.change(screen.getByRole("combobox", { name: "Language" }), { target: { value: "ja" } });
    await flush();
    expect(document.documentElement.lang).toBe("ja");
    expect((screen.getByLabelText("この試行を継続") as HTMLTextAreaElement).value).toBe("draft text");
    expect(queue.requests.length).toBe(before);
  });

  it("keeps the idempotency key of an uncertain send across a switch and reuses it", async () => {
    const queue = installBrowserFakes();
    render(<App />);
    await flush();
    queue.reply("GET", "/ui/api/status", { controller: "ok", tasks: 1, intake_paused: false, read_only: false });
    queue.reply("GET", "/ui/api/tasks", { tasks: [taskB] });
    await flush();
    replyDetail(queue);
    await flush();
    fireEvent.change(screen.getByLabelText("Continue this attempt"), { target: { value: "run tests" } });
    fireEvent.click(screen.getByRole("button", { name: "Send continuation" }));
    await flush();
    queue.take("POST", "/ui/api/tasks/task-b/turns").reject(new TypeError("Failed to fetch"));
    await flush();
    const key = pendingContinuationFor("task-b")?.intent?.key;
    expect(key).toBeTruthy();
    const before = queue.requests.length;
    fireEvent.change(screen.getByRole("combobox", { name: "Language" }), { target: { value: "ko" } });
    await flush();
    expect(queue.requests.length).toBe(before);
    expect(pendingContinuationFor("task-b")?.intent?.key).toBe(key);
    expect((screen.getByLabelText("이 시도 이어서 진행") as HTMLTextAreaElement).value).toBe("run tests");
    fireEvent.click(screen.getByRole("button", { name: createTranslator("ko")("detail.continuation.checkSame") }));
    await flush();
    const turns = queue.requests.filter((r) => r.method === "POST" && r.url === "/ui/api/tasks/task-b/turns");
    expect(turns).toHaveLength(2);
    expect(JSON.parse(turns[1].body!).idempotency_key).toBe(JSON.parse(turns[0].body!).idempotency_key);
  });

  it("returns the raw key for an unchecked unknown key at run time", () => {
    const t = createTranslator("ja");
    expect(t.message({ key: "no.such.key" as never })).toBe("no.such.key");
  });

  it("renders a translation containing markup as text", async () => {
    const catalogue = catalogues.ja as Record<string, unknown>;
    const original = catalogue["console.intro.title"];
    catalogue["console.intro.title"] = "<img src=x onerror=alert(1)>";
    try {
      localStorage.setItem("homelab.ui.locale", "ja");
      const queue = installBrowserFakes();
      render(<App />);
      await flush();
      queue.reply("GET", "/ui/api/tasks", { tasks: [] });
      await flush();
      expect(document.querySelector("img")).toBeNull();
      expect(document.getElementById("page-title")!.textContent).toBe("<img src=x onerror=alert(1)>");
    } finally {
      catalogue["console.intro.title"] = original;
    }
  });

  it("sets the localised title of both pages on first render, before any data arrives", async () => {
    localStorage.setItem("homelab.ui.locale", "ko");
    installBrowserFakes();
    render(<App />);
    await flush();
    expect(document.title).toBe(createTranslator("ko")("console.documentTitle"));
    expect(document.documentElement.lang).toBe("ko");
    cleanup();
    localStorage.setItem("homelab.ui.locale", "zh-TW");
    render(<SessionApp />);
    await flush();
    expect(document.title).toBe(createTranslator("zh-TW")("session.documentTitle"));
    expect(document.documentElement.lang).toBe("zh-TW");
  });
});
