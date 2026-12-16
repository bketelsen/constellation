// What the owner asks the Hub to do. The answer can get lost on the way, so the page sends the
// same request with the same id until it knows the outcome. The Hub does it once (ADR-0022).
import type { Env } from "./view.ts";

export type Outcome =
  | { status: "done"; value: unknown }
  | { status: "refused"; text: string }
  /** Nobody can say whether the Hub has done it. */
  | { status: "unknown"; text: string };

/** One request ends after this time without an answer. The Hub goes on with it. */
export const patience = 30_000;
/** The time until the same request is sent again. */
export const again = 5_000;
/** After this time the page gives up. */
export const limit = 60 * 60_000;

/** Sends until the outcome is known. late is called when the first answer does not come. */
export async function perform(send: (signal: AbortSignal) => Promise<Response>, env: Env, late: () => void): Promise<Outcome> {
  const began = env.now();
  for (let lost = false; ; ) {
    const running = new AbortController();
    const timer = env.setTimer(() => running.abort(), patience);
    const timeout = new Promise<never>((_, fail) => running.signal.addEventListener("abort", () => fail(new Error("no answer"))));
    timeout.catch(() => {});
    try {
      const response = await Promise.race([send(running.signal), timeout]);
      if (response.ok) return { status: "done", value: await Promise.race([response.json(), timeout]) };
      const text = (await Promise.race([response.text(), timeout])).trim();
      const { status } = response;
      if (status === 401 || status === 403) {
        // This is about the browser, and says nothing about a request before this one.
        if (!lost) return { status: "refused", text };
        if (status === 401) return { status: "unknown", text: "This browser is not paired any more, so it cannot see whether the Hub has done this." };
      } else if (status < 500 || status === 502) {
        return { status: "refused", text }; // the Hub says that it has not done it
      }
    } catch {
      // No answer, or half of one.
    } finally {
      env.clearTimer(timer);
    }
    if (env.now() - began >= limit) return { status: "unknown", text: "The Hub has not answered for an hour, so this page does not know whether it was done." };
    if (!lost) late();
    lost = true;
    await new Promise<void>((done) => env.setTimer(done, again));
  }
}

const digits = "0123456789ABCDEFGHJKMNPQRSTVWXYZ";

/** An id with the time, as the Hub makes them. */
export function ulid(now: number, random: Uint8Array = crypto.getRandomValues(new Uint8Array(16))): string {
  let time = "";
  for (let i = 0; i < 10; i++, now = Math.floor(now / 32)) time = digits[now % 32] + time;
  return time + Array.from(random, (byte) => digits[byte % 32]).join("");
}

export interface Action {
  state: "sending" | "late" | "done" | "refused" | "unknown";
  text: string;
  /** When its outcome came. */
  at?: number;
}

/** The actions of the page by what they are about, also while another page is open. */
export class Actions {
  /** What the owner has typed and not sent. */
  readonly notes = new Map<string, string>();
  readonly #all = new Map<string, Action>();
  readonly #env: Env;
  readonly #changed: () => void;
  readonly #done: () => void;

  constructor(env: Env, changed: () => void, done: () => void) {
    this.#env = env;
    this.#changed = changed;
    this.#done = done;
  }

  get(key: string): Action | undefined {
    return this.#all.get(key);
  }

  /** Something would be lost if the page loaded itself again. */
  get busy(): boolean {
    return [...this.#all.values()].some((a) => a.state === "sending" || a.state === "late") || [...this.notes.values()].some((n) => n.trim() !== "");
  }

  /** Asks the Hub once for what is in the body. send gets it with the id. */
  async ask(key: string, send: (body: { changeId: string }, signal: AbortSignal) => Promise<Response>): Promise<void> {
    if (["sending", "late", "done"].includes(this.#all.get(key)?.state ?? "")) return;
    this.#set(key, { state: "sending", text: "Sending." });
    const body = { changeId: ulid(this.#env.now()) };
    const late = () => this.#set(key, { state: "late", text: "The Hub has not answered yet. This page asks again until it does, and the Hub does it only once." });
    const outcome = await perform((signal) => send(body, signal), this.#env, late);
    if (outcome.status === "done") this.notes.delete(key);
    this.#set(key, { state: outcome.status, text: outcome.status === "done" ? "Done." : outcome.text, at: this.#env.now() });
    this.#done();
  }

  /** The page has an answer that it asked for at this time, so it shows what was done before. */
  answered(asked: number | undefined): void {
    for (const [key, a] of this.#all) if (a.state === "done" && asked !== undefined && asked >= a.at!) this.#all.delete(key);
  }

  #set(key: string, action: Action): void {
    this.#all.set(key, action);
    this.#changed();
  }
}
