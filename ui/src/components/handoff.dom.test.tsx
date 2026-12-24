// @vitest-environment jsdom
import { act, cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import HandoffCard from "./HandoffCard";
import RetryHandoffCard from "./RetryHandoffCard";
import { deriveRetryIdempotencyKey } from "./publishCommand";
import { I18nProvider } from "../i18n/context";
import type { AttemptDiff, Task } from "../types";

const NOT_PUSHED = "Not published: the commit is still on the Controller.";
const DRY_RUN = "codex-publish --db <controller-db> --execution-config <execution-config> --task task-1";
const RETRY = "python3 homelab-create-retry-card.py --task-json <task-1.json> --attempts-json <task-1-attempts.json>";

const diff: AttemptDiff = {
  task_id: "task-1",
  attempt_id: "att-1",
  custody_reference: "lc-1",
  branch: "refs/heads/codex/task-1/att-1",
  base_commit: "1".repeat(40),
  commit_sha: "2".repeat(40),
  stat: "",
  diff: "",
};
const task: Task = { id: "task-1", repository: "owner/repo", base_ref: "main", objective: "Fix it", execution_class: "worker", state: "FAILED", idempotency_key: "key-1" };

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

function showHandoff(change: Partial<AttemptDiff> = {}) {
  return render(<I18nProvider titleKey="console.documentTitle"><HandoffCard taskID="task-1" diff={{ ...diff, ...change }} /></I18nProvider>);
}

function showRetry(change: Partial<Task> = {}) {
  return render(<I18nProvider titleKey="console.documentTitle"><RetryHandoffCard task={{ ...task, ...change }} latestAttempt={{ id: "att-1", number: 1, model_profile: "worker", state: "EXECUTION_FAILED" }} /></I18nProvider>);
}

function stubClipboard() {
  const writeText = vi.fn().mockResolvedValue(undefined);
  vi.stubGlobal("navigator", { clipboard: { writeText } });
  return writeText;
}

async function copy(name: string) {
  await act(async () => { fireEvent.click(screen.getByRole("button", { name })); });
}

describe("publication hand-off", () => {
  it.each([undefined, "", "LOCAL"])("calls remote state %j not published", (remote_state) => {
    showHandoff({ remote_state });
    expect(screen.getByText(NOT_PUSHED)).toBeTruthy();
  });

  it.each(["PUSHED", "PR_READY", "SOMETHING_NEW"])("shows %s as its raw code, with or without a pull request", (remote_state) => {
    showHandoff({ remote_state });
    expect(screen.getByText(remote_state)).toBeTruthy();
    expect(screen.queryByText(NOT_PUSHED)).toBeNull();
    expect(screen.queryByRole("link")).toBeNull();
  });

  it("does not contradict a pull request that has no remote state", () => {
    showHandoff({ pull_request_url: "https://example.invalid/owner/repo/pull/1" });
    expect(screen.queryByText(NOT_PUSHED)).toBeNull();
  });

  it("links an https pull request in a separate, unprivileged tab", () => {
    showHandoff({ remote_state: "PR_READY", pull_request_url: "https://example.invalid/owner/repo/pull/1" });
    const link = screen.getByRole("link", { name: "https://example.invalid/owner/repo/pull/1" });
    expect(link.getAttribute("href")).toBe("https://example.invalid/owner/repo/pull/1");
    expect(link.getAttribute("rel")).toBe("noopener noreferrer");
  });

  it.each(["http://example.invalid/pull/1", "javascript:alert(1)", "not a url"])("never links %s", (pull_request_url) => {
    const { container } = showHandoff({ remote_state: "PUSHED", pull_request_url });
    expect(container.querySelector("a")).toBeNull();
  });

  it("copies the dry run and gives the confirming command no copy button, with the reason", async () => {
    const writeText = stubClipboard();
    showHandoff();
    await copy("Copy: Dry-run command");
    expect(writeText).toHaveBeenLastCalledWith(DRY_RUN);

    const confirm = screen.getByRole("group", { name: "Confirm push (manual entry only)" });
    expect(within(confirm).getByText(`${DRY_RUN} --confirm`)).toBeTruthy();
    expect(within(confirm).getByText("No copy button on purpose: type this one yourself after the dry run.")).toBeTruthy();
    expect(within(confirm).queryByRole("button")).toBeNull();
  });

  it("keeps commit and branch in a closed disclosure and drops the task id row", async () => {
    const writeText = stubClipboard();
    const { container } = showHandoff();
    const details = container.querySelector("details")!;
    expect(details.open).toBe(false);
    expect(details.querySelector("summary")?.textContent).toBe("Identifiers for manual use");
    expect(within(details).getByText(diff.commit_sha)).toBeTruthy();
    expect(within(details).getByText(diff.branch)).toBeTruthy();
    details.open = true;
    // Every copy button of the card: none of them for --confirm.
    expect(screen.getAllByRole("button").map((button) => button.getAttribute("aria-label"))).toEqual(["Copy: Dry-run command", "Copy: Commit", "Copy: Branch"]);
    await copy("Copy: Commit");
    expect(writeText).toHaveBeenLastCalledWith(diff.commit_sha);
    await copy("Copy: Branch");
    expect(writeText).toHaveBeenLastCalledWith(diff.branch);
  });

  it("leaves out an empty branch", () => {
    showHandoff({ branch: "" });
    expect(screen.queryByText("Branch")).toBeNull();
  });
});

describe("retry hand-off", () => {
  it("copies the exact command first, then the next key, and no failure class", async () => {
    const writeText = stubClipboard();
    const { container } = showRetry();
    expect(screen.getAllByRole("button").map((button) => button.getAttribute("aria-label"))).toEqual(["Copy: Hermes retry command", "Copy: Next retry key"]);
    await copy("Copy: Hermes retry command");
    expect(writeText).toHaveBeenLastCalledWith(RETRY);
    await copy("Copy: Next retry key");
    expect(writeText).toHaveBeenLastCalledWith("key-1-retry-1");
    expect(screen.getByRole("region", { name: "Failure & retry handoff" })).toBeTruthy();
    expect(container.textContent).not.toContain("EXECUTION_FAILED");
    expect(container.querySelector("[style]")).toBeNull();
  });

  it.each([
    [{ idempotency_key: " key-1-retry-9 " }, "key-1-retry-10"],
    [{ idempotency_key: "  " }, "task-1-retry-1"],
    [{ idempotency_key: undefined }, "task-1-retry-1"],
  ])("derives the next key of %j", (change, key) => {
    showRetry(change);
    expect(screen.getByText(key)).toBeTruthy();
  });

  // tools/ops/hermes-failure-retry-card.py needs a character before the suffix.
  it("counts up only behind a base, as the retry tool does", () => {
    expect(deriveRetryIdempotencyKey("-retry-1")).toBe("-retry-1-retry-1");
    expect(deriveRetryIdempotencyKey("a-retry-1-retry-2")).toBe("a-retry-1-retry-3");
  });
});
