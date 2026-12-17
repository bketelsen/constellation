import assert from "node:assert/strict";
import { test } from "node:test";
import { Actions, again, limit, perform, writing, unsure } from "../src/actions.ts";
import { ulid } from "@constellation/schema/ulid";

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
  const began = env.now();
  let late = 0;
  let took = 0;
  let result: unknown;
  void perform(send, env, () => late++).then((r) => ((result = r), (took = env.now() - began)));
  await settled();
  for (let i = 0; i < 1_000 && result === undefined; i++) await pass(again);
  assert.equal(timers.size, 0, "a timer is left");
  return { result: result as { status: string; text?: string }, requests: asked.length, late, took };
}

test("it asks until the outcome is known", async () => {
  assert.deepEqual(await outcome(200), { result: { status: "done", value: { id: "x" } }, requests: 1, late: 0, took: 0 });
  for (const lost of ["lost", "silent", "half", 500, 503] as Say[]) {
    const { result, requests, late } = await outcome(lost, lost, 200);
    assert.deepEqual([result.status, requests, late], ["done", 3, 1], String(lost));
  }
});

test("a refusal is an outcome", async () => {
  for (const status of [400, 401, 403, 404, 409, 502]) {
    assert.deepEqual(await outcome(status), { result: { status: "refused", text: `why ${status}` }, requests: 1, late: 0, took: 0 });
  }
});

test("after a lost answer, only a Hub that has looked for the id can refuse", async () => {
  for (const status of [409, 502]) assert.equal((await outcome("lost", status)).result.status, "refused");
  for (const status of [400, 401, 403, 404, 500]) {
    const { result, requests } = await outcome("lost", status, 200);
    assert.deepEqual([result.status, requests], ["done", 3], String(status));
  }
});

test("after an hour it gives up", async () => {
  for (const say of ["lost", "silent", 500] as Say[]) {
    const { result, took } = await outcome(say);
    assert.deepEqual([result.status, took], ["unknown", limit], String(say));
  }
  assert.equal((await outcome("lost")).requests, limit / again);
});

/** What the tab keeps. */
function storage() {
  const kept = new Map<string, string>();
  return { getItem: (k: string) => kept.get(k) ?? null, setItem: (k: string, v: string) => void kept.set(k, v), removeItem: (k: string) => void kept.delete(k) };
}

/** The actions of a page that a tab has loaded, and what they sent. */
function page(env: ReturnType<typeof world>["env"], tab: ReturnType<typeof storage>, ...says: Say[]) {
  const { send, asked } = hub(...says);
  const sent: string[] = [];
  let done = 0;
  const actions = new Actions(env, tab, (path, body, signal) => (sent.push(`${path} ${JSON.stringify(body)}`), send(signal)), () => {}, () => done++);
  return { actions, asked, sent, done: () => done };
}

test("one action at a time, with one id, until the page shows it", async () => {
  const { env, pass } = world();
  const { actions, sent, done } = page(env, storage(), "lost", 200);
  actions.write("d", "Less.");
  actions.write("e", "More.");
  void actions.ask("d", "/retry", { note: "Less." });
  void actions.ask("d", "/retry", { note: "Less." });
  await settled();
  assert.deepEqual([sent.length, actions.get("d")!.state, actions.busy], [1, "late", true]);
  const before = actions.turn();
  await pass(again);
  await settled();
  assert.deepEqual([sent.length, new Set(sent).size, actions.get("d")!.state, done()], [2, 1, "done", 1]);
  assert.deepEqual([actions.note("d"), actions.note("e")], ["", "More."]);
  void actions.ask("d", "/retry", {});
  actions.answered(before); // asked for before it was done, if also at the same time
  assert.equal(actions.get("d")!.state, "done");
  actions.answered(actions.turn());
  assert.equal(actions.get("d"), undefined);
  assert.equal(sent.length, 2);
  // Nobody has sent this note, and the owner still writes.
  void actions.ask("e", "/cancel", {});
  await settled();
  assert.deepEqual([actions.get("e")!.state, actions.note("e"), actions.busy], ["done", "More.", true]);
});

test("a page that is loaded again goes on with the same request", async () => {
  const { env, pass } = world();
  const tab = storage();
  const first = page(env, tab, "silent");
  first.actions.write("d", "Less.");
  void first.actions.ask("d", "/retry", { note: "Less." });
  await settled();
  // 401 is no outcome, because the first page may have got through.
  const second = page(env, tab, 401, 200);
  assert.equal(second.actions.note("d"), "Less.");
  second.actions.resume();
  await settled();
  assert.deepEqual([second.actions.get("d")!.state, second.actions.busy], ["late", true]);
  await pass(again);
  await settled();
  assert.deepEqual([second.sent, second.actions.get("d")!.state, second.actions.note("d")], [[first.sent[0], first.sent[0]], "done", ""]);
  const third = page(env, tab, 200);
  third.actions.resume();
  assert.deepEqual([third.sent.length, third.actions.busy], [0, false]);
});

test("the hour goes on while the page is loaded again", async () => {
  const { env, pass } = world();
  const tab = storage();
  void page(env, tab, "silent").actions.ask("d", "/retry", {});
  await pass(limit - 1);
  const { actions, sent } = page(env, tab, "silent");
  actions.resume();
  await pass(1);
  await settled();
  assert.deepEqual([sent.length, actions.get("d")!.state, actions.busy], [1, "unknown", false]);

  // What the page shows is from before, until it has asked anew.
  assert.equal(unsure(actions.get("d")), true);
  actions.answered(actions.turn());
  assert.deepEqual([unsure(actions.get("d")), actions.get("d")!.state], [false, "unknown"]);
});

test("a page that nobody writes on can load itself again", async () => {
  const { env, pass } = world();
  const { actions } = page(env, storage());
  assert.equal(actions.busy, false);
  actions.write("d", "Less.");
  await pass(writing - 1);
  assert.equal(actions.busy, true);
  await pass(1);
  assert.equal(actions.busy, false);
});

test("an id has its time", () => {
  assert.equal(ulid(Date.UTC(2026, 11, 16), new Uint8Array(16).fill(255)), "01M9Y2C500ZZZZZZZZZZZZZZZZ");
  assert.match(ulid(Date.now()), /^[0-7][0-9A-HJKMNP-TV-Z]{25}$/);
});
