import assert from "node:assert/strict";
import { fstatSync, mkdtempSync, openSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { chooseModel, readModelAuth } from "../src/auth.ts";

/** readModelAuth on a file descriptor that holds text. */
function read(text: string) {
  const dir = mkdtempSync(join(tmpdir(), "auth-test-"));
  try {
    writeFileSync(join(dir, "auth"), text);
    const fd = openSync(join(dir, "auth"), "r");
    try {
      return readModelAuth(["node", "main.ts", `--model-auth-fd=${fd}`]);
    } finally {
      assert.throws(() => fstatSync(fd), /EBADF/, "the descriptor stays open for the agent's commands");
    }
  } finally {
    rmSync(dir, { recursive: true });
  }
}

test("a key from the runner reaches pi's provider", async () => {
  const key = crypto.randomUUID();
  const { modelRuntime, model } = await chooseModel({ kind: "pi", provider: "anthropic", id: "claude-sonnet-5-5" }, read(JSON.stringify({ anthropic: key })));
  assert.equal(model.provider, "anthropic");
  assert.equal((await modelRuntime.getAuth("anthropic"))?.auth.apiKey, key);
});

test("with keys from the runner, pi's own sign-in is not used", async () => {
  await assert.rejects(chooseModel({ kind: "pi", provider: "anthropic", id: "claude-sonnet-5-5" }, new Map([["openai", "x"]])), /no credentials for anthropic/);
});

test("invalid keys are refused without quoting them", () => {
  assert.equal(readModelAuth(["node", "main.ts"]).size, 0);
  assert.equal(read("{}").size, 0);
  for (const text of ["", "canary", '["canary"]', '{"anthropic":{"key":"canary"}}', '{"anthropic":""}', '{"anthropic":"canary"']) {
    assert.throws(() => read(text), (error: Error) => /not a JSON object/.test(error.message) && !/canary/.test(String(error.stack)), text);
  }
});
