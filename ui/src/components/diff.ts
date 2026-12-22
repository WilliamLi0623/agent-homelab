export type DiffLineKind = "add" | "del" | "hunk" | "meta" | "ctx";

export interface DiffLine {
  kind: DiffLineKind;
  text: string;
}

export interface DiffFile {
  path: string;
  additions: number;
  deletions: number;
  lines: DiffLine[];
}

const ESCAPES: Record<string, number> = { a: 7, b: 8, t: 9, n: 10, v: 11, f: 12, r: 13 };

// Git writes a path with a quote, a backslash, a control character or (by
// default) any non-ASCII byte in C quotes, the bytes as octal: "\346\226\207".
function unquoteGitPath(token: string): string {
  const quoted = /^"((?:[^"\\]|\\.)*)"$/.exec(token);
  if (!quoted) return token;
  const bytes: number[] = [];
  for (const [part, escape] of quoted[1].matchAll(/\\([0-7]{3}|.)|[^\\]+/g)) {
    if (escape === undefined) bytes.push(...new TextEncoder().encode(part));
    else if (escape.length === 3) bytes.push(parseInt(escape, 8) & 0xff);
    else bytes.push(ESCAPES[escape] ?? escape.charCodeAt(0));
  }
  return new TextDecoder().decode(new Uint8Array(bytes));
}

function withoutSide(path: string): string {
  return path.replace(/^[ab]\//, "");
}

function parseDiffGitPath(headerLine: string): string {
  const rest = headerLine.slice("diff --git ".length).trim();
  // Each side is quoted on its own, so either one may be plain.
  const quotedNew = /"(?:[^"\\]|\\.)*"$/.exec(rest);
  if (quotedNew) return withoutSide(unquoteGitPath(quotedNew[0]));
  const plainNew = /^"(?:[^"\\]|\\.)*" (.+)$/.exec(rest);
  if (plainNew) return withoutSide(plainNew[1]);
  // Without a rename both sides are the same path, which may contain " b/".
  const middle = (rest.length - 1) / 2;
  if (rest[middle] === " " && withoutSide(rest.slice(0, middle)) === withoutSide(rest.slice(middle + 1))) return withoutSide(rest.slice(middle + 1));
  const bPrefix = rest.indexOf(" b/");
  if (bPrefix >= 0) return rest.slice(bPrefix + 3).trim();
  const parts = rest.split(/\s+/);
  return withoutSide(parts[parts.length - 1] ?? rest);
}

function classifyDiffLine(line: string, inHunk: boolean): DiffLineKind {
  if (line.startsWith("@@")) return "hunk";
  // Inside a hunk the first character decides alone: a deleted "-- comment"
  // reads "--- comment" and is not a file header.
  if (inHunk) return line.startsWith("+") ? "add" : line.startsWith("-") ? "del" : line.startsWith("\\") ? "meta" : "ctx";
  if (
    line.startsWith("+++") ||
    line.startsWith("---") ||
    line.startsWith("index ") ||
    line.startsWith("new file ") ||
    line.startsWith("deleted file ") ||
    line.startsWith("rename ") ||
    line.startsWith("similarity ") ||
    line.startsWith("old mode ") ||
    line.startsWith("new mode ") ||
    /^Binary files /.test(line) ||
    line.startsWith("GIT binary patch")
  ) {
    return "meta";
  }
  if (line.startsWith("+")) return "add";
  if (line.startsWith("-")) return "del";
  return "ctx";
}

export function parseUnifiedDiff(text: string): DiffFile[] {
  if (!text) return [];
  const rawLines = text.split(/\r?\n/);
  const files: DiffFile[] = [];
  let current: DiffFile | undefined;
  let inHunk = false;

  for (let i = 0; i < rawLines.length; i++) {
    const line = rawLines[i];
    if (i === rawLines.length - 1 && line === "") continue;
    if (line.startsWith("diff --git ")) {
      inHunk = false;
      current = {
        path: parseDiffGitPath(line),
        additions: 0,
        deletions: 0,
        lines: [],
      };
      files.push(current);
      continue;
    }
    if (!current) {
      if (line.startsWith("--- ") || line.startsWith("+++ ")) {
        current = {
          path: withoutSide(unquoteGitPath(line.slice(4).trim())) || "patch",
          additions: 0,
          deletions: 0,
          lines: [],
        };
        files.push(current);
      } else {
        continue;
      }
    }
    if (!inHunk && line.startsWith("+++ ")) {
      const candidate = unquoteGitPath(line.slice("+++ ".length).trim());
      if (candidate.length > 2 && candidate.startsWith("b/")) current.path = candidate.slice(2);
    } else if (!inHunk && line.startsWith("rename to ")) {
      const candidate = unquoteGitPath(line.slice("rename to ".length).trim());
      if (candidate) current.path = candidate;
    }
    const kind = classifyDiffLine(line, inHunk);
    if (kind === "hunk") inHunk = true;
    if (kind === "add") current.additions += 1;
    if (kind === "del") current.deletions += 1;
    current.lines.push({ kind, text: line });
  }
  return files;
}
