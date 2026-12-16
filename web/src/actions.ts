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
  const end = env.now() + limit;
  for (let lost = false; env.now() < end; ) {
    const running = new AbortController();
    const timer = env.setTimer(() => running.abort(), Math.min(patience, end - env.now()));
    const timeout = new Promise<never>((_, fail) => running.signal.addEventListener("abort", () => fail(new Error("no answer"))));
    timeout.catch(() => {});
    try {
      const response = await Promise.race([send(running.signal), timeout]);
      if (response.ok) return { status: "done", value: await Promise.race([response.json(), timeout]) };
      const text = (await Promise.race([response.text(), timeout])).trim();
      // With 409 and 502 the Hub has looked for the id, and says that it has not made the change.
      // Other refusals say nothing about a request before this one, such as that of a session
      // that has ended since.
      const { status } = response;
      if (status === 409 || status === 502 || (!lost && status < 500)) return { status: "refused", text };
    } catch {
      // No answer, or half of one.
    } finally {
      env.clearTimer(timer);
    }
    if (!lost) late();
    lost = true;
    await new Promise<void>((done) => env.setTimer(done, Math.max(0, Math.min(again, end - env.now()))));
  }
  return { status: "unknown", text: "For an hour the Hub has not said whether it has done this, and this page does not ask any more." };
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
  /** The turn in which it was done. */
  turn?: number;
}

/** The actions of the page by what they are about, also while another page is open. */
export class Actions {
  /** Keeps what the owner has typed, also when the page loads itself again. */
  readonly #notes: Pick<Storage, "getItem" | "setItem" | "removeItem">;
  #turn = 0;
  readonly #all = new Map<string, Action>();
  readonly #env: Env;
  readonly #changed: () => void;
  readonly #done: () => void;

  constructor(env: Env, notes: Pick<Storage, "getItem" | "setItem" | "removeItem">, changed: () => void, done: () => void) {
    this.#notes = notes;
    this.#env = env;
    this.#changed = changed;
    this.#done = done;
  }

  get(key: string): Action | undefined {
    return this.#all.get(key);
  }

  /** An outcome would be lost if the page loaded itself again. */
  get busy(): boolean {
    return [...this.#all.values()].some((a) => a.state === "sending" || a.state === "late");
  }

  /** What the owner has typed and not sent. */
  note(key: string): string {
    return this.#notes.getItem(`note ${key}`) ?? "";
  }

  write(key: string, note: string): void {
    this.#notes.setItem(`note ${key}`, note);
    this.#changed();
  }

  /** Asks the Hub once for what is in the body. send gets it with the id. */
  async ask(key: string, send: (body: { changeId: string }, signal: AbortSignal) => Promise<Response>): Promise<void> {
    if (["sending", "late", "done"].includes(this.#all.get(key)?.state ?? "")) return;
    this.#set(key, { state: "sending", text: "Sending." });
    const body = { changeId: ulid(this.#env.now()) };
    const late = () => this.#set(key, { state: "late", text: "The Hub has not answered yet. This page asks again until it does, and the Hub does it only once." });
    const outcome = await perform((signal) => send(body, signal), this.#env, late);
    if (outcome.status === "done") this.#notes.removeItem(`note ${key}`);
    this.#set(key, { state: outcome.status, text: outcome.status === "done" ? "Done." : outcome.text, turn: this.turn() });
    this.#done();
  }

  /** Orders the requests of the page and what was done. A clock can give both the same time. */
  turn(): number {
    return ++this.#turn;
  }

  /** The page has the answer to a request of this turn, so it shows what was done before. */
  answered(turn: number): void {
    for (const [key, a] of this.#all) if (a.state === "done" && turn > a.turn!) this.#all.delete(key);
  }

  #set(key: string, action: Action): void {
    this.#all.set(key, action);
    this.#changed();
  }
}
