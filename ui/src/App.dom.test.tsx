// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import App from "./App";
import { installBrowserFakes } from "./test/harness";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

async function flush() {
  await act(async () => {
    for (let i = 0; i < 5; i++) await Promise.resolve();
  });
}

function fill(repository: string, objective: string) {
  fireEvent.change(screen.getByLabelText("Repository"), { target: { value: repository } });
  fireEvent.change(screen.getByLabelText("Objective"), { target: { value: objective } });
}

function submit() {
  fireEvent.click(screen.getByRole("button", { name: "Submit task" }));
}

describe("new task submission identity (F5)", () => {
  it("reuses one idempotency key for a resubmit after a lost reply, and a new key for new content", async () => {
    const queue = installBrowserFakes();
    render(<App />);
    await flush();
    queue.reply("GET", "/ui/api/tasks", { tasks: [] });
    await flush();

    fill("owner/repo", "first objective");
    submit();
    await flush();
    queue.take("POST", "/ui/api/tasks").reject(new TypeError("Failed to fetch"));
    await flush();
    expect(screen.getByRole("alert").textContent).toContain("outcome is unknown");

    submit();
    await flush();
    const posts = () => queue.requests.filter((request) => request.method === "POST");
    expect(posts()).toHaveLength(2);
    const firstKey = JSON.parse(posts()[0].body!).idempotency_key;
    expect(JSON.parse(posts()[1].body!).idempotency_key).toBe(firstKey);
    posts()[1].resolve(new Response(JSON.stringify({ task: { id: "task-1", repository: "owner/repo", base_ref: "main", objective: "first objective", execution_class: "worker", state: "RECEIVED" } }), { status: 201 }));
    await flush();

    // A confirmed success ends the intent: the same content again is a new task.
    fill("owner/repo", "first objective");
    submit();
    await flush();
    const thirdKey = JSON.parse(posts()[2].body!).idempotency_key;
    expect(thirdKey).not.toBe(firstKey);
    posts()[2].resolve(new Response("{}", { status: 502 }));
    await flush();

    // Changed content after a failure is a new submission.
    fill("owner/repo", "changed objective");
    submit();
    await flush();
    expect(JSON.parse(posts()[3].body!).idempotency_key).not.toBe(thirdKey);
  });
});
