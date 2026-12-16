// The notifications of this browser (ADR-0024): the switch on the home page, and the number on the
// app's icon. sw.ts shows them.
import type { PushState } from "@constellation/schema/api";
import { useEffect, useRef, useState } from "preact/hooks";

type State = "asking" | "on" | "off" | "blocked" | "missing" | "none" | "unknown";

const asJSON = { "Content-Type": "application/json" };

/** The Hub has answered, and says no. */
class Refused extends Error {}

async function ask(method: string, body?: object): Promise<Response> {
  const response = await fetch("/v1/push", { method, cache: "no-store", headers: asJSON, body: body ? JSON.stringify(body) : null, signal: AbortSignal.timeout(30_000) });
  if (!response.ok && response.status !== 404) throw new Refused((await response.text()).trim());
  return response;
}

/** The subscription that this browser has, if it has one. */
async function own(): Promise<PushSubscription | null> {
  const registration = await navigator.serviceWorker.getRegistration("/");
  return (await registration?.pushManager.getSubscription()) ?? null;
}

async function look(): Promise<State> {
  if (!("serviceWorker" in navigator && "PushManager" in window && "Notification" in window)) return "missing";
  const response = await ask("GET");
  if (response.status === 404) return "none";
  if (Notification.permission === "denied") return "blocked";
  const { endpoints } = (await response.json()) as PushState;
  const mine = await own();
  return mine && endpoints.includes(mine.endpoint) ? "on" : "off";
}

async function turnOn(): Promise<void> {
  // First, because a browser asks its user only right after a click.
  if ((await Notification.requestPermission()) !== "granted") return;
  const { key } = (await (await ask("GET")).json()) as PushState;
  await navigator.serviceWorker.register("/app/sw.js", { scope: "/" });
  const { pushManager } = await navigator.serviceWorker.ready;
  // An old one can be for another key, such as that of a Hub that was set up anew.
  await (await pushManager.getSubscription())?.unsubscribe();
  const made = await pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: bytes(key) });
  const { keys } = made.toJSON();
  try {
    await ask("POST", { endpoint: made.endpoint, publicKey: keys!.p256dh, auth: keys!.auth });
  } catch (e) {
    // When the answer got lost, the Hub can have stored it. Then look says which it is.
    if (!(e instanceof Refused)) return;
    await made.unsubscribe();
    throw e;
  }
}

async function turnOff(): Promise<void> {
  // After this nothing comes any more, also when the Hub does not hear of it.
  const mine = await own();
  if (!mine) return;
  const { endpoint } = mine;
  await mine.unsubscribe();
  await ask("DELETE", { endpoint }).catch(() => {}); // the push service tells the Hub too
}

function bytes(base64url: string): Uint8Array<ArrayBuffer> {
  return Uint8Array.from(atob(base64url.replaceAll("-", "+").replaceAll("_", "/")), (c) => c.charCodeAt(0));
}

/** An iPhone or an iPad, where only an app on the home screen has notifications. */
const onHomeScreenOnly = (): boolean => /iPhone|iPad|Macintosh/.test(navigator.userAgent) && navigator.maxTouchPoints > 1;

export function Notifications() {
  const [state, setState] = useState<State>("asking");
  const [problem, setProblem] = useState("");
  const busy = useRef(false);
  const again = useRef(false);
  /** Does what the owner asked for, if anything, and then looks what is true. */
  const then = async (work?: () => Promise<void>) => {
    busy.current = true;
    setState("asking");
    setProblem("");
    try {
      await work?.();
    } catch (e) {
      setProblem((e as Error).message);
    }
    let found: State;
    do {
      again.current = false;
      found = await look().catch((): State => "unknown");
    } while (again.current);
    busy.current = false;
    setState(found);
  };
  useEffect(() => {
    void then();
    // It can have changed meanwhile, such as in another tab that was paired again. An answer that
    // is still on its way can be from before that.
    const back = () => {
      if (document.hidden) return;
      if (busy.current) again.current = true;
      else void then();
    };
    document.addEventListener("visibilitychange", back);
    window.addEventListener("online", back);
    return () => {
      document.removeEventListener("visibilitychange", back);
      window.removeEventListener("online", back);
    };
  }, []);
  if (state === "none") return null;
  return (
    <section class="notifications">
      <h2>Notifications</h2>
      {problem && <p class="bad text" role="status">{problem}</p>}
      {state === "asking" && <p class="quiet">Asking.</p>}
      {state === "missing" && <p class="quiet">{onHomeScreenOnly()
        ? "On this device only an app on the home screen has them: add this page to the home screen, and open it there. If it asks, pair it once more."
        : "This browser has none."}</p>}
      {state === "blocked" && <p class="quiet">This browser blocks them for this page. Its settings can allow them.</p>}
      {/* Turning them on ends what is there, so first it must be known. */}
      {state === "unknown" && <p>The Hub does not say whether they are on. <button type="button" class="plain" onClick={() => void then()}>Ask again</button></p>}
      {state === "off" && <p><button type="button" class="plain" onClick={() => void then(turnOn)}>Tell me when a delivery needs me</button></p>}
      {state === "on" && <p>This browser tells you when a delivery is ready or has stopped. <button type="button" class="plain" onClick={() => void then(turnOff)}>Turn off</button></p>}
    </section>
  );
}

/** Shows on the app's icon how many deliveries wait. Not every browser has that. */
export function badge(count: number): void {
  navigator.setAppBadge?.(count).catch(() => {});
}

/** Calls open with the page of a notification that was clicked while this page was there. */
export function opened(open: (to: string) => void): void {
  navigator.serviceWorker?.addEventListener("message", (event: MessageEvent<{ to: string }>) => open(event.data.to));
}
