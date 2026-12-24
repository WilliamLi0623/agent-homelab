import type { HistoryMessage } from "./types";

export type ConversationEntry = {
  id: string;
  role: "user" | "assistant";
  body: string;
  turnID?: string;
  state?: "sending" | "sent" | "complete" | "unknown";
};

export const MAX_ENTRIES = 200;

// The same message read twice: the longer text wins when one continues the
// other. Texts that differ are not comparable, and the live one stays.
function sameMessage(read: ConversationEntry, live: ConversationEntry): ConversationEntry {
  return read.body.length > live.body.length && read.body.startsWith(live.body) ? { ...live, body: read.body } : live;
}

// `known` holds the ids an earlier read returned. The server sends a recent
// excerpt, so a known message that is missing from it is an older one and
// keeps its place before the excerpt; every other live entry is newer.
export function mergeHistoryEntries(history: HistoryMessage[], live: ConversationEntry[], known?: ReadonlySet<string>): ConversationEntry[] {
  const read = new Set(history.map(({ id }) => id));
  const older = live.filter(({ id }) => known?.has(id) && !read.has(id));
  const merged = [...older, ...history.map<ConversationEntry>(({ id, role, text }) => ({ id, role, body: text }))];
  for (const entry of live) {
    const sameID = merged.findIndex((candidate) => candidate.id === entry.id);
    if (sameID < 0) merged.push(entry);
    else merged[sameID] = sameMessage(merged[sameID], entry);
  }
  return merged.slice(-MAX_ENTRIES);
}

// A sent message has a local id until a history read returns it under its
// server id. This drops the local copy then. On a first read an older message
// with the same text cannot be told apart, so only a finished turn counts.
export function withoutConfirmed(history: HistoryMessage[], live: ConversationEntry[], known?: ReadonlySet<string>): ConversationEntry[] {
  const unused = history.filter(({ id, role }) => role === "user" && !known?.has(id));
  const confirmed = new Set<string>();
  for (const entry of live.slice().reverse()) {
    if (entry.role !== "user" || entry.state === undefined || entry.state === "sending") continue;
    if (!known && entry.state !== "complete") continue;
    for (let index = unused.length - 1; index >= 0; index--) {
      const { text, truncated } = unused[index];
      if (text !== entry.body && !(truncated && entry.body.startsWith(text))) continue;
      confirmed.add(entry.id);
      // An earlier local message can only match an earlier server message.
      unused.length = index;
      break;
    }
  }
  return live.filter(({ id }) => !confirmed.has(id));
}
