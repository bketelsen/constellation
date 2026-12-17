import assert from "node:assert/strict";
import { test } from "node:test";
import { type Hub, now, tools } from "../src/hub.ts";

const task = "01M9Z5WDFDYFVJEA317RDF5AG3";
const clock = () => new Date("2026-12-16T12:00:00Z");

/** A Hub that gives these answers in turn. */
function setup(...answers: (Response | Error)[]) {
  const asked: { url: string; init: RequestInit }[] = [];
  const waited: number[] = [];
  const hub: Hub = {
    url: "http://hub",
    token: "cst_chief_x",
    fetch: async (url, init) => {
      asked.push({ url: String(url), init: init! });
      const next = answers.shift()!;
      if (next instanceof Error) throw next;
      return next;
    },
    wait: async (ms) => void waited.push(ms),
  };
  const use = async (name: string, input: object) => {
    const found = tools(hub, clock).find((t) => t.name === name)!;
    const { content, isError } = (await found.handler(input as never, {})) as { content: { text: string }[]; isError?: boolean };
    return [isError ?? false, content[0]!.text];
  };
  return { asked, waited, hub, use };
}

test("a change whose answer got lost is asked again with the same id", async () => {
  const { asked, waited, use } = setup(new Error("reset"), new Response("not sure", { status: 500 }), new Response("{}"));
  assert.deepEqual(await use("cancel_delivery", { delivery: task }), [false, "{}"]);
  assert.deepEqual([new Set(asked.map((a) => a.init.body)).size, waited], [1, [2_000, 4_000]]);
  assert.match(String(asked[0]!.init.body), /^\{"changeId":"[0-9A-Z]{26}"\}$/);
  assert.equal(new Headers(asked[0]!.init.headers).get("Authorization"), "Bearer cst_chief_x");
});

test("reopen_delivery sends its note with an id, next to retry_delivery", async () => {
  const { asked, use } = setup(new Response("{}"), new Response("{}"));
  assert.deepEqual(await use("reopen_delivery", { delivery: task, note: "Use the other one." }), [false, "{}"]);
  assert.equal(asked[0]!.url, `http://hub/v1/deliveries/${task}/reopen`);
  assert.match(String(asked[0]!.init.body), /^\{"note":"Use the other one\.","changeId":"[0-9A-Z]{26}"\}$/);
  assert.deepEqual(await use("retry_delivery", { delivery: task }), [false, "{}"]);
  assert.equal(asked[1]!.url, `http://hub/v1/deliveries/${task}/retry`);
  const names = tools(setup().hub, clock).map((t) => t.name);
  assert.ok(names.includes("reopen_delivery") && names.includes("retry_delivery"));
  // The note is required.
  const found = tools(setup().hub, clock).find((t) => t.name === "reopen_delivery")!;
  assert.equal(found.inputSchema.note.safeParse(undefined).success, false);
  assert.equal(found.inputSchema.note.safeParse("").success, false);
});

test("it says when nobody knows, and gives a refusal as it is", async () => {
  const lost = setup(...Array.from({ length: 4 }, () => new Error("reset")));
  assert.deepEqual(await lost.use("resume", {}), [true, "nobody knows whether the Hub has done it, so look before you try again: reset"]);
  const pause = setup(new Error("reset"));
  assert.deepEqual([(await pause.use("pause", { reason: "x", minutes: 5 }))[0], pause.asked.length], [true, 1]); // a second one would be longer
  const no = setup(new Response("it has ended\n", { status: 409 }));
  assert.deepEqual([await no.use("cancel_delivery", { delivery: task }), no.asked.length], [[true, "409 it has ended"], 1]);
  const away = setup(new Error("refused"));
  assert.deepEqual(await away.use("home", {}), [true, "the Hub does not answer: refused"]);
});

test("a transcript ends where the stream is quiet, and keeps its newest part", async () => {
  const event = (n: number, text: string) => `id: ${n}\ndata: ${JSON.stringify({ type: "message.completed", data: { text } })}\n\n`;
  const body = `${event(1, "old ")}${Array.from({ length: 30 }, (_, i) => event(i + 2, "x".repeat(5_000))).join("")}data: {"type":"text.delta"}\n\n${event(99, "the end")}: keepalive\n\n`;
  const { asked, use } = setup(new Response(body));
  const [failed, text] = (await use("read_transcript", { task })) as [boolean, string];
  assert.deepEqual([failed, asked[0]!.url], [false, `http://hub/v1/events?stream=task/${task}`]);
  assert.match(text, /^\(\d+ older events are left out\)\n[^]*\(cut\)[^]*the end"\}\}$/);
  assert.ok(text.length < 61_000 && !text.includes("delta"));
  assert.deepEqual(await setup(new Response(": connected\n\n")).use("read_transcript", { task }), [false, "this task has no transcript"]);
});

test("the log has the newest lines, or those with some words", async () => {
  const body = (...lines: string[]) => new Response(`: connected\n\n${lines.map((text, i) => `id: a-${i + 1}\ndata: ${JSON.stringify(text)}\n\n`).join("")}`);
  const lines = ["level=WARN msg=one", 'level=WARN msg="two\tparts"', "level=INFO msg=three"];
  const all = setup(body(...lines));
  assert.deepEqual(await all.use("read_log", { lines: 3, words: "" }), [false, lines.join("\n")]);
  assert.equal(all.asked[0]!.url, "http://hub/v1/logs?last=3&follow=false");
  // The words are looked for in all that the Hub keeps.
  const some = setup(body(...lines));
  assert.deepEqual(await some.use("read_log", { lines: 1, words: "level=warn" }), [false, lines[1]]);
  assert.equal(some.asked[0]!.url, "http://hub/v1/logs?last=1000&follow=false");
  assert.deepEqual(await setup(body(...lines)).use("read_log", { lines: 9, words: "four" }), [false, "none of the 3 lines that the Hub keeps has that"]);
  assert.deepEqual(await setup(body()).use("read_log", { lines: 9, words: "" }), [false, "the log has no lines yet"]);
  const [, long] = await setup(body(...Array.from({ length: 30 }, (_, i) => `${i} ${"x".repeat(4_000)}`))).use("read_log", { lines: 30, words: "" });
  assert.match(String(long), /^\(1[56] older lines are left out\)\n1[56] x[^]*\n29 x+$/);
  assert.deepEqual(await setup(new Response("this Hub does not keep its log", { status: 404 })).use("read_log", { lines: 5, words: "" }), [true, "404 this Hub does not keep its log"]);
});

test("the chief only asks for another text of a notebook", async () => {
  const card = { id: task, kind: "notebook", steward: "apps", text: "Small.", author: "chief", createdAt: "2026-12-16T12:00:00Z", state: "open" };
  const asks = setup(new Response(JSON.stringify(card)));
  const [failed, text] = await asks.use("ask_notebook", { steward: "apps", text: "Small.", version: 3 });
  assert.equal(failed, false, String(text));
  const { changeId, ...body } = JSON.parse(String(asks.asked[0]!.init.body)) as Record<string, unknown>;
  assert.deepEqual([asks.asked[0]!.url, typeof changeId, body], ["http://hub/v1/taps", "string", { kind: "notebook", steward: "apps", text: "Small.", seen: 3 }]);
  const saves = setup(new Response("{}"));
  await saves.use("save_steward", { steward: "apps", join: ["web"], leave: [] });
  assert.equal(saves.asked[0]!.url, "http://hub/v1/stewards/apps");
});

test("the state of now is there also without the Hub", async () => {
  assert.equal(await now(setup(new Error("refused")).hub, clock), "<constellation>\nNow it is 2026-12-16T12:00:00.000Z.\nThe Hub could not be asked: the Hub does not answer: refused\n</constellation>");
});

test("the chief reads, changes and picks ideas", async () => {
  const calls = setup(...Array.from({ length: 4 }, () => new Response("{}")));
  await calls.use("change_idea", { idea: task, state: "declined", reason: "Too big." });
  await calls.use("pick_idea", { idea: task, digest: "ab" });
  await calls.use("look_now", { steward: "apps" });
  await calls.use("stop_look", { steward: "apps" });
  assert.deepEqual(calls.asked.map((a) => [a.url, { ...(JSON.parse(String(a.init.body)) as object), changeId: "" }]), [
    [`http://hub/v1/ideas/${task}`, { state: "declined", reason: "Too big.", changeId: "" }],
    [`http://hub/v1/ideas/${task}/pick`, { digest: "ab", changeId: "" }],
    ["http://hub/v1/stewards/apps/look", { changeId: "" }],
    ["http://hub/v1/stewards/apps/look", { stop: true, changeId: "" }],
  ]);
});

test("the state of now counts the open ideas of each steward", async () => {
  const home = { runners: 1, drain: { on: false }, deliveries: [], ideas: 3 };
  const stewards = { stewards: [{ name: "apps", ideas: 3 }, { name: "hub" }] };
  const text = await now(setup(...[home, stewards, { taps: [] }].map((a) => new Response(JSON.stringify(a)))).hub, clock);
  assert.match(text, /\nIdeas that wait for the owner to pick them: 3 of the steward apps\.\n/);
});
