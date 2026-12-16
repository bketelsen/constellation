// What an agent wrote and did in one task, from the events of the stream task/<id>.

export type Item =
  | { kind: "turn"; key: number; at: string }
  | { kind: "text"; key: number; text: string }
  | { kind: "tool"; key: number; name: string; args: string; output: string; status: string; ms?: number };

interface TaskEvent {
  ts: string;
  type: string;
  data: Record<string, unknown>;
}

const text = (value: unknown): string => (typeof value === "string" ? value : "");

/** The arguments of a call in one text. A command is shown as it is. */
function argsText(args: unknown): string {
  if (typeof args === "string") return args;
  const only = args && typeof args === "object" ? Object.entries(args) : [];
  if (only.length === 1 && typeof only[0]![1] === "string") return only[0]![1];
  return args === undefined || args === null ? "" : JSON.stringify(args, null, 1);
}

export class Transcript {
  items: Item[] = [];
  // Ids of messages and calls can come again in another attempt, so each turn starts with none.
  #messages = new Map<string, Item & { kind: "text" }>();
  #calls = new Map<string, Item & { kind: "tool" }>();
  #keys = 0;

  clear(): void {
    this.items = [];
    this.#messages.clear();
    this.#calls.clear();
  }

  #add<T extends Item>(item: T): T {
    this.items.push(item);
    return item;
  }

  #message(id: string): Item & { kind: "text" } {
    let item = this.#messages.get(id);
    if (!item) this.#messages.set(id, (item = this.#add({ kind: "text", key: ++this.#keys, text: "" })));
    return item;
  }

  apply(event: TaskEvent): void {
    const { data } = event;
    const call = this.#calls.get(text(data.callId));
    switch (event.type) {
      case "turn.started":
        this.#messages.clear();
        this.#calls.clear();
        this.#add({ kind: "turn", key: ++this.#keys, at: event.ts });
        break;
      case "text.delta":
        this.#message(text(data.messageId)).text += text(data.delta);
        break;
      case "message.completed":
        // An agent that only makes calls writes nothing.
        if (data.text || this.#messages.has(text(data.messageId))) this.#message(text(data.messageId)).text = text(data.text);
        break;
      case "tool.started":
        this.#calls.set(text(data.callId), this.#add({ kind: "tool", key: ++this.#keys, name: text(data.name), args: argsText(data.args), output: "", status: "" }));
        break;
      case "tool.output": // all output so far
        if (call) call.output = text(data.chunk);
        break;
      case "tool.finished":
        if (call) {
          call.output = text(data.summary) || call.output;
          call.status = text(data.status);
          call.ms = typeof data.durationMs === "number" ? data.durationMs : undefined;
        }
        break;
    }
  }
}
