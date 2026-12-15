import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

test("the sidecar refuses to start when SIGUSR1 could open a debugger", () => {
  const main = fileURLToPath(new URL("../src/main.ts", import.meta.url));
  const run = (...options: string[]) => spawnSync(process.execPath, [...options, main, "--model-auth-fd=99"], { input: "", encoding: "utf8" });
  // It stops before it reads the keys: descriptor 99 does not exist.
  const refused = run();
  assert.equal(refused.status, 1);
  assert.equal(refused.stdout, "");
  assert.match(refused.stderr, /node --disable-sigusr1/);
  assert.doesNotMatch(refused.stderr, /EBADF/);
  assert.match(run("--disable-sigusr1").stderr, /EBADF/);
});
