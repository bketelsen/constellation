import { render } from "preact";
import type { Home } from "@constellation/schema/api";
import { HomePage } from "./home.tsx";
import { Signals, home, pair } from "./hub.ts";
import { type Env, type Shown, View } from "./view.ts";
import { groups, pairingCode } from "./words.ts";

const root = document.getElementById("app")!;
const env: Env = {
  now: () => Date.now(),
  setTimer: (f, ms) => setTimeout(f, ms),
  clearTimer: (timer) => clearTimeout(timer as number | undefined),
};

let shown: Shown<Home> = { fresh: false };
let notice: string | undefined;
let version: string | undefined;

function draw(): void {
  const needs = shown.value ? groups(shown.value).needsYou.length : 0;
  document.title = needs > 0 ? `(${needs}) Constellation` : "Constellation";
  render(<HomePage shown={shown} notice={notice} />, root);
}

const view = new View<Home>(home, env, (next) => {
  shown = next;
  if (next.value) {
    // The Hub has another version of the app: this page is old.
    if (version !== undefined && version !== next.value.app) return location.reload();
    version = next.value.app;
  }
  if (next.refused) signals.close();
  else if (next.fresh && !document.hidden) signals.open(); // also after a browser gave up on the stream
  draw();
});
const signals = new Signals(() => view.signal(), () => view.ask());

function front(): void {
  if (document.hidden) {
    signals.close();
    view.close();
  } else {
    signals.open(); // before the first request, so that nothing falls between the two
    view.open();
  }
}

// A link from hubd browser: trade its code for a session, and take the code out of the address.
async function start(): Promise<void> {
  const code = pairingCode(location.hash);
  if (code) {
    history.replaceState(null, "", "/");
    notice = "Pairing this browser.";
    draw();
    try {
      const answer = await pair(code);
      notice = answer.status === "ok" ? `This browser is paired, as ${answer.value.name}.` : `Not paired: ${answer.text}`;
      if (answer.status === "ok") {
        setTimeout(() => {
          notice = undefined;
          draw();
        }, 10_000);
      }
    } catch {
      notice = "The Hub did not answer, so this browser may not be paired. If it is not, make a new link with hubd browser.";
    }
  }
  signals.close();
  front();
}

document.addEventListener("visibilitychange", front);
window.addEventListener("online", () => view.ask());
window.addEventListener("hashchange", () => void start());
void start();
