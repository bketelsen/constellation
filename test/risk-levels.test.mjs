// The Hub computes the risk level of a change in Go, and core's workflow sets the label with
// the vendored code here. Both must read .github/risk-paths.json in the same way, so both
// are held against the same cases.
import assert from "node:assert/strict";
import { test } from "node:test";
import { readFileSync } from "node:fs";
import { ORG_FLOORS, levelOfPullRequest, parseStrictJson, validateGlob, validateRiskPaths } from "../scripts/lib/risk-paths.mjs";

const read = (path) => readFileSync(new URL(`../${path}`, import.meta.url), "utf8");
const { lists, globs, cases } = JSON.parse(read("internal/hub/checks/testdata/levels.json"));

// The level, or null for a list that is not valid.
function level(text, paths) {
  try {
    const list = parseStrictJson(text);
    return validateRiskPaths(list).ok ? levelOfPullRequest(list, paths).level : null;
  } catch {
    return null;
  }
}

test("core's code gives the levels that the Hub's tests expect", () => {
  for (const { list, paths, level: want } of cases) {
    assert.equal(level(lists[list], paths), want, `${list}: ${paths}`);
  }
  for (const glob of globs.valid) assert.deepEqual(validateGlob(glob), [], glob);
  for (const glob of globs.invalid) assert.notDeepEqual(validateGlob(glob), [], glob);
});

test("the Hub has the floor of the organization", () => {
  const source = read("internal/hub/checks/risk.go");
  const strings = (name) => [...source.match(new RegExp(`${name}\\s+= \\[\\]string\\{([^}]*)\\}`))[1].matchAll(/"([^"]*)"/g)].map((m) => m[1]);
  assert.deepEqual(strings("floorWords"), ORG_FLOORS.L1.words);
  assert.deepEqual(strings("floorExtensions"), ORG_FLOORS.L1.extensions);
  assert.deepEqual(strings("floorGlobs"), ORG_FLOORS.L2.globs);
});
