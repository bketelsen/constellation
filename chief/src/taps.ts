// What the chief has asked the owner for. When they have decided, the conversation that asked hears of it and goes on.
import type { Tap, TapList, TapPage } from "@constellation/schema/api";
import { ask, Refused, type Hub } from "./hub.ts";

const pause = 5_000;

const what = (t: Tap) =>
  t.kind === "notebook" ? `another text for the notebook of the steward ${t.steward}` : t.kind === "merge" ? `the merge of ${t.repo}#${t.pull}, ${JSON.stringify(t.title)}, commit ${t.head?.slice(0, 12)}` : `the merge rule for ${t.base} of ${t.repo}: ${t.upTo ? `up to ${t.upTo}` : "off"}`;
const target = (t: Tap) => [t.kind, t.steward ?? t.repo, t.pull ?? t.base].join(" ").toLowerCase();

/** What was decided, in one line. */
export function decided(t: Tap): string {
  return t.state === "open" ? `It waits for the owner: ${what(t)}.` : t.state === "done" ? `The owner tapped yes, and it is done: ${what(t)}.` : `The owner said no, or put away a card that did not fit any more, and nothing was done: ${what(t)}.`;
}

export class Taps {
  readonly #hub: Hub;
  /** Says something in a conversation, and returns false when it cannot now. */
  readonly #say: (conversation: string, text: string) => boolean;
  /** Two conversations can wait for the same card. */
  readonly #waiting = new Set<{ conversation: string; tap: Tap }>();
  #timer: ReturnType<typeof setTimeout> | undefined;

  constructor(hub: Hub, say: (conversation: string, text: string) => boolean) {
    this.#hub = hub;
    this.#say = say;
  }

  /** After a restart nobody is told, but the state of now has what was decided in the last day. */
  watch(conversation: string, tap: Tap): void {
    // Its own new request takes the place of the old one, and it knows that.
    for (const w of this.#waiting) if (w.conversation === conversation && target(w.tap) === target(tap)) this.#waiting.delete(w);
    this.#waiting.add({ conversation, tap });
    this.#timer ??= setTimeout(() => void this.#look(), pause);
  }

  async #look(): Promise<void> {
    await this.look().catch(() => {}); // the Hub is away, and is asked again
    this.#timer = this.#waiting.size > 0 ? setTimeout(() => void this.#look(), pause) : undefined;
  }

  async look(): Promise<void> {
    const { taps } = JSON.parse(await ask(this.#hub, "GET", "/v1/taps")) as TapList;
    for (const w of this.#waiting) {
      const { conversation, tap } = w;
      const now = taps.find((t) => t.id === tap.id) ?? (await this.#older(tap.id));
      if (now?.state === "open") continue;
      const text = now ? decided(now) : `Nobody has decided this, because a newer request from another conversation has taken its place: ${what(tap)}.`;
      if (this.#say(conversation, text)) this.#waiting.delete(w);
    }
  }

  /** One that is not in the list was decided long ago, or is gone. */
  async #older(id: string): Promise<Tap | undefined> {
    try {
      return (JSON.parse(await ask(this.#hub, "GET", `/v1/taps/${id}`)) as TapPage).tap;
    } catch (error) {
      if (error instanceof Refused && error.message.startsWith("404 ")) return undefined;
      throw error;
    }
  }

  close(): void {
    clearTimeout(this.#timer);
    this.#waiting.clear();
  }
}
