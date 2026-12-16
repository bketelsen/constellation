"use strict";
// The whole address, because the page's own one can have a password in it, which fetch refuses.
const home = `${location.origin}/`;
const every = 15_000;
const stale = document.getElementById("stale");
let fresh = new Date();
let timer;

function warn(text) {
  stale.textContent = `${text} The page is from ${fresh.toLocaleTimeString()}.`;
  stale.hidden = false;
}

async function refresh() {
  clearTimeout(timer);
  timer = setTimeout(refresh, every);
  if (document.hidden) return;
  try {
    const answer = await fetch(home, { cache: "no-store", signal: AbortSignal.timeout(every - 1000) });
    if (!answer.ok) throw new Error(`The Hub answers ${answer.status}.`);
    const page = new DOMParser().parseFromString(await answer.text(), "text/html");
    const main = document.querySelector("main");
    const next = page.querySelector("main");
    if (!next) throw new Error("This is not the Hub's answer.");
    if (next.innerHTML !== main.innerHTML) main.replaceWith(next);
    document.title = page.title;
    fresh = new Date();
    stale.hidden = true;
  } catch (error) {
    warn(error.message.startsWith("Th") ? error.message : "The Hub does not answer.");
  }
}

timer = setTimeout(refresh, every);
// A phone stops the timer while the page is in the background.
document.addEventListener("visibilitychange", () => {
  if (document.hidden) return;
  if (new Date() - fresh > 2 * every) warn("Asking the Hub.");
  refresh();
});
