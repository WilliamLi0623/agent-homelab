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
    expect(document.body.textContent).toContain("Failure & retry handoff");
    expect(document.body.textContent).toContain("task-ro-2-retry-1");
  });

  it("skips redundant SSE connection on settled SUCCEEDED tasks, renders multi-file diff jump links and expand/collapse toggle", async () => {
    const { FakeEventSource } = await import("./test/harness");
    const queue = installBrowserFakes();
    const task = {
      id: "task-ro-3",
      repository: "owner/repo",
      base_ref: "main",
      objective: "Multi-file change",
      execution_class: "dedicated-lxc",
      state: "SUCCEEDED",
      created_at: "2026-12-18T12:00:00Z",
      idempotency_key: "key-ro-3",
    };
    const attempt = { id: "att-3", number: 1, model_profile: "worker", state: "COMPLETED" };

    const { container } = render(<App />);
    await flush();
    queue.reply("GET", "/ui/api/status", { controller: "ok", tasks: 1, intake_paused: false, read_only: true });
    queue.reply("GET", "/ui/api/tasks", { tasks: [task] });
    await flush();
    queue.reply("GET", "/ui/api/tasks/task-ro-3", { task });
    queue.reply("GET", "/ui/api/tasks/task-ro-3/attempts", { attempts: [attempt] });
    queue.reply("GET", "/ui/api/tasks/task-ro-3/messages", { messages: [] });
    queue.reply("GET", "/ui/api/tasks/task-ro-3/events", { events: [{ id: "ev-1", type: "task.SUCCEEDED", created_at: "2026-12-18T12:01:00Z" }] });
    await flush();
    queue.reply("GET", "/ui/api/tasks/task-ro-3/attempts/att-3/diff", {
      task_id: "task-ro-3",
      attempt_id: "att-3",
      custody_reference: "lc-multi",
      branch: "refs/heads/codex/task-ro-3/att-3",
      base_commit: "1111111111111111111111111111111111111111",
      commit_sha: "2222222222222222222222222222222222222222",
      stat: " a.go | 1 +\n b.go | 1 -",
      diff: "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n+a\ndiff --git a/b.go b/b.go\n--- a/b.go\n+++ b/b.go\n@@ -1 +1 @@\n-b\n",
    });
    await flush();

    // Terminal tasks do not open a redundant SSE EventSource or duplicate /diff fetch.
    expect(FakeEventSource.instances).toHaveLength(0);
    expect(queue.requests.filter((r) => r.url.endsWith("/diff"))).toHaveLength(1);
    expect(document.body.textContent).toContain("key-ro-3");
    expect(screen.getByRole("link", { name: "a.go" }).getAttribute("href")).toBe("#diff-file-0");
    expect(screen.getByRole("link", { name: "b.go" }).getAttribute("href")).toBe("#diff-file-1");

    const toggle = screen.getByRole("button", { name: "Collapse all" });
    fireEvent.click(toggle);
    expect(Array.from(container.querySelectorAll("details.diff-file")).every((el) => !(el as HTMLDetailsElement).open)).toBe(true);
    fireEvent.click(screen.getByRole("button", { name: "Expand all" }));
    expect(Array.from(container.querySelectorAll("details.diff-file")).every((el) => (el as HTMLDetailsElement).open)).toBe(true);
  });

  it("hides RetryHandoffCard and displays reconcile warning when an attempt is UNKNOWN", async () => {
    const queue = installBrowserFakes();
    const task = {
      id: "task-ro-unk",
      repository: "owner/repo",
      base_ref: "main",
      objective: "Failed run with UNKNOWN attempt",
      execution_class: "dedicated-lxc",
      state: "FAILED",
      idempotency_key: "key-unk-1",
    };
    const attempt = { id: "att-unk", number: 1, model_profile: "worker", state: "UNKNOWN" };

    render(<App />);
    await flush();
    queue.reply("GET", "/ui/api/status", { controller: "ok", tasks: 1, intake_paused: false, read_only: true });
    queue.reply("GET", "/ui/api/tasks", { tasks: [task] });
    await flush();
    queue.reply("GET", "/ui/api/tasks/task-ro-unk", { task });
    queue.reply("GET", "/ui/api/tasks/task-ro-unk/attempts", { attempts: [attempt] });
    queue.reply("GET", "/ui/api/tasks/task-ro-unk/messages", { messages: [] });
    queue.reply("GET", "/ui/api/tasks/task-ro-unk/events", { events: [] });
    await flush();

    expect(document.body.textContent).toContain("reconcile on the Controller before retrying");
    expect(document.body.textContent).not.toContain("Failure & retry handoff");
    expect(document.body.textContent).not.toContain("key-unk-1-retry-1");
  });
});
