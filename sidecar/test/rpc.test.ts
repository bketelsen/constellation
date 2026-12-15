import assert from "node:assert/strict";
import { PassThrough } from "node:stream";
import { test } from "node:test";
import { type Handlers, RpcError, RpcPeer } from "../src/rpc.ts";

/** A peer with the runner's end of its connection. */
function connect(handlers: Partial<Handlers> = {}) {
  const input = new PassThrough();
  const sent: any[] = [];
  let wake = () => {};
  const rpc = new RpcPeer((line) => {
    assert.ok(line.endsWith("\n"));
    sent.push(JSON.parse(line));
    wake();
  });
  const closed = new Promise<void>((resolve) => rpc.listen(input, handlers as Handlers, resolve));
  /** Writes raw text and returns the next message that the peer sends. */
  const ask = async (text: string | Buffer) => {
    const next = new Promise<void>((resolve) => (wake = resolve));
    input.write(text);
    await next;
    return sent.at(-1);
  };
  return { rpc, input, sent, ask, closed };
}

const call = { callId: "c", name: "bash", args: { command: "ls" } };
const prompt = (id: unknown, text = "hi") => JSON.stringify({ jsonrpc: "2.0", id, method: "prompt", params: { text } });

test("answers requests, also when a message comes in pieces", async () => {
  const { input, ask } = connect({ prompt: async ({ text }) => ({ text: `${text}!` }) });
  const line = Buffer.from(`${prompt("a", "zażółć   🥟")}\n`);
  const cut = line.indexOf(0xf0) + 2; // inside the emoji
  input.write(line.subarray(0, cut));
  const answer = await ask(line.subarray(cut));
  assert.deepEqual(answer, { jsonrpc: "2.0", id: "a", result: { text: "zażółć \u2028 🥟!" } });
});

test("refuses invalid requests with the contract's error codes", async () => {
  const { ask } = connect({
    prompt: async ({ text }) => {
      throw text === "busy" ? new RpcError(-32001, "busy") : new Error("broke");
    },
  });
  const initialize = { taskId: "01ARZ3NDEKTSV4RRFFQ69G5FAV", agentId: "a", cwd: "/", model: { kind: "scripted", script: [] } };
  for (const [line, id, code] of [
    ["junk", null, -32700],
    ['{"jsonrpc":"2.0","id":1,"method":"prompt","params":{"text":"x","n":1e400}}', null, -32700],
    ["[]", null, -32600],
    ['{"jsonrpc":"2.0","method":"prompt","params":{"text":"x"}}', null, -32600],
    ['{"id":1,"method":"prompt","params":{"text":"x"}}', 1, -32600],
    ['{"jsonrpc":"2.0","id":1,"method":"nope"}', 1, -32601],
    ['{"jsonrpc":"2.0","id":1,"method":"prompt","params":{}}', 1, -32602],
    ['{"jsonrpc":"2.0","id":1,"method":"prompt","params":{"text":"x","extra":1}}', 1, -32602],
    [JSON.stringify({ jsonrpc: "2.0", id: 1, method: "initialize", params: { ...initialize, protocolVersion: 2 } }), 1, -32002],
    [prompt(1, "busy"), 1, -32001],
    [prompt(1), 1, -32000],
  ] as const) {
    const answer = await ask(`${line}\n`);
    assert.deepEqual([answer.id, answer.error?.code], [id, code], line);
  }
});

test("takes only a valid verdict", async () => {
  const { rpc, input, sent } = connect();
  const verdict = (answer: object) => {
    const result = rpc.toolBefore(call, 60_000);
    input.write(`${JSON.stringify({ jsonrpc: "2.0", id: sent.at(-1).id, ...answer })}\n`);
    return result;
  };
  assert.deepEqual(await verdict({ result: { verdict: "allow" } }), { verdict: "allow" });
  for (const [answer, reason] of [
    [{ error: { code: -32000, message: "policy broke" } }, /policy broke/],
    [{ result: { verdict: "deny" } }, /invalid verdict/],
    [{ result: { verdict: "modify" } }, /invalid verdict/],
    [{ result: { verdict: "allow", extra: 1 } }, /invalid verdict/],
    [{ result: {} }, /invalid verdict/],
    [{ result: null }, /invalid verdict/],
    [{ result: { verdict: "allow" }, error: { code: -32000, message: "x" } }, /invalid response/],
    [{ jsonrpc: "1.0", result: { verdict: "allow" } }, /invalid response/],
  ] as const) {
    await assert.rejects(verdict(answer), reason, JSON.stringify(answer));
  }
});

test("a verdict after the timeout has no effect", async (t) => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const { rpc, input, ask, sent } = connect({ prompt: async () => ({ text: "" }) });
  const late = rpc.toolBefore(call, 30_000);
  t.mock.timers.tick(30_000);
  await assert.rejects(late, /no answer within 30000 ms/);
  input.write(`${JSON.stringify({ jsonrpc: "2.0", id: sent.at(-1).id, result: { verdict: "allow" } })}\n`);
  assert.equal((await ask(`${prompt(9)}\n`)).id, 9); // the connection goes on
});

test("a lost connection fails the calls that wait, and later ones", async () => {
  const { rpc, input, closed } = connect();
  const waiting = assert.rejects(rpc.toolBefore(call, 60_000), /closed the connection/);
  input.end();
  await closed;
  await waiting;
  await assert.rejects(rpc.toolBefore(call, 60_000), /closed the connection/);
});
