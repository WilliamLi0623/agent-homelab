// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import DiffView from "./DiffView";
import { I18nProvider } from "../i18n/context";
import { stubMatchMedia } from "../test/harness";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  window.history.replaceState(null, "", "/");
});

describe("diff jump links", () => {
  it("opens and focuses the file without changing the location hash", () => {
    window.history.replaceState(null, "", "#task=task-1");
    const diff = ["a.go", "b.go"].map((name) => `diff --git a/${name} b/${name}\n--- a/${name}\n+++ b/${name}\n@@ -1 +1 @@\n+x\n`).join("");
    const { container } = render(<I18nProvider titleKey="console.documentTitle"><DiffView diff={diff} /></I18nProvider>);
    fireEvent.click(screen.getByRole("button", { name: "Collapse all" }));

    const allowed = fireEvent.click(screen.getByRole("link", { name: "b.go" }));
    const file = container.querySelector<HTMLDetailsElement>("#diff-file-1")!;
    expect(allowed).toBe(false);
    expect(file.open).toBe(true);
    expect(document.activeElement).toBe(file.querySelector("summary"));
    expect(window.location.hash).toBe("#task=task-1");
  });
});

function fileDiff(name: string, added = 1): string {
  return `diff --git a/${name} b/${name}\n--- a/${name}\n+++ b/${name}\n@@ -1 +1,${added} @@\n${"+x\n".repeat(added)}`;
}

function filesDiff(count: number): string {
  return Array.from({ length: count }, (_, index) => fileDiff(`dir/file-${index}.go`)).join("");
}

function page(diff: string) {
  return <I18nProvider titleKey="console.documentTitle"><DiffView diff={diff} /></I18nProvider>;
}

function openStates(container: HTMLElement): boolean[] {
  return Array.from(container.querySelectorAll<HTMLDetailsElement>("details.diff-file"), (file) => file.open);
}

describe("closed files", () => {
  it("starts with every file closed above eight files and renders no line of a closed file", () => {
    const { container } = render(page(filesDiff(35)));
    expect(openStates(container)).toEqual(Array(35).fill(false));
    expect(container.querySelectorAll(".diff-line")).toHaveLength(0);
    expect(container.querySelectorAll("*").length).toBeLessThan(700);
    // Every path and the totals are there without opening anything.
    expect(screen.getAllByText("dir/file-34.go").some((element) => element.closest("summary"))).toBe(true);
    expect(screen.getByText("35 files")).toBeTruthy();

    fireEvent.click(screen.getByRole("button", { name: "Expand all" }));
    expect(container.querySelectorAll(".diff-add")).toHaveLength(35);
    fireEvent.click(screen.getByRole("button", { name: "Collapse all" }));
    expect(container.querySelectorAll(".diff-line")).toHaveLength(0);
  });

  it("opens files of at most 400 lines and keeps a longer one closed", () => {
    const { container } = render(page(fileDiff("small.go") + fileDiff("exact.go", 397) + fileDiff("large.go", 398)));
    expect(openStates(container)).toEqual([true, true, false]);
    expect(container.querySelectorAll("#diff-file-1 .diff-line")).toHaveLength(400);
    expect(container.querySelectorAll("#diff-file-2 .diff-line")).toHaveLength(0);
  });

  it("starts closed on a narrow page unless there is only one file", () => {
    stubMatchMedia(false);
    const several = render(page(filesDiff(2)));
    expect(openStates(several.container)).toEqual([false, false]);
    several.unmount();
    expect(openStates(render(page(fileDiff("one.go"))).container)).toEqual([true]);
  });

  it("keeps the reader's open files when the page crosses the breakpoint", () => {
    const media = stubMatchMedia(true);
    const { container } = render(page(filesDiff(2)));
    act(() => media.set(false));
    expect(openStates(container)).toEqual([true, true]);
  });

  it("renders the lines of a file that the user opens and applies the defaults to a new diff", () => {
    const { container, rerender } = render(page(filesDiff(9)));
    const file = container.querySelector<HTMLDetailsElement>("#diff-file-3")!;
    file.open = true;
    fireEvent(file, new Event("toggle"));
    expect(file.querySelectorAll(".diff-line")).toHaveLength(4);
    expect(container.querySelectorAll(".diff-line")).toHaveLength(4);

    rerender(page(filesDiff(10)));
    expect(openStates(container)).toEqual(Array(10).fill(false));
  });
});

describe("jump list", () => {
  it("folds above eight files, shows full paths and still opens and focuses the file", () => {
    window.history.replaceState(null, "", "#task=task-1");
    const { container } = render(page(filesDiff(9)));
    const list = container.querySelector<HTMLDetailsElement>("nav details")!;
    expect(list.open).toBe(false);
    list.open = true;
    const link = screen.getByRole("link", { name: "dir/file-8.go" });
    expect(link.getAttribute("href")).toBe("#diff-file-8");
    fireEvent.click(link);
    const file = container.querySelector<HTMLDetailsElement>("#diff-file-8")!;
    expect(file.open).toBe(true);
    expect(file.querySelectorAll(".diff-add")).toHaveLength(1);
    expect(document.activeElement).toBe(file.querySelector("summary"));
    expect(window.location.hash).toBe("#task=task-1");
  });

  it("is a plain list up to eight files and absent for one", () => {
    const { container, rerender } = render(page(filesDiff(8)));
    expect(container.querySelector("nav details")).toBeNull();
    expect(screen.getAllByRole("link")).toHaveLength(8);
    rerender(page(filesDiff(1)));
    expect(container.querySelector("nav")).toBeNull();
  });
});

describe("wrap lines", () => {
  it("scrolls long lines in a named region on a wide page and wraps them on request", () => {
    const { container } = render(page(fileDiff("main.go")));
    const wrap = screen.getByRole<HTMLInputElement>("checkbox", { name: "Wrap lines" });
    expect(wrap.checked).toBe(false);
    const region = screen.getByRole("region", { name: "Changes in main.go, scrollable" });
    expect(region.tabIndex).toBe(0);
    expect(region.querySelector(".diff-add")?.textContent).toBe("+x");

    fireEvent.click(wrap);
    expect(screen.queryByRole("region")).toBeNull();
    expect(container.querySelector(".diff-lines--wrap .diff-add")?.textContent).toBe("+x");
    expect(container.querySelector("[style]")).toBeNull();
  });

  it("starts wrapped on a narrow page", () => {
    stubMatchMedia(false);
    render(page(fileDiff("main.go")));
    expect(screen.getByRole<HTMLInputElement>("checkbox", { name: "Wrap lines" }).checked).toBe(true);
    expect(screen.queryByRole("region")).toBeNull();
  });
});

describe("text as written", () => {
  it("marks hidden direction controls in paths and lines without changing the text", () => {
    const { container } = render(page("diff --git a/x\u202ey.go b/x\u202ey.go\n--- a/x\u202ey.go\n+++ b/x\u202ey.go\n@@ -1 +1 @@\n+a\u2066b\n"));
    expect(container.querySelector("summary .ctrl")?.getAttribute("data-code")).toBe("U+202E");
    const line = container.querySelector(".diff-add")!;
    expect(line.querySelector(".ctrl")?.getAttribute("data-code")).toBe("U+2066");
    expect(line.textContent).toBe("+a\u2066b");
  });

  it("shows text that is not a unified diff unchanged", () => {
    const { container } = render(page("no headers here\n  second line"));
    expect(container.querySelector("pre")?.textContent).toBe("no headers here\n  second line");
  });
});
