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

function parseDiffGitPath(headerLine: string): string {
  const rest = headerLine.slice("diff --git ".length).trim();
  const bPrefix = rest.indexOf(" b/");
  if (bPrefix >= 0) return rest.slice(bPrefix + 3).trim();
  const parts = rest.split(/\s+/);
  const last = parts[parts.length - 1] ?? rest;
  return last.replace(/^[ab]\//, "");
}

function classifyDiffLine(line: string): DiffLineKind {
  if (line.startsWith("@@")) return "hunk";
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
    line.startsWith("GIT binary patch") ||
    /^\\ No newline/.test(line)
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

  for (let i = 0; i < rawLines.length; i++) {
    const line = rawLines[i];
    if (i === rawLines.length - 1 && line === "") continue;
    if (line.startsWith("diff --git ")) {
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
          path: line.slice(4).replace(/^[ab]\//, "").trim() || "patch",
          additions: 0,
          deletions: 0,
          lines: [],
        };
        files.push(current);
      } else {
        continue;
      }
    }
    if (line.startsWith("+++ b/") && !current.lines.some((entry) => entry.kind === "hunk")) {
      const candidate = line.slice("+++ b/".length).trim();
      if (candidate && candidate !== "/dev/null") current.path = candidate;
    } else if (line.startsWith("rename to ")) {
      const candidate = line.slice("rename to ".length).trim();
      if (candidate) current.path = candidate;
    }
    const kind = classifyDiffLine(line);
    if (kind === "add") current.additions += 1;
    if (kind === "del") current.deletions += 1;
    current.lines.push({ kind, text: line });
  }
  return files;
}
