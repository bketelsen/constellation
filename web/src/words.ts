// What the page says, without a browser.
import type { ChiefTurn, DeliverySummary, Home, Idea, PullLine, RefinementLine } from "@constellation/schema/api";

export const states: Record<DeliverySummary["status"]["state"], string> = {
  admitted: "Starting",
  planning: "Planning",
  coding: "Coding",
  checking: "Checking",
  verifying: "Review and CI",
  ready: "Ready for you",
  needs_owner: "Stopped",
  merged: "Merged",
  closed: "Closed",
  cancelled: "Cancelled",
};

export interface Groups {
  needsYou: DeliverySummary[];
  moving: DeliverySummary[];
  recent: DeliverySummary[];
}

/** The groups of the home page, each in its order. */
export function groups(home: Home): Groups {
  const all: Groups = { needsYou: [], moving: [], recent: [] };
  for (const d of home.deliveries) {
    const waitsFor = d.status.waitsFor;
    all[waitsFor === "owner" ? "needsYou" : waitsFor === "nothing" ? "recent" : "moving"].push(d);
  }
  // What has waited the longest for the owner comes first. The Hub has put the others into order.
  all.needsYou.sort((a, b) => Date.parse(a.updatedAt) - Date.parse(b.updatedAt));
  return all;
}

export interface OtherPull extends PullLine {
  repo: string;
}

/** The open pull requests that no delivery has: first those that need a review, then the others, each oldest first. */
export function others(home: Home): OtherPull[] {
  const all = (home.otherPulls ?? []).flatMap((r) => r.pulls.map((p) => ({ ...p, repo: r.repo ?? "" })));
  const rank = (p: PullLine) => (!p.draft && p.review === "needed" ? 0 : 1);
  return all.sort((a, b) => rank(a) - rank(b) || Date.parse(a.createdAt) - Date.parse(b.createdAt));
}

/** Where a pull request is, such as "needs a review, checks failed". */
export function pullState(p: PullLine): string {
  const review = p.draft ? "draft" : { needed: "needs a review", changes: "changes requested", approved: "approved" }[p.review];
  return p.checks ? `${review}, checks ${p.checks === "running" ? "run" : p.checks}` : review;
}

/** The first thing on the page. A change of a project that waits for an approval needs the owner too. */
export function sentence({ needsYou, moving }: Groups, proposals = 0): string {
  const count = needsYou.length + proposals;
  const needs = count === 0 ? "Nothing needs you" : count === 1 ? "1 needs you" : `${count} need you`;
  const moves = moving.length === 0 ? "nothing is moving" : moving.length === 1 ? "1 is moving" : `${moving.length} are moving`;
  return `${needs}, ${moves}`;
}

/** The name of the steward in the address of its page. */
export const stewardIn = (hash: string): string | undefined => /^#steward\/([a-z0-9][a-z0-9-]{0,39})$/.exec(hash)?.[1];

/** The idea that an address names after its #. */
export const ideaIn = (hash: string): string | undefined => /^#idea\/([0-9A-Z]{26})$/.exec(hash)?.[1];

export const ideaStates: Record<Idea["state"], string> = { open: "Idea", picked: "Picked", parked: "For later", declined: "Declined", gone: "Gone" };

/** How far a time is from another, such as "5 min ago". */
export function distance(at: string, from: string): string {
  const ms = Date.parse(at) - Date.parse(from);
  const minutes = Math.floor(Math.abs(ms) / 60_000);
  if (minutes < 1) return "now";
  const text = minutes < 60 ? `${minutes} min` : minutes < 48 * 60 ? `${Math.floor(minutes / 60)} h` : `${Math.floor(minutes / (24 * 60))} days`;
  return ms < 0 ? `${text} ago` : `in ${text}`;
}

/** The code of a link from hubd browser, from the part of the address after the #. */
export function pairingCode(hash: string): string | undefined {
  return /^#pair=([\w-]+)$/.exec(hash)?.[1];
}

/** The delivery that an address names after its #. */
export function deliveryIn(hash: string): string | undefined {
  return /^#delivery\/([0-9A-Z]{26})$/.exec(hash)?.[1];
}

/** The issue that an address names after its #. */
export function issueIn(hash: string): { project: string; number: number } | undefined {
  const found = /^#issue\/([\w.-]+)\/([1-9][0-9]{0,14})$/.exec(hash);
  return found ? { project: found[1]!, number: Number(found[2]) } : undefined;
}

/** Whether a question has no end yet. */
export const opens = (turn: ChiefTurn): boolean => turn.state === "waiting" || turn.state === "running";

/** Where a question for the chief is, beside its text. An answer that is there needs no word. */
export function turnState(turn: ChiefTurn, runner: boolean): string {
  switch (turn.state) {
    case "waiting":
      return runner ? "Waiting for a runner." : "No runner for the chief is connected. The question waits for one, but not for long.";
    case "running":
      return turn.text === "" ? "Thinking." : "Still writing.";
    case "stopped":
      return "Stopped.";
    case "failed":
      return turn.reason ?? "It failed.";
    default:
      return "";
  }
}

/** A record of the Hub that an answer refers to. */
export type Ref = { kind: "delivery" | "proposal"; id: string } | { kind: "pull"; repo: string; number: number } | { kind: "issue"; project: string; number: number } | { kind: "project"; project: string };

/** A part of an answer: a record on a line of its own, or text with records in it. */
export type Part = { card: Ref } | { text: (string | Ref)[] };

// The Hub lets only references through that it gave to the chief. What looks like another one is text.
const refs = /\[\[(?:(delivery|proposal)\/([0-9A-Z]{26})|pull\/([\w.-]+\/[\w.-]+)\/([1-9][0-9]{0,14})|issue\/([a-z0-9-]+)\/([1-9][0-9]{0,14})|project\/([a-z0-9-]+))\]\]/g;

function ref([, kind, id, repo, pull, project, issue, name]: RegExpMatchArray): Ref {
  if (kind) return { kind: kind as "delivery" | "proposal", id: id! };
  if (repo) return { kind: "pull", repo, number: Number(pull) };
  return project ? { kind: "issue", project, number: Number(issue) } : { kind: "project", project: name! };
}

/** An answer of the chief with the records that it refers to. Each has one card, however often the answer names it. */
export function answerParts(answer: string): Part[] {
  const parts: Part[] = [];
  const cards = new Set<string>();
  let text: (string | Ref)[] | undefined;
  for (const line of answer.split("\n")) {
    const found = [...line.matchAll(refs)];
    // The page knows only the address of a pull request that no delivery has, of an issue and of a project, so
    // they have no card.
    if (found.length === 1 && found[0]![1] !== undefined && !cards.has(found[0]![0]) && line.replace(found[0]![0], "").replace(/^\s*- /, "").trim() === "") {
      cards.add(found[0]![0]);
      parts.push({ card: ref(found[0]!) });
      text = undefined;
      continue;
    }
    if (text) text.push("\n");
    else parts.push({ text: (text = []) });
    let from = 0;
    for (const m of found) {
      text.push(line.slice(from, m.index), ref(m));
      from = m.index + m[0].length;
    }
    text.push(line.slice(from));
  }
  // What has no words, such as the line between two cards, is no part.
  return parts.filter((p) => "card" in p || p.text.some((t) => typeof t !== "string" || t.trim() !== ""));
}

/** What an answer took, such as "sonnet, first words after 3.1 s, 5 s in all, 12 tokens". */
export function turnCost(turn: ChiefTurn): string {
  const seconds = (ms: number) => `${Math.round(ms / 100) / 10} s`;
  return [
    turn.model,
    turn.firstMs !== undefined && `first words after ${seconds(turn.firstMs)}`,
    turn.tookMs !== undefined && turn.model !== undefined && `${seconds(turn.tookMs)} in all`,
    turn.tokens && `${turn.tokens.total} tokens`,
  ].filter(Boolean).join(", ");
}

/** Why work stands still for a reason that no card explains. */
export function standstill(home: Home): string[] {
  const reasons: string[] = [];
  if (!home.movesDeliveries) reasons.push("This Hub moves no deliveries: it was started without -deliveries.");
  if (home.runners === 0) reasons.push("No runner is connected, so no task can start.");
  return reasons;
}

/**
 * Makes a text of an issue, an agent or a runner safe to show: what could hide, or show the text
 * in another order than it has, becomes an escape such as ‮. It is internal/cleantext of the
 * Hub.
 */
export function clean(text: string): string {
  return text
    .replaceAll("\r\n", "\n")
    .replaceAll("\r", "\n")
    .replace(/(?![\n\t‌‍])[\p{Cc}\p{Cf}\p{Zl}\p{Zp}\p{Noncharacter_Code_Point}]/gu, (c) => {
      const code = c.codePointAt(0)!;
      return code > 0xffff ? `\\U${code.toString(16).padStart(8, "0")}` : `\\u${code.toString(16).padStart(4, "0")}`;
    });
}

/** So many rows show the whole text also on a phone, because the owner has to read all of what they approve. */
export const rows = (text: string): number => text.split("\n").reduce((n, line) => n + 1 + Math.floor(line.length / 36), 1);

export const refinementStates: Record<RefinementLine["state"], string> = {
  working: "The agent works on it.",
  asks: "The agent has a question for you.",
  draft: "There is a draft for you to read.",
  failed: "The last try brought nothing.",
  updated: "The issue has the new text.",
  ended: "This has ended.",
};

/** The refinement that an address is for. */
export function refinementIn(hash: string): string | undefined {
  return /^#refine\/([0-9A-Z]{26})$/.exec(hash)?.[1];
}
