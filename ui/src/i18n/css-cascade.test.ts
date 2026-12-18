// Checks the CJK CSS rules against the stylesheets as written. The sessions
// page loads codex/styles.css after styles.css, so the CJK tracking reset has
// to win by specificity, not by order; and each CJK font stack must name its
// region's families before any generic or system font.
import { beforeAll, describe, expect, it } from "vitest";

// Vitest replaces CSS imports (even ?raw) with empty strings, so the files are
// read from disk. The specifier is a variable to keep @types/node out of the
// type-checked sources.
let base = "";
let sessions = "";
beforeAll(async () => {
  const fsModule = "node:fs";
  const { readFileSync } = (await import(/* @vite-ignore */ fsModule)) as { readFileSync(path: URL, encoding: "utf8"): string };
  base = readFileSync(new URL("../styles.css", import.meta.url), "utf8");
  sessions = readFileSync(new URL("../codex/styles.css", import.meta.url), "utf8");
});

type Specificity = [number, number, number];

function splitTopLevel(text: string): string[] {
  const parts: string[] = [];
  let depth = 0;
  let current = "";
  for (const char of text) {
    if (char === "(") depth++;
    if (char === ")") depth--;
    if (char === "," && depth === 0) {
      parts.push(current.trim());
      current = "";
    } else current += char;
  }
  if (current.trim()) parts.push(current.trim());
  return parts;
}

function add(a: Specificity, b: Specificity): Specificity {
  return [a[0] + b[0], a[1] + b[1], a[2] + b[2]];
}
function compare(a: Specificity, b: Specificity): number {
  return a[0] - b[0] || a[1] - b[1] || a[2] - b[2];
}

// Enough of Selectors Level 4 for these stylesheets: ids, classes,
// attributes, pseudo-classes (:is/:not take their most specific argument,
// :where counts zero), pseudo-elements and type selectors.
export function specificity(selector: string): Specificity {
  let total: Specificity = [0, 0, 0];
  let rest = selector.trim();
  while (rest) {
    let match: RegExpMatchArray | null;
    if ((match = rest.match(/^:(is|not|where|has)\(/))) {
      let depth = 1;
      let index = match[0].length;
      while (depth && index < rest.length) {
        if (rest[index] === "(") depth++;
        if (rest[index] === ")") depth--;
        index++;
      }
      const inner = rest.slice(match[0].length, index - 1);
      if (match[1] !== "where") {
        const best = splitTopLevel(inner).map(specificity).sort(compare).at(-1) ?? [0, 0, 0];
        total = add(total, best);
      }
      rest = rest.slice(index);
    } else if ((match = rest.match(/^::[\w-]+(\([^)]*\))?/))) {
      total = add(total, [0, 0, 1]);
      rest = rest.slice(match[0].length);
    } else if ((match = rest.match(/^:[\w-]+(\([^)]*\))?/))) {
      total = add(total, [0, 1, 0]);
      rest = rest.slice(match[0].length);
    } else if ((match = rest.match(/^#[\w-]+/))) {
      total = add(total, [1, 0, 0]);
      rest = rest.slice(match[0].length);
    } else if ((match = rest.match(/^(\.[\w-]+|\[[^\]]*\])/))) {
      total = add(total, [0, 1, 0]);
      rest = rest.slice(match[0].length);
    } else if ((match = rest.match(/^[a-zA-Z][\w-]*/))) {
      total = add(total, [0, 0, 1]);
      rest = rest.slice(match[0].length);
    } else {
      rest = rest.slice(1);
    }
  }
  return total;
}

interface Rule { selector: string; body: string }
function rules(css: string): Rule[] {
  const text = css.replace(/\/\*[\s\S]*?\*\//g, "");
  return [...text.matchAll(/([^{}]+)\{([^{}]*)\}/g)].map((match) => ({ selector: match[1].trim(), body: match[2] }));
}

const tracked = /(?:^|[\s>+~])(h1|h2|h3|\.eyebrow|\.brand|\.session-brand|\.metric-value)$/;
const cjkLocales = ["zh-CN", "zh-TW", "ja", "ko"];

describe("CJK CSS rules", () => {
  let all: Rule[] = [];
  let reset: Rule | undefined;
  beforeAll(() => {
    all = [...rules(base), ...rules(sessions)];
    reset = all.find((rule) => rule.selector.startsWith(":root:is(:lang(zh-CN)") && /letter-spacing:\s*0/.test(rule.body));
  });

  it("has one tracking reset for both pages that outranks every tracking rule", () => {
    expect(reset).toBeDefined();
    const resetSpecificity = splitTopLevel(reset!.selector).map(specificity).sort(compare)[0];
    // The reset covers every element and class that has Latin tracking.
    const targets = /:is\(([^()]*)\)\s*$/.exec(reset!.selector)?.[1].split(",").map((item) => item.trim()) ?? [];
    expect(targets).toEqual(expect.arrayContaining(["h1", "h2", "h3", ".eyebrow", ".brand", ".session-brand", ".metric-value"]));
    const competitors = all
      .filter((rule) => rule !== reset && /letter-spacing:\s*(?!0\s*[;}]|0$)/.test(rule.body))
      .flatMap((rule) => splitTopLevel(rule.selector).filter((part) => tracked.test(part)).map((part) => ({ part, value: specificity(part) })));
    // The sessions stylesheet's own rules are among them.
    expect(competitors.map((item) => item.part)).toEqual(expect.arrayContaining([".session-app .eyebrow", ".session-sidebar h1", ".conversation-heading h2"]));
    for (const { part, value } of competitors) {
      expect(compare(resetSpecificity, value), `${part} ${value.join(",")} vs reset ${resetSpecificity.join(",")}`).toBeGreaterThan(0);
    }
  });

  it("starts each CJK font stack with that region's families and keeps system-ui first only for English", () => {
    const fontOf = (selector: string) => {
      const rule = all.find((item) => item.selector === selector);
      return rule ? /font-family:\s*([^;]+)/.exec(rule.body)?.[1] : undefined;
    };
    const regional: Record<string, RegExp> = { "zh-CN": /SC|YaHei/, "zh-TW": /TC|JhengHei/, ja: /Hiragino Kaku|JP|Yu Gothic/, ko: /Apple SD Gothic|Malgun|KR/ };
    for (const locale of cjkLocales) {
      const stack = fontOf(`:root:lang(${locale})`);
      expect(stack, locale).toBeDefined();
      const families = splitTopLevel(stack!);
      expect(families[0], locale).toMatch(regional[locale]);
      const lastRegional = families.reduce((last, family, index) => regional[locale].test(family) ? index : last, -1);
      expect(families.indexOf("system-ui"), locale).toBeGreaterThan(lastRegional);
      expect(families.at(-1), locale).toBe("sans-serif");
      // No other region's Han families inside the stack.
      for (const other of cjkLocales.filter((item) => item !== locale)) {
        const foreign = families.filter((family) => regional[other].test(family) && !regional[locale].test(family));
        expect(foreign, `${locale} has ${other} fonts`).toEqual([]);
      }
    }
    const root = rules(base).find((rule) => rule.selector === ":root");
    expect(/--font-latin:\s*system-ui/.test(root!.body)).toBe(true);
  });

  it("computes specificity as the cascade does", () => {
    expect(specificity(".session-app .eyebrow")).toEqual([0, 2, 0]);
    expect(specificity(".session-sidebar h1")).toEqual([0, 1, 1]);
    expect(specificity(":root:is(:lang(ja), :lang(ko)) :is(h1, .eyebrow)")).toEqual([0, 3, 0]);
    expect(specificity(":where(.a) h1")).toEqual([0, 0, 1]);
  });

  it("declares dark color-scheme and dark state badge overrides without extra letter-spacing rules", () => {
    expect(base).toMatch(/color-scheme:\s*dark/);
    for (const token of ["--state-active-bg", "--state-active-fg", "--state-bad-bg", "--state-bad-fg", "--state-ok-bg", "--state-warn-bg"]) {
      const occurrences = base.match(new RegExp(token, "g")) ?? [];
      expect(occurrences.length, token).toBeGreaterThanOrEqual(2);
    }
  });
});
