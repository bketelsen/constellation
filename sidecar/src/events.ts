// Turns pi's session events into event bodies of schema/events.schema.json.
// The runner stamps id, seq and stream.
import { randomUUID } from "node:crypto";
import type { AgentSessionEvent } from "@earendil-works/pi-coding-agent";
import type * as events from "@constellation/schema/events";
import { sendable } from "./args.ts";
import { clip, textOf } from "./text.ts";

const maxArgChars = 2_000;
const maxSummaryChars = 200;

export class EventMapper {
  #messageId: string = randomUUID();
  #turnStart = 0;
  #usage = emptyUsage();
  #blocked = new Set<string>();
  readonly #emit: (body: events.Body) => void;
  readonly #owner: events.TurnStarted;

  constructor(owner: events.TurnStarted, emit: (body: events.Body) => void) {
    this.#owner = owner;
    this.#emit = emit;
  }

  /** The gate blocked this call, so its tool.finished says denied, not error. */
  markBlocked(callId: string): void {
    this.#blocked.add(callId);
  }

  /** A turn is one prompt until pi settles; pi's own turn is one model request. */
  startTurn(): void {
    this.#turnStart = performance.now();
    this.#usage = emptyUsage();
    this.#blocked.clear();
    this.#send("turn.started", this.#owner);
  }

  finishTurn(aborted: boolean): void {
    this.#send("turn.finished", { usage: this.#usage, durationMs: count(performance.now() - this.#turnStart), aborted });
  }

  map(event: AgentSessionEvent): void {
    switch (event.type) {
      case "message_start":
        if (event.message.role === "assistant") this.#messageId = randomUUID();
        return;
      case "message_update": {
        const update = event.assistantMessageEvent;
        if (update.type === "text_delta") this.#send("text.delta", { messageId: this.#messageId, delta: update.delta });
        if (update.type === "thinking_delta") this.#send("thinking.delta", { messageId: this.#messageId, delta: update.delta });
        return;
      }
      case "message_end": {
        if (event.message.role !== "assistant") return;
        const { usage, content, stopReason } = event.message;
        for (const key of ["input", "output", "cacheRead", "cacheWrite", "totalTokens"] as const) this.#usage[key] += count(usage[key]);
        this.#usage.cost += Number.isFinite(usage.cost.total) ? Math.max(0, usage.cost.total) : 0;
        const text = textOf(content.filter((block) => block.type === "text"));
        if (text) this.#send("message.completed", { messageId: this.#messageId, text, stopReason });
        return;
      }
      // pi reports the start before the gate decides, so this means requested.
      case "tool_execution_start":
        this.#send("tool.started", { callId: event.toolCallId, name: event.toolName || "unknown", args: clipArgs(event.args) });
        return;
      case "tool_execution_update":
        this.#send("tool.output", { callId: event.toolCallId, chunk: clip(textOf(event.partialResult?.content), maxArgChars) });
        return;
      case "tool_execution_end":
        this.#send("tool.finished", {
          callId: event.toolCallId,
          status: this.#blocked.delete(event.toolCallId) ? "denied" : event.isError ? "error" : "ok",
          summary: clip(textOf(event.result?.content), maxSummaryChars),
          durationMs: count(event.durationMs), // absent when the call did not run
        });
        return;
    }
  }

  #send(type: events.EventType, data: events.Body["data"]): void {
    this.#emit({ ts: new Date().toISOString(), type, data } as events.Body);
  }
}

function emptyUsage() {
  return { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, totalTokens: 0, cost: 0 };
}

/** The contract's counts are non-negative integers; a provider may leave one out. */
function count(n: number | undefined): number {
  return Number.isFinite(n) ? Math.max(0, Math.round(n!)) : 0;
}

function clipArgs(args: unknown): events.ToolStarted["args"] {
  const { copy = null } = sendable(args);
  const text = JSON.stringify(copy);
  return text.length <= maxArgChars ? (copy as events.ToolStarted["args"]) : { _clipped: clip(text, maxArgChars) };
}
