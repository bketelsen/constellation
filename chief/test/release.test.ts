import assert from "node:assert/strict";
import { execFileSync, spawnSync } from "node:child_process";
import { readFileSync, readdirSync } from "node:fs";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

const root = fileURLToPath(new URL("../../", import.meta.url));
const out = `${root}chief/dist/chief`;

test("what a release has for the chief", () => {
  execFileSync(process.execPath, ["chief/build.mjs"], { cwd: root });
  assert.deepEqual(readdirSync(out).sort(), ["docs", "main.mjs", "package-lock.json", "package.json", "sign-in.mjs"]);
  // The license of the SDK does not let a release have it. It comes from npm, in the version that was tested.
  const program = readFileSync(`${out}/main.mjs`, "utf8");
  assert.match(program, /from "@anthropic-ai\/claude-agent-sdk"/);
  assert.ok(program.length < 200_000, `${program.length} bytes`);
  const ours = JSON.parse(readFileSync(`${root}package-lock.json`, "utf8")).packages;
  const lock = JSON.parse(readFileSync(`${out}/package-lock.json`, "utf8")).packages;
  for (const name of ["@anthropic-ai/claude-agent-sdk", "@anthropic-ai/claude-agent-sdk-linux-x64", "@anthropic-ai/claude-agent-sdk-linux-arm64", "@modelcontextprotocol/sdk", "zod"]) {
    assert.ok(lock[`node_modules/${name}`]?.integrity, name);
    assert.equal(lock[`node_modules/${name}`].integrity, ours[`node_modules/${name}`].integrity);
  }
  assert.deepEqual(Object.keys(lock).filter((k) => /esbuild|react|constellation|pi-ai/.test(k)), []);
  // The other program runs beside the first, and is not in it.
  const { status, stderr } = spawnSync(process.execPath, [`${out}/sign-in.mjs`, "git-credential", "get"], { input: "protocol=https\nhost=github.com\npath=a/b\n", encoding: "utf8", env: { CHIEF_SOCKET: "/nowhere/s" } });
  assert.deepEqual([status, stderr.startsWith("the chief's service gives no sign-in: ")], [1, true], stderr);
});
