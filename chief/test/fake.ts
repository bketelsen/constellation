// A session that says what the test says.
import type { SDKMessage } from "@anthropic-ai/claude-agent-sdk";
import type { Agent, Start } from "../src/agent.ts";

export class Fake implements Agent {
  readonly said: { text: string; id: string }[] = [];
  readonly start: Start;
  interrupts = 0;
  closed = false;
  named: string | undefined;
  /** What an interrupt does. */
  onInterrupt: () => Promise<unknown> = async () => {};
  readonly #waiting: (SDKMessage | Error | undefined)[] = [];
  #wake = () => {};

  constructor(start: Start) {
    this.start = start;
  }

  async *[Symbol.asyncIterator](): AsyncGenerator<SDKMessage> {
    for (;;) {
      while (this.#waiting.length === 0) await new Promise<void>((done) => (this.#wake = done));
      const next = this.#waiting.shift();
      if (next === undefined) return;
      if (next instanceof Error) throw next;
      yield next;
    }
  }

  /** Its next message, undefined for its end. It returns when the service has read it. */
  async send(message: object | undefined): Promise<void> {
    this.#waiting.push(message as SDKMessage | Error | undefined);
    this.#wake();
    await new Promise((done) => setImmediate(done));
  }

  text = (text: string) => this.send({ type: "assistant", parent_tool_use_id: null, message: { content: [{ type: "text", text }] } });
  words = (text: string) => this.send({ type: "stream_event", parent_tool_use_id: null, event: { type: "content_block_delta", index: 0, delta: { type: "text_delta", text } } });
  tool = (id: string, name: string, input: object) => this.send({ type: "assistant", parent_tool_use_id: null, message: { content: [{ type: "tool_use", id, name, input }] } });
  returns = (id: string, content: unknown, is_error = false) => this.send({ type: "user", parent_tool_use_id: null, message: { role: "user", content: [{ type: "tool_result", tool_use_id: id, content, is_error }] } });
  result = (more: object = {}) => this.send({ type: "result", subtype: "success", is_error: false, result: "", ...more });

  say(text: string, id: string): void {
    this.said.push({ text, id });
  }
  interrupt(): Promise<unknown> {
    this.interrupts++;
    return this.onInterrupt();
  }
  async model(name: string): Promise<void> {
    this.named = name;
  }
  close(): void {
    this.closed = true;
  }
}
