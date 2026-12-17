// The session of Claude, behind what the rest of the service needs of it, so that tests can play one.
import { getSessionInfo, query, type Query, type Options, type SDKMessage, type SDKUserMessage } from "@anthropic-ai/claude-agent-sdk";
import type { Tap } from "@constellation/schema/api";
import { type Hub, now, server } from "./hub.ts";

export interface Agent extends AsyncIterable<SDKMessage> {
  /** Says something to it. While it works, it reads that after the tool that runs. */
  say(text: string, id: string): void;
  /** Ends what it does now. The session goes on. */
  interrupt(): Promise<unknown>;
  model(name: string): Promise<void>;
  close(): void;
}

export interface Start {
  /** The conversation, which is also the id of the session. */
  id: string;
  model: string;
}

export interface Settings {
  /** Where it works. Its CLAUDE.md and its memory are there. */
  folder: string;
  /** The program of Claude Code. Without it, the SDK uses its own. */
  claude?: string;
  /** What it has to know about its job, after the prompt of Claude Code. */
  job: string;
  /** The Hub that it operates. Without it, it only talks. */
  hub?: Hub;
  /** Hears of what a conversation has asked the owner to tap. */
  asked?: (conversation: string, tap: Tap) => void;
  /** What its programs get beside the environment of the service. */
  env?: Record<string, string>;
  log(line: string): void;
}

/** Options of a session: all tools, and nobody is asked. What it can reach is set by its user on the machine (ADR-0035). */
export function options(start: Start, known: boolean, settings: Settings): Options {
  const { hub } = settings;
  return {
    ...(known ? { resume: start.id } : { sessionId: start.id }),
    model: start.model,
    cwd: settings.folder,
    ...(settings.env ? { env: { ...process.env, ...settings.env } } : {}),
    ...(settings.claude ? { pathToClaudeCodeExecutable: settings.claude } : {}),
    ...(hub
      ? {
          mcpServers: { constellation: server(hub, () => new Date(), (tap) => settings.asked?.(start.id, tap)) },
          hooks: { UserPromptSubmit: [{ hooks: [async () => ({ hookSpecificOutput: { hookEventName: "UserPromptSubmit" as const, additionalContext: await now(hub, () => new Date()) } })] }] },
        }
      : {}),
    systemPrompt: { type: "preset", preset: "claude_code", append: settings.job },
    settingSources: ["user", "project"],
    includePartialMessages: true,
    permissionMode: "bypassPermissions",
    allowDangerouslySkipPermissions: true,
    // Nobody sits at its terminal to answer these.
    disallowedTools: ["AskUserQuestion", "EnterPlanMode", "ExitPlanMode"],
    stderr: (text) => settings.log(text.trimEnd()),
  };
}

export function claude(start: Start, settings: Settings): Agent {
  const waiting: SDKUserMessage[] = [];
  let wake = () => {};
  let closed = false;
  async function* said(): AsyncGenerator<SDKUserMessage> {
    while (!closed) {
      const next = waiting.shift();
      if (next) yield next;
      else await new Promise<void>((done) => (wake = done));
    }
  }
  // Claude has the session when a message got to it, whatever came of that.
  const opened: Promise<Query> = getSessionInfo(start.id).then((known) => query({ prompt: said(), options: options(start, known !== undefined, settings) }));
  return {
    async *[Symbol.asyncIterator]() {
      const session = await opened;
      if (!closed) yield* session;
    },
    say(text, id) {
      waiting.push({ type: "user", message: { role: "user", content: text }, parent_tool_use_id: null, uuid: id as SDKUserMessage["uuid"] });
      wake();
    },
    interrupt: async () => (await opened).interrupt(),
    model: async (name) => (await opened).setModel(name),
    close() {
      closed = true;
      wake();
      opened.then((session) => session.close()).catch(() => {}); // who reads it hears of the error
    },
  };
}
