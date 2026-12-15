import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { chmodSync, copyFileSync, mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

const main = fileURLToPath(new URL("../src/main.ts", import.meta.url));
// Descriptor 99 does not exist, so EBADF says that the sidecar tried to read the keys.
const keys = "--model-auth-fd=99";

test("the sidecar refuses to start when SIGUSR1 could open a debugger", () => {
  const refused = spawnSync(process.execPath, [main, keys], { input: "", encoding: "utf8" });
  assert.equal(refused.status, 1);
  assert.equal(refused.stdout, "");
  assert.match(refused.stderr, /node --disable-sigusr1/);
  assert.doesNotMatch(refused.stderr, /EBADF/);
});

test("the sidecar refuses model keys that a command could get from its memory", () => {
  const dir = mkdtempSync(join(tmpdir(), "main-test-"));
  try {
    const node = join(dir, "node");
    const run = (filter: string) =>
      spawnSync("sh", ["-c", `echo ${filter} >/proc/self/coredump_filter && exec "$0" "$@"`, node, "--disable-sigusr1", main, keys], { input: "", encoding: "utf8" }).stderr;
    copyFileSync(process.execPath, node);
    chmodSync(node, 0o755);
    assert.match(run("0"), /refusing the model keys: other programs/);
    chmodSync(node, 0o111);
    assert.match(run("0x33"), /refusing the model keys: a core dump/);
    assert.match(run("0"), /EBADF/);
  } finally {
    rmSync(dir, { recursive: true });
  }
});
