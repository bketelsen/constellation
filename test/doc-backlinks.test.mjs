// Cross-links in both directions (AGENTS.md, "Cross-linking is mandatory"):
// each ADR, spec and schema guide that a design doc links must link that
// design doc back, and a design doc and its roadmap phase link each other.
import assert from "node:assert/strict";
import { after, test } from "node:test";
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, relative, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const repo = resolve(dirname(fileURLToPath(import.meta.url)), "..");
const temporary = [];

after(() => {
  for (const directory of temporary) rmSync(directory, { recursive: true, force: true });
});

// A link from docs/design/ to docs/adr/, docs/specs/ or schema/.
const TARGET_LINK = /\]\((\.\.\/(?:adr|specs|\.\.\/schema)\/[^)#\s]+\.md)(?:#[^)\s]*)?\)/g;

// True when text holds a complete Markdown link to <design>/<name>: the
// exact path, an optional fragment, an optional title, then ")".
export function linksDesign(text, name, design = "../design") {
  const path = `${design}/${name}`.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  return new RegExp(`\\]\\(${path}(?:#[^)\\s]*)?(?:\\s+"[^"]*")?\\)`).test(text);
}

// Returns { pairs, missing }: pairs is the number of links checked, missing
// lists each "design -> target" link with no back-link.
export function designBacklinks(root) {
  const designDir = join(root, "docs", "design");
  const result = { pairs: 0, missing: [] };
  if (!existsSync(designDir)) return result;
  for (const name of readdirSync(designDir).sort()) {
    if (!name.endsWith(".md") || name === "TEMPLATE.md") continue;
    const text = readFileSync(join(designDir, name), "utf8");
    const targets = new Set([...text.matchAll(TARGET_LINK)].map((m) => join(designDir, m[1])));
    for (const target of targets) {
      result.pairs++;
      const design = relative(dirname(target), designDir).replaceAll("\\", "/");
      const back = existsSync(target) && linksDesign(readFileSync(target, "utf8"), name, design);
      if (!back) result.missing.push(`docs/design/${name} -> ${relative(root, target).replaceAll("\\", "/")}`);
    }
  }
  return result;
}

test("every ADR, spec and schema guide that a design doc links links the design doc back", (t) => {
  const { pairs, missing } = designBacklinks(repo);
  t.diagnostic(`${pairs} links checked`);
  assert.deepEqual(missing, []);
});

// The design docs about the product and the repository itself. No phase builds them.
const WITHOUT_PHASE = ["TEMPLATE.md", "agent-ready-repository.md", "vision.md"];

// Lists each design doc that does not link a phase of docs/plans/roadmap.md, and
// each that the section of that phase does not link back.
export function roadmapGaps(root) {
  const roadmap = readFileSync(join(root, "docs", "plans", "roadmap.md"), "utf8");
  const gaps = [];
  for (const name of readdirSync(join(root, "docs", "design")).sort()) {
    if (!name.endsWith(".md") || WITHOUT_PHASE.includes(name)) continue;
    const text = readFileSync(join(root, "docs", "design", name), "utf8");
    const phase = /^- Built in: \[[^\]]+\]\(\.\.\/plans\/roadmap\.md#phase-(\d+)-[^)\s]*\)/m.exec(text)?.[1];
    if (!phase) {
      gaps.push(`docs/design/${name} links no phase`);
      continue;
    }
    const section = roadmap.split(/^(?=## )/m).find((part) => part.startsWith(`## Phase ${phase} `)) ?? "";
    if (!linksDesign(section, name)) gaps.push(`phase ${phase} does not link docs/design/${name}`);
  }
  return gaps;
}

test("every design doc and its roadmap phase link each other", () => {
  assert.deepEqual(roadmapGaps(repo), []);
});

test("a design doc without a phase and a phase without its design doc are reported", () => {
  const root = mkdtempSync(join(tmpdir(), "agentic-template-backlinks-"));
  temporary.push(root);
  for (const directory of ["docs/design", "docs/plans"]) mkdirSync(join(root, directory), { recursive: true });
  const link = (phase) => `- Built in: [roadmap](../plans/roadmap.md#phase-${phase}--x)\n`;
  writeFileSync(join(root, "docs/plans/roadmap.md"), "## Phase 1 — x\n\n[a](../design/a.md)\n\n## Phase 2 — x\n\n[b](../design/b.md)\n", "utf8");
  writeFileSync(join(root, "docs/design/a.md"), link(1), "utf8");
  writeFileSync(join(root, "docs/design/b.md"), link(1), "utf8");
  writeFileSync(join(root, "docs/design/c.md"), "- Rationale: none\n", "utf8");
  writeFileSync(join(root, "docs/design/d.md"), link(3), "utf8");
  writeFileSync(join(root, "docs/design/vision.md"), "\n", "utf8");
  assert.deepEqual(roadmapGaps(root), ["phase 1 does not link docs/design/b.md", "docs/design/c.md links no phase", "phase 3 does not link docs/design/d.md"]);
});

test("a design doc whose ADR has no back-link is reported", () => {
  const root = mkdtempSync(join(tmpdir(), "agentic-template-backlinks-"));
  temporary.push(root);
  mkdirSync(join(root, "docs", "design"), { recursive: true });
  mkdirSync(join(root, "docs", "adr"), { recursive: true });
  writeFileSync(join(root, "docs", "design", "a.md"),
    "Rationale: [ADR-0001](../adr/0001-x.md), [ADR-0002](../adr/0002-y.md#context).\n", "utf8");
  writeFileSync(join(root, "docs", "adr", "0001-x.md"), "- Shapes: [design: a](../design/a.md)\n", "utf8");
  writeFileSync(join(root, "docs", "adr", "0002-y.md"), "- Shapes: `AGENTS.md`\n", "utf8");
  assert.deepEqual(designBacklinks(root), { pairs: 2, missing: ["docs/design/a.md -> docs/adr/0002-y.md"] });
});

test("a spec or a schema guide without a back-link is reported", () => {
  const root = mkdtempSync(join(tmpdir(), "agentic-template-backlinks-"));
  temporary.push(root);
  for (const directory of ["docs/design", "docs/specs", "schema"]) mkdirSync(join(root, directory), { recursive: true });
  writeFileSync(join(root, "docs/design/a.md"), "Contracts: [s](../specs/s.md), [schema](../../schema/README.md)\n", "utf8");
  writeFileSync(join(root, "docs/design/b.md"), "Contracts: [s](../specs/s.md), [schema](../../schema/README.md#x)\n", "utf8");
  writeFileSync(join(root, "docs/specs/s.md"), "[a](../design/a.md)\n", "utf8");
  writeFileSync(join(root, "schema/README.md"), "[b](../docs/design/b.md), [a](../design/a.md)\n", "utf8");
  assert.deepEqual(designBacklinks(root), { pairs: 4, missing: ["docs/design/a.md -> schema/README.md", "docs/design/b.md -> docs/specs/s.md"] });
});

test("the design TEMPLATE.md is not checked", () => {
  const root = mkdtempSync(join(tmpdir(), "agentic-template-backlinks-"));
  temporary.push(root);
  mkdirSync(join(root, "docs", "design"), { recursive: true });
  writeFileSync(join(root, "docs", "design", "TEMPLATE.md"), "[ADR-NNNN](../adr/NNNN-x.md)\n", "utf8");
  assert.deepEqual(designBacklinks(root), { pairs: 0, missing: [] });
});

test("only a complete link to the exact design path counts as a back-link", () => {
  assert.equal(linksDesign("[d](../design/a.md)", "a.md"), true);
  assert.equal(linksDesign("[d](../design/a.md#overview)", "a.md"), true);
  assert.equal(linksDesign('[d](../design/a.md "A")', "a.md"), true);
  assert.equal(linksDesign("[d](../design/a.md-other)", "a.md"), false);
  assert.equal(linksDesign("[d](../design/a.md-other.md)", "a.md"), false);
  assert.equal(linksDesign("[d](../design/a.md", "a.md"), false);
  assert.equal(linksDesign("[d](../design/a.md\n", "a.md"), false);
  assert.equal(linksDesign("[d](../design/aXmd)", "a.md"), false);
  assert.equal(linksDesign("[d](../design/ba.md)", "a.md"), false);
});

test("an ADR with only a longer or an incomplete design link is reported", () => {
  const root = mkdtempSync(join(tmpdir(), "agentic-template-backlinks-"));
  temporary.push(root);
  mkdirSync(join(root, "docs", "design"), { recursive: true });
  mkdirSync(join(root, "docs", "adr"), { recursive: true });
  writeFileSync(join(root, "docs", "design", "a.md"),
    "Rationale: [ADR-0001](../adr/0001-x.md), [ADR-0002](../adr/0002-y.md).\n", "utf8");
  writeFileSync(join(root, "docs", "adr", "0001-x.md"), "- Shapes: [design](../design/a.md-other)\n", "utf8");
  writeFileSync(join(root, "docs", "adr", "0002-y.md"), "- Shapes: [design](../design/a.md\n", "utf8");
  assert.deepEqual(designBacklinks(root).missing,
    ["docs/design/a.md -> docs/adr/0001-x.md", "docs/design/a.md -> docs/adr/0002-y.md"]);
});
