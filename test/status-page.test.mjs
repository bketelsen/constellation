import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { test } from "node:test";
import vm from "node:vm";

const script = await readFile(new URL("../internal/hub/page/page.js", import.meta.url), "utf8");

// Runs the script of the status page with a small stand-in for a browser. An answer of the Hub
// is the text of the page's main part.
function open() {
  const asked = [];
  const on = {};
  const stale = { hidden: true, textContent: "" };
  const page = { innerHTML: "first", replaceWith: (next) => { page.innerHTML = next.innerHTML; } };
  const document = {
    hidden: false, title: "",
    getElementById: () => stale,
    querySelector: () => page,
    addEventListener: (name, f) => { on[name] = f; },
  };
  class DOMParser {
    parseFromString(text) { return { title: text, querySelector: () => ({ innerHTML: text }) }; }
  }
  const fetch = () => new Promise((resolve, reject) => {
    asked.push({ answer: (text) => resolve({ ok: true, text: async () => text }), refuse: (status) => resolve({ ok: false, status }), fail: () => reject(new Error("gone")) });
  });
  vm.runInNewContext(script, { document, DOMParser, fetch, AbortSignal, location: { origin: "http://hub" }, setTimeout: () => 0, clearTimeout: () => {} });
  const settle = () => new Promise((resolve) => { setImmediate(resolve); });
  return { asked, page, stale, show: () => on.visibilitychange(), settle };
}

test("the status page shows the newest answer", async () => {
  const p = open();
  p.show();
  p.asked[0].answer("second");
  await p.settle();
  assert.equal(p.page.innerHTML, "second");
  assert.equal(p.stale.hidden, true);
});

test("a late answer does not bring an older state back", async () => {
  const p = open();
  p.show();
  p.show();
  p.asked[1].answer("merged");
  await p.settle();
  p.asked[0].answer("ready");
  await p.settle();
  assert.equal(p.page.innerHTML, "merged");

  p.show();
  p.show();
  p.asked[3].fail();
  await p.settle();
  p.asked[2].answer("ready");
  await p.settle();
  assert.equal(p.page.innerHTML, "merged");
  assert.equal(p.stale.hidden, false, "the warning stays");

  p.show();
  p.show();
  p.asked[5].answer("merged");
  await p.settle();
  p.asked[4].fail();
  await p.settle();
  assert.equal(p.stale.hidden, true, "the newest question has an answer");
});

test("the status page says when the Hub gives no page", async () => {
  for (const [end, text] of [[(a) => a.fail(), /does not answer/], [(a) => a.refuse(401), /answers 401/]]) {
    const p = open();
    p.show();
    end(p.asked[0]);
    await p.settle();
    assert.match(p.stale.textContent, text);
    assert.equal(p.stale.hidden, false);
    assert.equal(p.page.innerHTML, "first");
    p.show();
    p.asked[1].answer("back");
    await p.settle();
    assert.equal(p.stale.hidden, true);
  }
});
