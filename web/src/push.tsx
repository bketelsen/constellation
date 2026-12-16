// The notifications of this browser (ADR-0024): the switch on the home page, and the number on the
// app's icon. sw.ts shows them.
import type { PushState } from "@constellation/schema/api";
import { useEffect, useState } from "preact/hooks";

type State =
  | { is: "asking" | "on" | "off" | "blocked" | "missing" | "none" }
  | { is: "failed"; text: string };

const asJSON = { "Content-Type": "application/json" };

async function ask(method: string, body?: object): Promise<Response> {
  const response = await fetch("/v1/push", { method, cache: "no-store", headers: asJSON, body: body ? JSON.stringify(body) : null, signal: AbortSignal.timeout(30_000) });
  if (!response.ok && response.status !== 404) throw new Error((await response.text()).trim());
  return response;
}

/** The subscription that this browser has, if it has one. */
async function own(): Promise<PushSubscription | null> {
  const registration = await navigator.serviceWorker.getRegistration("/");
  return (await registration?.pushManager.getSubscription()) ?? null;
}

async function look(): Promise<State> {
  if (!("serviceWorker" in navigator && "PushManager" in window && "Notification" in window)) return { is: "missing" };
  const response = await ask("GET");
  if (response.status === 404) return { is: "none" };
  if (Notification.permission === "denied") return { is: "blocked" };
  const { endpoint } = (await response.json()) as PushState;
  return { is: endpoint !== undefined && (await own())?.endpoint === endpoint ? "on" : "off" };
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
    await made.unsubscribe();
    throw e;
  }
}

async function turnOff(): Promise<void> {
  // After this nothing comes any more, also when the Hub does not hear of it.
  await (await own())?.unsubscribe();
  await ask("DELETE");
}

function bytes(base64url: string): Uint8Array<ArrayBuffer> {
  return Uint8Array.from(atob(base64url.replaceAll("-", "+").replaceAll("_", "/")), (c) => c.charCodeAt(0));
}

/** An iPhone or an iPad, where only an app on the home screen has notifications. */
const onHomeScreenOnly = (): boolean => /iPhone|iPad|Macintosh/.test(navigator.userAgent) && navigator.maxTouchPoints > 1;

export function Notifications() {
  const [state, setState] = useState<State>({ is: "asking" });
  const then = (work: Promise<unknown>) => {
    setState({ is: "asking" });
    work.then(look).then(setState, (e: Error) => setState({ is: "failed", text: e.message }));
  };
  useEffect(() => then(Promise.resolve()), []);
  if (state.is === "none") return null;
  return (
    <section class="notifications">
      <h2>Notifications</h2>
      {state.is === "asking" && <p class="quiet">Asking.</p>}
      {state.is === "missing" && <p class="quiet">{onHomeScreenOnly()
        ? "On this device only an app on the home screen has them: add this page to the home screen, and pair it there once more if it asks."
        : "This browser has none."}</p>}
      {state.is === "blocked" && <p class="quiet">This browser blocks them for this page. Its settings can allow them.</p>}
      {state.is === "failed" && <p class="bad text" role="status">{state.text}</p>}
      {(state.is === "off" || state.is === "failed") && (
        <p><button type="button" class="plain" onClick={() => then(turnOn())}>Tell me when a delivery needs me</button></p>
      )}
      {state.is === "on" && <p>This browser tells you when a delivery is ready or has stopped. <button type="button" class="plain" onClick={() => then(turnOff())}>Turn off</button></p>}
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
