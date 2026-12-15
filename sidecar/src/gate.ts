// The tool gate: a pi extension that asks the runner for a verdict before each
// tool call runs, and reports each call that ran. It fails closed: an error, a
// timeout, a lost connection or an answer that is not a valid verdict blocks
// the call.
import { type ToolCall, validateToolArguments } from "@earendil-works/pi-ai";
import type { ExtensionAPI, ExtensionFactory, ToolCallEvent } from "@earendil-works/pi-coding-agent";
import { sendable } from "./args.ts";
import { messageOf, type RpcPeer } from "./rpc.ts";
import { clip, textOf } from "./text.ts";

const maxOutputChars = 4_000;

export interface GateOptions {
  timeoutMs: number;
  /** Runs when the gate blocks a call, before pi reports the call's end. */
  onBlocked: (callId: string) => void;
}

export function gateExtension(rpc: Pick<RpcPeer, "toolBefore" | "notify">, options: GateOptions): ExtensionFactory {
  return (pi) => {
    pi.on("tool_call", async (event) => {
      // The runner cannot decide about arguments that it cannot read. This is
      // an error in the call, as when pi refuses arguments, and not a denial.
      const { problem } = sendable(event.input);
      if (problem !== undefined) return { block: true, reason: `Invalid arguments for ${event.toolName}: ${problem}` };
      const reason = await decide(rpc, pi, event, options.timeoutMs);
      if (reason === undefined) return undefined;
      options.onBlocked(event.toolCallId);
      return { block: true, reason };
    });

    // pi runs this hook only for calls that ran.
    pi.on("tool_result", (event) => {
      rpc.notify("tool.after", {
        callId: event.toolCallId,
        name: event.toolName,
        isError: event.isError,
        output: clip(textOf(event.content), maxOutputChars),
      });
    });
  };
}

/** Returns why the call must not run, or undefined to run it with event.input. */
async function decide(
  rpc: Pick<RpcPeer, "toolBefore">,
  pi: Pick<ExtensionAPI, "getAllTools">,
  event: ToolCallEvent,
  timeoutMs: number,
): Promise<string | undefined> {
  try {
    const verdict = await rpc.toolBefore(
      { callId: event.toolCallId, name: event.toolName, args: event.input, ...(event.parentToolCallId ? { parentCallId: event.parentToolCallId } : {}) },
      timeoutMs,
    );
    switch (verdict.verdict) {
      case "allow":
        return undefined;
      case "deny":
        return verdict.reason ?? "Denied by the runner";
      case "modify": {
        // pi validates the model's args before this hook and nothing after it,
        // so the replacement gets the same validation here.
        const args = validateArgs(pi, event, verdict.args!);
        const input = event.input as Record<string, unknown>;
        for (const key of Object.keys(input)) delete input[key];
        Object.assign(input, args);
        return undefined;
      }
    }
  } catch (err) {
    return `Blocked by the runner: ${messageOf(err)}`;
  }
}

/** Validates complete replacement args as pi validates the model's, and returns them coerced. */
function validateArgs(pi: Pick<ExtensionAPI, "getAllTools">, event: ToolCallEvent, args: Record<string, unknown>): Record<string, unknown> {
  const tool = pi.getAllTools().find((t) => t.name === event.toolName);
  if (!tool?.parameters) throw new Error(`modified args for ${event.toolName} cannot be validated: its schema is unknown`);
  try {
    return validateToolArguments(
      { name: tool.name, description: tool.description, parameters: tool.parameters },
      { type: "toolCall", id: event.toolCallId, name: event.toolName, arguments: args as ToolCall["arguments"] },
    );
  } catch (err) {
    // pi's message is a heading, one "  - path: problem" line each, and the args.
    const problems = messageOf(err).split("\n").filter((line) => line.startsWith("  - ")).map((line) => line.slice(4));
    throw new Error(`modified args failed the ${event.toolName} schema (${problems.join("; ") || messageOf(err)})`);
  }
}
