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
  #size: number;
  readonly #now: () => Date;

  constructor(path: string, now: () => Date) {
    this.#now = now;
    const text = existsSync(path) ? readFileSync(path, "utf8") : "";
    // A line without its end was being written when the machine stopped. Nobody was told of it.
    const whole = text.slice(0, text.lastIndexOf("\n") + 1);
    for (const line of whole.split("\n").slice(0, -1)) {
      const event = JSON.parse(line) as ChatEvent;
      const texts = [event.at, event.kind, event.text ?? "", event.id ?? "", event.name ?? ""];
      if (event.seq !== this.events.length + 1 || texts.some((t) => typeof t !== "string")) throw new Error(`line ${this.events.length + 1} is not the event of that number`);
      this.events.push(event);
    }
    this.#file = openSync(path, "a", 0o600);
    this.#size = Buffer.byteLength(whole);
    if (whole.length < text.length) ftruncateSync(this.#file, this.#size);
  }

  /** Keeps it, and only then returns it. */
  add(entry: Entry): ChatEvent {
    const event: ChatEvent = { seq: this.events.length + 1, at: this.#now().toISOString(), ...entry };
    if (event.text !== undefined && event.text.length > longest) {
      event.text = event.text.slice(0, longest).toWellFormed();
      event.cut = true;
    }
    const line = Buffer.from(`${JSON.stringify(event)}\n`);
    try {
      for (let at = 0; at < line.length; ) at += writeSync(this.#file, line, at);
      fsyncSync(this.#file);
    } catch (error) {
      ftruncateSync(this.#file, this.#size); // a full disk must not leave half a line for the next one
      throw error;
    }
    this.#size += line.length;
    this.events.push(event);
    return event;
  }

  close(): void {
    closeSync(this.#file);
  }
}
