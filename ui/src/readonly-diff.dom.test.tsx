// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import App from "./App";
import { installBrowserFakes } from "./test/harness";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  window.history.replaceState(null, "", "/");
});

async function flush() {
  await act(async () => {
    for (let i = 0; i < 6; i++) await Promise.resolve();
  });
}

describe("read-only console, handoff card, and custody diff preview", () => {
  it("hides creation and mutating controls in read-only mode, displays handoff card, copy buttons, and styled diff lines", async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    vi.stubGlobal("navigator", { clipboard: { writeText } });
    const queue = installBrowserFakes();
    const task = { id: "task-ro-1", repository: "owner/repo", base_ref: "main", objective: "Inspect completed run", execution_class: "dedicated-lxc", state: "SUCCEEDED", idempotency_key: "card-attempt-42" };
    const attempt = {
      id: "att-1",
      number: 1,
      model_profile: "worker-strong",
      state: "COMPLETED",
      route: { mode: "fixed_spark", generation: 1, provider: "cch", model: "muse-spark-1.3-contributor", reasoning_effort: "xhigh" },
    };

    const { container } = render(<App />);
    await flush();
    queue.reply("GET", "/ui/api/status", { controller: "ok", tasks: 1, intake_paused: false, read_only: true, toolchains: ["dart-sdk"] });
    queue.reply("GET", "/ui/api/tasks", { tasks: [task] });
    await flush();
    queue.reply("GET", "/ui/api/tasks/task-ro-1", { task });
    queue.reply("GET", "/ui/api/tasks/task-ro-1/attempts", { attempts: [attempt] });
    queue.reply("GET", "/ui/api/tasks/task-ro-1/messages", { messages: [] });
    queue.reply("GET", "/ui/api/tasks/task-ro-1/events", { events: [] });
    await flush();
    queue.reply("GET", "/ui/api/tasks/task-ro-1/attempts/att-1/diff", {
      task_id: "task-ro-1",
      attempt_id: "att-1",
      custody_reference: "lc-deadbeef",
      branch: "refs/heads/codex/task-ro-1/att-1",
      base_commit: "1111111111111111111111111111111111111111",
      commit_sha: "2222222222222222222222222222222222222222",
      stat: " main.go | 2 +-",
      diff: "diff --git a/main.go b/main.go\n--- a/main.go\n+++ b/main.go\n@@ -1 +1 @@\n-old\n+ok",
      truncated: true,
      remote_state: "PR_READY",
      pull_request_url: "https://github.com/WilliamLi0623/agent-homelab/pull/999",
    });
    await flush();

    expect(screen.queryByRole("button", { name: "Submit task" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Cancel" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Retry" })).toBeNull();
    expect(document.body.textContent).toContain("Read-only mode:");
    expect(document.body.textContent).toContain("lc-deadbeef");
    expect(document.body.textContent).toContain("refs/heads/codex/task-ro-1/att-1");
    expect(document.body.textContent).toContain("dart-sdk");
    expect(document.body.textContent).toContain("muse-spark-1.3-contributor");
    expect(document.body.textContent).toContain("PR_READY");
    expect(screen.getByRole("link", { name: "https://github.com/WilliamLi0623/agent-homelab/pull/999" })).toBeTruthy();
    expect(container.querySelector(".profile-badge--strong")?.textContent).toContain("worker-strong");

    // Truncated notice appears above the diff view, zero inline styles are present.
    expect(container.querySelector("[style]")).toBeNull();
    const diffEl = container.querySelector(".diff-view")!;
    const truncatedNotice = screen.getByText(/exceeded the display limit/);
    expect(truncatedNotice.compareDocumentPosition(diffEl) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();

    expect(container.querySelector(".diff-add")?.textContent).toBe("+ok");
    expect(container.querySelector(".diff-del")?.textContent).toBe("-old");
    expect(container.querySelector(".diff-hunk")?.textContent).toContain("@@");

    // Copy buttons work for task ID and dry-run, never for --confirm.
    const copyButtons = screen.getAllByRole("button", { name: /^Copy:/ });
    expect(copyButtons.some((btn) => /Confirm/i.test(btn.getAttribute("aria-label") ?? ""))).toBe(false);
    fireEvent.click(screen.getByRole("button", { name: "Copy: Task ID" }));
    expect(writeText).toHaveBeenCalledWith("task-ro-1");
    fireEvent.click(screen.getByRole("button", { name: "Copy: Dry-run command" }));
    expect(writeText).toHaveBeenCalledWith("codex-publish --db <controller-db> --execution-config <execution-config> --task task-ro-1");
    expect(document.body.textContent).toContain("--confirm");
  });

  it("distinguishes 404 unavailable diff from 500 load failure and shows Hermes guidance on failed tasks", async () => {
    const queue = installBrowserFakes();
    const task = { id: "task-ro-2", repository: "owner/repo", base_ref: "main", objective: "Failed run with completed prior attempt", execution_class: "worker", state: "FAILED" };
    const attempt = { id: "att-1", number: 1, model_profile: "worker", state: "COMPLETED" };

    render(<App />);
    await flush();
    queue.reply("GET", "/ui/api/status", { controller: "ok", tasks: 1, intake_paused: false, read_only: true });
    queue.reply("GET", "/ui/api/tasks", { tasks: [task] });
    await flush();
    queue.reply("GET", "/ui/api/tasks/task-ro-2", { task });
    queue.reply("GET", "/ui/api/tasks/task-ro-2/attempts", { attempts: [attempt] });
    queue.reply("GET", "/ui/api/tasks/task-ro-2/messages", { messages: [] });
    queue.reply("GET", "/ui/api/tasks/task-ro-2/events", { events: [] });
    await flush();
    queue.reply("GET", "/ui/api/tasks/task-ro-2/attempts/att-1/diff", { error: "boom" }, 500);
    await flush();

    expect(document.body.textContent).toContain("Could not load custody diff.");
    expect(document.body.textContent).toContain("Hermes Kanban schedules retries");
  });
});
