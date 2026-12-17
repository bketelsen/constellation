// The conversations, and the one session that works in one of them.
import { mkdirSync, readdirSync, renameSync } from "node:fs";
import type { ChatConversation, ChatDraft, ChatEvent, ChatLimit, ChatState } from "@constellation/schema/api";
import type { Agent, Start } from "./agent.ts";
import { entries, limit, signedOut, written } from "./events.ts";
import { type Entry, Journal } from "./journal.ts";

/** A request that cannot be done as things are. The page shows the text. */
export class Refused extends Error {
  readonly code: 404 | 409 | 502;
  constructor(code: 404 | 409 | 502, text: string) {
    super(text);
    this.code = code;
  }
}

export interface Deps {
  /** Where the conversations are kept. */
  folder: string;
  model: string;
  now(): Date;
  start(start: Start): Agent;
  log(line: string): void;
}

/** Who reads a conversation while it goes on. */
export interface Reader {
  event(event: ChatEvent): void;
  draft(draft: ChatDraft): void;
}

const uuid = /^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$/;
const signIn = "Claude does not know the chief: it has not signed in yet, or the sign-in has ended. On the Hub's machine, this signs it in: sudo -u constellation-chief /usr/local/lib/constellation/chief-start sign-in";
const fromService = (text: string) => `(From the service, not from the owner:) ${text}`;
/** What a session reads that is opened after a turn that did not come to its end. It may not have read the words that came meanwhile. */
function cutOff(events: ChatEvent[]): string {
  const ended = events.findLastIndex((e) => e.kind === "turn" && e.outcome !== "interrupted" && e.outcome !== "failed" && !e.more);
  const words = events.slice(ended + 1).flatMap((e) => (e.kind === "message" ? [`<owner>\n${e.text}\n</owner>`] : e.kind === "note" ? [fromService(e.text ?? "")] : []));
  return [fromService("Your last turn was cut off, with the tool that ran. See what is done, and go on. These are the owner's words since it began, of which some can be new to you:"), ...words].join("\n\n");
}

export class Chat {
  readonly #deps: Deps;
  readonly #journals = new Map<string, Journal>();
  readonly #readers = new Map<string, Set<Reader>>();
  /** The session that is open, also when it does nothing. */
  #open: { id: string; agent: Agent } | undefined;
  #works: string | undefined;
  #stopping = false;
  #draft = "";
  #model: string;
  #limit: ChatLimit | undefined;

  constructor(deps: Deps) {
    this.#deps = deps;
    this.#model = deps.model;
    mkdirSync(deps.folder, { recursive: true, mode: 0o700 });
    for (const name of readdirSync(deps.folder)) {
      const id = name.replace(/\.jsonl$/, "");
      if (id === name || !uuid.test(id)) continue;
      const path = `${deps.folder}/${name}`;
      try {
        this.#journals.set(id, new Journal(path, deps.now));
      } catch (error) {
        // It stays for a person to look at, and all others go on.
        deps.log(`${path} cannot be read and is set aside: ${String(error)}`);
        renameSync(path, `${path}.damaged`);
      }
    }
  }

  /** Goes on with what the end of the service has cut off. When that happens twice in a row it only says so. */
  recover(): void {
    for (const [id, { events }] of this.#journals) {
      const last = events.findLastIndex((e) => e.kind === "turn");
      if (last === events.length - 1 && !events[last]?.more) continue;
      this.#add(id, { kind: "turn", outcome: "interrupted" });
      if (events[last]?.outcome === "interrupted" && !events.slice(last + 1, -1).some((e) => e.kind === "message")) continue;
      if (!this.#works) this.#say(id, cutOff(events), crypto.randomUUID());
    }
  }

  state(): ChatState {
    const conversations: ChatConversation[] = [...this.#journals].map(([id, { events }]) => {
      const first = events.find((e) => e.kind === "message")?.text?.trim() ?? "";
      return { id, title: first.split("\n")[0]!.slice(0, 80).toWellFormed(), at: events.at(-1)?.at ?? new Date(0).toISOString() };
    });
    conversations.sort((a, b) => (a.at < b.at ? 1 : a.at > b.at ? -1 : 0));
    return { conversations, model: this.#model, ...(this.#works ? { works: this.#works } : {}), ...(this.#limit ? { limit: this.#limit } : {}) };
  }

  /** Gives the reader all events after this one, and then each new one, until the returned function is called. */
  read(id: string, after: number, reader: Reader): () => void {
    const journal = this.#journals.get(id);
    if (!journal) throw new Refused(404, "there is no such conversation");
    for (const event of journal.events.slice(after)) reader.event(event);
    if (this.#works === id && this.#draft) reader.draft({ from: 0, text: this.#draft });
    const readers = this.#readers.get(id) ?? new Set();
    this.#readers.set(id, readers.add(reader));
    return () => readers.delete(reader);
  }

  /** The words of the owner. The first ones begin the conversation. */
  message(id: string, message: { id: string; text: string }): void {
    if (!uuid.test(id)) throw new Refused(404, "there is no such conversation");
    let journal = this.#journals.get(id);
    if (journal?.events.some((e) => e.kind === "message" && e.id === message.id)) return; // it is here already
    if (this.#works && this.#works !== id) throw new Refused(409, "the chief works in another conversation: wait for it, or stop it there");
    if (!journal) this.#journals.set(id, (journal = new Journal(`${this.#deps.folder}/${id}.jsonl`, this.#deps.now)));
    this.#add(id, { kind: "message", id: message.id, text: message.text });
    this.#say(id, message.text, message.id);
  }

  /** Tells the chief something that it waits for, and it goes on. It returns false while it works in another conversation. */
  note(id: string, text: string): boolean {
    if (this.#works && this.#works !== id) return false;
    if (!this.#journals.has(id)) return true; // nobody waits for it any more
    this.#add(id, { kind: "note", text });
    this.#say(id, fromService(text), crypto.randomUUID());
    return true;
  }

  stop(id: string): void {
    if (this.#works !== id || !this.#open) return; // it has ended already
    this.#stopping = true;
    const { agent } = this.#open;
    agent.interrupt().catch((error: unknown) => {
      // It does not listen any more. Without it, the next message opens the session again.
      this.#deps.log(`the session does not stop: ${String(error)}`);
      if (this.#open?.agent === agent) this.#ended(id, agent, "stopped");
    });
  }

  async model(name: string): Promise<void> {
    await this.#open?.agent.model(name);
    this.#model = name;
  }

  close(): void {
    this.#open?.agent.close();
    this.#open = undefined;
    for (const journal of this.#journals.values()) journal.close();
  }

  #say(id: string, text: string, messageId: string): void {
    if (this.#open?.id !== id) {
      this.#open?.agent.close();
      const { events } = this.#journals.get(id)!;
      const before = events.findLast((e) => e.kind === "turn")?.outcome;
      if (before === "interrupted" || before === "failed") text = cutOff(events); // which has the new words too
      const agent = this.#deps.start({ id, model: this.#model });
      this.#open = { id, agent };
      void this.#listen(id, agent);
    }
    this.#works = id;
    this.#open!.agent.say(text, messageId);
  }

  async #listen(id: string, agent: Agent): Promise<void> {
    let why = "the session has ended";
    let out = false;
    try {
      for await (const message of agent) {
        if (this.#open?.agent !== agent) return; // another conversation is open
        this.#limit = limit(message) ?? this.#limit;
        const words = written(message);
        if (message.type === "stream_event") this.#works = id; // it can begin by itself, or with a message that waited
        if (words) {
          const draft = { from: this.#draft.length, text: words };
          this.#draft += words;
          for (const reader of this.#readers.get(id) ?? []) reader.draft(draft);
        }
        out ||= signedOut(message);
        for (const entry of signedOut(message) ? [] : entries(message)) {
          this.#works = id;
          this.#add(id, entry);
        }
        if (message.type === "result" && out) {
          this.#ended(id, agent, "failed", signIn); // the next message opens a session that looks for the sign-in again
          return;
        }
        if (message.type === "result") {
          const failed = message.subtype !== "success" || message.is_error;
          const text = message.subtype === "success" ? message.result : message.errors.join("\n");
          this.#turn(id, this.#stopping ? { outcome: "stopped" } : failed ? { outcome: "failed", text } : { outcome: "done" }, (message.queued_turn_count ?? 0) > 0);
        }
      }
    } catch (error) {
      why = String(error instanceof Error ? error.message : error);
      this.#deps.log(`the session has failed: ${why}`);
    }
    if (this.#open?.agent === agent) this.#ended(id, agent, this.#stopping ? "stopped" : "failed", why);
  }

  /** The session is gone. The next message opens it again. */
  #ended(id: string, agent: Agent, outcome: "stopped" | "failed", text?: string): void {
    this.#open = undefined;
    agent.close();
    if (this.#works === id) this.#turn(id, { outcome, ...(outcome === "failed" && text ? { text } : {}) }, false);
  }

  #turn(id: string, how: Pick<Entry, "outcome" | "text">, more: boolean): void {
    this.#stopping = false;
    this.#works = more ? id : undefined;
    this.#add(id, { kind: "turn", ...how, ...(more ? { more } : {}) });
  }

  #add(id: string, entry: Entry): void {
    if (entry.kind !== "message") this.#draft = "";
    const event = this.#journals.get(id)!.add(entry);
    for (const reader of this.#readers.get(id) ?? []) reader.event(event);
  }
}
