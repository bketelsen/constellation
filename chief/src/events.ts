// What the messages of the Agent SDK mean for a conversation.
import type { SDKMessage } from "@anthropic-ai/claude-agent-sdk";
import type { ChatLimit } from "@constellation/schema/api";
import type { Entry } from "./journal.ts";

/** What stays of one message. The work of its own helpers is not shown, only what they return. */
export function entries(message: SDKMessage): Entry[] {
  if ((message.type !== "assistant" && message.type !== "user") || message.parent_tool_use_id !== null) return [];
  const content = message.message.content;
  if (typeof content === "string") return [];
  const all: Entry[] = [];
  for (const block of content) {
    if (message.type === "assistant" && block.type === "text" && block.text.trim() !== "") all.push({ kind: "text", text: block.text });
    if (block.type === "tool_use") all.push({ kind: "tool", id: block.id, name: block.name, text: JSON.stringify(block.input) });
    if (block.type === "tool_result") {
      const parts = typeof block.content === "string" ? [block.content] : (block.content ?? []).map((part) => (part.type === "text" ? part.text : `(${part.type})`));
      all.push({ kind: "result", id: block.tool_use_id, text: parts.join("\n"), ...(block.is_error ? { failed: true } : {}) });
    }
  }
  return all;
}

/** Whether Claude did not take the sign-in. */
export const signedOut = (message: SDKMessage) => message.type === "assistant" && (message.error === "authentication_failed" || message.error === "oauth_org_not_allowed");

/** The words that were written since the last message, in the answer itself. */
export function written(message: SDKMessage): string {
  if (message.type !== "stream_event" || message.parent_tool_use_id !== null) return "";
  const { event } = message;
  return event.type === "content_block_delta" && event.delta.type === "text_delta" ? event.delta.text : "";
}

export function limit(message: SDKMessage): ChatLimit | undefined {
  if (message.type !== "rate_limit_event") return undefined;
  const { status, utilization, resetsAt } = message.rate_limit_info;
  return {
    status: status === "allowed" ? "allowed" : status === "rejected" ? "reached" : "warning",
    ...(utilization === undefined ? {} : { used: utilization }),
    ...(resetsAt === undefined ? {} : { until: new Date(resetsAt * 1000).toISOString() }),
  };
}
