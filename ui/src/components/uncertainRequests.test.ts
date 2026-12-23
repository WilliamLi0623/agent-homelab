// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { clearCancelRecord, clearOpenRequest, readBack, READ_BACK_MS, readCancelRecord, readOpenRequest, settlesRequest, writeCancelRecord, writeOpenRequest, type OpenRequest } from "./uncertainRequests";

const request: OpenRequest = { kind: "retry", knownAttemptIDs: ["a1"], failedAt: 1_000 };
const attempt = (id: string, number: number) => ({ id, number, model_profile: "worker", state: "CREATED" });

afterEach(() => {
  vi.unstubAllGlobals();
  sessionStorage.clear();
});

describe("reading back a lost retry", () => {
  it("finds an attempt that was not known, however early it is read", () => {
    expect(readBack(request, [attempt("a1", 1), attempt("a2", 2)], 1_001, false)).toEqual({ kind: "found", number: 2 });
  });
  it("concludes that there is none only from a read that started 30 seconds later", () => {
    expect(readBack(request, [attempt("a1", 1)], 1_000 + READ_BACK_MS - 1, true)).toEqual({ kind: "wait" });
    expect(readBack(request, [attempt("a1", 1)], 1_000 + READ_BACK_MS, true)).toEqual({ kind: "absent" });
  });
  it("keeps waiting while the task state says that something took effect", () => {
    expect(readBack(request, [attempt("a1", 1)], 1_000 + 10 * READ_BACK_MS, false)).toEqual({ kind: "wait" });
  });
});

describe("stored records", () => {
  it("survive in session storage and hold ids and times only", () => {
    writeOpenRequest("task/1", request);
    writeCancelRecord("task/1", { attemptID: "a1", attemptNumber: 1, state: "sent", at: 5 });
    expect(Object.keys(sessionStorage).sort()).toEqual(["homelab.cancel-state.v1:task%2F1", "homelab.open-request.v1:task%2F1"]);
    expect(readOpenRequest("task/1")).toEqual(request);
    expect(readCancelRecord("task/1")).toMatchObject({ attemptID: "a1", state: "sent" });
    expect(readOpenRequest("task/2")).toBeUndefined();
    clearOpenRequest("task/1");
    clearCancelRecord("task/1");
    expect(sessionStorage).toHaveLength(0);
  });

  it("ignores values that are not a record", () => {
    for (const raw of ["", "{", "null", "7", "{}", '{"kind":"retry","failedAt":1}', '{"kind":"other","knownAttemptIDs":[],"failedAt":1}', '{"kind":"retry","knownAttemptIDs":[1],"failedAt":1}']) {
      sessionStorage.setItem("homelab.open-request.v1:t", raw);
      expect(readOpenRequest("t")).toBeUndefined();
    }
    for (const raw of ["null", '{"state":"done","at":1}', '{"state":"sent"}', '{"state":"sent","at":1,"attemptID":3}']) {
      sessionStorage.setItem("homelab.cancel-state.v1:t", raw);
      expect(readCancelRecord("t")).toBeUndefined();
    }
  });

  it("are kept in memory when storage refuses them", () => {
    vi.stubGlobal("sessionStorage", { getItem() { throw new Error("denied"); }, setItem() { throw new Error("denied"); }, removeItem() { throw new Error("denied"); } });
    writeOpenRequest("t", request);
    expect(readOpenRequest("t")).toEqual(request);
    clearOpenRequest("t");
    expect(readOpenRequest("t")).toBeUndefined();
  });
});

describe("what settles a request", () => {
  const error = (errorClass: string) => ({ status: 1, messageKey: "error.request" as const, errorClass });
  it("never lets an uncertain answer settle it, nor a sign-in or mode refusal an earlier one", () => {
    expect(settlesRequest(error("unavailable"), false)).toBe(false);
    for (const name of ["auth", "access-session", "upstream-auth", "intake-paused", "read-only"]) {
      expect(settlesRequest(error(name), false)).toBe(true);
      expect(settlesRequest(error(name), true)).toBe(false);
    }
    expect(settlesRequest(error("conflict"), true)).toBe(true);
    // The rate limiter answers before anything reads the request.
    expect(settlesRequest({ ...error("request"), status: 429 }, true)).toBe(false);
    expect(settlesRequest({ ...error("request"), status: 429 }, false)).toBe(true);
    expect(settlesRequest({ ...error("request"), status: 400 }, true)).toBe(true);
  });
});
