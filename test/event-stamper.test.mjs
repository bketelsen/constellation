// One place on the runner gives an event its id, seq and stream: emit of the Hub
// client, because only it knows the lease and what the Hub has stored. A second
// one would give two events one seq, or leave a gap (ADR-0013).
import assert from "node:assert/strict";
import { test } from "node:test";
import { globSync, readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

const root = fileURLToPath(new URL("../", import.meta.url));
// The type that has the three fields, the fields, and the package that makes ids.
const stamps = /\bevents\.Event\b|\bSeq\b|\bStream\b|oklog\/ulid/;
const withoutComments = (code) => code.replace(/\/\/.*/g, "");
const read = (file) => withoutComments(readFileSync(root + file, "utf8"));

test("only the Hub client stamps events on the runner", () => {
  const files = globSync(["cmd/runner/**/*.go", "internal/runner/**/*.go"], { cwd: root })
    .filter((file) => !file.endsWith("_test.go"));
  assert.ok(files.includes("internal/runner/session/session.go") && files.includes("cmd/runner/main.go"));
  const client = files.filter((file) => file.startsWith("internal/runner/hubclient/"));
  assert.deepEqual(files.filter((file) => !client.includes(file) && stamps.test(read(file))), []);
  const places = client.flatMap((file) => [...read(file).matchAll(/\bevents\.Event\{/g)].map(() => file));
  assert.deepEqual(places, ["internal/runner/hubclient/leases.go"]);
});

test("the guard sees each way to stamp an event", () => {
  for (const code of [
    "events.Event{ID: id}", "var e events.Event", "e.Seq++", "body.Stream = stream", 'import "github.com/oklog/ulid/v2"',
  ]) assert.match(withoutComments(code), stamps, code);
  for (const code of ["func(events.Body) error", "events.EventTypeTextDelta", "// Seq comes later"]) {
    assert.doesNotMatch(withoutComments(code), stamps, code);
  }
});
