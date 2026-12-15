// The repository docs describe Constellation, not the template it came from,
// and their setup steps work with and without a root package.json.
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { chmodSync, existsSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

const repo = resolve(dirname(fileURLToPath(import.meta.url)), "..");

const TEMPLATE_ONLY = [
  [/this template/i, "speaks of a template"],
  [/from this one/i, "speaks of repositories created from this one"],
  [/a repository made from/i, "names template consumers as the subject"],
  [/create a repository from/i, "tells the reader to create a repository"],
];

for (const file of ["docs/new-repository.md", "docs/org-adrs.md"]) {
  test(`${file} has no statements meant for template consumers`, () => {
    const text = readFileSync(join(repo, file), "utf8");
    const found = TEMPLATE_ONLY.filter(([pattern]) => pattern.test(text)).map(([, why]) => why);
    assert.deepEqual(found, []);
  });
}

const ADR_0003 = join(repo, "docs", "adr", "0003-verify-gate-risk-paths-and-corrections.md");

// ADR-0001: accepted ADRs are immutable. Later facts belong in an amendment
// note, not in a rewrite of Context, Decision, Consequences or Alternatives.
const ACCEPTED_ADR_BODY = `# 0003 — Verify gate, risk paths and corrections

- **Status:** Accepted
- **Date:** 2026-12-15

## Context

A template repository needs one local gate for canonical instruction surfaces,
documentation links, policy files, an append-only knowledge inbox and copied
implementation code. Pull requests that touch governance or CI files need an
explicit risk label. Blocking reviews need one durable route into a future
guard.

## Decision

The repository exposes the \`make verify\`/\`check\`/\`ci\` triad. The CI job \`verify\`
is the required status check. \`make verify\` checks the template with Node.js
and \`make\`; \`make check\` runs the verify gate; \`make ci\` runs verify and, with
\`BASE\` set, the corrections append-only check.

The repository stores a strict \`.github/risk-paths.json\` list and runs the
pinned frostyard/core caller workflow. A matched pull request receives the
\`risk:high\` label. The list and caller are themselves high-risk paths.

The repository stores durable corrections in \`.memory/corrections.jsonl\`.
A blocker-to-guard rule requires a targeted test or an \`AGENTS.md\` rule in the
fixing pull request. The PR that fixes the blocker appends 1 corrections line.

The repository copies the risk-path library and corrections checker from
frostyard/core. \`make verify\` records and checks a SHA-256 pin for each copied
file. A core update is a copy from the pinned core commit, not a manual edit.

## Consequences

- Node.js 22 or later and \`make\` are required for local verification.
- \`make verify\` has no package install, \`package.json\` or third-party runtime dependency.
- A repository made from this template needs 2 manual steps: create the
  \`risk:high\` label and add a branch ruleset that requires \`verify\`. The template
  does not copy rulesets or labels.
- The vendored core files stay independent of project dependencies. Updates
  require a copy from core and a hash-pin update.
- A risk:high pull request declares tier 3 and waits for the repository's owner
  review policy.
- A blocking review produces a guard and a durable correction record.
- **Note, 2026-11-09:** the list is schema version 2 and the caller runs core's
  \`pr-triage.yml\`, so a matched pull request gets 1 level label, \`level:L1\` to
  \`level:L4\`, and \`risk:high\` only at L1 and L2 (core ADR-0068, ADR-0077 and
  ADR-0078). The manual steps are now the 5 labels and the branch ruleset.

## Alternatives considered

- **Unpinned shell or package-manager setup:** rejected because the template
  must be language-neutral and must need only Node.js 22 and \`make\`.
- **No risk-path list:** rejected because CI and policy files are not protected
  without an explicit high-risk path gate.
- **Local corrections without append-only validation:** rejected because
  corrections could disappear or change without review.
- **Copied and edited core implementation:** rejected because vendored files
  need byte-identical copies and verifiable updates.`;

test("ADR-0003 keeps its accepted sections unchanged", () => {
  const text = readFileSync(ADR_0003, "utf8");
  const body = text.split("\n## References\n", 1)[0].trimEnd();
  assert.equal(body, ACCEPTED_ADR_BODY);
});

test("ADR-0003 records the package install and Go and TypeScript checks in an amendment note", () => {
  const text = readFileSync(ADR_0003, "utf8");
  assert.match(
    text,
    /- Note, 2026-12-15: the schema contracts added `package\.json`, the\n  generated-code check and the Go and TypeScript tests, so `make verify` now\n  needs `npm ci --ignore-scripts` and the pinned Go toolchain\./,
  );
});

test("relative links in the adapted docs resolve", () => {
  const files = [
    "README.md",
    "docs/new-repository.md",
    "docs/org-adrs.md",
    "docs/adr/0003-verify-gate-risk-paths-and-corrections.md",
  ];
  for (const file of files) {
    const path = join(repo, file);
    const text = readFileSync(path, "utf8");
    for (const match of text.matchAll(/\]\(([^)\s]+)(?:\s+"[^"]*")?\)/g)) {
      let target = match[1];
      if (/^[A-Za-z][A-Za-z0-9+.-]*:/i.test(target) || target.startsWith("#")) continue;
      target = decodeURIComponent(target.split("#", 1)[0]).replace(/^<|>$/g, "");
      if (!target) continue;
      assert.ok(
        existsSync(resolve(dirname(path), target)),
        `${file}: relative link ${match[0]} does not resolve`,
      );
    }
  }
});

// run executes the README Develop block in an empty directory with a stub
// `mise` that only logs its arguments, and returns the log.
function run(files) {
  const readme = readFileSync(join(repo, "README.md"), "utf8");
  const steps = readme.match(/^## Develop\n[^#]*?```sh\n(.*?)```/ms);
  assert.ok(steps, "the README Develop section has no sh block with the setup steps");
  const dir = mkdtempSync(join(tmpdir(), "readme-"));
  try {
    writeFileSync(join(dir, "mise"), '#!/bin/sh\necho "$*" >> log\n');
    chmodSync(join(dir, "mise"), 0o755);
    for (const file of files) writeFileSync(join(dir, file), "{}\n");
    execFileSync("/bin/sh", ["-eu", "-c", steps[1]], { cwd: dir, env: { PATH: dir } });
    return readFileSync(join(dir, "log"), "utf8").trim().split("\n");
  } finally {
    rmSync(dir, { recursive: true });
  }
}

test("the README installs the npm packages before make ci when there is a package.json", () => {
  assert.deepEqual(run(["package.json"]), ["install", "exec -- npm ci --ignore-scripts", "exec -- make ci"]);
});

test("the README has no npm step without a package.json", () => {
  assert.deepEqual(run([]), ["install", "exec -- make ci"]);
});
