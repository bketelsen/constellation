// One place on the runner gives an event its id, seq and stream: emit of the Hub
// client, because only it knows the lease and what the Hub has stored. A second
// one would give two events one seq, or leave a gap (ADR-0013).
import assert from "node:assert/strict";
import { test } from "node:test";
import { globSync, readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

const root = fileURLToPath(new URL("../", import.meta.url));
const client = "internal/runner/hubclient/leases.go";
const session = "internal/runner/session/session.go";
// The types that have the three fields, the fields in Go and in JSON, and the
// package that makes ids. Many types have an ID, so for that one only a write counts.
const stamps = /\bevents\.Event\b|\bTaskEvent\b|\bSeq\b|\bStream\b|"(?:seq|stream)"|\.ID\s*=(?!=)|oklog\/ulid|\bulid\.\w+/g;
// What emit needs, and before it m.Seq, the Hub's acknowledgement. The list is
// exact, so a second stamper in the client fails however it is written.
const allowed = ["oklog/ulid", "Seq", "TaskEvent", "events.Event", "ulid.Make", "Seq", "Stream"];

const uses = (code) => code.replace(/\/\/.*/g, "").match(stamps) ?? [];
const read = (file) => readFileSync(root + file, "utf8");
const check = (file, code) => assert.deepEqual(uses(code), file === client ? allowed : [], file);

test("only emit of the Hub client stamps events on the runner", () => {
  const files = globSync(["cmd/runner/**/*.go", "internal/runner/**/*.go"], { cwd: root })
    .filter((file) => !file.endsWith("_test.go"));
  assert.ok([client, session, "cmd/runner/main.go"].every((file) => files.includes(file)));
  for (const file of files) check(file, read(file));
});

test("the guard sees a second stamper, however it is written", () => {
  for (const file of [client, session]) {
    for (const code of [
      "x := events.Event{ID: id}",
      "var e events.Event",
      "var m runner.TaskEvent",
      "m.Event.ID = id",
      "m.Event.Seq = l.seq + 1",
      "m.Event.ID, m.Event.Seq = id, 1",
      "e.Seq++",
      "seq := &e.Seq",
      "e.Stream = stream",
      'e := map[string]any{"seq": 1}',
      "id := ulid.Make()",
    ]) {
      assert.throws(() => check(file, `${read(file)}\nfunc second() { ${code} }\n`), { code: "ERR_ASSERTION" }, `${file}: ${code}`);
    }
    for (const code of ["var f func(events.Body) error", "t := events.EventTypeTextDelta", "if l.ID == id {}", "// Seq comes later"]) {
      check(file, `${read(file)}\nfunc other() {\n${code}\n}\n`);
    }
  }
});
