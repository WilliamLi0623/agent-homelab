// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, renderHook, screen } from "@testing-library/react";
import { StrictMode, type ReactNode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { I18nProvider, useI18n, usePageTitle } from "../i18n/context";
import { createTranslator } from "../i18n/translate";
import { stubMatchMedia } from "../test/harness";
import { paneHistory } from "./paneHistory";
import { safeLocal, safeSession } from "./storage";
import { useWide } from "./useMediaQuery";
import { useNow } from "./useNow";
import { useRovingList } from "./useRovingList";

beforeEach(() => { localStorage.clear(); });
afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  window.history.replaceState(null, "", "/");
});

describe("useRovingList", () => {
  function List({ ids, selectedID, onMove }: { ids: string[]; selectedID?: string; onMove(id: string, repeat: boolean): void }) {
    const list = useRovingList({ ids, selectedID, onMove });
    return (
      <>
        <ul onKeyDown={list.onKeyDown}>{ids.map((id) => <li key={id}><a href={`#task=${id}`} {...list.rowProps(id)}><span>{id}</span></a></li>)}</ul>
        <button type="button" onClick={(event) => { event.currentTarget.textContent = String(list.focus("c") && !list.focus("gone")); }}>focus</button>
      </>
    );
  }
  const stops = () => screen.getAllByRole("link").filter((row) => row.tabIndex === 0).map((row) => row.textContent);
  const press = (key: string, init = {}) => fireEvent.keyDown(document.activeElement!, { key, ...init });

  it("is one tab stop: the selected row, else the last focused, else the first", () => {
    const { rerender } = render(<StrictMode><List ids={["a", "b", "c"]} onMove={() => undefined} /></StrictMode>);
    expect(stops()).toEqual(["a"]);
    act(() => screen.getAllByRole("link")[1].focus());
    expect(stops()).toEqual(["b"]);
    rerender(<StrictMode><List ids={["a", "b", "c"]} selectedID="c" onMove={() => undefined} /></StrictMode>);
    expect(stops()).toEqual(["c"]);
    rerender(<StrictMode><List ids={["a", "c"]} selectedID="hidden" onMove={() => undefined} /></StrictMode>);
    expect(stops()).toEqual(["a"]);
  });

  it("moves focus with Up, Down, Home and End, stops at the ends and passes repeats on", () => {
    const onMove = vi.fn();
    render(<List ids={["a", "b", "c"]} onMove={onMove} />);
    act(() => screen.getAllByRole("link")[0].focus());
    expect(press("ArrowDown")).toBe(false);
    expect(document.activeElement!.textContent).toBe("b");
    press("End", { repeat: true });
    press("ArrowDown");
    press("Home");
    expect(onMove.mock.calls).toEqual([["b", false], ["c", true], ["a", false]]);
  });

  it("ignores modified keys, composition and keys outside a row", () => {
    const onMove = vi.fn();
    render(<List ids={["a", "b"]} onMove={onMove} />);
    act(() => screen.getAllByRole("link")[0].focus());
    for (const init of [{ ctrlKey: true }, { metaKey: true }, { altKey: true }, { shiftKey: true }, { isComposing: true }, { keyCode: 229 }]) expect(press("ArrowDown", init)).toBe(true);
    fireEvent.keyDown(screen.getByRole("list"), { key: "ArrowDown" });
    expect(press("PageDown")).toBe(true);
    expect(onMove).not.toHaveBeenCalled();
  });

  it("focuses a row by id and says when there is none", () => {
    render(<List ids={["a", "b", "c"]} onMove={() => undefined} />);
    fireEvent.click(screen.getByRole("button"));
    expect(screen.getByRole("button").textContent).toBe("true");
    expect(document.activeElement!.textContent).toBe("c");
  });
});

describe("paneHistory", () => {
  it("goes back in the browser after an open from the list, also after a replace", () => {
    const back = vi.spyOn(window.history, "back").mockImplementation(() => undefined);
    paneHistory.open("#task=a");
    expect(window.location.hash).toBe("#task=a");
    paneHistory.replace("#task=b");
    expect(window.history.state).toEqual({ fromList: true });
    expect(paneHistory.back("")).toBe(true);
    expect(back).toHaveBeenCalledOnce();
  });

  it("replaces a deep link with the list and never leaves the site", () => {
    const back = vi.spyOn(window.history, "back").mockImplementation(() => undefined);
    window.history.replaceState(null, "", "/#task=a");
    expect(paneHistory.back("#state=active")).toBe(false);
    expect(window.location.hash).toBe("#state=active");
    expect(paneHistory.back("")).toBe(false);
    expect(window.location.href).not.toContain("#");
    expect(back).not.toHaveBeenCalled();
  });
});

describe("useWide", () => {
  it("is wide without matchMedia and follows the query with it", () => {
    expect(renderHook(() => useWide()).result.current).toBe(true);
    const media = stubMatchMedia(false);
    const { result } = renderHook(() => useWide());
    expect(result.current).toBe(false);
    act(() => media.set(true));
    expect(result.current).toBe(true);
  });
});

describe("useNow", () => {
  it("ticks every 30 seconds, pauses while hidden and catches up when shown", () => {
    vi.useFakeTimers();
    const start = Date.now();
    const visibility = vi.spyOn(document, "visibilityState", "get").mockReturnValue("visible");
    const { result, unmount } = renderHook(() => [useNow(), useNow(60_000)]);
    act(() => { vi.advanceTimersByTime(30_000); });
    expect(result.current.map((now) => now - start)).toEqual([30_000, 0]);
    act(() => { vi.advanceTimersByTime(30_000); });
    expect(result.current.map((now) => now - start)).toEqual([60_000, 60_000]);
    visibility.mockReturnValue("hidden");
    fireEvent(document, new Event("visibilitychange"));
    expect(vi.getTimerCount()).toBe(0);
    act(() => { vi.advanceTimersByTime(90_000); });
    expect(result.current[0] - start).toBe(60_000);
    visibility.mockReturnValue("visible");
    act(() => { fireEvent(document, new Event("visibilitychange")); });
    expect(result.current[0] - start).toBe(150_000);
    unmount();
    expect(vi.getTimerCount()).toBe(0);
  });
});

describe("safe storage", () => {
  it("reads, writes and removes", () => {
    safeSession.set("k", "v");
    expect(safeSession.get("k")).toBe("v");
    safeSession.remove("k");
    expect(safeSession.get("k")).toBeUndefined();
  });

  it("never throws", () => {
    const denied = () => { throw new DOMException("denied", "SecurityError"); };
    vi.stubGlobal("localStorage", { getItem: denied, setItem: denied, removeItem: denied });
    expect(safeLocal.get("k")).toBeUndefined();
    expect(() => { safeLocal.set("k", "v"); safeLocal.remove("k"); }).not.toThrow();
  });
});

describe("usePageTitle", () => {
  function Title({ objective }: { objective?: string }) {
    const { setLocale } = useI18n();
    usePageTitle(objective === undefined ? undefined : { key: "console.documentTitle.task", params: { state: "FAILED", objective } });
    return <button type="button" onClick={() => setLocale("ko")}>ko</button>;
  }
  const page = (child: ReactNode) => <I18nProvider titleKey="console.documentTitle" initialLocale="en">{child}</I18nProvider>;

  it("overrides the page title across a language change and gives it back", () => {
    const { rerender } = render(page(<Title objective="Fix the report" />));
    expect(document.title).toBe("FAILED · Fix the report");
    fireEvent.click(screen.getByRole("button"));
    expect(document.documentElement.lang).toBe("ko");
    expect(document.title).toBe("FAILED · Fix the report");
    rerender(page(<Title objective="Another task" />));
    expect(document.title).toBe("FAILED · Another task");
    rerender(page(<Title />));
    expect(document.title).toBe(createTranslator("ko")("console.documentTitle"));
    rerender(page(<Title objective="Another task" />));
    rerender(page(null));
    expect(document.title).toBe(createTranslator("ko")("console.documentTitle"));
  });

  it("does nothing without a provider", () => {
    document.title = "untouched";
    render(<Title objective="x" />);
    expect(document.title).toBe("untouched");
  });
});
