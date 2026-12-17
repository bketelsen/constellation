import assert from "node:assert/strict";
import { test } from "node:test";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import type { Tap } from "@constellation/schema/api";
import { Chat } from "../src/chat.ts";
import { Taps } from "../src/taps.ts";
import { Fake } from "./fake.ts";

const one: Tap = { id: "01M9Z5WDFDYFVJEA317RDF5AG3", kind: "merge", repo: "acme/web", base: "main", pull: 7, title: "fix: x", head: "a".repeat(40), author: "chief", createdAt: "2026-12-16T12:00:00Z", state: "open" };
const conversation = "11111111-1111-4111-8111-111111111111";

test("a conversation hears once of what the owner has decided", async () => {
  let taps: Tap[] = [one];
  let old: Tap | undefined;
  const said: string[] = [];
  let free = false;
  const watch = new Taps({ url: "http://hub", token: "x", fetch: async (url) => (String(url).endsWith("/taps") ? new Response(JSON.stringify({ taps })) : old ? new Response(JSON.stringify({ tap: old })) : new Response("there is none", { status: 404 })) }, (id, text) => (free && said.push(`${id} ${text}`), free));
  watch.watch(conversation, one);
  await watch.look();
  watch.watch("another", one);
  taps = [{ ...one, state: "done", decidedBy: "phone", decidedAt: "2026-12-16T12:01:00Z" }];
  await watch.look(); // it works in another conversation
  assert.deepEqual(said, []);
  free = true;
  await watch.look();
  await watch.look();
  const outcome = 'The owner tapped yes, and it is done: the merge of acme/web#7, "fix: x", commit aaaaaaaaaaaa.';
  assert.deepEqual(said, [`${conversation} ${outcome}`, `another ${outcome}`]);

  // Its own newer request says nothing about the old one, and that of another conversation does.
  said.length = 0;
  const [two, three] = [{ ...one, id: "01M9Z5WDFDYFVJEA317RDF5AG4" }, { ...one, id: "01M9Z5WDFDYFVJEA317RDF5AG5" }];
  watch.watch(conversation, one);
  watch.watch(conversation, two);
  watch.watch("another", three);
  taps = [three];
  await watch.look();
  assert.equal(said.length, 1);
  assert.match(said[0]!, new RegExp(`^${conversation} Nobody has decided this, [^]*acme/web#7`));

  // One that was decided so long ago that the list does not have it.
  said.length = 0;
  watch.watch(conversation, one);
  [taps, old] = [[], { ...one, state: "rejected", decidedBy: "phone", decidedAt: "2026-12-16T12:01:00Z" }];
  await watch.look();
  assert.match(said[0]!, /The owner said no/);
  watch.close();
});

test("a note goes to the session, and is not taken for words of the owner", async (t) => {
  const dir = mkdtempSync(join(tmpdir(), "chief-"));
  t.after(() => rmSync(dir, { recursive: true }));
  const agents: Fake[] = [];
  const make = () => new Chat({ folder: dir, model: "opus", now: () => new Date(0), start: (s) => (agents.push(new Fake(s)), agents.at(-1)!), log: () => {} });
  const chat = make();
  assert.equal(chat.note(conversation, "x"), true); // nobody waits for it
  chat.message(conversation, { id: "m1", text: "Merge 7" });
  await agents[0]!.result();
  chat.message("22222222-2222-4222-8222-222222222222", { id: "m2", text: "Else" });
  assert.equal(chat.note(conversation, "It is done."), false);
  await agents[1]!.result();
  assert.equal(chat.note(conversation, "It is done."), true);
  assert.equal(agents[2]!.said[0]!.text, "(From the service, not from the owner:) It is done.");
  chat.close(); // in the middle of the turn
  const after = make();
  after.recover();
  assert.match(agents[3]!.said[0]!.text, /was cut off[^]*\(From the service, not from the owner:\) It is done\.$/);
  assert.equal(agents[3]!.said[0]!.text.includes("<owner>"), false);
  after.close();
});
