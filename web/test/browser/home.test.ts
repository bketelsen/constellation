// The built app in a real browser, against a Hub whose deliveries do what the test says. After
// each step the page is compared with what the Hub has stored. Run it with `make test-web`.
import assert from "node:assert/strict";
import { type ChildProcess, spawn } from "node:child_process";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { createInterface } from "node:readline";
import { after, before, test } from "node:test";
import { type Browser, type Page, chromium } from "playwright-core";

const dir = mkdtempSync(join(tmpdir(), "constellation-web-"));
let hub: ChildProcess;
let browser: Browser;
let page: Page;
let lines: AsyncIterator<string>;
let url: string;
let code: string;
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
  ({ url, code } = (await reply()) as { url: string; code: string });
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
  await page.goto(`${url}/#pair=${code}`); // in the same tab, which stays loaded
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
  await shows("1 needs you, 1 is moving", 10_000);
  await same();
});

test("a session that was ended shows nothing", async () => {
  await tell({ revoke: true });
  await page.clock.runFor(31_000);
  await shows("This browser is not paired");
  assert.equal(await page.locator("article").count(), 0);
  assert.deepEqual(problems, []);
});
