// The Hub, as the page asks it.
import type { Delivery, Home, Session } from "@constellation/schema/api";
import type { Answer } from "./view.ts";

async function answer<T>(response: Response): Promise<Answer<T>> {
  if (response.ok) return { status: "ok", value: (await response.json()) as T };
  const text = (await response.text()).trim();
  // Only these two are about this browser. All else is a Hub that cannot answer now.
  if (response.status === 401 || response.status === 403) return { status: "refused", code: response.status, text };
  throw new Error(`the Hub answers ${response.status}: ${text}`);
}

export async function home(signal: AbortSignal): Promise<Answer<Home>> {
  return answer(await fetch("/v1/home", { cache: "no-store", signal }));
}

export async function delivery(id: string, signal: AbortSignal): Promise<Answer<Delivery>> {
  const response = await fetch(`/v1/deliveries/${id}`, { cache: "no-store", signal });
  if (response.status === 404) return { status: "refused", code: 404, text: "" };
  return answer(response);
}

/** Asks for a change. Its outcome can be lost, see actions.ts. */
export function change(path: string, body: object, signal: AbortSignal): Promise<Response> {
  return fetch(path, { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body), cache: "no-store", signal });
}

export async function pair(code: string): Promise<Answer<Session>> {
  const body = JSON.stringify({ code });
  return answer(await fetch("/v1/session", { method: "POST", headers: { "Content-Type": "application/json" }, body, signal: AbortSignal.timeout(10_000) }));
}

/** Calls signal for each event that can change what a page shows, and opened for each connection. */
export class Signals {
  readonly #signal: () => void;
  readonly #opened: () => void;
  #source: EventSource | undefined;

  constructor(signal: () => void, opened: () => void) {
    this.#signal = signal;
    this.#opened = opened;
  }

  /** Connects, if it is not connected or trying. A browser gives up for good after some errors. */
  open(): void {
    if (this.#source && this.#source.readyState !== EventSource.CLOSED) return;
    const source = new EventSource("/v1/events?stream=delivery/*&stream=task-state/*&stream=project/*&from=end");
    source.onopen = this.#opened;
    source.onmessage = this.#signal;
    this.#source = source;
  }

  close(): void {
    this.#source?.close();
    this.#source = undefined;
  }
}
