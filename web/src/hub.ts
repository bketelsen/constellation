// The Hub, as the page asks it.
import type { Chat, Chief, Delivery, Home, IdeaList, IdeaPage, Issue, IssueList, MergeRules, Refinement, Session, StewardList, StewardPage } from "@constellation/schema/api";
import type { Answer, Env } from "./view.ts";

export const env: Env = {
  now: () => Date.now(),
  setTimer: (f, ms) => setTimeout(f, ms),
  clearTimer: (timer) => clearTimeout(timer as number | undefined),
};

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

export async function chief(signal: AbortSignal): Promise<Answer<Chief>> {
  const response = await fetch("/v1/chief", { cache: "no-store", signal });
  if (response.status === 404) return { status: "refused", code: 404, text: "" };
  return answer(response);
}

export async function chat(signal: AbortSignal): Promise<Answer<Chat>> {
  const response = await fetch("/v1/chat", { cache: "no-store", signal });
  if (response.status === 404) return { status: "refused", code: 404, text: "" };
  return answer(response);
}

export async function issues(signal: AbortSignal): Promise<Answer<IssueList>> {
  return answer(await fetch("/v1/issues", { cache: "no-store", signal }));
}

export async function issue(project: string, number: number, signal: AbortSignal): Promise<Answer<Issue>> {
  const response = await fetch(issuePath(project, number), { cache: "no-store", signal });
  // With 502 the Hub is there, and GitHub is not.
  if (response.status === 404 || response.status === 502) return { status: "refused", code: response.status, text: (await response.text()).trim() };
  return answer(response);
}

export async function refinement(id: string, signal: AbortSignal): Promise<Answer<Refinement>> {
  const response = await fetch(`/v1/refinements/${id}`, { cache: "no-store", signal });
  if (response.status === 404) return { status: "refused", code: 404, text: "" };
  return answer(response);
}

export async function rules(signal: AbortSignal): Promise<Answer<MergeRules>> {
  return answer(await fetch("/v1/merge-rules", { cache: "no-store", signal }));
}

export async function stewards(signal: AbortSignal): Promise<Answer<StewardList>> {
  const response = await fetch("/v1/stewards", { cache: "no-store", signal });
  if (response.status === 404) return { status: "refused", code: 404, text: "" };
  return answer(response);
}

export async function steward(name: string, signal: AbortSignal): Promise<Answer<StewardPage>> {
  const response = await fetch(`/v1/stewards/${name}`, { cache: "no-store", signal });
  if (response.status === 404) return { status: "refused", code: 404, text: "" };
  return answer(response);
}

export async function ideas(signal: AbortSignal): Promise<Answer<IdeaList>> {
  const response = await fetch("/v1/ideas", { cache: "no-store", signal });
  if (response.status === 404) return { status: "refused", code: 404, text: "" };
  return answer(response);
}

export async function idea(id: string, signal: AbortSignal): Promise<Answer<IdeaPage>> {
  const response = await fetch(`/v1/ideas/${id}`, { cache: "no-store", signal });
  if (response.status === 404) return { status: "refused", code: 404, text: "" };
  return answer(response);
}

export const issuePath = (project: string, number: number): string => `/v1/issues/${project}/${number}`;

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
    const source = new EventSource("/v1/events?stream=delivery/*&stream=task-state/*&stream=project/*&stream=tap/*&stream=steward/*&from=end");
    source.onopen = this.#opened;
    source.onmessage = this.#signal;
    this.#source = source;
  }

  close(): void {
    this.#source?.close();
    this.#source = undefined;
  }
}
