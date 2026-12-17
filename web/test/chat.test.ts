import assert from "node:assert/strict";
import { test } from "node:test";
import type { ChatEvent } from "@constellation/schema/api";
import { Conversation, about, chatIn, shown } from "../src/chat.ts";

const at = "2026-12-16T12:00:00Z";

function after(...events: Partial<ChatEvent>[]): Conversation {
  const c = new Conversation();
  events.forEach((e, i) => c.apply({ seq: i + 1, at, kind: "text", ...e }));
  return c;
}

test("a conversation from its events", () => {
  const c = after(
    { kind: "message", id: "a", text: "Go" }, { kind: "tool", id: "1", name: "Bash", text: "{}" }, { kind: "tool", id: "2", name: "Read", text: "{}" },
    { kind: "result", id: "1", text: "ok" }, { kind: "text", text: "Done." }, { kind: "turn", outcome: "done" },
  );
  assert.deepEqual(c.items, [
    { kind: "message", key: 1, id: "a", text: "Go", at },
    { kind: "calls", key: 2, calls: [{ id: "1", name: "Bash", input: "{}", result: { text: "ok", failed: false, cut: false } }, { id: "2", name: "Read", input: "{}" }] },
    { kind: "text", key: 5, text: "Done." },
  ]);
  assert.deepEqual([c.works, c.last, [...c.messages]], [false, "6", ["a"]]);
  c.apply({ seq: 5, at, kind: "text", text: "Done." }); // it comes again after a lost connection
  assert.equal(c.items.length, 3);
});

test("what it writes now", () => {
  const c = after({ kind: "message", id: "a", text: "Go" });
  assert.equal(c.works, true);
  c.write({ from: 0, text: "Hel" });
  c.write({ from: 3, text: "lo" });
  assert.equal(c.draft, "Hello");
  c.write({ from: 0, text: "Hello you" }); // the whole, for a new connection
  assert.equal(c.draft, "Hello you");
  c.apply({ seq: 2, at, kind: "message", id: "b", text: "And" });
  assert.equal(c.draft, "Hello you");
  c.apply({ seq: 3, at, kind: "text", text: "Hello you" });
  assert.equal(c.draft, "");
});

test("the end of a turn is only shown when it was not a good one", () => {
  const ends = (["done", "stopped", "failed", "interrupted"] as const).map((outcome) => after({ kind: "turn", outcome, text: "x" }).items.length);
  assert.deepEqual(ends, [0, 1, 1, 1]);
});

test("a call in one line, and what it got", () => {
  for (const [name, input, line, whole] of [
    ["Bash", { command: "ls\npwd", description: "List files" }, "List files", "ls\npwd"],
    ["Bash", { command: "ls\npwd" }, "ls", "ls\npwd"],
    ["Edit", { file_path: "/a", old_string: "b" }, "Change /a", "file_path: /a\nold_string: b"],
    ["mcp__constellation__start_issue", { issue: 7 }, "constellation: start issue", "issue: 7"],
    ["New", {}, "New", ""],
  ] as const) {
    const call = { name, input: JSON.stringify(input) };
    assert.deepEqual([about(call), shown(call)], [line, whole]);
  }
  assert.deepEqual([about({ name: "Write", input: '{"file_pa' }), shown({ name: "Write", input: '{"file_pa' })], ["Write", '{"file_pa']);
});

test("the address of a conversation", () => {
  const id = "0193d1f2-0000-4000-8000-000000000001";
  assert.deepEqual(["#chat", `#chat/${id}`, "#chat/x", "#chats", "#", "#chief"].map(chatIn), ["", id, undefined, undefined, undefined, undefined]);
});
