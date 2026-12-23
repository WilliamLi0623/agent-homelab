// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { createRef, useRef, useState, type FormEvent, type ReactNode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { roleKey, stateCodes, stateTone } from "../components/labels";
import { I18nProvider, useI18n } from "../i18n/context";
import { AnnouncerProvider, useAnnounce } from "./Announcer";
import { Button } from "./Button";
import { CodeText } from "./CodeText";
import { CommandBlock } from "./CommandBlock";
import { ConfirmInline } from "./ConfirmInline";
import { CopyButton } from "./CopyButton";
import { Field } from "./Field";
import { Freshness } from "./Freshness";
import type { PageHealth } from "./health";
import { HealthBar } from "./HealthBar";
import { Notice } from "./Notice";
import type { Region } from "./region";
import { RegionState } from "./RegionState";
import { ScrollRegion } from "./ScrollRegion";
import { Section } from "./Section";
import { StateBadge } from "./StateBadge";
import { TimeText } from "./TimeText";
import { UserText } from "./UserText";

beforeEach(() => { localStorage.clear(); });
afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

function Page({ children }: { children?: ReactNode }) {
  return <I18nProvider titleKey="console.documentTitle" initialLocale="en"><AnnouncerProvider>{children}</AnnouncerProvider></I18nProvider>;
}
const spoken = (urgency: "polite" | "assertive") => document.querySelector(`[data-announcer="${urgency}"]`)!.textContent;
const flush = () => act(async () => { for (let i = 0; i < 4; i++) await Promise.resolve(); });

describe("Button", () => {
  it.each([["busy", { busy: true }], ["unavailable", { unavailable: "Intake is paused." }]])("%s ignores activation, blocks the submit and keeps focus", (_name, props) => {
    const onClick = vi.fn();
    const onSubmit = vi.fn((event: FormEvent) => event.preventDefault());
    const view = (extra: object) => <form onSubmit={onSubmit}><Button type="submit" onClick={onClick} {...extra}>Save</Button></form>;
    const { rerender } = render(view({}));
    const button = screen.getByRole("button");
    button.focus();
    fireEvent.click(button);
    expect([onClick.mock.calls.length, onSubmit.mock.calls.length]).toEqual([1, 1]);
    rerender(view(props));
    fireEvent.click(button);
    expect([onClick.mock.calls.length, onSubmit.mock.calls.length]).toEqual([1, 1]);
    expect(document.activeElement).toBe(button);
    expect(button.getAttribute("aria-disabled")).toBe("true");
    expect(button.hasAttribute("disabled")).toBe(false);
  });

  it("shows and links the reason, and defaults to type button", () => {
    render(<Button unavailable="Intake is paused." aria-describedby="other">Save</Button>);
    const button = screen.getByRole("button", { name: "Save" });
    expect(button.getAttribute("type")).toBe("button");
    const [other, reason] = button.getAttribute("aria-describedby")!.split(" ");
    expect(other).toBe("other");
    expect(document.getElementById(reason)!.textContent).toBe("Intake is paused.");
  });
});

describe("Notice", () => {
  it("has a live role only when asked", () => {
    render(<Page><Notice tone="info">plain</Notice><Notice tone="success" live="polite">done</Notice><Notice tone="danger" live="assertive" title="Not submitted" code="503 unavailable">text</Notice></Page>);
    expect(screen.getAllByRole("status")).toHaveLength(1);
    expect(screen.getByRole("status").textContent).toContain("done");
    expect(screen.getByRole("alert").textContent).toBe("Not submittedtext503 unavailable");
    expect(document.querySelectorAll(".notice")).toHaveLength(3);
  });

  it("can take focus through its ref and be dismissed", () => {
    const ref = createRef<HTMLDivElement>();
    const onDismiss = vi.fn();
    render(<Notice tone="unknown" ref={ref} onDismiss={onDismiss}>lost</Notice>);
    ref.current!.focus();
    expect(document.activeElement).toBe(ref.current);
    expect(ref.current!.hasAttribute("role")).toBe(false);
    fireEvent.click(screen.getByRole("button", { name: "Dismiss" }));
    expect(onDismiss).toHaveBeenCalledOnce();
  });

  it("says which notice a Dismiss button belongs to", () => {
    render(<><Notice tone="warning" onDismiss={() => undefined}>first warning</Notice><Notice tone="warning" onDismiss={() => undefined}>second warning</Notice></>);
    const described = screen.getAllByRole("button", { name: "Dismiss" }).map((button) => document.getElementById(button.getAttribute("aria-describedby") ?? "")?.textContent);
    expect(described).toEqual(["first warning", "second warning"]);
  });
});

describe("RegionState", () => {
  const view = (region: Region<string[]>, onRetry = () => undefined) => <RegionState region={region} loading="Loading tasks" errorTitle="Not loaded" isEmpty={(data) => data.length === 0} empty="Nothing here" onRetry={onRetry}>{(data) => <p>{data.join()}</p>}</RegionState>;

  it("shows exactly one of loading, empty, data and error", () => {
    const { container, rerender } = render(view({ phase: "loading" }));
    expect(container.textContent).toBe("Loading tasks");
    rerender(view({ phase: "ready", data: [], loadedAt: 1 }));
    expect(container.textContent).toBe("Nothing here");
    rerender(view({ phase: "ready", data: ["a", "b"], loadedAt: 1, failed: { status: 503, messageKey: "error.request", errorClass: "unavailable" } }));
    expect(container.textContent).toBe("a,b");
    const onRetry = vi.fn();
    rerender(view({ phase: "error", error: { status: 503, messageKey: "error.controller.unavailable", errorClass: "unavailable" } }, onRetry));
    expect(screen.getByRole("alert").textContent).toContain("The Controller is temporarily unavailable.503 unavailable");
    expect(container.textContent).not.toContain("Nothing here");
    fireEvent.click(screen.getByRole("button", { name: "Try again" }));
    expect(onRetry).toHaveBeenCalledOnce();
  });

  it("offers a page load instead of another read when the sign-in is gone", () => {
    render(view({ phase: "error", error: { status: 401, messageKey: "error.controller.accessSession", errorClass: "access-session" } }));
    expect(screen.getAllByRole("button").map((button) => button.textContent)).toEqual(["Reload page"]);
  });
});

describe("HealthBar and Freshness", () => {
  const error = { status: 503, messageKey: "error.controller.unavailable", errorClass: "unavailable" } as const;
  const bar = (health: PageHealth, page: "console" | "sessions" = "console") => <Page><HealthBar health={health} page={page} onRetry={() => undefined} /></Page>;

  it("stays away while the page is ok, late or without any data", () => {
    const { rerender } = render(bar({ kind: "ok", asOf: 1 }));
    for (const health of [{ kind: "late", asOf: 1, error }, { kind: "outage", error }, { kind: "checking" }] as PageHealth[]) {
      rerender(bar(health));
      expect(document.querySelector(".health-bar")).toBeNull();
    }
    expect(spoken("polite")).toBe("");
  });

  it("announces each change of kind once, and the recovery once", () => {
    const { rerender } = render(bar({ kind: "outage", asOf: 1, error }));
    expect(screen.getByRole("region").textContent).toContain("Not live: the Controller cannot be reached");
    expect(screen.getByRole("button", { name: "Try again" })).toBeTruthy();
    expect(spoken("polite")).toBe("Not live: the Controller cannot be reached");
    rerender(bar({ kind: "expired", asOf: 1, error: { status: 401, messageKey: "error.controller.accessSession", errorClass: "access-session" } }));
    expect(spoken("assertive")).toBe("Your sign-in expired");
    expect(screen.getAllByRole("button").map((button) => button.textContent)).toEqual(["Reload page"]);
    rerender(bar({ kind: "ok", asOf: 2 }));
    expect(document.querySelector(".health-bar")).toBeNull();
    expect(spoken("polite")).toBe("Not live: the Controller cannot be reached Up to date again.");
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("names the session service on the sessions page", () => {
    render(bar({ kind: "outage", asOf: 1, error }, "sessions"));
    expect(screen.getByRole("region").textContent).toContain("the local session service cannot be reached");
  });

  it("says how old the data is, and that the last check failed", () => {
    const now = Date.now();
    const { container, rerender } = render(<Freshness at={now - 120_000} />);
    expect(container.textContent).toBe("Updated 2 minutes ago");
    rerender(<Freshness at={now} failed />);
    expect(container.textContent).toMatch(/^Last check failed\. Data from .+\.$/);
    rerender(<Freshness failed />);
    expect(container.textContent).toBe("");
  });
});

describe("Field", () => {
  it("associates label, error and hint", () => {
    const view = (error?: string) => <Field id="cwd" label="Working directory" hint="A full path" error={error}>{(a) => <input {...a} />}</Field>;
    const { rerender } = render(view());
    const input = screen.getByLabelText("Working directory");
    expect(input.hasAttribute("aria-invalid")).toBe(false);
    expect(input.getAttribute("aria-describedby")).toBe("cwd-hint");
    rerender(view("Not a folder"));
    expect(input.getAttribute("aria-invalid")).toBe("true");
    expect(input.getAttribute("aria-describedby")!.split(" ").map((id) => document.getElementById(id)!.textContent)).toEqual(["Not a folder", "A full path"]);
  });
});

describe("Section", () => {
  it("reports its own toggle, not that of a nested details element", async () => {
    const onToggle = vi.fn();
    render(<Section id="s" title="Event timeline" level={2} summary="3" open onToggle={onToggle}><details data-testid="inner"><summary>file</summary></details></Section>);
    expect(within(document.querySelector("summary")!).getByRole("heading", { level: 2 }).textContent).toBe("Event timeline");
    const inner = screen.getByTestId("inner") as HTMLDetailsElement;
    inner.open = true;
    fireEvent(inner, new Event("toggle"));
    expect(onToggle).not.toHaveBeenCalled();
    const outer = document.getElementById("s") as HTMLDetailsElement;
    outer.open = false;
    fireEvent(outer, new Event("toggle"));
    expect(onToggle).toHaveBeenCalledWith(false);
  });
});

describe("StateBadge and state tones", () => {
  it("keeps the raw code in full badges and drops it from rows", () => {
    const { container, rerender } = render(<StateBadge kind="task" code="FAILED" />);
    expect(container.textContent).toBe("FailedFAILED");
    rerender(<StateBadge kind="task" code="FAILED" variant="row" />);
    expect(container.textContent).toBe("Failed");
    rerender(<StateBadge kind="task" code="NEW_STATE" variant="row" />);
    expect(container.textContent).toBe("NEW_STATE");
    expect(container.querySelector("[data-tone]")!.getAttribute("data-tone")).toBe("pending");
    rerender(<StateBadge kind="task" code="CANCELLED" />);
    expect(container.querySelector("svg")!.getAttribute("data-icon")).toBe("slash");
  });

  it("gives every known state its tone, and unknown never looks failed or done", () => {
    const by = (kind: "task" | "attempt" | "continuation") => Object.fromEntries(stateCodes(kind).map((code) => [code, stateTone(kind, code)]));
    expect(by("task")).toEqual({ RECEIVED: "pending", PLANNED: "pending", WAITING_FOR_CAPACITY: "pending", QUEUED: "pending", DISPATCHED: "active", RUNNING: "active", VALIDATING: "active", PUBLISHING: "active", SUCCEEDED: "success", FAILED: "danger", BLOCKED: "warning", CANCELLED: "pending" });
    expect(by("attempt")).toEqual({ CREATED: "pending", STARTING: "active", RUNNING: "active", PROVIDER_FAILED: "danger", EXECUTION_FAILED: "danger", VALIDATION_FAILED: "danger", COMPLETED: "success", CANCELLED: "pending", UNKNOWN: "unknown" });
    expect(by("continuation")).toEqual({ PENDING: "pending", DELIVERED: "success", REJECTED: "danger", UNKNOWN: "unknown" });
    expect(stateTone("task", "constructor")).toBe("pending");
    expect(["user", "assistant", "system", "tool"].map(roleKey)).toEqual(["detail.role.user", "detail.role.assistant", "detail.role.system", undefined]);
  });
});

describe("copying", () => {
  const clipboard = (writeText: (text: string) => Promise<void>) => vi.stubGlobal("navigator", { clipboard: { writeText }, languages: ["en"], language: "en" });

  it("writes the exact value, announces it and resets after 1.8 seconds", async () => {
    vi.useFakeTimers();
    const writeText = vi.fn(async () => undefined);
    clipboard(writeText);
    render(<Page><CopyButton value="task-1" label="Task ID" /></Page>);
    fireEvent.click(screen.getByRole("button", { name: "Copy: Task ID" }));
    await flush();
    expect(writeText).toHaveBeenCalledWith("task-1");
    expect(screen.getByRole("button", { name: "Copied: Task ID" })).toBeTruthy();
    expect(spoken("polite")).toBe("Task ID copied");
    act(() => { vi.advanceTimersByTime(1_800); });
    expect(screen.getByRole("button", { name: "Copy: Task ID" })).toBeTruthy();
  });

  it("selects the command and says so when the clipboard refuses", async () => {
    clipboard(async () => { throw new Error("denied"); });
    render(<Page><CommandBlock label="Dry-run command" command="codex-publish --task task-1" copy note="Run it first." /></Page>);
    expect(screen.getByRole("group", { name: "Dry-run command" }).textContent).toContain("Run it first.");
    fireEvent.click(screen.getByRole("button", { name: "Copy: Dry-run command" }));
    await flush();
    expect(window.getSelection()!.toString()).toBe("codex-publish --task task-1");
    expect(spoken("polite")).toContain("The text is selected");
    expect(screen.getByRole("button", { name: "Copy failed: Dry-run command" })).toBeTruthy();
  });

  it("has no copy button for a command that must be typed", () => {
    render(<CommandBlock label="Confirm push" command="codex-publish --confirm" copy={false} />);
    expect(screen.queryByRole("button")).toBeNull();
  });

  it("marks a hidden direction control and keeps the original text", () => {
    const value = "echo \u202Egnp.exe\u2066 ok";
    const { container } = render(<CodeText value={value} />);
    expect(container.textContent).toBe(value);
    expect(screen.getAllByRole("img").map((mark) => [mark.getAttribute("data-code"), mark.getAttribute("aria-label")])).toEqual([["U+202E", "Hidden direction control U+202E"], ["U+2066", "Hidden direction control U+2066"]]);
    const code = container.querySelector("code")!;
    expect([code.getAttribute("dir"), code.getAttribute("translate")]).toEqual(["ltr", "no"]);
  });
});

describe("text", () => {
  it("offers the full text only when the clamp cuts something, outside the heading", () => {
    render(<UserText as="h1" value="short" clamp={3} />);
    expect(screen.queryByRole("button")).toBeNull();
    cleanup();
    vi.spyOn(HTMLElement.prototype, "scrollHeight", "get").mockReturnValue(200);
    vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockReturnValue(60);
    const { rerender } = render(<UserText as="h1" id="detail-title" tabIndex={-1} value="long" clamp={3} />);
    const heading = screen.getByRole("heading", { level: 1 });
    expect([heading.id, heading.dir, heading.className]).toEqual(["detail-title", "auto", "user-text clamp-3"]);
    fireEvent.click(screen.getByRole("button", { name: "Show full text" }));
    expect(heading.className).toBe("user-text");
    expect(heading.querySelector("button")).toBeNull();
    expect(screen.getByRole("button", { name: "Show less" })).toBeTruthy();
    rerender(<UserText as="h1" id="detail-title" tabIndex={-1} value="another long text" clamp={3} />);
    expect(heading.className).toBe("user-text clamp-3");
  });

  it("shows times as text and an unreadable one as received", () => {
    const at = new Date(Date.now() - 3 * 3_600_000).toISOString();
    const { container, rerender } = render(<TimeText value={at} />);
    expect(container.textContent).toBe("3 hours ago");
    expect(container.querySelector("time")!.dateTime).toBe(at);
    rerender(<TimeText value={at} show="both" />);
    expect(container.textContent).toMatch(/2\d{3}.* · 3 hours ago$/);
    rerender(<TimeText value="soon" />);
    expect(container.textContent).toBe("soon");
    // A server clock slightly ahead is not the future.
    rerender(<TimeText value={Date.now() + 20_000} />);
    expect(container.textContent).toBe("now");
  });

  it("names a scroll region and lets the keyboard reach it", () => {
    render(<ScrollRegion axis="x" label="Changes in a.go">x</ScrollRegion>);
    expect(screen.getByRole("region", { name: "Changes in a.go, scrollable" }).tabIndex).toBe(0);
  });
});

describe("ConfirmInline", () => {
  function Panel({ onConfirm, busy }: { onConfirm(): void; busy?: boolean }) {
    const [open, setOpen] = useState(false);
    return (
      <>
        <button type="button" onClick={() => setOpen(true)}>opener</button>
        {open && <ConfirmInline question="Cancel attempt 2?" consequence="This cannot be undone." confirm="Yes" keep="Keep" busy={busy} onConfirm={onConfirm} onClose={() => setOpen(false)} />}
      </>
    );
  }

  it("starts on the safe button, closes with Escape and returns focus", () => {
    const onConfirm = vi.fn();
    render(<Panel onConfirm={onConfirm} />);
    const opener = screen.getByRole("button", { name: "opener" });
    opener.focus();
    fireEvent.click(opener);
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "Keep" }));
    expect(screen.getByRole("group", { name: "Cancel attempt 2?" })).toBeTruthy();
    // The held key that opened the panel must not press a button in it.
    expect(fireEvent.keyDown(document.activeElement!, { key: "Enter", repeat: true })).toBe(false);
    fireEvent.keyDown(document.activeElement!, { key: "Escape" });
    expect(screen.queryByRole("group")).toBeNull();
    expect(document.activeElement).toBe(opener);
    expect(onConfirm).not.toHaveBeenCalled();
  });

  it("confirms once and cannot be left while the request runs", () => {
    const onConfirm = vi.fn();
    const { rerender } = render(<Panel onConfirm={onConfirm} />);
    fireEvent.click(screen.getByRole("button", { name: "opener" }));
    fireEvent.click(screen.getByRole("button", { name: "Yes" }));
    rerender(<Panel onConfirm={onConfirm} busy />);
    fireEvent.click(screen.getByRole("button", { name: "Yes" }));
    fireEvent.keyDown(screen.getByRole("button", { name: "Yes" }), { key: "Escape" });
    expect(onConfirm).toHaveBeenCalledOnce();
    expect(screen.getByRole("group")).toBeTruthy();
  });
});

describe("Announcer", () => {
  function Speaker() {
    const announce = useAnnounce();
    const { setLocale } = useI18n();
    const first = useRef(announce);
    return (
      <>
        <button type="button" onClick={() => announce({ key: "fresh.recovered" })}>one</button>
        <button type="button" onClick={() => announce({ key: "health.expired.title" }, "assertive")}>two</button>
        <button type="button" onClick={() => setLocale("ja")}>{first.current === announce ? "stable" : "changed"}</button>
        <button type="button" onClick={() => { announce({ key: "fresh.recovered" }); announce({ key: "common.copied" }); announce({ key: "health.expired.title" }, "assertive"); }}>three</button>
      </>
    );
  }

  it("speaks without a role, replaces the previous message and drops a quick repeat", () => {
    vi.useFakeTimers();
    render(<Page><Speaker /></Page>);
    const [one, two] = screen.getAllByRole("button");
    fireEvent.click(one);
    expect(spoken("polite")).toBe("Up to date again.");
    const node = document.querySelector('[data-announcer="polite"] span');
    const entries = () => [...document.querySelectorAll('[data-announcer="polite"] > *')];
    fireEvent.click(one);
    expect(entries()).toHaveLength(1);
    expect(entries()[0]).toBe(node);
    vi.advanceTimersByTime(4_999);
    fireEvent.click(one);
    expect(entries()).toHaveLength(1);
    expect(entries()[0]).toBe(node);
    vi.advanceTimersByTime(1);
    fireEvent.click(one);
    expect(entries()).toHaveLength(1);
    expect(entries()[0]).not.toBe(node);
    fireEvent.click(two);
    expect([spoken("polite"), spoken("assertive")]).toEqual(["Up to date again.", "Your sign-in expired"]);
    expect(screen.queryByRole("alert")).toBeNull();
    expect(screen.queryByRole("status")).toBeNull();
  });

  it("keeps every message of one moment, each in its node and element", () => {
    render(<Page><Speaker /></Page>);
    fireEvent.click(screen.getByRole("button", { name: "three" }));
    const texts = (urgency: string) => [...document.querySelector(`[data-announcer="${urgency}"]`)!.children].map((node) => node.textContent);
    expect(texts("polite")).toEqual(["Up to date again.", "Copied"]);
    expect(texts("assertive")).toEqual(["Your sign-in expired"]);
    // Read as one text they are still two sentences.
    expect(spoken("polite")).toBe("Up to date again. Copied");
  });

  it.each([["one", 1_001], ["two", 5_000]])("removes older messages from both nodes with the next one (%s)", (next, later) => {
    vi.useFakeTimers();
    render(<Page><Speaker /></Page>);
    fireEvent.click(screen.getByRole("button", { name: "three" }));
    const old = [...document.querySelectorAll("[data-announcer] > *")];
    expect(old).toHaveLength(3);
    vi.advanceTimersByTime(later);
    // Nothing is removed before there is something to say.
    expect(old.every((node) => node.isConnected)).toBe(true);
    fireEvent.click(screen.getByRole("button", { name: next }));
    expect(old.some((node) => node.isConnected)).toBe(false);
    expect(document.querySelectorAll("[data-announcer] > *")).toHaveLength(1);
  });

  it("does not repeat an old message in a new language", () => {
    render(<Page><Speaker /></Page>);
    fireEvent.click(screen.getByRole("button", { name: "one" }));
    fireEvent.click(screen.getByRole("button", { name: "stable" }));
    expect(document.documentElement.lang).toBe("ja");
    expect(spoken("polite")).toBe("Up to date again.");
    expect(screen.getByRole("button", { name: "stable" })).toBeTruthy();
  });
});
