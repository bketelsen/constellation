import assert from "node:assert/strict";
import { test } from "node:test";
import type { DeliverySummary, Home, PullLine } from "@constellation/schema/api";
import { clean, deliveryIn, distance, groups, others, pairingCode, pullState, sentence, standstill } from "../src/words.ts";

const at = "2026-12-16T12:00:00Z";
const delivery = (id: string, waitsFor: DeliverySummary["status"]["waitsFor"], updatedAt = at): DeliverySummary => ({
  id, project: "web", repo: "acme/web", issue: 7, title: "Title", createdAt: at, updatedAt,
  status: { state: waitsFor === "owner" ? "ready" : waitsFor === "nothing" ? "merged" : "coding", waitsFor, round: 1 },
});
const home = (deliveries: DeliverySummary[], more: Partial<Home> = {}): Home => ({
  at, app: "1", deliveries, movesDeliveries: true, runners: 1, drain: { on: false, running: 0 }, ...more,
});

test("each delivery is in one group, and the longest wait for the owner comes first", () => {
  const all = groups(home([
    delivery("b", "owner", "2026-12-16T11:00:00Z"), delivery("a", "owner", "2026-12-16T10:00:00Z"),
    delivery("c", "task"), delivery("d", "event"), delivery("e", "nothing"),
  ]));
  const ids = (list: DeliverySummary[]) => list.map((d) => d.id).join("");
  assert.deepEqual([ids(all.needsYou), ids(all.moving), ids(all.recent)], ["ab", "cd", "e"]);
  assert.equal(sentence(all), "2 need you, 2 are moving");
});

test("other pull requests: those that need a review come first, each oldest first", () => {
  const pull = (number: number, hour: number, more: Partial<PullLine> = {}): PullLine => ({
    number, title: "t", by: "bob", createdAt: `2026-12-16T${hour}:00:00Z`, draft: false, review: "needed", ...more,
  });
  const list = others(home([], { otherPulls: [
    { repo: "acme/web", at, more: false, pulls: [pull(1, 13), pull(2, 10, { draft: true }), pull(3, 11, { review: "approved" })] },
    { repo: "acme/api", at, more: false, pulls: [pull(4, 12)] },
  ] }));
  assert.deepEqual(list.map((p) => `${p.repo}#${p.number}`), ["acme/api#4", "acme/web#1", "acme/web#2", "acme/web#3"]);
  assert.deepEqual(others(home([])), []);
  assert.equal(pullState(pull(1, 10)), "needs a review");
  assert.equal(pullState(pull(1, 10, { draft: true, checks: "running" })), "draft, checks run");
  assert.equal(pullState(pull(1, 10, { review: "changes", checks: "failed" })), "changes requested, checks failed");
});

test("the first sentence, also with changes of projects that wait", () => {
  assert.equal(sentence(groups(home([])), 1), "1 needs you, nothing is moving");
  assert.equal(sentence(groups(home([delivery("a", "owner")])), 1), "2 need you, nothing is moving");
  const say = (...w: DeliverySummary["status"]["waitsFor"][]) => sentence(groups(home(w.map((x, i) => delivery(`${i}`, x)))));
  assert.equal(say(), "Nothing needs you, nothing is moving");
  assert.equal(say("owner", "task"), "1 needs you, 1 is moving");
});

test("how far a time is", () => {
  for (const [time, want] of [
    ["2026-12-16T11:59:01Z", "now"], ["2026-12-16T11:57:00Z", "3 min ago"], ["2026-12-16T14:00:00Z", "in 2 h"],
    ["2026-12-14T12:00:00Z", "2 days ago"], ["2026-12-14T12:01:00Z", "47 h ago"],
  ] as const) assert.equal(distance(time, at), want);
});

test("only a whole link has a code", () => {
  assert.equal(pairingCode("#pair=cst_pair_01ABC_x-Y_z"), "cst_pair_01ABC_x-Y_z");
  for (const hash of ["", "#", "#pair=", "#pair=a b", "#other=x"]) assert.equal(pairingCode(hash), undefined);
  assert.equal(deliveryIn("#delivery/01M9Z5WDFDYFVJEA317RDF5AG3"), "01M9Z5WDFDYFVJEA317RDF5AG3");
  for (const hash of ["", "#delivery/", "#delivery/../tasks", "#pair=01M9Z5WDFDYFVJEA317RDF5AG3"]) assert.equal(deliveryIn(hash), undefined);
});

test("the page says why work stands still", () => {
  assert.deepEqual(standstill(home([])), []);
  assert.equal(standstill(home([], { runners: 0, movesDeliveries: false })).length, 2);
});

// The cases of internal/cleantext, which the command line uses.
test("text cannot hide or turn itself around", () => {
  assert.equal(clean("a\r\nb\rc\td"), "a\nb\nc\td");
  assert.equal(clean("a‮b\u0007\u001b[2J﻿ "), "a\\u202eb\\u0007\\u001b[2J\\ufeff\\u2028");
  assert.equal(clean("\u{e0041}"), "\\U000e0041");
  assert.equal(clean("👩‍💻 می‌خواهم"), "👩‍💻 می‌خواهم");
});
