// The setup steps in the design guide must work as written, with and without
// a root package.json: a reader who skips a step gets a red `make verify`.
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { chmodSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

const repo = resolve(dirname(fileURLToPath(import.meta.url)), "..");
const guide = readFileSync(join(repo, "docs/design/agent-ready-repository.md"), "utf8");

// run executes the guide's sh block in an empty directory with a stub `mise`
// that only logs its arguments, and returns the log.
function run(files) {
  const steps = guide.match(/^## Operational notes\n[^#]*?```sh\n(.*?)```/ms);
  assert.ok(steps, "the operational notes have no sh block with the setup steps");
  const dir = mkdtempSync(join(tmpdir(), "guide-"));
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

test("the guide installs the npm packages before make verify when there is a package.json", () => {
  assert.deepEqual(run(["package.json"]), ["install", "exec -- npm ci --ignore-scripts", "exec -- make verify"]);
});

test("the guide has no npm step without a package.json", () => {
  assert.deepEqual(run([]), ["install", "exec -- make verify"]);
});
