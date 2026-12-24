// The sessions page's location: which conversation is open, and whether the
// new-session form is. With both, the form shows and closing it returns to the
// conversation.
export interface SessionHash {
  session?: string;
  view?: "new";
}

const KEYS = ["session", "view"];

function paramsOf(hash: string): URLSearchParams | undefined {
  const cleaned = hash.startsWith("#") ? hash.slice(1) : hash;
  return cleaned.includes("=") ? new URLSearchParams(cleaned) : undefined;
}

// True for an empty hash and for one that carries page state; false for a
// plain in-page anchor.
export function isSessionHash(hash: string): boolean {
  if (hash === "" || hash === "#") return true;
  const params = paramsOf(hash);
  return params !== undefined && KEYS.some((key) => params.has(key));
}

export function parseSessionHash(hash: string): SessionHash {
  const params = paramsOf(hash);
  const session = params?.get("session")?.trim();
  return {
    ...(session ? { session } : {}),
    ...(params?.get("view") === "new" ? { view: "new" as const } : {}),
  };
}

export function formatSessionHash({ session, view }: SessionHash): string {
  const params = new URLSearchParams();
  if (session) params.set("session", session);
  if (view) params.set("view", view);
  const text = params.toString();
  return text ? `#${text}` : "";
}
