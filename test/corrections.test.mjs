import assert from "node:assert/strict";
import { test } from "node:test";
import { readFileSync, readdirSync } from "node:fs";

test("a correction record names the pull request that its evidence cites first", () => {
  const dir = new URL("../.memory/corrections/", import.meta.url);
  for (const name of readdirSync(dir).filter((f) => /-pr-\d+-/.test(f)))
    assert.match(JSON.parse(readFileSync(new URL(name, dir), "utf8")).evidence, new RegExp(`^\\S+#${name.match(/-pr-(\d+)-/)[1]}\\b`), name);
});
