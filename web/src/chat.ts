// A conversation with the chief as the page shows it, made from its events. It has no browser in it.
import type { ChatDraft, ChatEvent } from "@constellation/schema/api";

export interface Call {
  id: string;
  name: string;
  input: string;
  /** Absent while it runs. */
  result?: { text: string; failed: boolean; cut: boolean };
}

export type Item =
  | { kind: "message"; key: number; id: string; text: string; at: string }
  | { kind: "text"; key: number; text: string }
  | { kind: "note"; key: number; text: string }
  | { kind: "calls"; key: number; calls: Call[] }
  | { kind: "end"; key: number; outcome: "stopped" | "failed" | "interrupted"; text: string };

export class Conversation {
  items: Item[] = [];
  /** What it writes now. */
  draft = "";
  works = false;
  /** The id of the last event, to go on after it. */
  last = "";
  /** The messages that the service has. */
  readonly messages = new Set<string>();

  apply(event: ChatEvent): void {
    if (event.seq <= Number(this.last)) return;
    this.last = String(event.seq);
    this.works = event.kind !== "turn" || (event.more ?? false);
    if (event.kind !== "message") this.draft = "";
    const key = event.seq;
    const text = event.text ?? "";
    switch (event.kind) {
      case "message":
        this.messages.add(event.id ?? "");
        this.items.push({ kind: "message", key, id: event.id ?? "", text, at: event.at });
        break;
      case "note":
        this.items.push({ kind: "note", key, text });
        break;
      case "text":
        this.items.push({ kind: "text", key, text });
        break;
      case "tool": {
        const call: Call = { id: event.id ?? "", name: event.name ?? "", input: text };
        const before = this.items.at(-1);
        if (before?.kind === "calls") before.calls.push(call);
        else this.items.push({ kind: "calls", key, calls: [call] });
        break;
      }
      case "result": {
        const call = this.items.flatMap((i) => (i.kind === "calls" ? i.calls : [])).findLast((c) => c.id === event.id);
        if (call) call.result = { text, failed: event.failed ?? false, cut: event.cut ?? false };
        break;
      }
      case "turn":
        if (event.outcome && event.outcome !== "done") this.items.push({ kind: "end", key, outcome: event.outcome, text });
    }
  }

  /** Whether the call with this id can have asked the owner for something. */
  asks(id: string | undefined): boolean {
    return this.items.some((i) => i.kind === "calls" && i.calls.some((c) => c.id === id && /^mcp__constellation__(ask_|save_project)/.test(c.name)));
  }

  write(draft: ChatDraft): void {
    this.draft = this.draft.slice(0, draft.from) + draft.text;
    this.works = true;
  }
}

const said: Record<string, (input: Record<string, unknown>) => unknown> = {
  Bash: (i) => i.description ?? i.command,
  Read: (i) => `Read ${i.file_path}`,
  Write: (i) => `Write ${i.file_path}`,
  Edit: (i) => `Change ${i.file_path}`,
  Glob: (i) => `Look for files ${i.pattern}`,
  Grep: (i) => `Search for ${i.pattern}`,
  WebFetch: (i) => `Open ${i.url}`,
  WebSearch: (i) => `Search the web for ${i.query}`,
  Agent: (i) => `Give to a helper: ${i.description}`,
};

/** What a call does, in one line. */
export function about(call: Pick<Call, "name" | "input">): string {
  try {
    const line = said[call.name]?.(JSON.parse(call.input) as Record<string, unknown>);
    if (typeof line === "string" && line.trim()) return line.trim().split("\n")[0]!;
  } catch {
    // A long input was cut. Its name has to do.
  }
  return call.name.replace(/^mcp__(\w+?)__/, "$1: ").replaceAll("_", " ");
}

/** The input of a call for who opens it: a command as it is, and all else as its fields. */
export function shown(call: Pick<Call, "name" | "input">): string {
  try {
    const input = JSON.parse(call.input) as Record<string, unknown>;
    if (call.name === "Bash" && typeof input.command === "string") return input.command;
    return Object.entries(input).map(([name, value]) => `${name}: ${typeof value === "string" ? value : JSON.stringify(value)}`).join("\n");
  } catch {
    return call.input;
  }
}

const uuid = "[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}";
/** The conversation that the address names, "" for the newest, and undefined on another page. */
export function chatIn(hash: string): string | undefined {
  return new RegExp(`^#chat(?:/(${uuid}))?$`).exec(hash)?.slice(1).map((id) => id ?? "")[0];
}
