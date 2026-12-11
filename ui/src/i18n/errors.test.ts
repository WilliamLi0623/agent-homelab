import { afterEach, describe, expect, it, vi } from "vitest";
import { controllerErrorFor, ControllerError, listTasks } from "../api/controller";
import { listSessions, SessionUIError } from "../codex/api";
import { SUPPORTED_LOCALES } from "./locales";
import { createTranslator } from "./translate";
import type { MessageKey } from "./types";

afterEach(() => vi.unstubAllGlobals());

const json = (status: number, body: unknown = {}) => new Response(JSON.stringify(body), { status });

// Each case: the response, the expected message key, and the English text the
// page showed before localisation (kept so the mapping keeps its meaning).
const controllerCases: [string, () => Response, MessageKey, string][] = [
  ["401 bearer", () => json(401, { error: "UI authorization required" }), "error.controller.auth", "This console is not authorized."],
  ["401 Access session", () => json(401, { error: "access_session_required" }), "error.controller.accessSession", "Your Cloudflare Access session expired. Reload the page."],
  ["403", () => json(403, { error: "access_session_required" }), "error.controller.auth", "This console is not authorized."],
  ["404", () => json(404), "error.controller.notFound", "The requested task was not found."],
  ["409", () => json(409), "error.controller.conflict", "The operation conflicts with the current task state."],
  ["413", () => json(413, { error: "request_too_large" }), "error.tooLarge", "The request is too large to send."],
  ["503 intake_paused", () => json(503, { error: "intake_paused" }), "error.intakePaused", "Task intake is paused by the operator."],
  ["502 controller_auth_failed", () => json(502, { error: "controller_auth_failed" }), "error.controller.upstreamAuth", "The console backend is not authorized at the Controller."],
  ["generic 500", () => new Response("stack trace and secret", { status: 500 }), "error.controller.unavailable", "The Controller is temporarily unavailable."],
  ["generic 503", () => json(503, { error: "Controller operation failed" }), "error.controller.unavailable", "The Controller is temporarily unavailable."],
];

const sessionCases: [string, number, string | undefined, MessageKey, string][] = [
  ["401", 401, undefined, "error.session.auth", "The local session UI authorization expired. Reload this page."],
  ["403", 403, undefined, "error.session.auth", "The local session UI authorization expired. Reload this page."],
  ["404", 404, undefined, "error.session.notFound", "This local session is no longer available."],
  ["409", 409, undefined, "error.session.conflict", "That approval is no longer pending or is not supported."],
  ["413", 413, undefined, "error.tooLarge", "The request is too large to send."],
  ["503 intake_paused", 503, "intake_paused", "error.intakePaused", "Task intake is paused by the operator."],
  ["generic 502", 502, undefined, "error.session.unavailable", "The local Codex session service is unavailable."],
];

describe("Controller error codes map to translated messages", () => {
  it.each(controllerCases)("%s", async (_name, response, key, english) => {
    const error = await controllerErrorFor(response());
    expect(error).toBeInstanceOf(ControllerError);
    expect(error.messageKey).toBe(key);
    expect(createTranslator("en").message({ key })).toBe(english);
    for (const locale of SUPPORTED_LOCALES) {
      const text = createTranslator(locale).message({ key: error.messageKey });
      expect(text, locale).not.toBe(key);
      if (locale !== "en") expect(text, locale).not.toBe(english);
    }
  });

  it("maps an edge redirect to the Access-session message", async () => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue({ type: "opaqueredirect", ok: false, status: 0 } as Response));
    await expect(listTasks()).rejects.toMatchObject({ messageKey: "error.controller.accessSession" });
  });

  it("names Cloudflare Access verbatim in every locale", () => {
    for (const locale of SUPPORTED_LOCALES) expect(createTranslator(locale)("error.controller.accessSession")).toContain("Cloudflare Access");
  });
});

describe("session error codes map to translated messages", () => {
  it.each(sessionCases)("%s", async (_name, status, reason, key, english) => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(json(status, reason ? { error: reason } : {})));
    const error = await listSessions().catch((cause: unknown) => cause);
    expect(error).toBeInstanceOf(SessionUIError);
    expect((error as SessionUIError).messageKey).toBe(key);
    expect(createTranslator("en").message({ key })).toBe(english);
    for (const locale of SUPPORTED_LOCALES) {
      const text = createTranslator(locale).message({ key });
      expect(text, locale).not.toBe(key);
      if (locale !== "en") expect(text, locale).not.toBe(english);
    }
  });
});
