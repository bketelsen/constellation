import assert from "node:assert/strict";
import { test } from "node:test";
import { type Deps, Parser, type Reader, follow, pause, refused, silence } from "../src/sse.ts";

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
  const connections: { last: string | undefined; send(text: string): Promise<unknown>; bytes(b: Uint8Array): Promise<unknown>; end(): Promise<unknown>; signal: AbortSignal }[] = [];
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
        bytes: (b) => (body.enqueue(b), settled()),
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

test("the Hub refuses for a while", async () => {
  const { connections, deps, reader, got, refuse, timers, pass } = hub();
  const stop = new AbortController();
  let listeners = 0;
  const { signal } = stop;
  const add = signal.addEventListener.bind(signal);
  const remove = signal.removeEventListener.bind(signal);
  signal.addEventListener = (...args: Parameters<typeof add>) => (listeners++, add(...args));
  signal.removeEventListener = (...args: Parameters<typeof remove>) => (listeners--, remove(...args));
  refuse(403);
  const ended = follow("/x", reader, signal, deps);
  for (let i = 0; i < 4; i++) {
    await settled();
    assert.deepEqual([connections.length, timers.size, listeners], [0, 1, 1]);
    if (i === 3) refuse(200);
    await pass(refused);
  }
  await connections[0]!.send("id: a\ndata: 1\n\n");
  assert.deepEqual(got, ["1"]);
  stop.abort();
  await ended;
  assert.deepEqual([timers.size, listeners], [0, 0]);
});

test("the signal ends it between two connections", async () => {
  const { connections, deps, reader, timers } = hub();
  const stop = new AbortController();
  const ended = follow("/x", reader, stop.signal, deps);
  await settled();
  await connections[0]!.end();
  assert.equal(timers.size, 1);
  stop.abort();
  await ended;
  assert.deepEqual([connections.length, timers.size], [1, 0]);
});

test("an event that the reader could not take comes again, and none comes after the end", async () => {
  const { connections, deps, reader, got, pass } = hub();
  const stop = new AbortController();
  const take = reader.event;
  let fails = true;
  reader.event = (data, id) => {
    if (data === "2" && fails) throw new Error("not now");
    take(data, id);
    if (data === "3") stop.abort();
  };
  const ended = follow("/x", reader, stop.signal, deps);
  await settled();
  await connections[0]!.send("id: a\ndata: 1\n\nid: b\ndata: 2\n\n");
  fails = false;
  await pass(pause);
  assert.equal(connections[1]!.last, "a");
  await connections[1]!.send("id: b\ndata: 2\n\nid: c\ndata: 3\n\nid: d\ndata: 4\n\n");
  await ended;
  assert.deepEqual(got, ["1", "2", "3"]);
});

test("a reset that failed comes again", async () => {
  const { connections, deps, reader, pass } = hub();
  const stop = new AbortController();
  reader.last = "x";
  reader.reset = () => {
    throw new Error("not now");
  };
  const ended = follow("/x", reader, stop.signal, deps);
  await settled();
  await connections[0]!.send("id:\nevent: reset\ndata: {}\n\n");
  await pass(pause);
  assert.equal(connections[1]!.last, "x");
  stop.abort();
  await ended;
});

test("a character is whole when its bytes come in two parts", async () => {
  const { connections, deps, reader, got } = hub();
  const stop = new AbortController();
  const ended = follow("/x", reader, stop.signal, deps);
  await settled();
  for (const byte of new TextEncoder().encode("id: a\ndata: é→😀\n\n")) await connections[0]!.bytes(Uint8Array.of(byte));
  assert.deepEqual(got, ["é→😀"]);
  stop.abort();
  await ended;
});

test("the reader is told when the Hub refuses, answers or is gone", async () => {
  const { connections, deps, reader, refuse, pass } = hub();
  const states: unknown[] = [];
  reader.state = (s) => states.push(s);
  const stop = new AbortController();
  refuse(401);
  const ended = follow("/x", reader, stop.signal, deps);
  await settled();
  assert.deepEqual(states, [401]);
  refuse(200);
  await pass(refused);
  assert.deepEqual(states, [401, "open"]);
  await connections[0]!.end();
  assert.deepEqual(states, [401, "open", "down"]);
  stop.abort();
  await ended;
  assert.deepEqual(states, [401, "open", "down"]);
});
