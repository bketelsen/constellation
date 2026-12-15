// Code that handles credentials, also code that only hands them on or keeps
// them, or that decides which environment the agent's commands get, must be on
// the high-risk path list at L1.
import assert from "node:assert/strict";
import { test } from "node:test";
import { globSync, readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { levelOfFile } from "../scripts/lib/risk-paths.mjs";

const root = fileURLToPath(new URL("../", import.meta.url));
const handlesCredentials = /CredentialStore|ModelRuntime|model-?auth|\/auth\.ts|\bos\.(Environ|Getenv|LookupEnv)\b|\bprocess\.env\b|\.Env\b/i;

test("the runner's and the sidecar's credential and environment code is L1", () => {
  const files = globSync(["cmd/runner/**/*.go", "internal/runner/**/*.go", "sidecar/src/**/*.ts"], { cwd: root })
    .filter((file) => !file.endsWith("_test.go") && !file.startsWith("internal/runner/sidecartest/")) // only tests use it
    .filter((file) => handlesCredentials.test(readFileSync(root + file, "utf8")));
  for (const known of ["cmd/runner/main.go", "sidecar/src/auth.ts", "sidecar/src/main.ts", "sidecar/src/session.ts", "internal/runner/session/environment.go"]) {
    assert.ok(files.includes(known), `the guard misses ${known}`);
  }
  const list = JSON.parse(readFileSync(`${root}.github/risk-paths.json`, "utf8"));
  assert.deepEqual(files.filter((file) => levelOfFile(list, file).level !== "L1"), []);
});
