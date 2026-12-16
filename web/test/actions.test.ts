import assert from "node:assert/strict";
import { test } from "node:test";
import { Actions, again, limit, patience, perform, ulid } from "../src/actions.ts";

const settled = () => new Promise((done) => setImmediate(done));

/** A clock that only the test moves. */
function world() {
  let time = 1_000_000;
  const timers = new Map<object, { f: () => void; at: number }>();
  const env = {
    now: () => time,
    setTimer(f: () => void, ms: number) {
      const timer = {};
      timers.set(timer, { f, at: time + ms });
      return timer;
    },
    clearTimer: (timer: unknown) => void timers.delete(timer as object),
  };
  const pass = async (ms: number) => {
    for (const end = time + ms; ; await settled()) {
      const next = [...timers].filter(([, t]) => t.at <= end).sort((a, b) => a[1].at - b[1].at)[0];
      if (!next) return void (time = end);
      time = next[1].at;
      timers.delete(next[0]);
      next[1].f();
    }
  };
  return { env, pass, timers };
}

type Say = number | "lost" | "silent" | "half";
function hub(...says: Say[]) {
  const asked: AbortSignal[] = [];
  const send = async (signal: AbortSignal): Promise<Response> => {
    asked.push(signal);
    const say = says[Math.min(asked.length, says.length) - 1]!;
    if (say === "lost") throw new TypeError("Failed to fetch");
    if (say === "silent") return new Promise(() => {});
    if (say === "half") return new Response('{"id":');
    return new Response(say === 200 ? '{"id":"x"}' : `why ${say}`, { status: say });
  };
  return { asked, send };
}

async function outcome(...says: Say[]) {
  const { env, pass, timers } = world();
  const { asked, send } = hub(...says);
  let late = 0;
  let result: unknown;
  void perform(send, env, () => late++).then((r) => (result = r));
  await settled();
  for (let i = 0; i < 200 && result === undefined; i++) await pass(patience);
  assert.equal(timers.size, 0, "a timer is left");
  return { result: result as { status: string; text?: string }, requests: asked.length, late };
}

test("it asks until the outcome is known", async () => {
  assert.deepEqual(await outcome(200), { result: { status: "done", value: { id: "x" } }, requests: 1, late: 0 });
  for (const lost of ["lost", "silent", "half", 500, 503] as Say[]) {
    const { result, requests, late } = await outcome(lost, lost, 200);
    assert.deepEqual([result.status, requests, late], ["done", 3, 1], String(lost));
  }
});

test("a refusal is an outcome", async () => {
  for (const status of [400, 403, 404, 409, 502]) {
    assert.deepEqual(await outcome(status), { result: { status: "refused", text: `why ${status}` }, requests: 1, late: 0 });
  }
  assert.equal((await outcome("lost", 409)).result.status, "refused");
});

test("a browser that is not let in does not know about the request before", async () => {
  assert.equal((await outcome(401)).result.status, "refused");
  assert.equal((await outcome("lost", 401)).result.status, "unknown");
  const { result, requests } = await outcome("lost", 403, 200);
  assert.deepEqual([result.status, requests], ["done", 3]);
});

test("after an hour it gives up", async () => {
  const { result, requests } = await outcome("lost");
  assert.equal(result.status, "unknown");
  assert.equal(requests, limit / again + 1);
});

test("one action at a time, with one id, until the page shows it", async () => {
  const { env, pass } = world();
  let done = 0;
  const actions = new Actions(env, () => {}, () => done++);
  const { send, asked } = hub("lost", 200);
  const ids: string[] = [];
  const ask = () => actions.ask("d", (body, signal) => (ids.push(body.changeId), send(signal)));
  actions.notes.set("d", "Less.");
  void ask();
  void ask();
  await settled();
  assert.deepEqual([asked.length, actions.get("d")!.state, actions.busy], [1, "late", true]);
  await pass(again);
  await settled();
  assert.deepEqual([asked.length, new Set(ids).size, actions.get("d")!.state, actions.busy, done], [2, 1, "done", false, 1]);
  void ask();
  actions.answered(env.now() - 1); // asked for before it was done
  assert.equal(actions.get("d")!.state, "done");
  actions.answered(env.now());
  assert.equal(actions.get("d"), undefined);
  assert.equal(asked.length, 2);
});

test("an id has its time", () => {
  assert.equal(ulid(Date.UTC(2026, 11, 16), new Uint8Array(16).fill(255)), "01M9Y2C500ZZZZZZZZZZZZZZZZ");
  assert.match(ulid(Date.now()), /^[0-7][0-9A-HJKMNP-TV-Z]{25}$/);
});
