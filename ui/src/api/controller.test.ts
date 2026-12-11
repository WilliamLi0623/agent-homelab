import { afterEach, describe, expect, it, vi } from "vitest";
import { ControllerError, cancelTask, cancellationIntentFor, createTask, getTaskEvents, listTasks, retryTask, startTaskAttempt } from "./controller";

afterEach(() => vi.unstubAllGlobals());

describe("controller client", () => {
  it("loads tasks through the same-origin BFF", async () => {
    const fetchMock = vi.fn().mockResolvedValue(new Response(JSON.stringify({ tasks: [{ id: "task-1" }] }), { status: 200 }));
    vi.stubGlobal("fetch", fetchMock);

    await expect(listTasks()).resolves.toEqual([{ id: "task-1" }]);
    expect(fetchMock).toHaveBeenCalledWith("/ui/api/tasks", expect.objectContaining({ credentials: "same-origin" }));
  });

  it("requests events after a cursor", async () => {
    const fetchMock = vi.fn().mockResolvedValue(new Response(JSON.stringify({ events: [] }), { status: 200 }));
    vi.stubGlobal("fetch", fetchMock);

    await getTaskEvents("task/1", "event-2");
    expect(fetchMock).toHaveBeenCalledWith("/ui/api/tasks/task%2F1/events?after=event-2", expect.anything());
  });

  it("uses a generated-safe request and redacts controller error bodies", async () => {
    const fetchMock = vi.fn().mockResolvedValue(new Response("secret token and stack trace", { status: 503 }));
    vi.stubGlobal("fetch", fetchMock);

    await expect(createTask({ repository: "owner/repo", base_ref: "main", objective: "test", idempotency_key: "ui-1" })).rejects.toMatchObject({
      status: 503,
      errorClass: "unavailable",
      message: "The Controller is temporarily unavailable.",
    } satisfies Partial<ControllerError>);
  });

  it("submits the fixed worker model profile for new tasks", async () => {
    const fetchMock = vi.fn().mockResolvedValue(new Response(JSON.stringify({ task: { id: "task-1" } }), { status: 200 }));
    vi.stubGlobal("fetch", fetchMock);

    await createTask({ repository: "owner/repo", base_ref: "main", objective: "test", idempotency_key: "ui-1" });

    expect(JSON.parse(fetchMock.mock.calls[0][1].body as string)).toEqual({
      repository: "owner/repo",
      base_ref: "main",
      objective: "test",
      idempotency_key: "ui-1",
      model_profile: "worker",
    });
  });

  it("submits the fixed worker model profile for new attempts", async () => {
    const fetchMock = vi.fn().mockResolvedValue(new Response(JSON.stringify({ task: { id: "task-1" }, attempt: { id: "attempt-1" } }), { status: 200 }));
    vi.stubGlobal("fetch", fetchMock);

    await startTaskAttempt("task-1");

    expect(JSON.parse(fetchMock.mock.calls[0][1].body as string)).toEqual({ model_profile: "worker" });
  });

  it("submits the fixed worker model profile when retrying a task", async () => {
    const fetchMock = vi.fn().mockResolvedValue(new Response(JSON.stringify({ task: { id: "task-1" }, attempt: { id: "attempt-2" } }), { status: 200 }));
    vi.stubGlobal("fetch", fetchMock);

    await retryTask("task-1");

    expect(JSON.parse(fetchMock.mock.calls[0][1].body as string)).toEqual({ model_profile: "worker" });
  });
});

it("sends cancellation through the identity-aware endpoint", async () => {
  const fetchMock = vi.fn().mockResolvedValue(new Response(JSON.stringify({ task: { id: "task-1" }, cancellation: { id: "cancel-1", task_id: "task-1", outcome: "CANCELLED", state: "REQUESTED", cleanup_state: "PENDING" } }), { status: 202 }));
  vi.stubGlobal("fetch", fetchMock);
  await cancelTask("task-1");
  expect(fetchMock).toHaveBeenCalledWith("/ui/api/tasks/task-1/cancellations", expect.objectContaining({ method: "POST" }));
});

it("keeps a cancellation identity through a failed request and session reload", async () => {
  const values = new Map<string, string>();
  const storage = { getItem: (key: string) => values.get(key) ?? null, setItem: (key: string, value: string) => { values.set(key, value); } };
  const first = cancellationIntentFor("retry-task", "attempt-1", storage);
  const fetchMock = vi.fn().mockRejectedValueOnce(new Error("connection lost")).mockResolvedValueOnce(new Response(JSON.stringify({ task: { id: "retry-task" }, cancellation: { id: "cancel-1", task_id: "retry-task", attempt_id: "attempt-1", outcome: "CANCELLED", state: "REQUESTED", cleanup_state: "PENDING" } }), { status: 202 }));
  vi.stubGlobal("fetch", fetchMock);
  await expect(cancelTask(first.taskID, first.expectedAttemptID, first.idempotencyKey)).rejects.toThrow("connection lost");
  const restored = cancellationIntentFor("retry-task", "attempt-1", storage);
  expect(restored).toEqual(first);
  const result = await cancelTask(restored.taskID, restored.expectedAttemptID, restored.idempotencyKey);
  expect(result.pending).toBe(true);
  expect(fetchMock.mock.calls[0][1].body).toBe(fetchMock.mock.calls[1][1].body);
  expect(JSON.parse(fetchMock.mock.calls[1][1].body)).toEqual({ expected_attempt_id: "attempt-1", idempotency_key: first.idempotencyKey });
  const next = cancellationIntentFor("retry-task", "attempt-2", storage);
  expect(next.expectedAttemptID).toBe("attempt-2");
  expect(next.idempotencyKey).not.toBe(first.idempotencyKey);
});

it("does not call a new attempt stopped because an old request returned 200", async () => {
  vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(JSON.stringify({ task: { id: "task-identity", state: "PLANNED" }, cancellation: { id: "old-cancel", task_id: "task-identity", attempt_id: "attempt-old", outcome: "CANCELLED", state: "SETTLED", cleanup_state: "DONE" } }), { status: 200 })));
  await expect(cancelTask("task-identity", "attempt-new", "new-key")).rejects.toMatchObject({ status: 502 });
});

it("distinguishes completed cancellation from pending resource cleanup", async () => {
  vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(JSON.stringify({ task: { id: "task-completed", state: "CANCELLED" }, cancellation: { id: "cancel-complete", task_id: "task-completed", attempt_id: "attempt-1", outcome: "CANCELLED", state: "SETTLED", cleanup_state: "PENDING" } }), { status: 200 })));
  const result = await cancelTask("task-completed", "attempt-1", "same-key");
  expect(result.pending).toBe(false);
  expect(result.cancellation.cleanup_state).toBe("PENDING");
});

it("recovers a cancellation key from session storage without a prior component instance", () => {
  const storage = { getItem: (key: string) => key === "homelab.cancel.v1:persisted-task:attempt-a" ? "persisted-cancel-key" : null, setItem: vi.fn() };
  const intent = cancellationIntentFor("persisted-task", "attempt-a", storage);
  expect(intent.idempotencyKey).toBe("persisted-cancel-key");
  expect(storage.setItem).toHaveBeenCalledWith("homelab.cancel.v1:persisted-task:attempt-a", "persisted-cancel-key");
});

describe("controller error classes (F4, F9, F12)", () => {
  it("shows a paused intake as its own plain message", async () => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(JSON.stringify({ error: "intake_paused" }), { status: 503 })));
    await expect(createTask({ repository: "owner/repo", base_ref: "main", objective: "test", idempotency_key: "ui-1" })).rejects.toMatchObject({
      status: 503,
      errorClass: "intake-paused",
      message: "Task intake is paused by the operator.",
    });
  });

  it("keeps other 5xx answers as an outage", async () => {
    for (const body of [JSON.stringify({ error: "Controller operation failed" }), "not json", JSON.stringify({ error: "intake_paused" })]) {
      const status = body.includes("intake_paused") ? 500 : 503;
      vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(body, { status })));
      await expect(listTasks()).rejects.toMatchObject({ errorClass: "unavailable", message: "The Controller is temporarily unavailable." });
    }
  });

  it("reports an oversized request as a client error, not an outage", async () => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(JSON.stringify({ error: "request_too_large" }), { status: 413 })));
    await expect(createTask({ repository: "owner/repo", base_ref: "main", objective: "x", idempotency_key: "ui-1" })).rejects.toMatchObject({
      status: 413,
      errorClass: "too-large",
      message: "The request is too large to send.",
    });
  });

  it("separates the BFF's own Controller credential failure from the operator's", async () => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(JSON.stringify({ error: "controller_auth_failed" }), { status: 502 })));
    await expect(listTasks()).rejects.toMatchObject({ errorClass: "upstream-auth", message: "The console backend is not authorized at the Controller." });
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(JSON.stringify({ error: "UI authorization required" }), { status: 401 })));
    await expect(listTasks()).rejects.toMatchObject({ errorClass: "auth", message: "This console is not authorized." });
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(JSON.stringify({ error: "access_session_required" }), { status: 401 })));
    await expect(listTasks()).rejects.toMatchObject({ errorClass: "access-session", message: "Your Cloudflare Access session expired. Reload the page." });
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(JSON.stringify({ error: "access_session_required" }), { status: 403 })));
    await expect(listTasks()).rejects.toMatchObject({ errorClass: "auth", message: "This console is not authorized." });
  });

  it("treats an edge redirect (expired Access session) as a session error and never follows it", async () => {
    const fetchMock = vi.fn().mockResolvedValue({ type: "opaqueredirect", ok: false, status: 0 } as Response);
    vi.stubGlobal("fetch", fetchMock);
    await expect(listTasks()).rejects.toMatchObject({ errorClass: "access-session", message: "Your Cloudflare Access session expired. Reload the page." });
    expect(fetchMock).toHaveBeenCalledWith("/ui/api/tasks", expect.objectContaining({ redirect: "manual" }));
  });
});
