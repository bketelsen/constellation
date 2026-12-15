// The schema guide is a contract spec, so its ADR links are complete in both
// directions (AGENTS.md, "Cross-linking is mandatory").
import assert from "node:assert/strict";
import { existsSync, readFileSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

const repo = resolve(dirname(fileURLToPath(import.meta.url)), "..");
const readme = join(repo, "schema", "README.md");

test("schema/README.md links its ADRs and each ADR links it back", () => {
  const text = readFileSync(readme, "utf8");
  const links = [...text.matchAll(/\]\((\.\.\/docs\/adr\/[^)#\s]+\.md)(?:#[^)\s]*)?\)/g)].map((match) => match[1]);
  assert.ok(links.length > 0, "schema/README.md links no ADR");
  for (const link of new Set(links)) {
    const adrPath = resolve(dirname(readme), link);
    assert.ok(existsSync(adrPath), `schema/README.md: link ${link} does not resolve`);
    const adr = readFileSync(adrPath, "utf8");
    assert.match(
      adr,
      /\]\(\.\.\/\.\.\/schema\/README\.md(?:#[^)\s]*)?\)/,
      `${link} does not link schema/README.md back`,
    );
  }
});
