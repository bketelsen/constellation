// The sidecar's one pi session and the runner's requests on it.
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { type AssistantMessage, InMemoryCredentialStore } from "@earendil-works/pi-ai";
import {
  type AgentSession,
  createAgentSession,
  DefaultResourceLoader,
  ModelRuntime,
  SessionManager,
  SettingsManager,
  VERSION,
} from "@earendil-works/pi-coding-agent";
import type * as wire from "@constellation/schema/sidecar";
import { EventMapper } from "./events.ts";
import { gateExtension } from "./gate.ts";
import { errorCode, type Handlers, RpcError, type RpcPeer } from "./rpc.ts";
import { scriptedModel } from "./scripted.ts";
import { textOf } from "./text.ts";

// The bundler sets this: pi reads its version from its package.json, which a
// bundle does not have.
declare const __PI_VERSION__: string | undefined;

const defaultTools = ["read", "bash", "edit", "write"];
const defaultGateTimeoutMs = 30_000;

export class Session implements Pick<Handlers, "initialize" | "prompt"> {
  readonly #rpc: RpcPeer;
  #starting = false;
  #busy = false;
  #pi: AgentSession | undefined;
  #events: EventMapper | undefined;
  #agentDir: string | undefined;
  #answer: AssistantMessage | undefined;

  constructor(rpc: RpcPeer) {
    this.#rpc = rpc;
  }

  async initialize(params: wire.InitializeParams): Promise<wire.InitializeResult> {
    if (this.#starting) throw new RpcError(errorCode.invalidRequest, "already initialized");
    this.#starting = true;
    const tools = params.tools ?? defaultTools;
    const events = new EventMapper({ agentId: params.agentId, taskId: params.taskId }, (body) => this.#rpc.notify("event", body));

    // An empty directory instead of pi's own: the host's pi settings,
    // extensions and skills must not change what an agent does.
    const agentDir = (this.#agentDir = mkdtempSync(join(tmpdir(), "constellation-pi-")));
    const settingsManager = SettingsManager.inMemory({ compaction: { enabled: false }, retry: { enabled: false } });
    const { modelRuntime, model } = await chooseModel(params.model);
    const resourceLoader = new DefaultResourceLoader({
      cwd: params.cwd,
      agentDir,
      settingsManager,
      noExtensions: true, // none from disk; extensionFactories still load
      noSkills: true,
      noPromptTemplates: true,
      noThemes: true,
      noContextFiles: true,
      systemPrompt: "You are a coding agent. A Constellation runner checks each of your tool calls before it runs.",
      extensionFactories: [
        {
          name: "constellation-gate",
          factory: gateExtension(this.#rpc, {
            timeoutMs: params.gateTimeoutMs ?? defaultGateTimeoutMs,
            onBlocked: (callId) => events.markBlocked(callId),
          }),
        },
      ],
    });
    await resourceLoader.reload();
    const { session, extensionsResult } = await createAgentSession({
      cwd: params.cwd,
      agentDir,
      model,
      thinkingLevel: "off",
      modelRuntime,
      resourceLoader,
      settingsManager,
      sessionManager: SessionManager.inMemory(params.cwd),
      tools,
    });
    // pi goes on without an extension that fails to load, so a session without
    // the gate must not start.
    if (extensionsResult.extensions.length !== 1 || extensionsResult.errors.length > 0) {
      session.dispose();
      throw new Error(`the tool gate did not load: ${extensionsResult.errors.map((e) => e.error).join("; ")}`);
    }
    const active = session.getActiveToolNames();
    const unknown = tools.filter((name) => !active.includes(name));
    if (unknown.length > 0) {
      session.dispose();
      throw new RpcError(errorCode.invalidParams, `unknown tools: ${unknown.join(", ")}`);
    }

    session.subscribe((event) => {
      if (params.traceRaw) {
        const sub = event.type === "message_update" ? event.assistantMessageEvent.type : "message" in event ? event.message.role : undefined;
        this.#rpc.notify("pi.event", { type: event.type, ...(sub ? { sub } : {}) });
      }
      if (event.type === "message_end" && event.message.role === "assistant") this.#answer = event.message;
      events.map(event);
      if (event.type === "agent_settled") events.finishTurn(event.aborted);
    });
    this.#events = events;
    this.#pi = session;
    return {
      protocolVersion: 1,
      piVersion: typeof __PI_VERSION__ === "string" ? __PI_VERSION__ : VERSION,
      piReportedVersion: VERSION,
      node: process.version,
      model: `${model.provider}/${model.id}`,
      tools: active,
    };
  }

  async prompt({ text }: wire.PromptParams): Promise<wire.PromptResult> {
    if (!this.#pi || !this.#events) throw new RpcError(errorCode.invalidRequest, "not initialized");
    if (this.#busy) throw new RpcError(errorCode.promptBusy, "a prompt is already running");
    this.#busy = true;
    this.#answer = undefined;
    try {
      this.#events.startTurn();
      let settled = false;
      const unsubscribe = this.#pi.subscribe((event) => (settled ||= event.type === "agent_settled"));
      try {
        // The text is a prompt as it is, also when it starts with a slash.
        await this.#pi.prompt(text, { expandPromptTemplates: false });
      } finally {
        unsubscribe();
        // pi settles only a run that it started, not one it refused.
        if (!settled) this.#events.finishTurn(false);
      }
    } finally {
      this.#busy = false;
    }
    const answer = this.#answer as AssistantMessage | undefined;
    if (answer?.stopReason === "error") throw new Error(`the model failed: ${answer.errorMessage ?? "no reason given"}`);
    return { text: textOf(answer?.content.filter((block) => block.type === "text")) };
  }

  /** Stops the running turn, with the commands its tools started, and removes pi's directory. */
  dispose(): void {
    this.#pi?.dispose();
    if (this.#agentDir) rmSync(this.#agentDir, { recursive: true, force: true });
  }
}

async function chooseModel(model: wire.Model) {
  if (model.kind === "scripted") {
    const modelRuntime = await ModelRuntime.create({ credentials: new InMemoryCredentialStore(), modelsPath: null, refreshOnCreate: false });
    const faux = scriptedModel(model.script ?? []);
    modelRuntime.registerNativeProvider(faux.provider);
    return { modelRuntime, model: faux.getModel() };
  }
  // pi's own sign-in on this machine.
  const modelRuntime = await ModelRuntime.create();
  const found = modelRuntime.getModel(model.provider!, model.id!);
  if (!found) throw new RpcError(errorCode.invalidParams, `unknown model ${model.provider}/${model.id}`);
  return { modelRuntime, model: found };
}
