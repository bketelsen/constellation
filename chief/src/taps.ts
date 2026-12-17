// What the chief has asked the owner for. When they have decided, the conversation that asked hears of it and goes on.
import type { Tap, TapList } from "@constellation/schema/api";
import { ask, type Hub } from "./hub.ts";

const pause = 5_000;

/** What was decided, in one line. */
export function decided(t: Tap): string {
  const what = t.kind === "merge" ? `the merge of ${t.repo}#${t.pull}, ${JSON.stringify(t.title)}, commit ${t.head?.slice(0, 12)}` : `the merge rule for ${t.base} of ${t.repo}: ${t.upTo ? `up to ${t.upTo}` : "off"}`;
  return t.state === "open" ? `It waits for the owner: ${what}.` : t.state === "done" ? `The owner tapped yes, and it is done: ${what}.` : `The owner said no, or put away a card that did not fit any more, and nothing was done: ${what}.`;
}

export class Taps {
  readonly #hub: Hub;
  /** Says something in a conversation, and returns false when it cannot now. */
  readonly #say: (conversation: string, text: string) => boolean;
  readonly #waiting = new Map<string, string>();
  #timer: ReturnType<typeof setTimeout> | undefined;

  constructor(hub: Hub, say: (conversation: string, text: string) => boolean) {
    this.#hub = hub;
    this.#say = say;
  }

  /** After a restart nobody is told, but the state of now has what was decided in the last day. */
  watch(conversation: string, id: string): void {
    this.#waiting.set(id, conversation);
    this.#timer ??= setTimeout(() => void this.#look(), pause);
  }

  async #look(): Promise<void> {
    await this.look().catch(() => {}); // the Hub is away, and is asked again
    this.#timer = this.#waiting.size > 0 ? setTimeout(() => void this.#look(), pause) : undefined;
  }

  async look(): Promise<void> {
    const { taps } = JSON.parse(await ask(this.#hub, "GET", "/v1/taps")) as TapList;
    for (const [id, conversation] of this.#waiting) {
      const tap = taps.find((t) => t.id === id);
      if (tap?.state === "open" || (tap && !this.#say(conversation, decided(tap)))) continue;
      this.#waiting.delete(id); // or the chief has replaced it
    }
  }

  close(): void {
    clearTimeout(this.#timer);
    this.#waiting.clear();
  }
}
