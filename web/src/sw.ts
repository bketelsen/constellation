// The service worker: it shows the notifications that the Hub sends (ADR-0024), also while no page
// is open. It keeps nothing and answers no requests of the page.
import type { PushMessage } from "@constellation/schema/api";
import { clean } from "./words.ts";

// What a service worker has beside a page. TypeScript's own types for it do not go together with
// those of a page.
interface Waits extends Event {
  waitUntil(p: Promise<unknown>): void;
}
interface Push extends Waits {
  data: { json(): unknown } | null;
}
interface Click extends Waits {
  notification: Notification;
}
interface Client {
  focus(): Promise<unknown>;
  postMessage(message: unknown): void;
}
interface Worker {
  registration: ServiceWorkerRegistration;
  navigator: Navigator;
  clients: { matchAll(which: { type: "window"; includeUncontrolled: boolean }): Promise<Client[]>; openWindow(url: string): Promise<unknown> };
  addEventListener(type: "push", f: (event: Push) => void): void;
  addEventListener(type: "notificationclick", f: (event: Click) => void): void;
}
const worker = self as unknown as Worker;

worker.addEventListener("push", (event) => {
  const m = event.data!.json() as PushMessage;
  // A browser that shows nothing for a message ends the subscription after some.
  const shown = worker.registration.showNotification(clean(m.title), { body: clean(m.body), tag: m.tag, icon: "/app/icon.png", data: m.to });
  const badge = m.tag === "on" ? undefined : worker.navigator.setAppBadge?.(m.count).catch(() => {});
  event.waitUntil(Promise.all([shown, badge]));
});

worker.addEventListener("notificationclick", (event) => {
  event.notification.close();
  event.waitUntil(open(event.notification.data as string));
});

async function open(to: string): Promise<void> {
  const [page] = await worker.clients.matchAll({ type: "window", includeUncontrolled: true });
  if (page) {
    page.postMessage({ to });
    await page.focus();
  } else {
    await worker.clients.openWindow(`/${to}`);
  }
}
