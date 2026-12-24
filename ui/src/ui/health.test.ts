import { describe, expect, it } from "vitest";
import { ControllerError } from "../api/controller";
import { SessionUIError } from "../codex/api";
import { asUIError, errorCode, isUncertain, needsPageReload, type UIErrorLike } from "./errors";
import { INITIAL_HEALTH, pageHealth, reduceHealth, type HealthEvent, type HealthSource } from "./health";

const missing: UIErrorLike = { status: 404, messageKey: "error.controller.notFound", errorClass: "not-found" };
const outage: UIErrorLike = { status: 503, messageKey: "error.controller.unavailable", errorClass: "unavailable" };
const expired: UIErrorLike = { status: 401, messageKey: "error.controller.accessSession", errorClass: "access-session" };
const denied: UIErrorLike = { status: 502, messageKey: "error.controller.upstreamAuth", errorClass: "upstream-auth" };

const ok = (source: HealthSource, at: number): HealthEvent => ({ source, at, type: "success" });
const fail = (source: HealthSource, at: number, error = outage): HealthEvent => ({ source, at, type: "failure", error });
const after = (now: number, ...events: HealthEvent[]) => pageHealth(events.reduce(reduceHealth, INITIAL_HEALTH), now);

describe("page health", () => {
  it("is checking before the first answer and ok after it", () => {
    expect(after(0)).toEqual({ kind: "checking", asOf: undefined });
    expect(after(10, ok("list", 5))).toEqual({ kind: "ok", asOf: 5 });
    expect(after(10, ok("status", 5)).kind).toBe("checking");
  });

  it("is late after one failure and an outage after two in a row or 30 seconds", () => {
    const once = [ok("list", 1_000), fail("list", 16_000)];
    expect(after(16_000, ...once)).toMatchObject({ kind: "late", asOf: 1_000, error: outage });
    expect(after(45_999, ...once).kind).toBe("late");
    expect(after(46_000, ...once).kind).toBe("outage");
    expect(after(31_000, ...once, fail("list", 31_000))).toMatchObject({ kind: "outage", asOf: 1_000 });
    // One failure of each source is not two in a row of one source.
    expect(after(16_000, ...once, fail("detail", 16_000)).kind).toBe("late");
  });

  it("clears an outage only on a success of the same source", () => {
    const out = [ok("list", 1), ok("detail", 2), fail("list", 3), fail("list", 4)];
    expect(after(5, ...out, ok("detail", 5))).toMatchObject({ kind: "outage", asOf: 1 });
    expect(after(5, ...out, ok("list", 5)).kind).toBe("ok");
  });

  it("claims no more than the older data when both sources fail", () => {
    expect(after(9, ok("detail", 1), ok("list", 2), fail("list", 3), fail("list", 4), fail("detail", 5), fail("detail", 6)).asOf).toBe(1);
  });

  it("keeps an expiry above every later failure and clears it on any success", () => {
    const gone = [ok("list", 1), fail("list", 2, expired)];
    expect(after(2, ...gone)).toEqual({ kind: "expired", asOf: 1, error: expired });
    expect(after(5, ...gone, fail("list", 3), fail("list", 4)).kind).toBe("expired");
    expect(after(5, ...gone, fail("detail", 3, denied)).error).toBe(expired);
    expect(after(5, ...gone, ok("detail", 4)).kind).toBe("ok");
    expect(after(5, ok("list", 1), fail("list", 2, denied)).kind).toBe("denied");
    expect(after(5, ok("list", 1), fail("list", 2, denied), fail("list", 3, expired)).kind).toBe("expired");
  });

  it("lets the mode read report only a lost sign-in", () => {
    expect(after(90_000, ok("list", 1), fail("status", 2), fail("status", 3)).kind).toBe("ok");
    expect(after(5, ok("list", 1), fail("status", 2, expired))).toMatchObject({ kind: "expired", asOf: 1 });
  });

  it.each(["not-found", "request", "conflict", "intake-paused", "read-only", "too-large"])("ignores %s", (errorClass) => {
    const error = { ...outage, errorClass };
    expect(after(90_000, ok("list", 1), fail("detail", 2, error), fail("detail", 3, error)).kind).toBe("ok");
  });

  it("ends a detail streak on a not-found answer, and on nothing else of it", () => {
    const late = [ok("list", 1), ok("detail", 2), fail("detail", 3)];
    expect(after(90_000, ...late).kind).toBe("outage");
    expect(after(90_000, ...late, fail("detail", 4, missing))).toEqual({ kind: "ok", asOf: 1 });
    // The streak starts anew: one failure is late again, not yet an outage.
    expect(after(91_000, ...late, fail("detail", 4, missing), fail("detail", 91_000)).kind).toBe("late");
    const reset = [...late, fail("detail", 4, missing)].reduce(reduceHealth, INITIAL_HEALTH);
    expect([reset.list.lastSuccess, reset.detail.lastSuccess]).toEqual([1, 2]);
  });

  it("lets a not-found detail end neither a list outage nor a lost sign-in", () => {
    const out = [ok("list", 1), ok("detail", 2), fail("list", 3), fail("list", 4), fail("detail", 5, missing)];
    expect(after(5, ...out)).toMatchObject({ kind: "outage", asOf: 1 });
    expect(after(5, ok("list", 1), fail("list", 3), fail("list", 4, missing), fail("list", 5)).kind).toBe("outage");
    expect(after(5, ok("list", 1), fail("list", 3, expired), fail("detail", 5, missing)).kind).toBe("expired");
    expect(after(5, ok("list", 1), fail("list", 3, denied), fail("detail", 5, missing)).kind).toBe("denied");
  });

  it("has no time to show when nothing was ever read", () => {
    expect(after(5, fail("list", 1), fail("list", 2))).toMatchObject({ kind: "outage", asOf: undefined });
  });
});

describe("asUIError", () => {
  it("passes a Controller error through", () => {
    const cause = new ControllerError(409, "error.controller.conflict");
    expect(asUIError(cause, "error.request")).toBe(cause);
  });

  it("classifies a session error by its status", () => {
    const classOf = (status: number, reason?: string) => asUIError(new SessionUIError(status, reason), "error.request").errorClass;
    expect([400, 401, 403, 404, 409, 413, 500, 503].map((status) => classOf(status))).toEqual(["request", "access-session", "access-session", "not-found", "conflict", "too-large", "unavailable", "unavailable"]);
    expect(classOf(503, "intake_paused")).toBe("intake-paused");
  });

  it("treats anything else as an unknown outcome with the caller's text", () => {
    for (const cause of [new TypeError("Failed to fetch"), "text", undefined, { status: 400, messageKey: "error.request" }]) {
      const error = asUIError(cause, "error.task.loadDetail");
      expect(error).toEqual({ status: 0, messageKey: "error.task.loadDetail", errorClass: "unavailable" });
      expect(isUncertain(error)).toBe(true);
      expect(errorCode(error)).toBeUndefined();
    }
    expect(errorCode(outage)).toBe("503 unavailable");
    expect([outage, expired, denied].map(needsPageReload)).toEqual([false, true, false]);
  });
});
