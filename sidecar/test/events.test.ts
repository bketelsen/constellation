import assert from "node:assert/strict";
import { test } from "node:test";
import type { AgentSessionEvent } from "@earendil-works/pi-coding-agent";
import { validator } from "@constellation/schema/wire";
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
  for (const body of sent) assert.ok(valid(JSON.parse(JSON.stringify(body))), JSON.stringify([body, valid.errors]));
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

test("clip keeps surrogate pairs whole", () => {
  assert.equal(clip("ab", 2), "ab");
  assert.equal(clip("a🥟b", 2), "a… [3 more chars]");
  assert.equal(clip("a🥟b", 3), "a🥟… [1 more chars]");
});
