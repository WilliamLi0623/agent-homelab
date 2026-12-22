// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it } from "vitest";
import DiffView from "./DiffView";
import { I18nProvider } from "../i18n/context";

afterEach(() => {
  cleanup();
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
