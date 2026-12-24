import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it } from "vitest";
import StatusSummary from "./StatusSummary";
import type { RoutingStatus } from "./types";

const normal: RoutingStatus = { mode: "normal", observed_mode: "normal", observed_at: "2026-09-29T00:00:00Z", generation: 3, fresh: true, published: true, can_start: true, fallback_enabled: false };
const show = (status: RoutingStatus, variant: "line" | "full" = "full", failed = false) => renderToStaticMarkup(
  <StatusSummary variant={variant} region={{ phase: "ready", data: status, loadedAt: 0, ...(failed ? { failed: { status: 503, messageKey: "error.session.unavailable", errorClass: "unavailable" } } : {}) }} />,
);

describe("routing status summary", () => {
  it("labels a fresh normal route and leaves the model to the service", () => {
    const html = show(normal);
    expect(html).toContain("Normal route");
    expect(html).toContain("Fresh reading");
    expect(html).toContain("The service picks the model");
    expect(html).toMatch(/Route generation.*>3</);
  });

  it("names no model, provider account or effort in any state", () => {
    for (const mode of ["normal", "quota_fallback", "unknown"] as const) for (const fallback_enabled of [true, false]) for (const published of [true, false]) {
      expect(show({ ...normal, mode, fallback_enabled, published })).not.toMatch(/gpt|muse|spark|luna|astra|high|medium/i);
    }
  });

  it("makes unknown routing explicit and does not suggest a route", () => {
    const html = show({ ...normal, mode: "unknown", observed_mode: "unknown", observed_at: null, fresh: false, published: false, can_start: false });
    expect(html).toContain("Quota state unknown");
    expect(html).toContain("No quota observation available");
    expect(html).toContain("creating a session will re-check quota");
    expect(html).not.toContain("OpenAI");
  });

  it("labels a persisted reading as last known", () => {
    expect(show({ ...normal, fresh: false })).toContain("Last known reading");
  });

  it("says when a new session may be refused: route not published, or fallback disabled", () => {
    expect(show({ ...normal, published: false })).toContain("not published yet");
    const fallback: RoutingStatus = { ...normal, mode: "quota_fallback", observed_mode: "quota_fallback", observed_at: null };
    expect(show(fallback)).toContain("fallback route is disabled");
    expect(show({ ...fallback, fallback_enabled: true })).toContain("Fallback route. The service picks");
  });

  it("keeps the last reading when a refresh fails, and says so when there is none", () => {
    const stale = show(normal, "line", true);
    expect(stale).toContain("Normal route");
    expect(stale).toContain("could not be refreshed");
    const none = renderToStaticMarkup(<StatusSummary variant="line" region={{ phase: "error", error: { status: 503, messageKey: "error.session.unavailable", errorClass: "unavailable" } }} />);
    expect(none).toContain("could not be refreshed");
    expect(none).not.toContain("Normal route");
  });
});
