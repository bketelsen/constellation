import assert from "node:assert/strict";
import { appendFileSync, mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { type TestContext, test } from "node:test";
import type { ChatDraft, ChatEvent } from "@constellation/schema/api";
import { Chat, Refused } from "../src/chat.ts";
import { longest } from "../src/journal.ts";
import { Fake } from "./fake.ts";

const one = "0193d1f2-0000-4000-8000-000000000001";
const two = "0193d1f2-0000-4000-8000-000000000002";

function setup(t: TestContext) {
  const folder = mkdtempSync(join(tmpdir(), "chief-"));
  t.after(() => rmSync(folder, { recursive: true }));
  const agents: Fake[] = [];
  let seconds = 0;
  const service = () =>
    new Chat({
      folder,
      model: "opus",
      now: () => new Date(Date.UTC(2026, 11, 16, 12, 0, seconds++)),
      start: (start) => {
        agents.push(new Fake(start));
        return agents.at(-1)!;
      },
      log: () => {},
    });
  return { folder, agents, service };
}

/** Reads a conversation from after an event, and keeps what comes. */
function reads(chat: Chat, id: string, after = 0) {
  const events: ChatEvent[] = [];
  const drafts: ChatDraft[] = [];
  const end = chat.read(id, after, { event: (e) => events.push(e), draft: (d) => drafts.push(d) });
  return { events, drafts, end, short: () => events.map((e) => [e.kind, e.text ?? e.outcome].join(" ")) };
}

test("a conversation", async (t) => {
  const { agents, service } = setup(t);
  const chat = service();
  assert.deepEqual(chat.state(), { conversations: [], model: "opus" });
  chat.message(one, { id: "a", text: "What needs me?\nAll of it." });
  const [agent] = agents as [Fake];
  assert.deepEqual([agent.start, agent.said], [{ id: one, model: "opus" }, [{ text: "What needs me?\nAll of it.", id: "a" }]]);
  const page = reads(chat, one);
  await agent.words("Let me ");
  await agent.words("look.");
  const late = reads(chat, one);
  assert.deepEqual([page.drafts, late.drafts], [[{ from: 0, text: "Let me " }, { from: 7, text: "look." }], [{ from: 0, text: "Let me look." }]]);
  await agent.text("Let me look.");
  await agent.tool("t1", "Bash", { command: "ls" });
  await agent.returns("t1", [{ type: "text", text: "no" }, { type: "image" }], true);
  assert.equal(chat.state().works, one);
  await agent.send({ type: "rate_limit_event", rate_limit_info: { status: "allowed_warning", utilization: 0.8, resetsAt: 1_765_900_800 } });
  await agent.result();
  assert.deepEqual(page.events.map(({ at: _, ...e }) => e), [
    { seq: 1, kind: "message", id: "a", text: "What needs me?\nAll of it." },
    { seq: 2, kind: "text", text: "Let me look." },
    { seq: 3, kind: "tool", id: "t1", name: "Bash", text: '{"command":"ls"}' },
    { seq: 4, kind: "result", id: "t1", text: "no\n(image)", failed: true },
    { seq: 5, kind: "turn", outcome: "done" },
  ]);
  assert.deepEqual(chat.state(), {
    conversations: [{ id: one, title: "What needs me?", at: "2026-12-16T12:00:04.000Z" }], model: "opus",
    limit: { status: "warning", used: 0.8, until: "2025-12-16T16:00:00.000Z" },
  });
  assert.deepEqual(reads(chat, one, 4).short(), ["turn done"]);
  // The session stays open for the next message.
  chat.message(one, { id: "b", text: "And now?" });
  assert.deepEqual([agents.length, agent.said.length], [1, 2]);
});

test("the same message twice is said once, also after a restart", async (t) => {
  const { agents, service } = setup(t);
  const chat = service();
  chat.message(one, { id: "a", text: "Go" });
  chat.message(one, { id: "a", text: "Go" });
  assert.equal(agents[0]!.said.length, 1);
  await agents[0]!.result();
  chat.close();
  const next = service();
  next.recover();
  next.message(one, { id: "a", text: "Go" });
  assert.deepEqual([agents.length, reads(next, one).short()], [1, ["message Go", "turn done"]]);
});

test("what its helpers do stays out, and so do words without an answer", async (t) => {
  const { agents, service } = setup(t);
  const chat = service();
  chat.message(one, { id: "a", text: "Go" });
  const page = reads(chat, one);
  await agents[0]!.send({ type: "assistant", parent_tool_use_id: "t1", message: { content: [{ type: "text", text: "inside" }] } });
  await agents[0]!.send({ type: "stream_event", parent_tool_use_id: "t1", event: { type: "content_block_delta", index: 0, delta: { type: "text_delta", text: "inside" } } });
  await agents[0]!.send({ type: "user", parent_tool_use_id: null, message: { role: "user", content: [{ type: "text", text: "[Request interrupted by user]" }] } });
  await agents[0]!.text(" \n");
  assert.deepEqual([page.short(), page.drafts], [["message Go"], []]);
});

test("stop", async (t) => {
  const { agents, service } = setup(t);
  const chat = service();
  chat.message(one, { id: "a", text: "Count" });
  const page = reads(chat, one);
  chat.stop(two); // it does not work there
  assert.equal(agents[0]!.interrupts, 0);
  chat.stop(one);
  await agents[0]!.result({ subtype: "error_during_execution", is_error: true, errors: ["aborted"] });
  assert.deepEqual([agents[0]!.interrupts, page.short(), chat.state().works], [1, ["message Count", "turn stopped"], undefined]);
  // The next turn is not taken for a stopped one.
  chat.message(one, { id: "b", text: "Go on" });
  await agents[0]!.result();
  assert.equal(page.short().at(-1), "turn done");
  // One that does not listen is closed, and the next message opens another.
  chat.message(one, { id: "c", text: "Count" });
  agents[0]!.onInterrupt = () => Promise.reject(new Error("gone"));
  chat.stop(one);
  await new Promise((done) => setImmediate(done));
  assert.deepEqual([agents[0]!.closed, page.short().at(-1)], [true, "turn stopped"]);
  chat.message(one, { id: "d", text: "Hello" });
  assert.equal(agents.length, 2);
});

test("a message that waits keeps it at work", async (t) => {
  const { agents, service } = setup(t);
  const chat = service();
  chat.message(one, { id: "a", text: "One" });
  chat.message(one, { id: "b", text: "Two" });
  await agents[0]!.result({ queued_turn_count: 1 });
  assert.equal(chat.state().works, one);
  await agents[0]!.result({ queued_turn_count: 0 });
  assert.equal(chat.state().works, undefined);
  assert.deepEqual(reads(chat, one).events.filter((e) => e.kind === "turn").map((e) => e.more), [true, undefined]);
  await agents[0]!.words("By itself"); // a command that ran in the background has ended
  assert.equal(chat.state().works, one);
});

test("failures", async (t) => {
  const { agents, service } = setup(t);
  const chat = service();
  chat.message(one, { id: "a", text: "Go" });
  const page = reads(chat, one);
  await agents[0]!.result({ is_error: true, result: "You have reached your limit" });
  chat.message(one, { id: "b", text: "Go" });
  await agents[0]!.send(new Error("claude is not there"));
  assert.deepEqual([agents[0]!.closed, chat.state().works], [true, undefined]);
  chat.message(one, { id: "c", text: "Go" });
  await agents[1]!.send(undefined);
  assert.deepEqual(page.short().filter((e) => e.startsWith("turn")), ["turn You have reached your limit", "turn claude is not there", "turn the session has ended"]);
  // Without a sign-in the owner reads how to get one, and the next message looks for it again.
  chat.message(one, { id: "s", text: "Go" });
  await agents[2]!.send({ type: "assistant", parent_tool_use_id: null, error: "authentication_failed", message: { content: [{ type: "text", text: "Please run /login" }] } });
  await agents[2]!.result({ is_error: true, result: "Please run /login" });
  assert.match(page.short().at(-1)!, /^turn Claude does not know the chief: [^]*chief-start sign-in$/);
  assert.equal(page.short().some((e) => e.includes("/login")), false);
  assert.equal(agents.splice(2, 1)[0]!.closed, true);
  // One that ends while it does nothing is no failure.
  chat.message(one, { id: "d", text: "Go" });
  await agents[2]!.result();
  await agents[2]!.send(undefined);
  assert.deepEqual([page.events.at(-1)?.outcome, agents[2]!.closed], ["done", true]);
});

test("it works in one conversation at a time", async (t) => {
  const { agents, service } = setup(t);
  const chat = service();
  chat.message(one, { id: "a", text: "One" });
  assert.throws(() => chat.message(two, { id: "b", text: "Two" }), (e) => e instanceof Refused && e.code === 409);
  assert.equal(chat.state().conversations.length, 1);
  await agents[0]!.result();
  chat.message(two, { id: "b", text: "Two" });
  assert.deepEqual([agents[0]!.closed, agents[1]!.start.id, chat.state().conversations.map((c) => c.title)], [true, two, ["Two", "One"]]);
  // What the closed one still says goes nowhere.
  await agents[0]!.text("late");
  assert.deepEqual([reads(chat, one).short().at(-1), reads(chat, two).short()], ["turn done", ["message Two"]]);
  for (const id of ["../x", "", one.toUpperCase()]) assert.throws(() => chat.message(id, { id: "c", text: "x" }), (e) => e instanceof Refused && e.code === 404);
  assert.throws(() => reads(chat, "0193d1f2-0000-4000-8000-000000000003"), Refused);
});

test("the model can change, also before the session is open", async (t) => {
  const { agents, service } = setup(t);
  const chat = service();
  await chat.model("sonnet");
  chat.message(one, { id: "a", text: "Go" });
  await chat.model("opus");
  assert.deepEqual([agents[0]!.start.model, agents[0]!.named, chat.state().model], ["sonnet", "opus", "opus"]);
});

test("the service ends in the middle", async (t) => {
  const { folder, agents, service } = setup(t);
  const first = service();
  first.message(one, { id: "a", text: "Go" });
  await agents[0]!.tool("t1", "Bash", {});
  first.close();
  appendFileSync(join(folder, `${one}.jsonl`), '{"seq":3,"at":"2026-'); // the machine lost its power
  const second = service();
  const page = reads(second, one);
  assert.deepEqual(page.short(), ["message Go", "tool {}"]);
  second.recover();
  assert.deepEqual([page.short().at(-1), agents[1]!.start.id, second.state().works], ["turn interrupted", one, one]);
  assert.match(agents[1]!.said[0]!.text, /From the service, not from the owner/);
  await agents[1]!.text("Going on.");
  second.close();
  // The second time in a row it may be the work itself that ends the service.
  const third = service();
  third.recover();
  assert.deepEqual([agents.length, third.state().works, reads(third, one).short().slice(-2)], [2, undefined, ["text Going on.", "turn interrupted"]]);
  third.recover();
  assert.equal(reads(third, one).events.length, 5);
  const lines = readFileSync(join(folder, `${one}.jsonl`), "utf8").trimEnd().split("\n").map((l) => JSON.parse(l) as ChatEvent);
  assert.deepEqual(lines.map((e) => e.seq), [1, 2, 3, 4, 5]);
});

test("words that the session had not read are not lost with it", async (t) => {
  const { agents, service } = setup(t);
  const first = service();
  first.message(one, { id: "a", text: "First" });
  await agents[0]!.tool("t1", "Bash", {});
  first.message(one, { id: "b", text: "Do not merge" });
  await agents[0]!.result({ queued_turn_count: 1 });
  first.close();
  const second = service();
  second.recover();
  assert.match(agents[1]!.said[0]!.text, /<owner>\nFirst\n<\/owner>\n\n<owner>\nDo not merge\n<\/owner>/);
  second.close(); // before it has read that
  const third = service();
  third.recover(); // it waits for the owner
  third.message(one, { id: "c", text: "Now" });
  assert.match(agents[2]!.said[0]!.text, /From the service[^]*Do not merge[^]*<owner>\nNow\n/);
  await agents[2]!.result();
  await agents[2]!.send(undefined);
  third.message(one, { id: "d", text: "More" });
  assert.equal(agents[3]!.said[0]!.text, "More"); // all was read
});

test("a damaged file stops no other conversation", async (t) => {
  const { folder, agents, service } = setup(t);
  const first = service();
  for (const id of [one, two]) {
    first.message(id, { id: "a", text: "Go" });
    await agents.at(-1)!.result();
  }
  first.close();
  appendFileSync(join(folder, `${one}.jsonl`), '{"seq":3,"at":"2026-12-16T12:00:00Z","kind":"message","text":7}\n');
  const second = service();
  second.recover();
  assert.deepEqual(second.state().conversations.map((c) => c.id), [two]);
  assert.match(readFileSync(join(folder, `${one}.jsonl.damaged`), "utf8"), /"Go"/);
  second.message(one, { id: "b", text: "Again" });
  assert.deepEqual(reads(second, one).short(), ["message Again"]);
});

test("a very long text is cut", async (t) => {
  const { agents, service } = setup(t);
  const chat = service();
  chat.message(one, { id: "a", text: "Go" });
  await agents[0]!.returns("t1", `${"x".repeat(longest - 1)}😀`);
  const last = reads(chat, one).events.at(-1)!;
  assert.deepEqual([last.cut, last.text!.length, last.text!.isWellFormed()], [true, longest, true]);
});
