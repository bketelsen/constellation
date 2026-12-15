// Cross-links in both directions (AGENTS.md, "Cross-linking is mandatory"):
// each ADR, spec and schema guide that a design doc links must link that
// design doc back, a design doc and its roadmap phase link each other, and so do
// a phase of the design and build plan and the design docs that it implements.
import assert from "node:assert/strict";
import { after, test } from "node:test";
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, posix, relative, resolve } from "node:path";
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

const PLAN = "docs/plans/design-and-build-plan.md";

// The fragment that GitHub gives a heading.
const fragment = (heading) => heading.toLowerCase().replace(/[^\p{L}\p{N}\s_-]/gu, "").replaceAll(" ", "-");

// The text of a document without its code blocks and comments.
const prose = (text) => text.replace(/^ *(`{3,}|~{3,})[\s\S]*?^ *\1.*$/gm, "").replace(/<!--[\s\S]*?-->/g, "");

// The complete links from text, a part of the document file, to files of the
// repository: the path from its root, and the fragment.
function localLinks(text, file) {
  return [...text.matchAll(/\]\(([^)#\s]+)(?:#([^)\s]*))?(?:\s+"[^"]*")?\)/g)]
    .filter(([, path]) => !/^(?:[a-z][a-z0-9+.-]*:|\/)/i.test(path))
    .map(([, path, id]) => ({ path: posix.join(posix.dirname(file), path), id }));
}

// A list item that starts with "Implements:", with the lines that it wraps onto
// and the items under it.
const IMPLEMENTS = /^[-*] \*\*Implements:\*\*.*(?:\n(?:[ \t]+\S.*|(?![-*+] |\d+[.)] |#)\S.*|[ \t]*(?=\n[ \t]+\S)))*/gm;

// The phases of a plan: each "Phase N" heading of level 2, as in the plans'
// TEMPLATE.md, or 3. A phase goes on until the next heading of its level or above.
function planPhases(text) {
  const headings = [...text.matchAll(/^(#{1,6}) (.*)$/gm)];
  return headings.flatMap(([, marks, title], i) => {
    const number = /^Phase (\d+)\b/.exec(title)?.[1];
    if (!number || marks.length < 2 || marks.length > 3) return [];
    const next = headings.slice(i + 1).find((heading) => heading[1].length <= marks.length);
    const items = text.slice(headings[i].index, next?.index).match(IMPLEMENTS);
    return [{ number, id: fragment(title.trim()), links: items && localLinks(items.join("\n"), PLAN) }];
  });
}

// Lists each phase of the plan that has no Implements item, or one that links
// neither a design doc nor a contract; each design doc or file of schema/ that
// such an item links and that does not exist; and each link between a phase and
// a design doc that has no link back. A phase may link only contracts, because
// its design doc can still be to write, or only design docs.
export function planGaps(root) {
  const phases = planPhases(prose(readFileSync(join(root, PLAN), "utf8")));
  const gaps = phases.length === 0 ? ["the plan has no phases"] : [];
  const designs = readdirSync(join(root, "docs", "design")).sort()
    .filter((name) => name.endsWith(".md") && name !== "TEMPLATE.md")
    .map((name) => {
      const path = `docs/design/${name}`;
      const links = localLinks(prose(readFileSync(join(root, path), "utf8")), path);
      return { path, ids: new Set(links.filter((link) => link.path === PLAN && link.id?.startsWith("phase-")).map((link) => link.id)) };
    });
  for (const { number, id, links } of phases) {
    const targets = new Set(links?.map((link) => link.path));
    if (!links) gaps.push(`phase ${number} has no Implements item`);
    else if (![...targets].some((path) => /^(?:docs\/design\/(?!TEMPLATE\.md$).+\.md|schema\/.+\.schema\.json)$/.test(path))) {
      gaps.push(`phase ${number} links no design doc and no contract`);
    }
    for (const path of targets) {
      if (/^(?:docs\/design|schema)\//.test(path) && !existsSync(join(root, path))) gaps.push(`phase ${number} links ${path}, which does not exist`);
    }
    for (const { path, ids } of designs) {
      if (targets.has(path) && !ids.has(id)) gaps.push(`${path} does not link phase ${number}`);
      if (!targets.has(path) && ids.has(id)) gaps.push(`phase ${number} does not link ${path}`);
    }
  }
  const known = new Set(phases.map((phase) => phase.id));
  for (const { path, ids } of designs) {
    for (const id of ids) if (!known.has(id)) gaps.push(`${path} links #${id}, which is no phase`);
  }
  return gaps;
}

test("every phase of the plan links a design doc or a contract, and its design docs link it back", () => {
  assert.deepEqual(planGaps(repo), []);
});

// A repository with a plan, the contract s.schema.json, and design docs that each
// link the fragments of the plan that designs names.
function planFixture(plan, designs) {
  const root = mkdtempSync(join(tmpdir(), "agentic-template-backlinks-"));
  temporary.push(root);
  for (const directory of ["docs/design", "docs/plans", "schema"]) mkdirSync(join(root, directory), { recursive: true });
  writeFileSync(join(root, PLAN), plan, "utf8");
  writeFileSync(join(root, "schema/s.schema.json"), "{}\n", "utf8");
  for (const [name, ids] of Object.entries(designs)) {
    writeFileSync(join(root, "docs/design", name), ids.map((id) => `[p](../plans/design-and-build-plan.md#${id})\n`).join(""), "utf8");
  }
  return root;
}
const CONTRACT = "[s](../../schema/s.schema.json)";

test("a phase of the plan without links, and a missing link back in each direction, are reported", () => {
  const root = planFixture(`# Plan

[c](../design/c.md)

### Phase 1: Hub, one agent (no UI)

- **Implements:** [a](../design/a.md), [b](../design/b.md#x). Contracts: ${CONTRACT}.

### Phase 2: UI
- **Implements:** a design doc, to be written first. Contracts: ${CONTRACT}.

### Phase 3: Hooks
- **Implements:** a design doc, to be written first. See the [schema](../../schema/s.schema.json.md) and the [form](../design/TEMPLATE.md).
- Goal: ${CONTRACT}

### Phase 4: Org
- Goal: [a](../design/a.md), ${CONTRACT}

<!--
- **Implements:** [a](../design/a.md)
-->

### Later
- **Implements:** [b](../design/b.md)
`, {
    "a.md": ["phase-1-hub-one-agent-no-ui", "phase-4-org", "3-architecture"],
    "b.md": ["phase-1", "phase-2-ui"],
    "c.md": [], // like a new doc that the plan does not name yet
    "TEMPLATE.md": ["phase-2-ui"],
  });
  writeFileSync(join(root, "schema/s.schema.json.md"), "\n", "utf8");
  assert.deepEqual(planGaps(root), [
    "docs/design/b.md does not link phase 1",
    "phase 2 does not link docs/design/b.md",
    "phase 3 links no design doc and no contract",
    "phase 4 has no Implements item",
    "phase 4 does not link docs/design/a.md",
    "docs/design/b.md links #phase-1, which is no phase",
  ]);
  assert.deepEqual(planGaps(planFixture("# Plan\n", { "a.md": [] })), ["the plan has no phases"]);
});

test("an Implements item of the plan counts with all its lines", () => {
  const plan = `### Phase 1: Hub
- **Implements:** the first
  [a](../design/a.md), and
[b](../design/b.md), with
  - the contract ${CONTRACT}

  and [c](../design/c.md).
- Not a part of it: [d](../design/d.md)
`;
  const ids = ["phase-1-hub"];
  assert.deepEqual(planGaps(planFixture(plan, { "a.md": ids, "b.md": ids, "c.md": ids })), []);
  assert.deepEqual(planGaps(planFixture(plan, { "a.md": [], "b.md": ids, "c.md": [], "d.md": ids })), [
    "docs/design/a.md does not link phase 1",
    "docs/design/c.md does not link phase 1",
    "phase 1 does not link docs/design/d.md",
  ]);
});

test("a phase of the plan may link only design docs", () => {
  const plan = "### Phase 1: Hub\n- **Implements:** [a](../design/a.md)\n";
  assert.deepEqual(planGaps(planFixture(plan, { "a.md": ["phase-1-hub"] })), []);
});

test("a design doc or a contract that the plan links and that does not exist is reported", () => {
  const plan = `### Phase 1: Hub\n- **Implements:** [a](../design/a.md), ${CONTRACT}, [gone](../../schema/gone.schema.json)\n`;
  assert.deepEqual(planGaps(planFixture(plan, {})), [
    "phase 1 links docs/design/a.md, which does not exist",
    "phase 1 links schema/gone.schema.json, which does not exist",
  ]);
});

test("a phase of the plan can have the heading level of the plans' TEMPLATE.md", () => {
  const level = /^(#+) Phase 1\b/m.exec(readFileSync(join(repo, "docs/plans/TEMPLATE.md"), "utf8"))[1];
  const plan = `${level} Phase 1 — Hub (small)

\`\`\`yaml
# not a heading
\`\`\`

${level}# Work

- **Implements:** [a](../design/a.md)

${level} Phase 2 — UI

- Work item.
`;
  assert.deepEqual(planGaps(planFixture(plan, { "a.md": ["phase-1--hub-small"] })), ["phase 2 has no Implements item"]);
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
