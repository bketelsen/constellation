import assert from "node:assert/strict";
import { test } from "node:test";
import { copyFileSync, existsSync, mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { execFileSync, spawnSync } from "node:child_process";

// The stub generator writes 1 Go and 1 TypeScript file per schema into
// OUT/pkg/schema and OUT/ts/schema/src (OUT defaults to the repository), and
// empties both first, as generate.sh does.
const stub = `#!/bin/sh
set -eu
out=\${1:-.}
rm -rf "$out/pkg/schema" "$out/ts/schema/src"
mkdir -p "$out/pkg/schema" "$out/ts/schema/src"
for f in schema/*.schema.json; do
	n=$(basename "$f" .schema.json)
	cp "$f" "$out/pkg/schema/$n.gen.go"
	cp "$f" "$out/ts/schema/src/$n.gen.ts"
done
`;

function repo(t) {
  const dir = mkdtempSync(join(tmpdir(), "check-generated-"));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  for (const sub of ["scripts", "schema", "pkg/schema", "ts/schema/src"]) mkdirSync(join(dir, sub), { recursive: true });
  copyFileSync(new URL("../scripts/check-generated.sh", import.meta.url), join(dir, "scripts/check-generated.sh"));
  writeFileSync(join(dir, "scripts/generate.sh"), stub, { mode: 0o755 });
  for (const n of ["a", "b"]) {
    writeFileSync(join(dir, `schema/${n}.schema.json`), `{"title": "${n}"}\n`);
    writeFileSync(join(dir, `pkg/schema/${n}.gen.go`), `{"title": "${n}"}\n`);
    writeFileSync(join(dir, `ts/schema/src/${n}.gen.ts`), `{"title": "${n}"}\n`);
  }
  git(dir, "init", "-q");
  commit(dir);
  return dir;
}

function git(dir, ...args) {
  const id = ["-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false"];
  return execFileSync("git", ["-C", dir, ...id, ...args], { encoding: "utf8" });
}

function commit(dir) {
  git(dir, "add", "-A");
  git(dir, "commit", "-qm", "change");
}

// Runs the check and asserts that it left the working tree as it found it.
function check(dir) {
  const status = () => git(dir, "status", "--porcelain", "--untracked-files=all", "--ignored");
  const before = status();
  const run = spawnSync("sh", [join(dir, "scripts/check-generated.sh")], { encoding: "utf8" });
  assert.equal(status(), before, `check-generated changed the working tree\n${run.stdout}${run.stderr}`);
  return run;
}

test("check-generated passes when the outputs match", (t) => {
  const run = check(repo(t));
  assert.equal(run.status, 0, run.stdout + run.stderr);
});

const failing = {
  "a removed schema": (dir) => rmSync(join(dir, "schema/b.schema.json")),
  "a stray file": (dir) => writeFileSync(join(dir, "pkg/schema/notes.txt"), "keep me\n"),
  "a stale output": (dir) => (writeFileSync(join(dir, "pkg/schema/a.gen.go"), "old\n"), commit(dir)),
  "a missing output": (dir) => (rmSync(join(dir, "ts/schema/src/a.gen.ts")), commit(dir)),
  "an extra output": (dir) => (writeFileSync(join(dir, "ts/schema/src/c.gen.ts"), "c\n"), commit(dir)),
};
for (const [name, change] of Object.entries(failing)) {
  test(`check-generated fails on ${name} and changes nothing`, (t) => {
    const dir = repo(t);
    change(dir);
    const run = check(dir);
    assert.notEqual(run.status, 0, run.stdout + run.stderr);
    if (name === "a stray file") assert.ok(existsSync(join(dir, "pkg/schema/notes.txt")));
  });
}

// The check guards the pull request that adds or changes generated code only
// when that pull request's make verify runs it.
test("make verify runs check-generated", () => {
  const root = fileURLToPath(new URL("..", import.meta.url));
  const plan = execFileSync("make", ["-n", "--no-print-directory", "verify"], { cwd: root, encoding: "utf8" });
  assert.match(plan, /^\.\/scripts\/check-generated\.sh$/m);
});
