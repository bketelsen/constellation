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
  /** How the connection is: a number is the status that the Hub refused with. */
  connection: "connecting" | "open" | "down" | number = "connecting";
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

  state(state: LogFeed["connection"]): void {
    if (state === this.connection) return;
    this.connection = state;
    this.#changed();
  }

  reset(): void {
    this.lines = [];
    this.#changed();
  }
}

export const logsPath = `/v1/logs?last=${first}`;

/** What the page says about the connection. */
export function connectionText(connection: LogFeed["connection"]): string {
  if (connection === 401) return "The Hub refused the stream: this browser is not paired, or its session ended. Pair it again with a link from the Hub, then reload.";
  if (typeof connection === "number") return `The Hub refused the stream (status ${connection}). Trying again.`;
  if (connection === "down") return "Disconnected from the Hub. Trying again; the lines shown may be old.";
  if (connection === "connecting") return "Connecting to the Hub.";
  return "Streaming, newest line first.";
}
