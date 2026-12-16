import assert from "node:assert/strict";
import { test } from "node:test";
import { type Answer, type Env, type Shown, View, again, every, freshFor, gather, patience } from "../src/view.ts";

/** A clock that only the test moves. */
class Clock implements Env {
  time = 1_000_000;
  #timers = new Map<number, { at: number; f: () => void }>();
  #last = 0;
  now(): number {
    return this.time;
  }
  setTimer(f: () => void, ms: number): number {
    this.#timers.set(++this.#last, { at: this.time + ms, f });
    return this.#last;
  }
  clearTimer(timer: unknown): void {
    this.#timers.delete(timer as number);
  }
  async pass(ms: number): Promise<void> {
    const end = this.time + ms;
    for (;;) {
      await settled();
      const due = [...this.#timers].filter(([, t]) => t.at <= end).sort(([, a], [, b]) => a.at - b.at)[0];
      if (!due) break;
      this.#timers.delete(due[0]);
      this.time = Math.max(this.time, due[1].at);
      due[1].f();
    }
    this.time = end;
  }
}

// All that waits for a promise has run after a turn of the loop.
const settled = () => new Promise((done) => setImmediate(done));

/** A Hub whose answers the test gives, and the page's last state. */
function page() {
  const clock = new Clock();
  const asked: { at: number; answer: (a: Answer<string>) => Promise<unknown>; fail: () => Promise<unknown>; signal: AbortSignal }[] = [];
  const all: Shown<string>[] = [];
  const view = new View<string>(
    (signal) =>
      new Promise((ok, no) => {
        asked.push({ at: clock.time, answer: (a) => (ok(a), settled()), fail: () => (no(new Error("no network")), settled()), signal });
      }),
    clock,
    (s) => all.push(s),
  );
  return { clock, asked, view, shown: () => all.at(-1)!, last: () => asked.at(-1)! };
}
const ok = (value: string): Answer<string> => ({ status: "ok", value });

test("it asks at the start, and then at least every 30 seconds", async () => {
  const { clock, asked, view, shown, last } = page();
  view.open();
  assert.equal(shown().fresh, false);
  await last().answer(ok("a"));
  assert.deepEqual([shown().value, shown().fresh], ["a", true]);
  await clock.pass(every - 1);
  assert.equal(asked.length, 1);
  await clock.pass(1);
  assert.equal(asked.length, 2);
});

test("signals within a second become one request, and one during a request leads to one more", async () => {
  const { clock, asked, view, last } = page();
  view.open();
  await last().answer(ok("a"));
  view.signal();
  await clock.pass(gather / 2);
  view.signal();
  view.signal();
  assert.equal(asked.length, 1);
  await clock.pass(gather / 2);
  assert.equal(asked.length, 2);
  // The request runs, and its answer can be older than these.
  view.signal();
  await clock.pass(gather);
  view.signal();
  await clock.pass(gather);
  assert.equal(asked.length, 2, "two requests at once");
  await last().answer(ok("b"));
  assert.equal(asked.length, 3);
  await last().answer(ok("c"));
  await clock.pass(gather);
  assert.equal(asked.length, 3);
});

test("an answer after the limit counts for nothing", async () => {
  const { clock, asked, view, shown, last } = page();
  view.open();
  const slow = last();
  view.signal();
  await clock.pass(patience);
  assert.equal(slow.signal.aborted, true);
  assert.equal(asked.length, 2, "it asks again for the signal");
  await last().answer(ok("new"));
  await slow.answer(ok("old"));
  assert.equal(shown().value, "new");
});

test("without a new answer the page says so after 45 seconds, and keeps what it has", async () => {
  const { clock, view, shown, last } = page();
  view.open();
  const asked = clock.time;
  await clock.pass(2_000); // the answer is as old as its question
  await last().answer(ok("a"));
  await clock.pass(every - 2_000);
  for (let tries = 0; clock.time + again < asked + freshFor; tries++) {
    await last().fail();
    await clock.pass(again);
    assert.equal(last().at, clock.time, "it does not try again soon");
  }
  await last().fail();
  await clock.pass(asked + freshFor - clock.time - 1);
  assert.equal(shown().fresh, true);
  await clock.pass(1);
  assert.deepEqual(shown(), { value: "a", asked, fresh: false });
  assert.equal(last().at, clock.time);
  await last().answer(ok("b"));
  assert.deepEqual([shown().value, shown().fresh], ["b", true]);
});

test("a page that comes back to the front is not fresh until it has asked", async () => {
  const { clock, asked, view, shown, last } = page();
  view.open();
  await last().answer(ok("a"));
  view.close();
  await clock.pass(10 * every);
  view.signal();
  assert.equal(asked.length, 1, "it asks while nobody looks");
  assert.equal(shown().fresh, false, "it gets old behind another tab too");
  view.open();
  assert.deepEqual([shown().value, shown().fresh], ["a", false]);
  await last().answer(ok("b"));
  assert.deepEqual([shown().value, shown().fresh], ["b", true]);
});

test("a page that goes away and comes back during a request asks again", async () => {
  const { asked, view, shown } = page();
  view.open();
  view.close();
  view.open();
  await settled();
  assert.equal(asked.length, 2);
  assert.equal(asked[0]!.signal.aborted, true);
  await asked[0]!.answer(ok("old"));
  await asked[1]!.answer(ok("new"));
  assert.equal(shown().value, "new");
});

test("a clock that is set back makes the page ask and not trust", async () => {
  const { clock, view, shown, last } = page();
  view.open();
  await last().answer(ok("a"));
  view.close();
  clock.time -= 3_600_000;
  view.open();
  assert.equal(shown().fresh, false);
});

test("a browser that is not let in shows nothing of before, and goes on asking", async () => {
  const { clock, asked, view, shown, last } = page();
  view.open();
  await last().answer(ok("a"));
  await clock.pass(every);
  await last().answer({ status: "refused", code: 401, text: "not paired" });
  assert.deepEqual(shown(), { fresh: false, refused: { code: 401, text: "not paired" } });
  await clock.pass(every);
  assert.equal(asked.length, 3);
  await last().answer(ok("b"));
  assert.deepEqual([shown().value, shown().fresh, shown().refused], ["b", true, undefined]);
});
