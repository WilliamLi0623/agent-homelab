// @vitest-environment jsdom
import { act, cleanup, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import App from "./App";
import { installBrowserFakes } from "./test/harness";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

async function flush() {
  await act(async () => {
    for (let i = 0; i < 6; i++) await Promise.resolve();
  });
}

describe("read-only console and custody diff preview", () => {
  it("hides creation and mutating controls in read-only mode and displays custody diff for completed attempts", async () => {
    const queue = installBrowserFakes();
    const task = { id: "task-ro-1", repository: "owner/repo", base_ref: "main", objective: "Inspect completed run", execution_class: "dedicated-lxc", state: "SUCCEEDED" };
    const attempt = { id: "att-1", number: 1, model_profile: "worker", state: "COMPLETED" };

    render(<App />);
    await flush();
    queue.reply("GET", "/ui/api/status", { controller: "ok", tasks: 1, intake_paused: false, read_only: true });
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
      diff: "--- a/main.go\n+++ b/main.go\n+ok",
      truncated: true,
    });
    await flush();

    expect(screen.queryByRole("button", { name: "Submit task" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Cancel" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Retry" })).toBeNull();
    expect(document.body.textContent).toContain("Read-only mode:");
    expect(document.body.textContent).toContain("lc-deadbeef");
    expect(document.body.textContent).toContain("+ok");
    expect(document.body.textContent).toContain("exceeded the display limit");
  });
});
