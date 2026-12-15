// Tests the wire-reader rules in lib/json.ts: duplicate object keys and whole
// numbers outside ±(2^53-1) are refused everywhere, including free-form JSON
// values. pkg/jsonint applies the same rules in Go.
import { test } from "node:test";
import assert from "node:assert/strict";
import { parseExact } from "../lib/json.ts";

test("parseExact refuses duplicate object keys anywhere", () => {
  const duplicates = [
    '{"a":1,"a":2}',
    '{"a":1,"a":1}',
    '{"a":{"b":1,"b":2}}',
    '[{"x":1},{"y":1,"y":2}]',
    '{"a":1,"\\u0061":2}',
    '{"args":{"command":"ls","command":"rm"}}',
  ];
  for (const text of duplicates) {
    assert.throws(() => parseExact(text), SyntaxError, text);
  }
  for (const text of ['{"a":1,"b":2}', '{"a":1,"A":2}', '[{"a":1},{"a":2}]', '{"a":1,"a ":2}']) {
    assert.doesNotThrow(() => parseExact(text), text);
  }
});

test("parseExact refuses whole numbers beyond ±(2^53-1) even in free-form values", () => {
  const refused = [
    '{"args":{"n":9007199254740992}}',
    '{"args":{"n":-9007199254740992}}',
    '{"args":{"n":18446744073709551616}}',
    '{"args":{"n":1e300}}',
    '{"subject":{"items":[1,{"n":-1e19}]}}',
    '{"args":{"n":1e400}}',
    '{"args":{"n":1.00000000000000001}}',
  ];
  for (const text of refused) {
    assert.throws(() => parseExact(text), SyntaxError, text);
  }
  const allowed = [
    '{"args":{"n":9007199254740991}}',
    '{"args":{"n":-9007199254740991}}',
    '{"args":{"n":9007199254740991.0}}',
    '{"args":{"a":0.1,"b":1e-5}}',
    '{"args":{"n":0}}',
  ];
  for (const text of allowed) {
    assert.doesNotThrow(() => parseExact(text), text);
  }
});
