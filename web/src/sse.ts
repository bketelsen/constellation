// Reads an event stream of the Hub to its end, over all the connections that takes. EventSource
// shows no comments, so with it a page could not tell a quiet stream from a dead one.

export interface Message {
  id: string;
  event: string;
  data: string;
}

/** Cuts the text of a stream into its messages. A comment is a message without data. */
export class Parser {
  #rest = "";

  feed(text: string): Message[] {
    const blocks = (this.#rest + text).split("\n\n");
    this.#rest = blocks.pop()!;
    return blocks.map((block) => {
      const message = { id: "", event: "", data: "" };
      for (const line of block.split("\n")) {
        const [, field, value] = /^(id|event|data): ?(.*)$/.exec(line) ?? [];
        if (field) message[field as keyof Message] = value!;
      }
      return message;
    });
  }
}

/** The Hub sends at least a comment every 15 seconds. After this time without one it is gone. */
export const silence = 45_000;
/** The time between two connections. */
export const pause = 2_000;
/** The same after the Hub refused one. It can be for a moment, such as while its node on the tailnet starts. */
export const refused = 30_000;

export interface Deps {
  fetch(path: string, init: RequestInit): Promise<Response>;
  setTimer(f: () => void, ms: number): unknown;
  clearTimer(timer: unknown): void;
}

export interface Reader {
  /** The last event that the reader has, to go on after it. */
  last: string;
  /** An event that the reader throws at comes again. */
  event(data: string, id: string): void;
  /** A message without an id, which is not kept and does not come again. */
  passing?(event: string, data: string): void;
  /** The Hub does not know the last event any more and sends all from the first one. */
  reset(): void;
  /** Optional: how the connection is. A number is the status that the Hub refused with. */
  state?(state: "open" | "down" | number): void;
}

/** Reads until signal ends it. */
export async function follow(path: string, reader: Reader, signal: AbortSignal, deps: Deps): Promise<void> {
  while (!signal.aborted) {
    let wait = pause;
    const connection = new AbortController();
    const end = () => connection.abort();
    signal.addEventListener("abort", end);
    let timer = deps.setTimer(end, silence);
    try {
      const headers: Record<string, string> = reader.last ? { "Last-Event-ID": reader.last } : {};
      const response = await deps.fetch(path, { headers, cache: "no-store", signal: connection.signal });
      if (response.status >= 400 && response.status < 500) wait = refused;
      if (!response.ok) reader.state?.(response.status);
      if (response.ok && response.body) {
        reader.state?.("open");
        const parser = new Parser();
        const decoder = new TextDecoder();
        for (const body = response.body.getReader(); ; ) {
          const { done, value } = await body.read();
          if (done || connection.signal.aborted) break;
          deps.clearTimer(timer);
          timer = deps.setTimer(end, silence);
          for (const message of parser.feed(decoder.decode(value, { stream: true }))) {
            if (signal.aborted) return;
            if (message.event === "reset") {
              reader.reset();
              reader.last = "";
            } else if (message.data && !message.id) {
              reader.passing?.(message.event, message.data);
            } else if (message.data) {
              reader.event(message.data, message.id);
              reader.last = message.id;
            }
          }
        }
      }
      if (response.ok && !signal.aborted) reader.state?.("down");
    } catch {
      // The connection is gone: the next one goes on after the last event.
      if (!signal.aborted) reader.state?.("down");
    } finally {
      deps.clearTimer(timer);
      signal.removeEventListener("abort", end);
      connection.abort();
    }
    if (signal.aborted) return;
    await new Promise<void>((done) => {
      const go = () => {
        deps.clearTimer(timer);
        signal.removeEventListener("abort", go);
        done();
      };
      const timer = deps.setTimer(go, wait);
      signal.addEventListener("abort", go);
    });
  }
}
