import assert from "node:assert/strict";
import { mkdtempSync, rmSync } from "node:fs";
import { type IncomingMessage, request } from "node:http";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { type TestContext, test } from "node:test";
import { Chat } from "../src/chat.ts";
import { serve } from "../src/server.ts";
import { Fake } from "./fake.ts";

const one = "0193d1f2-0000-4000-8000-000000000001";

async function setup(t: TestContext) {
  const folder = mkdtempSync(join(tmpdir(), "chief-"));
  const agents: Fake[] = [];
  const chat = new Chat({ folder: join(folder, "conversations"), model: "opus", now: () => new Date(0), start: (start) => (agents.push(new Fake(start)), agents.at(-1)!), log: () => {} });
  const socket = join(folder, "s");
  const server = serve(chat, () => {});
  await new Promise<void>((done) => server.listen(socket, done));
  t.after(() => {
    server.close();
    server.closeAllConnections();
    rmSync(folder, { recursive: true });
  });
  const open = (method: string, path: string, body?: string, headers = {}) =>
    new Promise<IncomingMessage>((done, failed) => {
      request({ socketPath: socket, method, path, headers }, done).on("error", failed).end(body);
    });
  const ask = async (method: string, path: string, body?: unknown) => {
    const response = await open(method, path, body === undefined ? undefined : typeof body === "string" ? body : JSON.stringify(body));
    let text = "";
    for await (const part of response) text += String(part);
    return { code: response.statusCode, text };
  };
  return { agents, open, ask };
}

test("what the Hub can ask", async (t) => {
  const { agents, ask } = await setup(t);
  const state = { conversations: [], model: "opus" };
  assert.deepEqual(await ask("GET", "/state"), { code: 200, text: JSON.stringify(state) });
  const said = await ask("POST", `/conversations/${one}/messages`, { id: "a", text: "Go" });
  assert.deepEqual([said.code, JSON.parse(said.text).works, agents[0]!.said], [200, one, [{ id: "a", text: "Go" }]]);
  assert.equal((await ask("POST", `/conversations/${one}/stop`, {})).code, 200);
  assert.equal(agents[0]!.interrupts, 1);
  assert.equal(JSON.parse((await ask("POST", "/model", { model: "sonnet" })).text).model, "sonnet");
  for (const [method, path, body, code] of [
    ["GET", "/", undefined, 404],
    ["GET", `/conversations/${one}/messages`, undefined, 404],
    ["GET", "/conversations/0193d1f2-0000-4000-8000-000000000002/events", undefined, 404],
    ["POST", "/conversations/0193d1f2-0000-4000-8000-000000000002/messages", { id: "a", text: "Go" }, 409],
    ["POST", `/conversations/${one}/messages`, { id: "b", text: " " }, 400],
    ["POST", `/conversations/${one}/messages`, { id: "", text: "Go" }, 400],
    ["POST", `/conversations/${one}/messages`, { id: "b", text: "Go", more: 1 }, 400],
    ["POST", `/conversations/${one}/messages`, "[]", 400],
    ["POST", `/conversations/${one}/messages`, "{", 400],
    ["POST", `/conversations/${one}/messages`, "x".repeat(1_000_001), 400],
    ["POST", "/model", { model: "--dangerous" }, 400],
  ] as const) {
    assert.equal((await ask(method, path, body)).code, code, `${method} ${path} ${JSON.stringify(body)?.slice(0, 80)}`);
  }
  assert.equal(agents[0]!.said.length, 1);
});

test("a page follows a conversation, and gets what it has missed", async (t) => {
  const { agents, open, ask } = await setup(t);
  await ask("POST", `/conversations/${one}/messages`, { id: "a", text: "Go" });
  await agents[0]!.words("Hel");
  const follow = async (last?: string) => {
    const response = await open("GET", `/conversations/${one}/events`, undefined, last === undefined ? {} : { "Last-Event-ID": last });
    let got = "";
    let wake = () => {};
    response.on("data", (part) => ((got += String(part)), wake())).on("error", () => {});
    const until = async (text: string) => {
      while (!got.includes(text)) await new Promise<void>((done) => (wake = done));
      return got;
    };
    return { response, until };
  };
  const first = await follow();
  assert.equal(
    await first.until(": connected\n\n"),
    'id: 1\ndata: {"seq":1,"at":"1970-01-01T00:00:00.000Z","kind":"message","id":"a","text":"Go"}\n\nevent: draft\ndata: {"from":0,"text":"Hel"}\n\n: connected\n\n',
  );
  await agents[0]!.text("Hello");
  await first.until('"kind":"text","text":"Hello"');
  first.response.destroy();
  await agents[0]!.result();
  const second = await follow("2");
  const got = await second.until('"outcome":"done"');
  assert.deepEqual([got.includes('"seq":2'), got.includes('"seq":3')], [false, true]);
  assert.equal((await open("GET", `/conversations/${one}/events`, undefined, { "Last-Event-ID": "x" })).statusCode, 400);
});
