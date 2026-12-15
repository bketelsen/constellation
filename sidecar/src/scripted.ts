// The scripted model: pi-ai's faux provider, driven by the steps in the
// initialize request. Tests use it; it needs no network and no credentials.
import { type AssistantMessage, type Context, type FauxResponseStep, fauxAssistantMessage, fauxProvider, fauxText, fauxToolCall } from "@earendil-works/pi-ai";
import { textOf } from "./text.ts";

/**
 * One step per model request:
 * - { text }: a plain answer.
 * - { toolCalls: [{ name, args }], text? }: tool calls, after optional text.
 * - { reflect: true }: an answer that quotes the tool results of the last
 *   request, which shows what the model saw.
 */
interface Step {
  text?: string;
  toolCalls?: { name: string; args: Parameters<typeof fauxToolCall>[1] }[];
  reflect?: boolean;
}

export function scriptedModel(script: Step[]) {
  const faux = fauxProvider({
    provider: "scripted",
    models: [{ id: "scripted-1", name: "Scripted test model", input: ["text"], contextWindow: 200_000, maxTokens: 8_000 }],
    tokenSize: { min: 3, max: 6 },
  });
  faux.setResponses(script.map(response));
  return faux;
}

function response(step: Step): FauxResponseStep {
  if (step.reflect) return reflect;
  if (!step.toolCalls) return fauxAssistantMessage(step.text ?? "");
  const calls = step.toolCalls.map((call) => fauxToolCall(call.name, call.args));
  return fauxAssistantMessage([...(step.text ? [fauxText(step.text)] : []), ...calls], { stopReason: "toolUse" });
}

function reflect({ messages }: Pick<Context, "messages">): AssistantMessage {
  const results = messages.slice(messages.findLastIndex((m) => m.role === "assistant") + 1).filter((m) => m.role === "toolResult");
  const lines = results.map((r) => `- ${r.toolName} ${r.isError ? "ERROR" : "ok"}: ${textOf(r.content).split("\n")[0]}`);
  return fauxAssistantMessage(`I saw ${results.length} tool results:\n${lines.join("\n")}`);
}
