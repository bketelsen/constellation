// The result of a task in a fixed form: a tool whose parameters are the JSON Schema of the
// result, and a hook that does not let the session end before a valid call of it.
import type { AgentToolResult, ExtensionFactory } from "@earendil-works/pi-coding-agent";
import { checker } from "@constellation/schema/wire";
import { clip, textOf } from "./text.ts";

/** The runner knows this name too: session.ResultTool. */
export const resultTool = "submit_result";

/** How often a prompt asks the model again, after a message with a refused call or a turn without one. */
const maxReminders = 5;
const maxProblemChars = 1_000;

export const resultPrompt = `End your work with a call of the tool ${resultTool}, alone in its message, as soon as the work is done. Nobody reads a result that you write as text. When the call is refused, correct it and call the tool again.`;

export class ResultCollector {
  readonly #schema: object;
  readonly #mismatch: ReturnType<typeof checker>;
  #result: Record<string, unknown> | undefined;
  #misses = 0;
  #problem = "";

  constructor(schema: object) {
    this.#schema = schema;
    this.#mismatch = checker(schema);
  }

  /** Forgets the result of the prompt before. */
  start(): void {
    this.#result = undefined;
    this.#misses = 0;
  }

  /** The arguments of the last call. Throws when the prompt ended without a valid one. */
  take(): Record<string, unknown> {
    if (this.#result) return this.#result;
    if (this.#misses > maxReminders) throw new Error(`the model gave no valid result, after ${maxReminders} reminders: ${this.#problem}`);
    throw new Error(`the session ended before the model called ${resultTool}`);
  }

  #miss(problem: string): void {
    this.#misses++;
    this.#problem = problem;
  }

  extension(): ExtensionFactory {
    return (pi) => {
      pi.registerTool({
        name: resultTool,
        label: "Submit result",
        description: "Hands over the result of your work and ends the session. Call it once, when all of the work is done, and with no other tool call beside it.",
        parameters: this.#schema,
        // pi fits arguments to the schema before it checks them: false becomes the text
        // "false", which as "blocked" would end a step with a question that nobody asked.
        prepareArguments: (args) => {
          const problem = this.#mismatch(args);
          if (problem !== undefined) throw new Error(`These arguments do not have the form that is asked for: ${problem}`);
          return args as object;
        },
        // The calls before it in the same message have ended when it runs.
        executionMode: "sequential",
        execute: async (_callId, args): Promise<AgentToolResult<unknown>> => ({ content: [{ type: "text", text: "The result is handed over." }], details: args, terminate: true }),
      });

      // Here and not in execute, because pi and the gate can refuse a call before it runs.
      pi.on("turn_end", (event, ctx) => {
        const call = event.toolResults.findLast((result) => result.toolName === resultTool);
        if (!call) return;
        // After a refused correction, the result before it is not what the model means.
        this.#result = call.isError ? undefined : (call.details as Record<string, unknown>);
        if (call.isError) this.#miss(`it called ${resultTool} wrongly: ${clip(textOf(call.content), maxProblemChars)}`);
        if (this.#misses > maxReminders) ctx.abort();
      });

      pi.on("agent_before_settle", (event) => {
        // A model that failed is not asked again: the prompt fails with its error.
        if (this.#result || event.outcome !== "completed") return undefined;
        this.#miss(`it ended its turn without a call of ${resultTool}`);
        if (this.#misses > maxReminders) return undefined;
        return {
          entries: [
            ...event.entries,
            {
              type: "custom_message",
              customType: "constellation-result",
              content: `You have ended your turn without a valid call of the tool ${resultTool}, so nobody has your result. A result in text does not count. Finish the work if something is left, and then call ${resultTool}.`,
              display: false,
            },
          ],
          continue: true,
        };
      });
    };
  }
}
