// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import App from "../App";
import SessionApp from "../codex/App";
import { installBrowserFakes, type FetchQueue } from "../test/harness";
import { en } from "./en";
import { LOCALE_STORAGE_KEY, SUPPORTED_LOCALES, type Locale } from "./locales";
import { createTranslator } from "./translate";

const keys = Object.keys(en);
const task = { id: "task-1", repository: "owner/repo", base_ref: "main", objective: "Objective one", execution_class: "worker", state: "FAILED" };
const attempt = { id: "attempt-1", number: 1, model_profile: "worker", state: "EXECUTION_FAILED", failure_code: "setup_failed", failure_detail: "source.budget/tool_unsupported:git" };
const session = { id: "thread-1", provider: "openai", model: "gpt-6-luna", effort: "high", mode: "normal", generation: 3, created_at: "2026-12-11T00:00:00Z" };
const routing = { mode: "normal", observed_mode: "normal", observed_at: "2026-12-11T00:00:00Z", generation: 3, fresh: true, published: true, can_start: true, fallback_enabled: false };

async function flush() {
  await act(async () => {
    for (let i = 0; i < 5; i++) await Promise.resolve();
  });
}

beforeEach(() => {
  try { localStorage.clear(); } catch { /* storage may be stubbed */ }
  document.documentElement.lang = "en";
});
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

// Every visible text and every attribute value of the page, so a raw key in
// an aria-label or placeholder is caught as well as in a text node.
function renderedStrings(): string[] {
  const values = [document.body.textContent ?? ""];
  for (const element of document.body.querySelectorAll("*")) {
    for (const attribute of element.attributes) values.push(attribute.value);
  }
  return values;
}

function expectNoRawKeys() {
  const strings = renderedStrings();
  const leaked = keys.filter((key) => strings.some((value) => value.includes(key)));
  expect(leaked).toEqual([]);
}

async function renderConsole(queue: FetchQueue) {
  render(<App />);
  await flush();
  queue.reply("GET", "/ui/api/tasks", { tasks: [task] });
  await flush();
  queue.reply("GET", "/ui/api/tasks/task-1", { task });
  queue.reply("GET", "/ui/api/tasks/task-1/attempts", { attempts: [attempt] });
  queue.reply("GET", "/ui/api/tasks/task-1/messages", { messages: [{ id: "m1", role: "operator", body: "hello", created_at: "2026-12-11T00:00:00Z" }] });
  queue.reply("GET", "/ui/api/tasks/task-1/events", { events: [{ id: "e1", type: "task.failed", created_at: "2026-12-11T00:00:00Z" }] });
  await flush();
}

async function renderSessions(queue: FetchQueue) {
  render(<SessionApp />);
  await flush();
  queue.reply("GET", "/api/status", routing);
  queue.reply("GET", "/api/sessions", { sessions: [session] });
  await flush();
  queue.reply("GET", "/api/sessions/thread-1/history", { messages: [], truncated: false });
  await flush();
}

describe.each(SUPPORTED_LOCALES)("task console in %s", (locale: Locale) => {
  it("shows localised headings, state and failure labels with raw codes, and no raw keys", async () => {
    localStorage.setItem(LOCALE_STORAGE_KEY, locale);
    const t = createTranslator(locale);
    const queue = installBrowserFakes();
    await renderConsole(queue);
    expect(screen.getByRole("heading", { level: 1 }).textContent).toBe(t("console.intro.title"));
    expect(screen.getByRole("heading", { name: `${t("console.filter.state.attention")} 1` })).toBeTruthy();
    expect(screen.getByRole("heading", { name: t("detail.reason.title") })).toBeTruthy();
    expect(screen.getByRole("heading", { name: t("detail.facts") })).toBeTruthy();
    expect(document.documentElement.lang).toBe(locale);
    expect(document.title).toBe(t("console.documentTitle.task", { state: t("state.task.FAILED"), objective: "Objective one" }));
    expect(screen.getByRole("combobox", { name: t("common.language") })).toBeTruthy();
    expect(screen.getAllByText(t("state.task.FAILED")).length).toBeGreaterThan(0);
    expect(screen.getAllByText("FAILED").length).toBeGreaterThan(0);
    expect(screen.getAllByText(t("state.attempt.EXECUTION_FAILED")).length).toBeGreaterThan(0);
    // Once in the verdict and once in the list of attempts.
    expect(screen.getAllByText("setup_failed")).toHaveLength(2);
    expect(screen.getAllByText("source.budget/tool_unsupported:git")).toHaveLength(2);
    expect(document.body.textContent).toContain(t("detail.failure", { label: t("failure.code.setup_failed") }));
    expect(document.body.textContent).toContain(t("detail.failureDetail", { stage: t("failure.stage.sourceBudget"), cause: t("failure.cause.toolUnsupported", { tool: "git" }) }));
    expect(document.body.textContent).toContain(t("detail.messageCount", { count: 1 }));
    expectNoRawKeys();
  });
});

describe.each(SUPPORTED_LOCALES)("Codex sessions page in %s", (locale: Locale) => {
  it("shows localised headings and no raw keys", async () => {
    localStorage.setItem(LOCALE_STORAGE_KEY, locale);
    const t = createTranslator(locale);
    const queue = installBrowserFakes();
    await renderSessions(queue);
    expect(screen.getByRole("heading", { level: 1 }).textContent).toBe(t("session.sidebar.title"));
    expect(screen.getByRole("heading", { name: t("status.mode.normal") })).toBeTruthy();
    expect(screen.getByRole("heading", { name: t("session.history.emptyTitle") })).toBeTruthy();
    expect(document.documentElement.lang).toBe(locale);
    expect(document.title).toBe(t("session.documentTitle"));
    expect(screen.getByRole("combobox", { name: t("common.language") })).toBeTruthy();
    expectNoRawKeys();
  });
});

describe("runtime language switch", () => {
  it("re-renders the task console, updates <html lang> and the title, and persists the choice", async () => {
    vi.stubGlobal("navigator", { languages: ["en-US"], language: "en-US" });
    const queue = installBrowserFakes();
    await renderConsole(queue);
    expect(screen.getByRole("heading", { level: 1 }).textContent).toBe("Tasks");
    const switcher = screen.getByRole("combobox", { name: "Language" });
    expect([...(switcher as HTMLSelectElement).options].map((option) => option.textContent)).toEqual(["English", "简体中文", "繁體中文", "日本語", "한국어"]);
    fireEvent.change(switcher, { target: { value: "ja" } });
    await flush();
    expect(screen.getByRole("heading", { level: 1 }).textContent).toBe("タスク");
    expect(document.documentElement.lang).toBe("ja");
    expect(document.title).toBe("失敗 · Objective one");
    expect(localStorage.getItem(LOCALE_STORAGE_KEY)).toBe("ja");
    // The task already on screen is not reloaded for a language change.
    expect(queue.requests.filter((request) => request.url === "/ui/api/tasks")).toHaveLength(1);
    expect(screen.getByRole("combobox", { name: "言語" })).toBeTruthy();
    fireEvent.change(screen.getByRole("combobox", { name: "言語" }), { target: { value: "zh-TW" } });
    await flush();
    expect(screen.getByRole("heading", { name: createTranslator("zh-TW")("detail.reason.title") })).toBeTruthy();
    expect(document.documentElement.lang).toBe("zh-TW");
  });

  it("re-renders a stored error message in the new language", async () => {
    const queue = installBrowserFakes();
    render(<App />);
    await flush();
    queue.take("GET", "/ui/api/tasks").resolve(new Response(JSON.stringify({ error: "intake_paused" }), { status: 503 }));
    await flush();
    expect(screen.getByRole("alert").textContent).toContain("Task intake is paused by the operator.");
    expect(screen.getByRole("alert").textContent).toContain("intake-paused");
    fireEvent.change(screen.getByRole("combobox", { name: "Language" }), { target: { value: "ko" } });
    await flush();
    expect(screen.getByRole("alert").textContent).toContain(createTranslator("ko")("error.intakePaused"));
  });

  it("picks the browser language when nothing is stored", async () => {
    vi.stubGlobal("navigator", { languages: ["fr-FR", "zh-HK"], language: "fr-FR" });
    const queue = installBrowserFakes();
    await renderSessions(queue);
    expect(screen.getByRole("heading", { level: 1 }).textContent).toBe("工作階段");
    expect(document.documentElement.lang).toBe("zh-TW");
    fireEvent.change(screen.getByRole("combobox", { name: "語言" }), { target: { value: "ko" } });
    await flush();
    expect(screen.getByRole("heading", { level: 1 }).textContent).toBe("세션");
    expect(localStorage.getItem(LOCALE_STORAGE_KEY)).toBe("ko");
  });

  it("works when localStorage is unavailable", async () => {
    const original = Object.getOwnPropertyDescriptor(window, "localStorage");
    Object.defineProperty(window, "localStorage", { configurable: true, get() { throw new DOMException("denied", "SecurityError"); } });
    try {
      expect(() => globalThis.localStorage).toThrow();
      vi.stubGlobal("navigator", { languages: ["ko-KR"], language: "ko-KR" });
      const queue = installBrowserFakes();
      await renderConsole(queue);
      expect(screen.getByRole("heading", { level: 1 }).textContent).toBe("작업");
      fireEvent.change(screen.getByRole("combobox", { name: "언어" }), { target: { value: "zh-CN" } });
      await flush();
      expect(screen.getByRole("heading", { level: 1 }).textContent).toBe("任务");
      expect(document.documentElement.lang).toBe("zh-CN");
    } finally {
      if (original) Object.defineProperty(window, "localStorage", original);
    }
  });
});
