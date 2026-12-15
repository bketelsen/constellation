// The sidecar's end of the protocol in schema/sidecar.schema.json:
// newline-delimited JSON-RPC 2.0 with requests in both directions.
import type { Readable } from "node:stream";
import type * as wire from "@constellation/schema/sidecar";
import { matches, mismatch, parseExact } from "@constellation/schema/wire";

/** The requests that the runner may send, each with its params and result. */
export interface Handlers {
  initialize(params: wire.InitializeParams): Promise<wire.InitializeResult>;
  prompt(params: wire.PromptParams): Promise<wire.PromptResult>;
  shutdown(params: wire.EmptyParams): Promise<wire.EmptyParams>;
}

/** The notifications that the sidecar sends. */
interface Notifications {
  event: wire.EventParams;
  "tool.after": wire.ToolAfterParams;
  "pi.event": wire.PiEventParams;
}

/** An error that the runner receives with its own code; any other error becomes -32000. */
export class RpcError extends Error {
  readonly code: wire.ErrorCode;

  constructor(code: wire.ErrorCode, message: string) {
    super(message);
    this.code = code;
  }
}

export const errorCode = {
  parse: -32700,
  invalidRequest: -32600,
  unknownMethod: -32601,
  invalidParams: -32602,
  failed: -32000,
  promptBusy: -32001,
  unsupportedProtocolVersion: -32002,
} as const satisfies Record<string, wire.ErrorCode>;

type Pending = PromiseWithResolvers<unknown>;

export class RpcPeer {
  #nextId = 1;
  #pending = new Map<number | string, Pending>();
  #handlers: Handlers | undefined;
  #closed = false;
  readonly #write: (line: string) => void;

  constructor(write: (line: string) => void) {
    this.#write = write;
  }

  /** Reads messages from input until it ends. Then every open request fails and onClose runs. */
  listen(input: Readable, handlers: Handlers, onClose: () => void): void {
    this.#handlers = handlers;
    let tail: string[] = [];
    input.setEncoding("utf8");
    input.on("data", (chunk: string) => {
      const lines = chunk.split("\n");
      const rest = lines.pop()!;
      if (lines.length > 0) {
        lines[0] = tail.join("") + lines[0];
        tail = [];
      }
      tail.push(rest);
      for (const line of lines) this.#receive(line);
    });
    input.on("close", () => {
      this.#closed = true;
      for (const call of this.#pending.values()) call.reject(new Error("the runner closed the connection"));
      this.#pending.clear();
      onClose();
    });
  }

  notify<M extends keyof Notifications>(method: M, params: Notifications[M]): void {
    this.#send({ jsonrpc: "2.0", method, params } as wire.Message);
  }

  /**
   * Asks the runner for a verdict. Fails when the runner answers with an
   * error or anything but a valid Verdict, closes the connection, or does not
   * answer within timeoutMs.
   */
  async toolBefore(params: wire.ToolBeforeParams, timeoutMs: number): Promise<wire.Verdict> {
    if (this.#closed) throw new Error("the runner closed the connection");
    const id = this.#nextId++;
    const call: Pending = Promise.withResolvers();
    const timer = setTimeout(() => call.reject(new Error(`no answer within ${timeoutMs} ms`)), timeoutMs);
    this.#pending.set(id, call);
    try {
      this.#send({ jsonrpc: "2.0", id, method: "tool.before", params });
      const verdict = await call.promise;
      if (!matches("Verdict", verdict)) throw new Error(`invalid verdict: ${mismatch("Verdict", verdict)}`);
      return verdict;
    } finally {
      clearTimeout(timer);
      this.#pending.delete(id);
    }
  }

  #send(message: wire.Message | wire.Response): void {
    this.#write(`${JSON.stringify(message)}\n`);
  }

  #fail(id: wire.Response["id"], code: wire.ErrorCode, message: string): void {
    this.#send({ jsonrpc: "2.0", id, error: { code, message } });
  }

  #receive(line: string): void {
    let value: unknown;
    try {
      value = parseExact(line);
    } catch (err) {
      this.#fail(null, errorCode.parse, messageOf(err));
      return;
    }
    const fields = (typeof value === "object" && value !== null ? value : {}) as Record<string, unknown>;
    if (!("method" in fields) && ("result" in fields || "error" in fields)) this.#answer(value, fields.id);
    else void this.#serve(value, fields);
  }

  // An answer that matches no open request came after its timeout: that call is
  // already blocked, so the answer has no effect.
  #answer(value: unknown, id: unknown): void {
    const call = this.#pending.get(id as number | string);
    if (!matches("Response", value)) {
      const reason = `invalid response: ${mismatch("Response", value)}`;
      process.stderr.write(`${reason}\n`);
      call?.reject(new Error(reason));
    } else if (value.error) {
      call?.reject(new Error(value.error.message));
    } else {
      call?.resolve(value.result);
    }
  }

  async #serve(value: unknown, fields: Record<string, unknown>): Promise<void> {
    const { id, method, params } = fields;
    // The runner sends no notifications in protocol 1.
    if (typeof id !== "string" && !Number.isSafeInteger(id)) {
      this.#fail(null, errorCode.invalidRequest, "a request needs an id that is a string or an integer");
      return;
    }
    const replyTo = id as number | string;
    if (fields.jsonrpc !== "2.0" || typeof method !== "string") {
      this.#fail(replyTo, errorCode.invalidRequest, "not a JSON-RPC 2.0 request");
      return;
    }
    if (method !== "initialize" && method !== "prompt" && method !== "shutdown") {
      this.#fail(replyTo, errorCode.unknownMethod, `unknown method ${method}`);
      return;
    }
    if (!matches("Message", value)) {
      const version = (params as Partial<wire.InitializeParams> | null | undefined)?.protocolVersion;
      if (method === "initialize" && Number.isSafeInteger(version) && version !== 1) {
        this.#fail(replyTo, errorCode.unsupportedProtocolVersion, `protocol version ${version} is not supported; this sidecar speaks version 1`);
      } else {
        this.#fail(replyTo, errorCode.invalidParams, mismatch("Message", value) ?? "");
      }
      return;
    }
    try {
      const handler = this.#handlers![method] as (params: unknown) => Promise<unknown>;
      this.#send({ jsonrpc: "2.0", id: replyTo, result: await handler(params) });
    } catch (err) {
      this.#fail(replyTo, err instanceof RpcError ? err.code : errorCode.failed, messageOf(err));
    }
  }
}

export function messageOf(err: unknown): string {
  return err instanceof Error ? err.message : String(err);
}
