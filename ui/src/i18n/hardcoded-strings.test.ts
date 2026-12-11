// A pragmatic lint, run by `npm test`: user-visible text in ui/src must come
// from the message catalogues. It parses every .ts/.tsx file (catalogues and
// tests excluded) with Vite's parser (oxc, ESTree with JSX) and reports
//   - JSX text with a word in it,
//   - a literal in a user-visible JSX attribute (aria-label, title, alt,
//     placeholder, ...) with a word in it,
//   - any string literal, of any length, that reaches JSX children or a
//     visible attribute directly or through a conditional (`a ? "x" : "y"`)
//     or logical (`a && "x"`, `a ?? "x"`) expression,
//   - any other string literal that reads like an English sentence or label:
//     two or more words and a capitalised word or sentence punctuation.
// Identifiers, codes, class names and URLs do not match. A deliberate
// exception goes in ALLOWED with the reason.
import { parseAst } from "vite";
import { describe, expect, it } from "vitest";

const sources = import.meta.glob(["../**/*.ts", "../**/*.tsx"], { query: "?raw", import: "default", eager: true }) as Record<string, string>;

// Catalogues (and the native language names) hold the text; tests hold fixtures.
const EXCLUDED = /(?:\.test\.tsx?|\.d\.ts|\/test\/harness\.ts|^\.\/(?:en|zh-CN|zh-TW|ja|ko|locales)\.ts)$/;

const ALLOWED = new Set([
  // Identifiers: provider · model · reasoning effort of a published route.
  "OpenAI · gpt-6-luna · high",
  "Spark · muse-spark-1.3-contributor · xhigh",
  // An example path in a path field, not prose.
  "C:\\\\src\\\\project",
  // Product name shown as the author of assistant messages.
  "Codex",
]);

const VISIBLE_ATTRIBUTES = new Set(["aria-label", "aria-description", "aria-placeholder", "aria-roledescription", "aria-valuetext", "title", "alt", "placeholder", "label"]);
const word = /[A-Za-z]{2,}/;

function looksLikeSentence(text: string): boolean {
  const words = text.trim().split(/\s+/).filter((part) => /[A-Za-z]{2,}/.test(part));
  if (words.length < 2) return false;
  return words.some((part) => /^[A-Z][a-z]/.test(part)) || /[.!?…:]\s*$/.test(text.trim());
}

interface Finding { file: string; line: number; text: string }
type AstNode = { type: string; start: number; [field: string]: unknown };

const isNode = (value: unknown): value is AstNode => typeof value === "object" && value !== null && typeof (value as { type?: unknown }).type === "string";
// Type positions hold no user-visible text.
const SKIPPED = new Set(["ImportDeclaration", "ExportAllDeclaration", "TSTypeAnnotation", "TSTypeAliasDeclaration", "TSInterfaceDeclaration", "TSLiteralType", "TSTypeParameterInstantiation", "TSTypeParameterDeclaration"]);

function attributeLiteral(value: unknown): { node: AstNode; text: string } | undefined {
  if (!isNode(value)) return undefined;
  if (value.type === "Literal" && typeof value.value === "string") return { node: value, text: value.value };
  if (value.type === "JSXExpressionContainer") return attributeLiteral(value.expression);
  if (value.type === "TemplateLiteral" && Array.isArray(value.expressions) && value.expressions.length === 0) {
    const [quasi] = value.quasis as { value: { cooked: string } }[];
    return { node: value, text: quasi.value.cooked };
  }
  return undefined;
}

// Literals that a JSX expression renders: the expression itself, both
// branches of a conditional, and the value side of a logical expression.
function renderedLiterals(expression: unknown): { node: AstNode; text: string }[] {
  if (!isNode(expression)) return [];
  if (expression.type === "Literal" && typeof expression.value === "string") return [{ node: expression, text: expression.value }];
  if (expression.type === "TemplateLiteral") {
    return (expression.quasis as AstNode[]).map((quasi) => ({ node: quasi, text: (quasi.value as { cooked?: string }).cooked ?? "" }));
  }
  if (expression.type === "ConditionalExpression") return [...renderedLiterals(expression.consequent), ...renderedLiterals(expression.alternate)];
  if (expression.type === "LogicalExpression") return [...(expression.operator === "&&" ? [] : renderedLiterals(expression.left)), ...renderedLiterals(expression.right)];
  if (expression.type === "ParenthesizedExpression" || expression.type === "TSAsExpression") return renderedLiterals(expression.expression);
  return [];
}

export function findHardcodedStrings(file: string, source: string): Finding[] {
  const program = parseAst(source, { lang: file.endsWith(".tsx") ? "tsx" : "ts" }, file) as unknown as AstNode;
  const lineOf = (offset: number) => source.slice(0, offset).split("\n").length;
  const findings: Finding[] = [];
  const reported = new Set<AstNode>();
  const report = (node: AstNode, text: string) => {
    if (ALLOWED.has(text.trim()) || reported.has(node)) return;
    reported.add(node);
    findings.push({ file, line: lineOf(node.start), text: text.trim() });
  };
  const visit = (node: AstNode, parent?: AstNode) => {
    if (SKIPPED.has(node.type)) return;
    if (node.type === "JSXText") {
      if (word.test(String(node.value))) report(node, String(node.value));
      return;
    }
    if (node.type === "JSXExpressionContainer" && parent && (parent.type === "JSXElement" || parent.type === "JSXFragment")) {
      for (const literal of renderedLiterals(node.expression)) {
        if (word.test(literal.text)) report(literal.node, literal.text);
      }
    }
    if (node.type === "JSXAttribute") {
      const name = isNode(node.name) && typeof node.name.name === "string" ? node.name.name : "";
      if (VISIBLE_ATTRIBUTES.has(name)) {
        const value = isNode(node.value) && node.value.type === "JSXExpressionContainer" ? node.value.expression : node.value;
        const literals = attributeLiteral(node.value) ? [attributeLiteral(node.value)!] : renderedLiterals(value);
        const visible = literals.filter((literal) => word.test(literal.text));
        for (const literal of visible) report(literal.node, literal.text);
        if (visible.length) return;
      }
    }
    if (node.type === "Literal" && typeof node.value === "string") {
      // Object keys are code, not text; so is a module specifier.
      const isKey = parent && parent.type === "Property" && parent.key === node;
      const isSource = parent && "source" in parent && parent.source === node;
      if (!isKey && !isSource && looksLikeSentence(node.value)) report(node, node.value);
      return;
    }
    if (node.type === "TemplateElement") {
      const cooked = (node.value as { cooked?: string }).cooked ?? "";
      if (looksLikeSentence(cooked)) report(node, cooked);
      return;
    }
    for (const value of Object.values(node)) {
      if (Array.isArray(value)) {
        for (const item of value) if (isNode(item)) visit(item, node);
      } else if (isNode(value)) {
        visit(value, node);
      }
    }
  };
  visit(program);
  return findings;
}

describe("no hard-coded user-visible text", () => {
  it("finds the sources it is meant to scan", () => {
    const scanned = Object.keys(sources).filter((file) => !EXCLUDED.test(file));
    expect(scanned).toEqual(expect.arrayContaining(["../App.tsx", "../codex/App.tsx", "../components/TaskDetail.tsx", "../api/controller.ts", "../codex/api.ts", "../codex/StatusSummary.tsx"]));
  });

  it("flags English in JSX text, visible attributes and sentence literals", () => {
    const sample = `
      const a = <p>Loading tasks</p>;
      const b = <button aria-label="Close">x</button>;
      const c = <input placeholder={"Search here"} />;
      throw new Error("The request failed.");
      const d = { label: "Turn started" };
      const ok = <div className="button button-primary" title={t("x.y")}>{t("a.b")}</div>;
      const e = <span>{"Cancel"}</span>;
      const f = <span>{live ? "Live" : "Connecting"}</span>;
      const g = <span>{busy && "Wait"}{name ?? "Anonymous"}</span>;
      const h = <button title={open ? "Hide" : t("k.v")}>{label}</button>;
      const i = <span className={on ? "is-on" : "is-off"}>{on ? t("a.on") : null}</span>;
      const code = "setup_failed";
      const url = \`/ui/api/tasks/\${id}\`;
    `;
    expect(findHardcodedStrings("sample.tsx", sample).map((finding) => finding.text)).toEqual(["Loading tasks", "Close", "Search here", "The request failed.", "Turn started", "Cancel", "Live", "Connecting", "Wait", "Anonymous", "Hide"]);
  });

  it("finds none in ui/src", () => {
    const findings = Object.entries(sources)
      .filter(([file]) => !EXCLUDED.test(file))
      .flatMap(([file, source]) => findHardcodedStrings(file, source));
    expect(findings.map(({ file, line, text }) => `${file}:${line}: ${text}`)).toEqual([]);
  });
});
