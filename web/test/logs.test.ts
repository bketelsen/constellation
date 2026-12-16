import assert from "node:assert/strict";
import { test } from "node:test";
import { LogFeed, connectionText, most } from "../src/logs.ts";

test("the newest line is first, and the oldest ones go", () => {
  let changes = 0;
  const feed = new LogFeed(() => changes++);
  for (let i = 1; i <= most + 2; i++) feed.event(JSON.stringify(`line ${i}`), String(i));
  assert.equal(feed.lines.length, most);
  assert.deepEqual(feed.lines[0], { id: String(most + 2), text: `line ${most + 2}` });
  assert.equal(feed.lines.at(-1)!.text, "line 3");
  assert.equal(changes, most + 2);
});

test("a reset forgets the lines, and data that is no text is not a line", () => {
  const feed = new LogFeed(() => {});
  feed.event('"a"', "1");
  feed.event("5", "2");
  assert.deepEqual(feed.lines.map((l) => l.text), ["a"]);
  feed.reset();
  assert.deepEqual(feed.lines, []);
});

test("the feed tells when the Hub refuses or is gone, and says so in words", () => {
  let changes = 0;
  const feed = new LogFeed(() => changes++);
  assert.equal(feed.connection, "connecting");
  feed.state("open");
  feed.state("open");
  assert.equal(changes, 1);
  feed.state(401);
  assert.match(connectionText(feed.connection), /not paired/);
  feed.state("down");
  assert.match(connectionText(feed.connection), /Disconnected/);
  assert.equal(connectionText("open"), "Streaming, newest line first.");
});
