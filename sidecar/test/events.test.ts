import assert from "node:assert/strict";
import { test } from "node:test";
import type { AgentSessionEvent } from "@earendil-works/pi-coding-agent";
import { parseExact, validator } from "@constellation/schema/wire";
import { EventMapper } from "../src/events.ts";
import { clip } from "../src/text.ts";

function mapAll(events: object[], blocked?: string): any[] {
  const sent: any[] = [];
  const mapper = new EventMapper({ agentId: "a", taskId: "01ARZ3NDEKTSV4RRFFQ69G5FAV" }, (body) => sent.push(body));
  mapper.startTurn();
  if (blocked) mapper.markBlocked(blocked);
  for (const event of events) mapper.map(event as AgentSessionEvent);
  mapper.finishTurn(false);
  const valid = validator("events", "Body");
  for (const body of sent) assert.ok(valid(parseExact(JSON.stringify(body))), JSON.stringify([body, valid.errors]));
  return sent;
}

test("odd values from pi or a provider still make valid events", () => {
  const usage = { input: 1.5, output: -1, cacheRead: Number.NaN, totalTokens: 3, cost: { total: Number.NaN } };
  const sent = mapAll([
    { type: "message_start", message: { role: "assistant" } },
    { type: "message_end", message: { role: "assistant", content: [{ type: "text", text: "hi" }], stopReason: "stop", usage } },
    { type: "tool_execution_start", toolCallId: "c", toolName: "", args: undefined },
    { type: "tool_execution_end", toolCallId: "c", toolName: "", isError: true, result: undefined },
  ]);
  assert.deepEqual(sent.at(-1).data.usage, { input: 2, output: 0, cacheRead: 0, cacheWrite: 0, totalTokens: 3, cost: 0 });
  assert.equal(sent.at(-2).data.status, "error");
});

test("a blocked call is denied, and large values are cut", () => {
  const big = "x".repeat(10_000);
  const content = [{ type: "text", text: big }, { type: "image" }];
  const [, started, output, finished] = mapAll([
    { type: "tool_execution_start", toolCallId: "c", toolName: "write", args: { content: big } },
    { type: "tool_execution_update", toolCallId: "c", partialResult: { content } },
    { type: "tool_execution_end", toolCallId: "c", isError: true, result: { content }, durationMs: 1.4 },
  ], "c");
  assert.equal(finished.data.status, "denied");
  for (const body of [started, output, finished]) assert.ok(JSON.stringify(body).length < 3_000, body.type);
});

test("arguments that the runner cannot read are sent in a form that it can", () => {
  const args = JSON.parse('{"limit":1e300,"list":[{"n":1e400,"ok":1.5}],"\\ud800":1,"\\ud801":2,"__proto__":{"a":1}}');
  const deep = JSON.parse("[".repeat(100_000) + "]".repeat(100_000));
  const [, started, nested] = mapAll([
    { type: "tool_execution_start", toolCallId: "c", toolName: "read", args },
    { type: "tool_execution_start", toolCallId: "d", toolName: "read", args: deep },
  ]);
  const want = '{"limit":"1e+300","list":[{"n":"Infinity","ok":1.5}],"\ufffd":2,"__proto__":{"a":1}}';
  assert.equal(JSON.stringify(started.data.args), want);
  assert.ok(JSON.stringify(nested.data.args).length < 3_000);
});

test("absurd usage counts and durations are clamped to the contract's range", () => {
  const max = Number.MAX_SAFE_INTEGER;
  const usage = { input: 1e300, output: max + 100, cacheRead: Infinity, cacheWrite: -5, totalTokens: 1e300, cost: { total: 1e308 } };
  const message = (u: object) => ({
    type: "message_end",
    message: { role: "assistant", content: [{ type: "text", text: "hi" }], stopReason: "stop", usage: u },
  });
  const sent = mapAll([
    { type: "message_start", message: { role: "assistant" } },
    message(usage),
    message(usage),
    { type: "tool_execution_end", toolCallId: "c", toolName: "bash", isError: false, result: undefined, durationMs: 1e300 },
  ]);
  assert.deepEqual(sent.find((body) => body.type === "turn.finished").data.usage, {
    input: max,
    output: max,
    cacheRead: 0,
    cacheWrite: 0,
    totalTokens: max,
    cost: max,
  });
  assert.equal(sent.find((body) => body.type === "tool.finished").data.durationMs, max);
});

test("clip keeps surrogate pairs whole", () => {
  assert.equal(clip("ab", 2), "ab");
  assert.equal(clip("a🥟b", 2), "a… [3 more chars]");
  assert.equal(clip("a🥟b", 3), "a🥟… [1 more chars]");
});
