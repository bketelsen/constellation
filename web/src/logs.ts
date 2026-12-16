// The lines of hubd's log that a page shows, from the stream of GET /v1/logs.
import type { Reader } from "./sse.ts";

/** The lines that the page asks for when it starts. */
export const first = 100;
/** The most lines that the page keeps. */
export const most = 1000;

export interface LogLine {
  id: string;
  text: string;
}

/** Takes the lines of the stream, which come oldest first, and keeps the newest ones, newest first. */
export class LogFeed implements Reader {
  last = "";
  lines: LogLine[] = [];
  readonly #changed: () => void;

  constructor(changed: () => void) {
    this.#changed = changed;
  }

  event(data: string, id: string): void {
    const text: unknown = JSON.parse(data);
    if (typeof text !== "string") return;
    this.lines = [{ id, text }, ...this.lines.slice(0, most - 1)];
    this.#changed();
  }

  reset(): void {
    this.lines = [];
    this.#changed();
  }
}

export const logsPath = `/v1/logs?last=${first}`;
