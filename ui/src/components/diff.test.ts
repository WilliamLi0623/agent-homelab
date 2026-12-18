import { describe, expect, it } from "vitest";
import { parseUnifiedDiff } from "./diff";

describe("unified diff parser", () => {
  it("parses multi-file diffs with adds, deletes, renames, binary notices, and no-newline markers", () => {
    const sample = [
      "diff --git a/src/a.ts b/src/a.ts",
      "index 1111111..2222222 100644",
      "--- a/src/a.ts",
      "+++ b/src/a.ts",
      "@@ -1,3 +1,3 @@",
      " keep",
      "-oldLine",
      "+newLine",
      "\\ No newline at end of file",
      "diff --git a/old.txt b/new.txt",
      "similarity index 90%",
      "rename from old.txt",
      "rename to new.txt",
      "diff --git a/icon.png b/icon.png",
      "new file mode 100644",
      "Binary files /dev/null and b/icon.png differ",
      "",
    ].join("\n");

    const files = parseUnifiedDiff(sample);
    expect(files).toHaveLength(3);
    expect(files[0].path).toBe("src/a.ts");
    expect(files[0].additions).toBe(1);
    expect(files[0].deletions).toBe(1);
    expect(files[0].lines.some((line) => line.kind === "meta" && line.text.startsWith("---"))).toBe(true);
    expect(files[0].lines.some((line) => line.kind === "meta" && line.text.startsWith("+++"))).toBe(true);
    expect(files[0].lines.some((line) => line.kind === "meta" && line.text.includes("No newline"))).toBe(true);
    expect(files[1].path).toBe("new.txt");
    expect(files[2].path).toBe("icon.png");
    expect(files[2].lines.some((line) => line.kind === "meta" && line.text.includes("Binary files"))).toBe(true);
  });

  it("handles empty and truncated mid-line diffs cleanly", () => {
    expect(parseUnifiedDiff("")).toEqual([]);
    const truncated = "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n+partial";
    const files = parseUnifiedDiff(truncated);
    expect(files).toHaveLength(1);
    expect(files[0].additions).toBe(1);
    expect(files[0].deletions).toBe(0);
  });
});
