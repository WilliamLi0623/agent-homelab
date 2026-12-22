import { describe, expect, it } from "vitest";
import { formatHash, isStateHash, parseHash } from "./hash";

describe("URL hash state", () => {
  it("round-trips task, repo, state, and search query with special characters", () => {
    const original = {
      task: "task-123",
      repo: "WilliamLi0623/BoPoMoFo",
      state: "attention" as const,
      q: "中文 & spacing?id=1",
    };
    const encoded = formatHash(original);
    expect(parseHash(encoded)).toEqual(original);
  });

  it("ignores unknown keys and invalid state filters", () => {
    expect(parseHash("#task=t-1&foo=bar&state=unknown_group")).toEqual({ task: "t-1" });
  });

  it("treats legacy section anchors as empty state", () => {
    expect(parseHash("#tasks")).toEqual({});
    expect(parseHash("#new-task")).toEqual({});
    expect(parseHash("")).toEqual({});
  });

  it("tells console state apart from plain in-page anchors", () => {
    for (const hash of ["", "#", "#task=t-1", "#repo=owner%2Frepo&q=x", "#state=active"]) expect(isStateHash(hash)).toBe(true);
    for (const hash of ["#main-content", "#diff-file-0", "#tasks", "#section=2"]) expect(isStateHash(hash)).toBe(false);
  });
});
