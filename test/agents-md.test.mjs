// AGENTS.md describes Constellation, an application repository, not the
// template it was created from: statements written for template consumers
// would send agents the wrong way.
import assert from "node:assert/strict";
import { test } from "node:test";
import { readFileSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const repo = resolve(dirname(fileURLToPath(import.meta.url)), "..");

const TEMPLATE_ONLY = [
  [/no application code/i, "says application code belongs elsewhere"],
  [/created from (?:it|the\s+template)/i, "speaks of repositories created from this one"],
  [/Use\s+this\s+template/i, "names template consumers as users"],
  [/copies\s+`?main`?/i, "says new repositories copy main"],
  [/A new project: replace/i, "keeps a template prompt"],
  [/date is a\s+placeholder/i, "calls the adopted ADR dates placeholders"],
];

test("AGENTS.md has no statements meant for template consumers", () => {
  const text = readFileSync(join(repo, "AGENTS.md"), "utf8");
  const found = TEMPLATE_ONLY.filter(([pattern]) => pattern.test(text)).map(([, why]) => why);
  assert.deepEqual(found, []);
});
