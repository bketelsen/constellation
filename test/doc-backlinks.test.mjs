// Cross-links in both directions (AGENTS.md, "Cross-linking is mandatory"):
// each ADR, spec and schema guide that a design doc links must link that
// design doc back, a design doc and its roadmap phase link each other, and so do
// a phase of the design and build plan and the design docs that it implements.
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

const PLAN = "design-and-build-plan.md";

// The fragment that GitHub gives a heading.
const fragment = (heading) => heading.toLowerCase().replace(/[^\p{L}\p{N}\s_-]/gu, "").replaceAll(" ", "-");

// Lists each phase of the plan whose Implements line is missing or links no
// contract, and each link between such a line and a design doc that has no link
// back. A phase may link no design doc: its own can still be to write.
export function planGaps(root) {
  const plan = readFileSync(join(root, "docs", "plans", PLAN), "utf8");
  const designs = readdirSync(join(root, "docs", "design")).sort()
    .filter((name) => name.endsWith(".md") && name !== "TEMPLATE.md")
    .map((name) => {
      const text = readFileSync(join(root, "docs", "design", name), "utf8");
      const links = text.matchAll(/\]\(\.\.\/plans\/design-and-build-plan\.md#(phase-[^)\s]*)(?:\s+"[^"]*")?\)/g);
      return { name, phases: new Set([...links].map((m) => m[1])) };
    });
  const gaps = [];
  const known = new Set();
  for (const section of plan.split(/^(?=#{1,3} )/m)) {
    const [, heading, number] = /^### (Phase (\d+)\b.*)/.exec(section) ?? [];
    if (!heading) continue;
    const id = fragment(heading.trim());
    known.add(id);
    const line = /^- \*\*Implements:\*\*.*/m.exec(section)?.[0];
    if (line === undefined) gaps.push(`phase ${number} has no Implements line`);
    else if (!/\]\(\.\.\/\.\.\/schema\/[^)#\s]+\.schema\.json(?:#[^)\s]*)?(?:\s+"[^"]*")?\)/.test(line)) gaps.push(`phase ${number} links no contract`);
    for (const { name, phases } of designs) {
      const implemented = linksDesign(line ?? "", name);
      if (implemented && !phases.has(id)) gaps.push(`docs/design/${name} does not link phase ${number}`);
      if (!implemented && phases.has(id)) gaps.push(`phase ${number} does not link docs/design/${name}`);
    }
  }
  if (known.size === 0) gaps.push("the plan has no phases");
  for (const { name, phases } of designs) {
    for (const id of phases) if (!known.has(id)) gaps.push(`docs/design/${name} links #${id}, which is no phase`);
  }
  return gaps;
}

test("every phase of the plan links its contracts, and links its design docs in both directions", () => {
  assert.deepEqual(planGaps(repo), []);
});

test("a phase of the plan without its contract or design doc, and a design doc without its phase, are reported", () => {
  const root = mkdtempSync(join(tmpdir(), "agentic-template-backlinks-"));
  temporary.push(root);
  for (const directory of ["docs/design", "docs/plans"]) mkdirSync(join(root, directory), { recursive: true });
  const plan = (text) => writeFileSync(join(root, "docs/plans", PLAN), text, "utf8");
  const design = (name, ...ids) => writeFileSync(join(root, "docs/design", name), ids.map((id) => `[p](../plans/${PLAN}#${id})\n`).join(""), "utf8");
  const contract = "[s](../../schema/s.schema.json)";
  plan(`# Plan

[c](../design/c.md)

### Phase 1: Hub, one agent (no UI)

- **Implements:** [a](../design/a.md), [b](../design/b.md#x). Contracts: ${contract}.

### Phase 2: UI
- **Implements:** a design doc, to be written first. Contracts: ${contract}.

### Phase 3: Hooks
- **Implements:** [a](../design/a.md), [schema](../../schema/README.md).

### Phase 4: Org
- Goal: [a](../design/a.md), ${contract}

### Later
- **Implements:** [b](../design/b.md)
`);
  design("a.md", "phase-1-hub-one-agent-no-ui", "phase-3-hooks", "phase-4-org", "3-architecture");
  design("b.md", "phase-1", "phase-2-ui");
  design("c.md"); // like a new doc that the plan does not name yet
  design("TEMPLATE.md", "phase-2-ui");
  assert.deepEqual(planGaps(root), [
    "docs/design/b.md does not link phase 1",
    "phase 2 does not link docs/design/b.md",
    "phase 3 links no contract",
    "phase 4 has no Implements line",
    "phase 4 does not link docs/design/a.md",
    "docs/design/b.md links #phase-1, which is no phase",
  ]);
  plan("# Plan\n");
  design("a.md");
  design("b.md");
  assert.deepEqual(planGaps(root), ["the plan has no phases"]);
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
