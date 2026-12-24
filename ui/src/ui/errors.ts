import type { MessageKey } from "../i18n/types";

// What every region, notice and health bar needs to know about a failure.
// ControllerError already has this shape; the session error gets it here.
export interface UIErrorLike {
  readonly status: number;
  readonly messageKey: MessageKey;
  readonly errorClass: string;
}

// A refused session request means that the local sign-in is gone: the page has
// to be reloaded, exactly as for an expired Access session on the console.
function sessionErrorClass(status: number, messageKey: string): string {
  if (messageKey === "error.intakePaused") return "intake-paused";
  if (status === 401 || status === 403) return "access-session";
  if (status === 404) return "not-found";
  if (status === 409) return "conflict";
  if (status === 413) return "too-large";
  if (status === 0 || status >= 500) return "unavailable";
  return "request";
}

// The only conversion of a caught cause. Both error classes are recognised by
// shape, because this directory does not import the API modules. Anything else
// (a network failure, an unreadable body) has an unknown outcome.
export function asUIError(cause: unknown, fallback: MessageKey): UIErrorLike {
  if (cause instanceof Error) {
    const { status, messageKey, errorClass } = cause as Partial<UIErrorLike>;
    if (typeof status === "number" && typeof messageKey === "string") {
      if (typeof errorClass === "string") return cause as Error & UIErrorLike;
      return { status, messageKey, errorClass: sessionErrorClass(status, messageKey) };
    }
  }
  return { status: 0, messageKey: fallback, errorClass: "unavailable" };
}

// After a mutation this class means that the request may have taken effect.
export function isUncertain(error: UIErrorLike): boolean {
  return error.errorClass === "unavailable";
}

// Reading again cannot help: only a new sign-in, which a page load starts.
export function needsPageReload(error: UIErrorLike): boolean {
  return error.errorClass === "access-session" || error.errorClass === "auth";
}

// "503 unavailable", or undefined for a failure without an HTTP status.
export function errorCode(error: UIErrorLike): string | undefined {
  return error.status > 0 ? `${error.status} ${error.errorClass}` : undefined;
}
