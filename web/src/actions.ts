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

/**
 * Sends until the outcome is known. late is called when the first answer does not come. before is
 * when the request was sent first, if that was by a page that was loaded again since.
 */
export async function perform(send: (signal: AbortSignal) => Promise<Response>, env: Env, late: () => void, before?: number): Promise<Outcome> {
  const end = (before ?? env.now()) + limit;
  for (let lost = before !== undefined; env.now() < end; ) {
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
    if (env.now() >= end) break;
    await new Promise<void>((done) => env.setTimer(done, Math.min(again, end - env.now())));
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
  /** The page has an answer from after it. */
  seen?: boolean;
}

/** Whether what the page shows can be from before the action. Also after the page has given up, until it has asked anew. */
export const unsure = (a: Action | undefined): boolean => a !== undefined && a.state !== "refused" && !a.seen;

/** A request whose outcome is not known. It is the same each time that it is sent. */
interface Open {
  path: string;
  body: { changeId: string };
  began: number;
}

export type Send = (path: string, body: object, signal: AbortSignal) => Promise<Response>;

/** So long after the last key the owner still writes. */
export const writing = 60_000;

/**
 * The actions of the page by what they are about, also while another page is open. The tab keeps
 * the open ones and the notes, so a page that is loaded again goes on with them.
 */
export class Actions {
  readonly #tab: Pick<Storage, "getItem" | "setItem" | "removeItem">;
  readonly #env: Env;
  readonly #send: Send;
  readonly #changed: () => void;
  readonly #done: () => void;
  readonly #all = new Map<string, Action>();
  readonly #open: Map<string, Open>;
  #turn = 0;
  #wrote = -Infinity;

  constructor(env: Env, tab: Pick<Storage, "getItem" | "setItem" | "removeItem">, send: Send, changed: () => void, done: () => void) {
    this.#env = env;
    this.#tab = tab;
    this.#send = send;
    this.#changed = changed;
    this.#done = done;
    this.#open = new Map(JSON.parse(tab.getItem("open") ?? "[]") as [string, Open][]);
  }

  /** Goes on with what was open when the page was loaded again. */
  resume(): void {
    for (const [key, open] of this.#open) void this.#run(key, open, true);
  }

  get(key: string): Action | undefined {
    return this.#all.get(key);
  }

  /** The page must not load itself again now. */
  get busy(): boolean {
    return this.#open.size > 0 || this.#env.now() - this.#wrote < writing;
  }

  /** What the owner has typed and not sent. */
  note(key: string): string {
    return this.written(key) ?? "";
  }

  /** The same, and undefined before they have typed anything. What they have cleared is empty. */
  written(key: string): string | undefined {
    return this.#tab.getItem(`note ${key}`) ?? undefined;
  }

  write(key: string, note: string): void {
    this.#wrote = this.#env.now();
    this.#tab.setItem(`note ${key}`, note);
    this.#changed();
  }

  /** Asks the Hub once for what is in the body, which gets an id. It returns the answer, when it was done. */
  async ask(key: string, path: string, body: object): Promise<unknown> {
    if (this.#open.has(key) || this.#all.get(key)?.state === "done") return undefined;
    const began = this.#env.now();
    const open = { path, body: { ...body, changeId: ulid(began) }, began };
    this.#open.set(key, open);
    this.#keep();
    return this.#run(key, open, false);
  }

  async #run(key: string, open: Open, again: boolean): Promise<unknown> {
    const late = () => this.#set(key, { state: "late", text: "The Hub has not answered yet. This page asks again until it does, and the Hub does it only once." });
    if (again) late();
    else this.#set(key, { state: "sending", text: "Sending." });
    const outcome = await perform((signal) => this.#send(open.path, open.body, signal), this.#env, late, again ? open.began : undefined);
    this.#open.delete(key);
    if (outcome.status === "done" && ["note", "question", "offer", "text"].some((field) => field in open.body)) {
      this.#tab.removeItem(`note ${key}`);
      this.#tab.removeItem(`note ${key} title`); // only a new text of an issue has one
    }
    this.#keep();
    this.#set(key, { state: outcome.status, text: outcome.status === "done" ? "Done." : outcome.text, turn: this.turn() });
    this.#done();
    return outcome.status === "done" ? outcome.value : undefined;
  }

  /** Orders the requests of the page and what was done. A clock can give both the same time. */
  turn(): number {
    return ++this.#turn;
  }

  /** The page has the answer to a request of this turn, so it shows what was done before. */
  answered(turn: number): void {
    for (const [key, a] of this.#all) {
      if (a.turn === undefined || turn <= a.turn) continue;
      if (a.state === "done") this.#all.delete(key);
      else this.#all.set(key, { ...a, seen: true });
    }
  }

  #keep(): void {
    this.#tab.setItem("open", JSON.stringify([...this.#open]));
  }

  #set(key: string, action: Action): void {
    this.#all.set(key, action);
    this.#changed();
  }
}
