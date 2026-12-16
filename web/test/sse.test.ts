import assert from "node:assert/strict";
import { test } from "node:test";
import { type Deps, Parser, type Reader, follow, pause, silence } from "../src/sse.ts";

test("a message comes out whole, however the text is cut", () => {
  const text = 'id: 1\ndata: {"a":1}\n\n: keepalive\n\nid:\nevent: reset\ndata: {}\n\nid: 2\nda';
  for (const size of [1, 7, 1000]) {
    const parser = new Parser();
    const got = [];
    for (let i = 0; i < text.length; i += size) got.push(...parser.feed(text.slice(i, i + size)));
    assert.deepEqual(got, [
      { id: "1", event: "", data: '{"a":1}' }, { id: "", event: "", data: "" }, { id: "", event: "reset", data: "{}" },
    ]);
    assert.deepEqual(parser.feed("ta: x\n\n"), [{ id: "2", event: "", data: "x" }]);
  }
});

const settled = () => new Promise((done) => setImmediate(done));

/** A Hub whose connections the test feeds, and timers that only the test lets go off. */
function hub() {
  const connections: { last: string | undefined; send(text: string): Promise<unknown>; end(): Promise<unknown>; signal: AbortSignal }[] = [];
  const timers = new Map<object, { f: () => void; ms: number }>();
  let status = 200;
  const deps: Deps = {
    async fetch(_path, init) {
      if (status !== 200) return new Response("no", { status });
      let body!: ReadableStreamDefaultController<Uint8Array>;
      const stream = new ReadableStream<Uint8Array>({ start: (c) => void (body = c) });
      const signal = init.signal!;
      signal.addEventListener("abort", () => { try { body.error(new Error("aborted")); } catch { /* it has ended */ } });
      connections.push({
        last: (init.headers as Record<string, string>)["Last-Event-ID"], signal,
        send: (text) => (body.enqueue(new TextEncoder().encode(text)), settled()),
        end: () => (body.close(), settled()),
      });
      return new Response(stream);
    },
    setTimer(f, ms) {
      const timer = {};
      timers.set(timer, { f, ms });
      return timer;
    },
    clearTimer: (timer) => void timers.delete(timer as object),
  };
  const got: string[] = [];
  const reader: Reader = { last: "", event: (data) => got.push(data), reset: () => got.push("reset") };
  const pass = async (ms: number) => {
    for (const [timer, { f, ms: at }] of [...timers]) if (at === ms) (timers.delete(timer), f());
    await settled();
  };
  return { connections, deps, reader, got, pass, timers, refuse: (code: number) => void (status = code) };
}

test("the next connection goes on after the last event", async () => {
  const { connections, deps, reader, got, pass, timers } = hub();
  const stop = new AbortController();
  const ended = follow("/x", reader, stop.signal, deps);
  await settled();
  assert.equal(connections[0]!.last, undefined);
  await connections[0]!.send("id: a\ndata: 1\n\nid: b\ndata: 2\n\n: keepalive\n\n");
  await connections[0]!.end();
  await pass(pause);
  assert.equal(connections[1]!.last, "b");
  await connections[1]!.send("id: c\ndata: 3\n\n");
  // Nothing comes any more, and nobody says so.
  await pass(silence);
  assert.equal(connections[1]!.signal.aborted, true);
  await pass(pause);
  assert.equal(connections[2]!.last, "c");
  await connections[2]!.send("id:\nevent: reset\ndata: {}\n\nid: a\ndata: 1\n\n");
  assert.deepEqual(got, ["1", "2", "3", "reset", "1"]);
  stop.abort();
  await ended;
  assert.equal(timers.size, 0, "a timer is left");
  assert.equal(connections.length, 3);
});

test("a comment shows that the Hub is there", async () => {
  const { connections, deps, reader, timers } = hub();
  const stop = new AbortController();
  const ended = follow("/x", reader, stop.signal, deps);
  await settled();
  const [first] = timers.keys();
  await connections[0]!.send(": keepalive\n\n");
  assert.equal(timers.size, 1);
  assert.notEqual([...timers.keys()][0], first);
  stop.abort();
  await ended;
});

test("a refused browser does not ask again", async () => {
  const { connections, deps, reader, refuse, timers } = hub();
  refuse(401);
  await follow("/x", reader, new AbortController().signal, deps);
  assert.deepEqual([connections.length, timers.size], [0, 0]);
});
