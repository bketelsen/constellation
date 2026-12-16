"use strict";
// The whole address, because the page's own one can have a password in it, which fetch refuses.
const home = `${location.origin}/`;
const every = 15_000;
const stale = document.getElementById("stale");
let fresh = new Date();
let timer;
let turns = 0;

function warn(text) {
  stale.textContent = `${text} The page is from ${fresh.toLocaleTimeString()}.`;
  stale.hidden = false;
}

async function refresh() {
  clearTimeout(timer);
  timer = setTimeout(refresh, every);
  if (document.hidden) return;
  const turn = ++turns;
  const asked = new Date();
  let text;
  try {
    const answer = await fetch(home, { cache: "no-store", signal: AbortSignal.timeout(every - 1000) });
    if (answer.ok) text = await answer.text();
    else if (turn === turns) warn(`The Hub answers ${answer.status}.`);
  } catch {
    if (turn === turns) warn("The Hub does not answer.");
  }
  // An answer that comes after a newer question can be older than what is shown.
  if (text === undefined || turn !== turns) return;
  const page = new DOMParser().parseFromString(text, "text/html");
  const main = document.querySelector("main");
  const next = page.querySelector("main");
  if (!next) return warn("This is not the Hub's answer.");
  if (next.innerHTML !== main.innerHTML) main.replaceWith(next);
  document.title = page.title;
  fresh = asked;
  stale.hidden = true;
}

timer = setTimeout(refresh, every);
// A phone stops the timer while the page is in the background.
document.addEventListener("visibilitychange", () => {
  if (document.hidden) return;
  if (new Date() - fresh > 2 * every) warn("Asking the Hub.");
  refresh();
});
