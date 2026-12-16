// One view of the page and the answers that it shows, by the rules of ADR-0022: events only say
// that it should ask again. It has no browser in it, so that tests can drive it.

/** What the Hub answered. */
export type Answer<T> = { status: "ok"; value: T } | { status: "refused"; code: number; text: string };

/** What the page shows. */
export interface Shown<T> {
  value?: T;
  /** When the Hub was asked for the value, in milliseconds. */
  asked?: number;
  /** False when the value is too old to act on, and while there is none. */
  fresh: boolean;
  /** Why the Hub does not let this browser in. The value is gone then. */
  refused?: { code: number; text: string };
}

export interface Env {
  /** The time of day in milliseconds. It goes on while a phone sleeps. */
  now(): number;
  setTimer(f: () => void, ms: number): unknown;
  clearTimer(timer: unknown): void;
}

/** Signals within this time become one request. */
export const gather = 1_000;
/** The page asks at least this often. */
export const every = 30_000;
/** After a request without an answer, the next one comes this much later. */
export const again = 5_000;
/** A request ends after this time without an answer. */
export const patience = 10_000;
/** An answer that was asked for longer ago is not fresh. */
export const freshFor = 45_000;

export class View<T> {
  readonly #ask: (signal: AbortSignal) => Promise<Answer<T>>;
  readonly #env: Env;
  readonly #show: (shown: Shown<T>) => void;
  #shown: Shown<T> = { fresh: false };
  #front = false;
  #running: AbortController | undefined;
  #again = false;
  #gathering: unknown;
  #next: unknown;
  #aging: unknown;

  constructor(ask: (signal: AbortSignal) => Promise<Answer<T>>, env: Env, show: (shown: Shown<T>) => void) {
    this.#ask = ask;
    this.#env = env;
    this.#show = show;
  }

  /** The page is in front: ask now, and go on. */
  open(): void {
    this.#front = true;
    this.#age();
    this.ask();
  }

  /** The page is not in front: ask nothing. What it shows still gets old. */
  close(): void {
    this.#front = false;
    this.#again = false;
    this.#running?.abort();
    for (const timer of [this.#gathering, this.#next]) this.#env.clearTimer(timer);
    this.#gathering = undefined;
  }

  /** Something has changed at the Hub: ask soon. */
  signal(): void {
    if (!this.#front || this.#gathering !== undefined) return;
    this.#gathering = this.#env.setTimer(() => this.ask(), gather);
  }

  /** Ask now, or once more after the request that runs. */
  ask(): void {
    if (!this.#front) return;
    if (this.#running) {
      this.#again = true;
      return;
    }
    void this.#run();
  }

  async #run(): Promise<void> {
    this.#again = false;
    this.#env.clearTimer(this.#gathering);
    this.#gathering = undefined;
    this.#env.clearTimer(this.#next);
    this.#next = this.#env.setTimer(() => this.ask(), every);
    const asked = this.#env.now();
    const running = new AbortController();
    this.#running = running;
    const limit = this.#env.setTimer(() => running.abort(), patience);
    // An answer that comes after the limit counts for nothing, so none is older than what is shown.
    const late = new Promise<undefined>((done) => running.signal.addEventListener("abort", () => done(undefined)));
    const answer = await Promise.race([this.#ask(running.signal).catch(() => undefined), late]);
    this.#env.clearTimer(limit);
    this.#running = undefined;
    if (answer?.status === "ok") {
      this.#shown = { value: answer.value, asked, fresh: true };
      this.#age();
    } else if (answer) {
      this.#shown = { fresh: false, refused: { code: answer.code, text: answer.text } };
      this.#show(this.#shown);
    } else if (this.#front) {
      this.#env.clearTimer(this.#next);
      this.#next = this.#env.setTimer(() => this.ask(), again);
    }
    if (this.#again) this.ask();
  }

  // Shows whether the value is fresh, now and when that changes.
  #age(): void {
    this.#env.clearTimer(this.#aging);
    if (this.#shown.asked !== undefined) {
      const age = this.#env.now() - this.#shown.asked;
      // A negative age means that the clock was set back, so nobody knows.
      const fresh = age >= 0 && age < freshFor;
      this.#shown = { ...this.#shown, fresh };
      if (fresh) this.#aging = this.#env.setTimer(() => this.#age(), freshFor - age);
    }
    this.#show(this.#shown);
  }
}
