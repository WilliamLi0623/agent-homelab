import { describe, expect, it } from "vitest";
import { mergeHistoryEntries, withoutConfirmed, type ConversationEntry } from "./history";

describe("conversation history hydration", () => {
  it("keeps server chronology and preserves a new repeated user prompt", () => {
    const live: ConversationEntry[] = [
      { id: "item-2", role: "assistant", body: "partial answer" },
      { id: "local-user", role: "user", body: "next question", state: "sent" },
    ];

    expect(mergeHistoryEntries([
      { id: "item-1", role: "user", text: "first question" },
      { id: "item-2", role: "assistant", text: "complete answer" },
      { id: "item-3", role: "user", text: "next question" },
    ], live)).toEqual([
      { id: "item-1", role: "user", body: "first question" },
      { id: "item-2", role: "assistant", body: "partial answer" },
      { id: "item-3", role: "user", body: "next question" },
      { id: "local-user", role: "user", body: "next question", state: "sent" },
    ]);
  });

  it("does not collapse distinct assistant messages just because their text matches", () => {
    expect(mergeHistoryEntries(
      [{ id: "assistant-old", role: "assistant", text: "same answer" }],
      [{ id: "assistant-new", role: "assistant", body: "same answer" }],
    )).toEqual([
      { id: "assistant-old", role: "assistant", body: "same answer" },
      { id: "assistant-new", role: "assistant", body: "same answer" },
    ]);
  });

  it("takes the longer text when one continues the other", () => {
    const merge = (read: string, live: string) => mergeHistoryEntries([{ id: "i", role: "assistant", text: read }], [{ id: "i", role: "assistant", body: live, turnID: "t" }]);
    expect(merge("hello world", "hello")).toEqual([{ id: "i", role: "assistant", body: "hello world", turnID: "t" }]);
    expect(merge("hello", "hello world")[0].body).toBe("hello world");
  });

  it("keeps older messages, which a later excerpt no longer has, before it", () => {
    const live: ConversationEntry[] = [{ id: "h1", role: "user", body: "one" }, { id: "h2", role: "assistant", body: "two" }, { id: "new", role: "assistant", body: "four" }];
    expect(mergeHistoryEntries([{ id: "h2", role: "assistant", text: "two" }, { id: "h3", role: "user", text: "three" }], live, new Set(["h1", "h2"])).map(({ id }) => id)).toEqual(["h1", "h2", "h3", "new"]);
  });

  it("drops a local message only when the history has it as a new one", () => {
    const local: ConversationEntry[] = [{ id: "local", role: "user", body: "again", state: "sent" }];
    const history = [{ id: "h1", role: "user" as const, text: "again" }];
    expect(withoutConfirmed(history, local, new Set(["h1"]))).toEqual(local);
    expect(withoutConfirmed(history, local, new Set())).toEqual([]);
    // First read: the message may be an older one with the same text.
    expect(withoutConfirmed(history, local)).toEqual(local);
    expect(withoutConfirmed(history, [{ ...local[0], state: "complete" }])).toEqual([]);
    expect(withoutConfirmed(history, [{ ...local[0], state: "sending" }], new Set())).toHaveLength(1);
  });
});
