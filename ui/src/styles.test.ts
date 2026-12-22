// The visual rules that a reader cannot check by eye: every contrast ratio of
// the token table, recomputed in both schemes from the stylesheet as written,
// and the conventions that keep the two pages one system.
import { beforeAll, describe, expect, it } from "vitest";

// Vitest replaces CSS imports with empty strings, so the files are read from
// disk. The specifier is a variable to keep @types/node out of the sources.
const sheets: Record<string, string> = {};
beforeAll(async () => {
  const fsModule = "node:fs";
  const { readFileSync, readdirSync } = (await import(/* @vite-ignore */ fsModule)) as {
    readFileSync(path: URL, encoding: "utf8"): string;
    readdirSync(path: URL, options: { recursive: true }): string[];
  };
  const root = new URL("./", import.meta.url);
  for (const name of readdirSync(root, { recursive: true })) {
    if (name.endsWith(".css")) sheets[name.replaceAll("\\", "/")] = readFileSync(new URL(name.replaceAll("\\", "/"), root), "utf8").replace(/\/\*[\s\S]*?\*\//g, "").replace(/\r\n/g, "\n");
  }
});

type Scheme = "light" | "dark";
const schemes: Scheme[] = ["light", "dark"];

const LIGHT_BLOCK = /^\s*:root \{([^{}]*)\}/;
const DARK_BLOCK = /@media \(prefers-color-scheme: dark\) \{\s*:root \{([^{}]*)\}\s*\}/g;

function tokens(scheme: Scheme): Map<string, string> {
  const base = sheets["styles.css"];
  const body = scheme === "light" ? LIGHT_BLOCK.exec(base)?.[1] : [...base.matchAll(DARK_BLOCK)][0]?.[1];
  return new Map([...(body ?? "").matchAll(/(--[\w-]+):\s*(#[0-9a-f]{6});/g)].map((match) => [match[1], match[2]]));
}

function luminance(hex: string): number {
  const [r, g, b] = [1, 3, 5].map((start) => parseInt(hex.slice(start, start + 2), 16) / 255).map((value) => (value <= 0.04045 ? value / 12.92 : ((value + 0.055) / 1.055) ** 2.4));
  return 0.2126 * r + 0.7152 * g + 0.0722 * b;
}

function contrast(a: string, b: string): number {
  const [light, dark] = [luminance(a), luminance(b)].sort((x, y) => y - x);
  return (light + 0.05) / (dark + 0.05);
}

// [foreground, background, light, dark, needed]: the ratios are the design's
// published figures, rounded down to two decimals.
type Pair = [fg: string, bg: string, light: number, dark: number, needs: number];
const SURFACES = ["--page", "--surface", "--well", "--selected", "--field"];
const surfaceRows: [string, number, [number, number][]][] = [
  ["--ink", 4.5, [[13.91, 13.85], [14.91, 12.65], [12.91, 11.26], [12.89, 9.56], [15.56, 13.31]]],
  ["--muted", 4.5, [[6.03, 8.13], [6.46, 7.42], [5.59, 6.61], [5.59, 5.61], [6.74, 7.81]]],
  ["--accent-dark", 4.5, [[6.71, 10.4], [7.19, 9.49], [6.23, 8.45], [6.22, 7.17], [7.51, 9.99]]],
  ["--danger", 4.5, [[5.81, 8.57], [6.23, 7.82], [5.39, 6.97], [5.38, 5.91], [6.5, 8.23]]],
  ["--accent", 3, [[4.89, 8.32], [5.24, 7.6], [4.54, 6.76], [4.53, 5.74], [5.47, 7.99]]],
  ["--edge", 3, [[3.8, 4.93], [4.08, 4.5], [3.53, 4], [3.52, 3.4], [4.26, 4.73]]],
];
const TONES = ["active", "ok", "bad", "warn", "unknown", "pending"];
const toneRows: Record<string, [number, number][]> = {
  active: [[6.29, 7.55], [13.03, 10.06], [6.29, 7.55], [3.56, 3.58]],
  ok: [[6.9, 7.46], [13.15, 10.84], [6.34, 8.14], [3.59, 3.85]],
  bad: [[6.52, 7.2], [12.59, 11.64], [6.08, 8.74], [3.44, 4.14]],
  warn: [[6.26, 8.5], [13.45, 10.46], [6.49, 7.85], [3.68, 3.72]],
  unknown: [[6.97, 7.53], [12.56, 11.03], [6.06, 8.27], [3.43, 3.92]],
  pending: [[6.43, 7.47], [12.57, 10.12], [6.07, 7.59], [3.44, 3.6]],
};
const pairs: Pair[] = [
  ...surfaceRows.flatMap(([fg, needs, values]) => values.map(([light, dark], index): Pair => [fg, SURFACES[index], light, dark, needs])),
  ...TONES.flatMap((tone) => ([[`--state-${tone}-fg`, 4.5], ["--ink", 4.5], ["--accent-dark", 4.5], ["--edge", 3]] as const).map(([fg, needs], index): Pair => [fg, `--state-${tone}-bg`, ...toneRows[tone][index], needs])),
  ["--on-accent", "--accent", 5.47, 8.21, 4.5],
  ["--on-accent", "--accent-dark", 7.51, 10.26, 4.5],
  ["--on-danger", "--danger", 6.5, 8.9, 4.5],
  ["--diff-add-fg", "--diff-add-bg", 7.45, 9, 4.5],
  ["--diff-del-fg", "--diff-del-bg", 6.9, 7.63, 4.5],
  ["--diff-hunk-fg", "--diff-hunk-bg", 7.32, 7.57, 4.5],
  ["--diff-add-fg", "--well", 7, 8.98, 4.5],
  ["--diff-del-fg", "--well", 6.77, 7.07, 4.5],
];

describe("colour tokens", () => {
  it("computes contrast as WCAG 2 does", () => {
    expect(contrast("#000000", "#ffffff")).toBeCloseTo(21, 5);
    expect(contrast("#777777", "#ffffff")).toBeCloseTo(4.478, 2);
  });

  it("defines the same tokens once per scheme", () => {
    expect([...sheets["styles.css"].matchAll(DARK_BLOCK)]).toHaveLength(1);
    expect(tokens("light").size).toBeGreaterThan(30);
    expect([...tokens("dark").keys()].sort()).toEqual([...tokens("light").keys()].sort());
  });

  it.each(schemes)("%s: every pair in use has the published contrast and passes its minimum", (scheme) => {
    const values = tokens(scheme);
    const wrong: string[] = [];
    for (const [fg, bg, light, dark, needs] of pairs) {
      const ratio = contrast(values.get(fg)!, values.get(bg)!);
      const published = scheme === "light" ? light : dark;
      if (ratio < needs || Math.abs(Math.floor(ratio * 100 + 1e-6) / 100 - published) > 0.001) wrong.push(`${fg} on ${bg}: ${ratio.toFixed(3)}, published ${published}, needs ${needs}`);
    }
    expect(wrong).toEqual([]);
  });

  it.each(schemes)("%s: every state foreground is readable on every plain background", (scheme) => {
    const values = tokens(scheme);
    for (const tone of TONES) for (const bg of SURFACES) {
      expect(contrast(values.get(`--state-${tone}-fg`)!, values.get(bg)!), `${tone} on ${bg}`).toBeGreaterThanOrEqual(5.91);
    }
  });

  it("gives unknown and pending their own colours and a dashed border", () => {
    for (const scheme of schemes) {
      const values = tokens(scheme);
      expect(new Set(TONES.map((tone) => values.get(`--state-${tone}-bg`))).size).toBe(TONES.length);
      expect(new Set(TONES.map((tone) => values.get(`--state-${tone}-fg`))).size).toBe(TONES.length);
    }
    expect(sheets["styles.css"]).toMatch(/\[data-tone="unknown"\], \[data-tone="pending"\] \{ --tone-border: dashed; \}/);
  });
});

interface Declaration { sheet: string; property: string; value: string }
function declarations(sheet: string): Declaration[] {
  let css = sheets[sheet];
  if (sheet === "styles.css") css = css.replace(LIGHT_BLOCK, "").replace(DARK_BLOCK, "");
  return [...css.matchAll(/([\w-]+)\s*:\s*([^;{}]+)(?=[;}])/g)].map((match) => ({ sheet, property: match[1], value: match[2].trim() }));
}
const show = ({ sheet, property, value }: Declaration) => `${sheet}: ${property}: ${value}`;

describe("stylesheet conventions", () => {
  let all: Declaration[] = [];
  beforeAll(() => {
    all = Object.keys(sheets).flatMap(declarations);
  });
  const offenders = (test: (item: Declaration) => boolean) => all.filter(test).map(show);

  it("reads the stylesheets it is meant to check", () => {
    expect(Object.keys(sheets)).toEqual(expect.arrayContaining(["styles.css", "console.css", "components/detail.css", "components/diff.css", "codex/styles.css"]));
    expect(all.length).toBeGreaterThan(100);
  });

  it("uses colour literals only in the token blocks", () => {
    expect(offenders(({ value }) => /#[0-9a-f]{3,8}\b|\b(?:rgba?|hsla?|hwb|lab|lch|oklab|oklch|color)\(|\b(?:white|black|gr[ae]y|red|green|blue|yellow|orange|purple)\b/i.test(value))).toEqual([]);
  });

  it("uses only tokens that exist", () => {
    const base = sheets["styles.css"];
    const missing = Object.entries(sheets).flatMap(([sheet, css]) => [...css.matchAll(/var\((--[\w-]+)/g)].map((match) => match[1]).filter((name) => !base.includes(`${name}:`) && !css.includes(`${name}:`)).map((name) => `${sheet}: ${name}`));
    expect(missing).toEqual([]);
  });

  it("lets a chip take only its own tone, never that of a container", () => {
    const css = sheets["styles.css"];
    expect(/\n\.chip \{([^}]*)\}/.exec(css)?.[1]).not.toContain("--tone");
    expect(/\n\.chip:where\(\[data-tone\]\) \{([^}]*)\}/.exec(css)?.[1]).toContain("var(--tone-fg)");
  });

  // Otherwise the look of the class would depend on the order of the imports.
  it("marks a pressed chip by its shape as well, not by colour alone", () => {
    expect(sheets["styles.css"]).toMatch(/\n\.chip\[aria-pressed="true"\] \{[^}]*box-shadow: inset 0 0 0 2px var\(--accent-dark\);/);
  });

  it("styles a class of the console in one of its stylesheets only", () => {
    const owners = new Map<string, string[]>();
    for (const sheet of ["console.css", "components/detail.css", "components/diff.css"]) {
      const selectors = [...sheets[sheet].matchAll(/([^{};]+)\{/g)].flatMap((match) => match[1].split(",")).map((selector) => selector.trim());
      for (const name of new Set(selectors.map((selector) => /^\.([\w-]+)$/.exec(selector)?.[1]))) if (name) owners.set(name, [...(owners.get(name) ?? []), sheet]);
    }
    expect([...owners].filter(([, found]) => found.length > 1)).toEqual([]);
    expect(owners.size).toBeGreaterThan(50);
  });

  it("never dims text with opacity", () => {
    expect(offenders(({ property, value }) => property === "opacity" && value !== "1")).toEqual([]);
  });

  it("never removes the focus outline and keeps the shared rule", () => {
    expect(offenders(({ property, value }) => /^outline(?:-style|-width)?$/.test(property) && /^(?:none|0\w*)\b/.test(value))).toEqual([]);
    expect(sheets["styles.css"]).toMatch(/\n:focus-visible \{ outline: 2px solid var\(--accent-dark\); outline-offset: 2px; \}/);
  });

  it("uses logical instead of left and right properties", () => {
    expect(offenders(({ property, value }) => /(?:^|-)(?:left|right)(?:-|$)/.test(property) || (/^(?:text-align|float|clear)$/.test(property) && /left|right/.test(value)))).toEqual([]);
  });

  it("declares letter-spacing only in the two files the CJK reset covers", () => {
    const tracked = Object.keys(sheets).filter((sheet) => /letter-spacing/.test(sheets[sheet]));
    expect(tracked.filter((sheet) => sheet !== "styles.css" && sheet !== "codex/styles.css")).toEqual([]);
  });

  it("stops motion for people who ask for it", () => {
    expect(sheets["styles.css"]).toMatch(/@media \(prefers-reduced-motion: reduce\) \{\s*:root \{[^}]*--motion: 0s;/);
    // Every transition takes its duration from the token that is reset there.
    expect(offenders(({ property, value }) => /^transition/.test(property) && value.split(",").some((part) => !part.includes("var(--motion)")))).toEqual([]);
    expect(offenders(({ property, value }) => (property === "animation" && value !== "none") || (property === "scroll-behavior" && value === "smooth"))).toEqual([]);
  });

  it("hides [hidden] whatever the layout says, with the only !important", () => {
    expect(sheets["styles.css"]).toMatch(/\n\[hidden\] \{ display: none !important; \}/);
    expect(offenders(({ value }) => value.includes("!important"))).toEqual(["styles.css: display: none !important"]);
  });
});
