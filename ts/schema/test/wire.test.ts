import assert from "node:assert/strict";
import { globSync, readFileSync } from "node:fs";
import { test } from "node:test";
import { fileURLToPath } from "node:url";
import { matches, mismatch, parseExact } from "../lib/wire.ts";

// The TypeScript counterpart of TestOnlyDecoder in pkg/wire: a program that
// parses by itself skips the reader rules and the schema.
test("only json.ts parses JSON", () => {
  const root = fileURLToPath(new URL("../../../", import.meta.url));
  const files = globSync(["sidecar/src/**/*.ts", "ts/schema/lib/**/*.ts"], { cwd: root });
  const parsers = files.filter((file) => /\bJSON\s*(\?\.|\.|\[)\s*["'`]?parse\b|\.json\(\)/.test(readFileSync(root + file, "utf8")));
  assert.ok(files.length > 5);
  assert.deepEqual(parsers, ["ts/schema/lib/json.ts"]);
});

test("matches checks the schema's rules, not only the types", () => {
  const response = '{"jsonrpc":"2.0","id":1,"result":{}}';
  assert.ok(matches("Response", parseExact(response)));
  assert.match(mismatch("Response", parseExact(response.replace("}}", '},"error":{"code":-32000,"message":"x"}}')))!, /Response/);
  assert.ok(!matches("Verdict", { verdict: "deny" }));
  assert.throws(() => parseExact('{"verdict":"modify","args":{"n":1.00000000000000001}}'), SyntaxError);
});
