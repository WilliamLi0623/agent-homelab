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

  it("classifies by the first character only inside a hunk", () => {
    const [sql, next] = parseUnifiedDiff([
      "diff --git a/drop.sql b/drop.sql",
      "--- a/drop.sql",
      "+++ b/drop.sql",
      "@@ -1,5 +1,4 @@ section",
      " index of guards",
      "--- drop guard",
      "-- old",
      "+++ counter",
      "+rename to other.sql",
      "\\ No newline at end of file",
      "@@ -20 +19 @@",
      "-+++ b/not-a-path.sql",
      "diff --git a/next.sql b/next.sql",
      "--- a/next.sql",
      "+++ b/next.sql",
      "@@ -1 +1 @@",
      "+x",
    ].join("\n"));
    expect(sql.path).toBe("drop.sql");
    expect(sql.lines.map((line) => line.kind)).toEqual(["meta", "meta", "hunk", "ctx", "del", "del", "add", "add", "meta", "hunk", "del"]);
    expect([sql.additions, sql.deletions]).toEqual([2, 3]);
    // "diff --git" ends the hunk, so the next headers are headers again.
    expect(next.path).toBe("next.sql");
    expect(next.lines.map((line) => line.kind)).toEqual(["meta", "meta", "hunk", "add"]);
    expect([next.additions, next.deletions]).toEqual([1, 0]);
  });

  it.each([
    ["octal bytes as UTF-8", String.raw`"a/docs/\346\226\207\346\241\243.md" "b/docs/\346\226\207\346\241\243.md"`, "docs/文档.md"],
    ["quotes, backslashes, tabs and newlines", String.raw`"a/q\"b\\c\td\ne" "b/q\"b\\c\td\ne"`, 'q"b\\c\td\ne'],
    ["unescaped CJK beside an escape", String.raw`"a/文\"档" "b/文\"档"`, '文"档'],
    ["a quoted old path only", String.raw`"a/\346\226\207" b/plain.md`, "plain.md"],
    ["a quoted new path only", String.raw`a/plain.md "b/\346\226\207"`, "文"],
    ["a path that contains ' b/'", "a/x b/y.bin b/x b/y.bin", "x b/y.bin"],
  ])("reads the path of a header with %s", (_name, header, path) => {
    // A mode change has no ---/+++ lines: the first line is the only source.
    expect(parseUnifiedDiff(`diff --git ${header}\nold mode 100644\nnew mode 100755\n`)[0].path).toBe(path);
  });

  it("decodes quoted paths in +++ and rename lines and keeps the path of a deleted file", () => {
    const quoted = String.raw`\346\226\207.md`;
    const files = parseUnifiedDiff([
      `diff --git "a/${quoted}" "b/${quoted}"`, `--- "a/${quoted}"`, `+++ "b/${quoted}"`, "@@ -1 +1 @@", "+x",
      `diff --git a/old.md "b/${quoted}"`, "similarity index 100%", "rename from old.md", `rename to "${quoted}"`,
      "diff --git a/gone.md b/gone.md", "deleted file mode 100644", "--- a/gone.md", "+++ /dev/null", "@@ -1 +0,0 @@", "-x",
    ].join("\n"));
    expect(files.map((file) => file.path)).toEqual(["文.md", "文.md", "gone.md"]);
  });
});
