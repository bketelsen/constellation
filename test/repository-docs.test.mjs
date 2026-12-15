// The repository docs describe Constellation, not the template it came from,
// and their setup steps work with and without a root package.json.
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { createHash } from "node:crypto";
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
// SHA-256 of the accepted ADR-0003 text in main. Per ADR-0001 it is immutable:
// no text may change and nothing may be appended, including amendment notes.
const ACCEPTED_ADR_0003_SHA256 = "81484bd2953325c3c0ed171217605c6cf5b0afaef9a08ab6fe5bb8e0b25f925a";

test("ADR-0003 stays byte-identical to its accepted text with nothing appended", () => {
  const actual = createHash("sha256").update(readFileSync(ADR_0003)).digest("hex");
  assert.equal(actual, ACCEPTED_ADR_0003_SHA256);
});

test("the living settings guide states the gate prerequisites", () => {
  const text = readFileSync(join(repo, "docs", "new-repository.md"), "utf8");
  assert.match(text, /`make verify`/);
  assert.match(text, /`npm ci --ignore-scripts`/);
  assert.match(text, /Go toolchain pinned in `mise\.toml`/);
  assert.match(text, /generated Go and TypeScript code/);
  assert.match(text, /TypeScript tests/);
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
