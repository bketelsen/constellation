// Docs: a runner's sandbox label is not proof of trust; trust is stored on the
// Hub at registration, and the CLI says so (issue #17).
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { test } from "node:test";

const read = (path) => readFileSync(new URL(`../${path}`, import.meta.url), "utf8").replace(/\s+/g, " ");

test("docs say runner labels are not trust and trust is stored on the Hub at registration", () => {
  for (const path of ["schema/README.md", "docs/design/hub-core.md"]) {
    const text = read(path);
    assert.match(text, /stored on the Hub at registration/, `${path} names where trust is stored`);
    assert.match(text, /labels?[^.]*?(?:not trust|never proof of trust)/i, `${path} says labels are not trust`);
    assert.match(text, /sandbox[^.]*?(?:not trust|never proof of trust)|(?:not trust|never proof of trust)[^.]*?sandbox/i, `${path} names the sandbox label`);
  }
});
