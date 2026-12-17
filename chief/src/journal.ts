// What was said and done in one conversation, as a file with one event in each line. The page reads it from
// here, and not from the files of Claude Code, whose form can change.
import { closeSync, existsSync, fsyncSync, ftruncateSync, openSync, readFileSync, writeSync } from "node:fs";
import type { ChatEvent } from "@constellation/schema/api";

/** An event before it has its place and its time. */
export type Entry = Omit<ChatEvent, "seq" | "at">;

/** The longest text of one event that is kept, in UTF-16 units. */
export const longest = 100_000;

export class Journal {
  readonly events: ChatEvent[] = [];
  readonly #file: number;
  readonly #now: () => Date;

  constructor(path: string, now: () => Date) {
    this.#now = now;
    const text = existsSync(path) ? readFileSync(path, "utf8") : "";
    // A line without its end was being written when the machine stopped. Nobody was told of it.
    const whole = text.slice(0, text.lastIndexOf("\n") + 1);
    for (const line of whole.split("\n")) if (line) this.events.push(JSON.parse(line) as ChatEvent);
    this.#file = openSync(path, "a", 0o600);
    if (whole.length < text.length) ftruncateSync(this.#file, Buffer.byteLength(whole));
  }

  /** Keeps it, and only then returns it. */
  add(entry: Entry): ChatEvent {
    const event: ChatEvent = { seq: this.events.length + 1, at: this.#now().toISOString(), ...entry };
    if (event.text !== undefined && event.text.length > longest) {
      event.text = event.text.slice(0, longest).toWellFormed();
      event.cut = true;
    }
    writeSync(this.#file, `${JSON.stringify(event)}\n`);
    fsyncSync(this.#file);
    this.events.push(event);
    return event;
  }

  close(): void {
    closeSync(this.#file);
  }
}
