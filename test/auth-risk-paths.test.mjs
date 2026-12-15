// Code that checks who a client or a runner is, what it is trusted with, that
// carries their tokens, or that revokes them must be on the high-risk path list
// at L1.
import assert from "node:assert/strict";
import { test } from "node:test";
import { globSync, readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { levelOfFile } from "../scripts/lib/risk-paths.mjs";

const root = fileURLToPath(new URL("../", import.meta.url));
// The auth package and its tokens, the trust that the Hub stored with them, the
// header and the variables that carry one, and the database table that keeps and revokes them;
// also what a runner or the sidecar may write.
const handlesIdentity = /\bauth\.\w|\bToken\b|_TOKEN\b|\bAuthorization\b|\bBearer\b|\.Revoke\(|\btokens\b|\bTrust\b|\brevoked_at\b|\bfunc (?:RunnerMayWrite|SidecarMayEmit)\b|\bplaintext\b/;
const code = (file) => readFileSync(root + file, "utf8").replace(/(\/\/|--).*/g, "");

test("the code that enforces identity, carries tokens or revokes them is L1", () => {
  const files = globSync(["cmd/**/*.go", "internal/**/*.{go,sql}"], { cwd: root })
    .filter((file) => !file.endsWith("_test.go") && handlesIdentity.test(code(file)));
  for (const known of [
    "cmd/hub/main.go",
    "cmd/hubd/main.go",
    "cmd/runner/main.go",
    "internal/client/client.go",
    "internal/hub/auth/auth.go",
    "internal/hub/guard.go",
    "internal/hub/hub.go",
    "internal/hub/match.go",
    "internal/hub/projects.go",
    "internal/hub/runners.go",
    "internal/hub/sse.go",
    "internal/hub/tasks.go",
    "internal/hub/store/leases.go",
    "internal/hub/store/schema.sql",
    "internal/hub/store/tokens.go",
    "internal/runner/hubclient/hubclient.go",
    "internal/huburl/huburl.go",
    "internal/runnerproto/events.go",
    "internal/runner/session/events.go",
  ]) {
    assert.ok(files.includes(known), `the guard misses ${known}`);
  }
  const list = JSON.parse(readFileSync(`${root}.github/risk-paths.json`, "utf8"));
  assert.deepEqual(files.filter((file) => levelOfFile(list, file).level !== "L1"), []);
});

// The Hub starts the programs that the user approved. What starts them, stores
// or asks for the approval, or grants a permission is on the list too.
const runsPlugins = /\bexec\.Command|\bApprovePlugin\b|\bpluginhost\.|\bplugin\.HubPermission\b|\bLookupEnv\(/;

test("the code that starts, approves or grants something to a plugin is L1", () => {
  const files = globSync(["cmd/hubd/**/*.go", "internal/{hub,pluginhost,extension}/**/*.{go,sql}"], { cwd: root })
    .filter((file) => !file.endsWith("_test.go") && runsPlugins.test(code(file)));
  for (const known of [
    "cmd/hubd/plugin.go",
    "internal/hub/store/plugins.go",
    "internal/pluginhost/api.go",
    "internal/pluginhost/process.go",
  ]) {
    assert.ok(files.includes(known), `the guard misses ${known}`);
  }
  const list = JSON.parse(readFileSync(`${root}.github/risk-paths.json`, "utf8"));
  assert.deepEqual([...files, "internal/hub/store/plugins.sql"].filter((file) => levelOfFile(list, file).level !== "L1"), []);
});
