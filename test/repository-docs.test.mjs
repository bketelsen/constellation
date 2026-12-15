// The repository docs describe Constellation, not the template it came from,
// and their setup steps work with and without a root package.json.
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { chmodSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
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

test("ADR-0003 states the package install and Go and TypeScript checks of make verify", () => {
  const text = readFileSync(
    join(repo, "docs", "adr", "0003-verify-gate-risk-paths-and-corrections.md"),
    "utf8",
  );
  assert.doesNotMatch(text, /has no package install/i);
  assert.match(text, /npm ci --ignore-scripts/);
  assert.match(text, /go test/);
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
