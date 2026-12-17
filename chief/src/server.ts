// What the Hub asks, on a local socket. The Hub has checked who asks.
import { createServer, type IncomingMessage, type Server, type ServerResponse } from "node:http";
import type { ChatMessage, ChatModel } from "@constellation/schema/api";
import { parseExact } from "@constellation/schema/json";
import { type Chat, Refused } from "./chat.ts";
import type { SignIn } from "./github.ts";

/** What git and gh of the chief sign in with. The Hub never asks for it. */
export type SignIns = (host: string, path: string) => Promise<SignIn | undefined>;

const largest = 1_000_000;
/** The time between comments on a quiet stream, so that the other side can tell it from a dead one. */
const keepalive = 15_000;

async function body(request: IncomingMessage): Promise<Record<string, unknown>> {
  const parts: Buffer[] = [];
  let size = 0;
  for await (const part of request as AsyncIterable<Buffer>) {
    if ((size += part.length) > largest) throw new SyntaxError("the request is too long");
    parts.push(part);
  }
  const value = parseExact(Buffer.concat(parts).toString("utf8"));
  if (typeof value !== "object" || value === null || Array.isArray(value)) throw new SyntaxError("the request is no object");
  return value as Record<string, unknown>;
}

function only(value: Record<string, unknown>, ...names: string[]): void {
  for (const name of Object.keys(value)) if (!names.includes(name)) throw new SyntaxError(`the request has an unknown ${name}`);
}

function message(value: Record<string, unknown>): ChatMessage {
  only(value, "id", "text");
  const { id, text } = value;
  if (typeof id !== "string" || id === "" || id.length > 64) throw new SyntaxError("the message has no id");
  if (typeof text !== "string" || text.trim() === "") throw new SyntaxError("the message has no words");
  if (text.length > 100_000) throw new SyntaxError("the message is longer than 100,000 characters");
  return { id, text };
}

function model(value: Record<string, unknown>): ChatModel {
  only(value, "model");
  if (typeof value.model !== "string" || !/^[a-z0-9][a-z0-9.-]{0,63}$/.test(value.model)) throw new SyntaxError("this is no name of a model");
  return { model: value.model };
}

function stream(chat: Chat, id: string, request: IncomingMessage, response: ServerResponse): void {
  const after = Number(request.headers["last-event-id"] ?? 0);
  if (!Number.isSafeInteger(after) || after < 0) throw new SyntaxError("this is no id of an event");
  let started = false;
  const send = (text: string) => {
    if (!started) response.writeHead(200, { "Content-Type": "text/event-stream", "Cache-Control": "no-store" });
    started = true;
    // One that does not read is cut off, and comes back for the rest.
    if (!response.write(text) && response.writableLength > 10 * largest) response.destroy();
  };
  const end = chat.read(id, after, {
    event: (event) => send(`id: ${event.seq}\ndata: ${JSON.stringify(event)}\n\n`),
    draft: (draft) => send(`event: draft\ndata: ${JSON.stringify(draft)}\n\n`),
  });
  send(": connected\n\n");
  const timer = setInterval(() => send(":\n\n"), keepalive);
  response.on("close", () => {
    clearInterval(timer);
    end();
  });
}

async function answer(chat: Chat, request: IncomingMessage, response: ServerResponse, signIn?: SignIns): Promise<void> {
  const path = new URL(request.url ?? "/", "http://chief").pathname;
  const [, id, what] = /^\/conversations\/([^/]+)\/(events|messages|stop)$/.exec(path) ?? [];
  const asked = `${request.method} ${what ? `/${what}` : path}`;
  switch (asked) {
    case "GET /state":
      break;
    case "GET /events":
      return stream(chat, id!, request, response);
    case "POST /messages":
      chat.message(id!, message(await body(request)));
      break;
    case "POST /stop":
      only(await body(request));
      chat.stop(id!);
      break;
    case "POST /sign-in": {
      const asked = await body(request);
      const found =
        typeof asked.host === "string" && typeof asked.path === "string"
          ? await signIn?.(asked.host, asked.path).catch((error: unknown) => {
              throw new Refused(502, String(error instanceof Error ? error.message : error)); // what the Hub says, for the shell that asks
            })
          : undefined;
      if (!found) throw new Refused(404, "there is no sign-in for this");
      return void response.writeHead(200, { "Content-Type": "application/json", "Cache-Control": "no-store" }).end(JSON.stringify(found));
    }
    case "POST /model":
      await chat.model(model(await body(request)).model);
      break;
    default:
      throw new Refused(404, "not found");
  }
  response.writeHead(200, { "Content-Type": "application/json", "Cache-Control": "no-store" }).end(JSON.stringify(chat.state()));
}

export function serve(chat: Chat, log: (line: string) => void, signIn?: SignIns): Server {
  return createServer((request, response) => {
    answer(chat, request, response, signIn).catch((error: unknown) => {
      const code = error instanceof Refused ? error.code : error instanceof SyntaxError ? 400 : 500;
      if (code === 500) log(`${request.method} ${request.url}: ${String(error)}`);
      if (response.headersSent) return void response.destroy();
      response.writeHead(code, { "Content-Type": "text/plain; charset=utf-8" }).end(code === 500 ? "internal error" : (error as Error).message);
    });
  });
}
