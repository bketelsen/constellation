// What the chief does with the Hub: the requests of the web app, with a token of the kind "chief". The Hub decides what it opens.
import { createSdkMcpServer, type SdkMcpToolDefinition, tool } from "@anthropic-ai/claude-agent-sdk";
import type { Home, StewardList, Tap, TapList } from "@constellation/schema/api";
import { ulid } from "@constellation/schema/ulid";
import { z } from "zod";
import { decided } from "./taps.ts";

export interface Hub {
  url: string;
  token: string;
  /** For tests. */
  fetch?: typeof fetch;
  wait?: (ms: number) => Promise<void>;
}

const patience = 30_000;
/** The Hub does a change once for its id, so the same request again only asks what came of it. */
const tries = 4;
/** A transcript keeps its newest part. */
const longest = 60_000;

/** An answer of the Hub that is no success, in its words. */
export class Refused extends Error {}

/** again says whether the same request twice does the same as once. */
export async function ask(hub: Hub, method: string, path: string, body?: object, again = true): Promise<string> {
  const change = method !== "GET";
  for (let n = 1; ; n++) {
    let why: string;
    try {
      const response = await (hub.fetch ?? fetch)(hub.url + path, {
        method,
        headers: { Authorization: `Bearer ${hub.token}`, ...(change ? { "Content-Type": "application/json" } : {}) },
        ...(change ? { body: JSON.stringify(body ?? {}) } : {}),
        signal: AbortSignal.timeout(patience),
        redirect: "error",
      });
      const text = await response.text();
      if (response.ok) return response.status === 202 ? `It waits for the owner's approval on the home page, and nothing has changed yet:\n${text}` : text;
      why = `${response.status} ${text.trim()}`;
      if (response.status !== 500) throw new Refused(why);
    } catch (error) {
      if (error instanceof Refused) throw error;
      why = String(error instanceof Error ? error.message : error);
    }
    if (n === tries || !change || !again) throw new Error(change ? `nobody knows whether the Hub has done it, so look before you try again: ${why}` : `the Hub does not answer: ${why}`);
    await (hub.wait ?? ((ms) => new Promise((done) => setTimeout(done, ms))))(2_000 * n);
  }
}

/** The events of a task that are there now. The stream has no end, but the Hub is silent after the last one. */
async function transcript(hub: Hub, task: string): Promise<string> {
  const end = new AbortController();
  let quiet = setTimeout(() => end.abort(), patience);
  let text = "";
  try {
    const response = await (hub.fetch ?? fetch)(`${hub.url}/v1/events?stream=task/${task}`, { headers: { Authorization: `Bearer ${hub.token}` }, signal: end.signal, redirect: "error" });
    if (!response.ok) throw new Refused(`${response.status} ${(await response.text()).trim()}`);
    const decoder = new TextDecoder();
    for await (const part of response.body!) {
      text += decoder.decode(part, { stream: true });
      if (/(^|\n):/.test(text.slice(-64))) break; // a comment comes only after all that is there
      clearTimeout(quiet);
      quiet = setTimeout(() => end.abort(), 1_000);
    }
  } catch (error) {
    if (!end.signal.aborted || text === "") throw error;
  } finally {
    clearTimeout(quiet);
    end.abort();
  }
  const events = text.split("\n").flatMap((line) => (line.startsWith("data: ") ? [line.slice(6)] : [])).filter((e) => !/"type":"[a-z_.]*delta"/.test(e));
  let size = 0;
  const from = events.findLastIndex((e) => (size += Math.min(e.length, 4_000) + 1) > longest) + 1;
  const shown = events.slice(from).map((e) => (e.length > 4_000 ? `${e.slice(0, 4_000)}… (cut)` : e)).join("\n");
  return shown === "" ? "this task has no transcript" : from > 0 ? `(${from} older events are left out)\n${shown}` : shown;
}

/** How many lines of its log the Hub keeps. */
const kept = 1_000;

/** The newest lines of the Hub's log that have these words in them, oldest first. */
async function log(hub: Hub, lines: number, words: string): Promise<string> {
  const stream = await ask(hub, "GET", `/v1/logs?last=${words === "" ? lines : kept}&follow=false`);
  const all = stream.split("\n").flatMap((line) => (line.startsWith("data: ") ? [JSON.parse(line.slice(6)) as string] : []));
  const found = all.filter((line) => line.toLowerCase().includes(words.toLowerCase())).slice(-lines);
  let size = 0;
  const from = found.findLastIndex((line) => (size += line.length + 1) > longest) + 1;
  if (found.length === 0) return words === "" ? "the log has no lines yet" : `none of the ${all.length} lines that the Hub keeps has that`;
  return `${from > 0 ? `(${from} older lines are left out)\n` : ""}${found.slice(from).join("\n")}`;
}

/** What is so now, which the session reads with each message. */
export async function now(hub: Hub, clock: () => Date): Promise<string> {
  const lines = [`Now it is ${clock().toISOString()}.`];
  try {
    const home = JSON.parse(await ask(hub, "GET", "/v1/home")) as Home;
    const open = home.deliveries.filter((d) => d.status.waitsFor !== "nothing");
    lines.push(`The Hub has ${home.runners} runners connected${home.drain.on ? ", and is paused" : ""}. ${open.length} deliveries are open, and ${home.proposals?.length ?? 0} changes of projects wait for the owner's approval.`);
    for (const { id, repo, issue, title, status } of open.slice(0, 20)) {
      lines.push(`- ${repo}#${issue} ${JSON.stringify(title)}: ${status.state}, waits for ${status.waitsFor}${status.reason ? ` (${status.reason})` : ""}, delivery ${id}`);
    }
    if (home.ideas) {
      const { stewards } = JSON.parse(await ask(hub, "GET", "/v1/stewards")) as StewardList;
      lines.push(`Ideas that wait for the owner to pick them: ${stewards.flatMap((s) => (s.ideas ? [`${s.ideas} of the steward ${s.name}`] : [])).join(", ")}.`);
    }
    const { taps } = JSON.parse(await ask(hub, "GET", "/v1/taps")) as TapList;
    lines.push(...taps.map((t) => `- ${decided(t)}`));
  } catch (error) {
    lines.push(`The Hub could not be asked: ${String(error instanceof Error ? error.message : error)}`);
  }
  return `<constellation>\n${lines.join("\n")}\n</constellation>`;
}

const project = z.string().regex(/^[a-z0-9-]+$/).describe("Name of the project in Constellation");
const id = z.string().regex(/^[0-9A-Z]{26}$/);
const number = z.number().int().positive().describe("Number of the issue");
const digest = z.string().describe("The digest that read_issue gave. The Hub refuses when the issue has changed since");

const steward = z.string().regex(/^[a-z0-9][a-z0-9-]{0,39}$/).describe("Name of the steward");

/** asked hears of each thing that the owner has to tap. */
export function tools(hub: Hub, clock: () => Date, asked: (tap: Tap) => void = () => {}): SdkMcpToolDefinition<any>[] {
  const answer = async (what: Promise<string>) => {
    try {
      return { content: [{ type: "text" as const, text: await what }] };
    } catch (error) {
      return { content: [{ type: "text" as const, text: String(error instanceof Error ? error.message : error) }], isError: true };
    }
  };
  const get = (path: string) => answer(ask(hub, "GET", path));
  const post = (path: string, body: object = {}) => answer(ask(hub, "POST", path, { ...body, changeId: ulid(clock().getTime()) }));
  const tap = (body: object) =>
    answer(ask(hub, "POST", "/v1/taps", { ...body, changeId: ulid(clock().getTime()) }).then((text) => {
      asked(JSON.parse(text) as Tap);
      return `A card waits for the owner in this chat and on the home page. Nothing has happened yet. You get a message when they have decided, so do not wait or ask again.\n${text}`;
    }));
  const reads = { annotations: { readOnlyHint: true } };
  return [
    tool("home", "What needs the owner, what moves, what has ended lately, pull requests that are not from Constellation, changes of projects that wait for an approval, runners, and whether the Hub is paused.", {}, () => get("/v1/home"), reads),
    tool("list_deliveries", "All deliveries, newest first.", {}, () => get("/v1/deliveries"), reads),
    tool("read_delivery", "One delivery: the issue as it was approved, the plan, findings of the checks and the reviewer, notes, results, its tasks and its pull request.", { delivery: id }, (a) => get(`/v1/deliveries/${a.delivery}`), reads),
    tool("read_transcript", "What the agent of one task said and did, the newest part. The ids of the tasks are in read_delivery.", { task: id }, (a) => answer(transcript(hub, a.task)), reads),
    tool("list_issues", "The open issues of all projects.", {}, () => get("/v1/issues"), reads),
    tool("read_issue", "One open issue with its text and its digest.", { project, number }, (a) => get(`/v1/issues/${a.project}/${a.number}`), reads),
    tool("read_project", "The settings of a project: its repository, checks, models, reviewers and limits.", { project }, (a) => get(`/v1/projects/${a.project}`), reads),
    tool("list_runners", "The machines that run agents and are connected now.", {}, () => get("/v1/runners"), reads),
    tool("read_log", "The log of the Hub, oldest line first: what started, failed or was refused, and why. The Hub keeps the newest 1000 lines since its last start.",
      { lines: z.number().int().min(1).max(kept).default(100).describe("How many of the newest ones"), words: z.string().max(200).default("").describe("Only lines that have exactly this in them, such as level=WARN or the id of a task") }, (a) => answer(log(hub, a.lines, a.words)), reads),
    tool("list_merge_rules", "What the Hub merges by itself. Only the owner can change that: see ask_merge_rule.", {}, () => get("/v1/merge-rules"), reads),
    tool("start_issue", "Start a delivery of an issue, which ends in a pull request. Read the issue first: agents work on exactly the text that it has.", { project, number, digest }, (a) => post(`/v1/issues/${a.project}/${a.number}/start`, { digest: a.digest })),
    tool("open_issue", "Open a new issue at GitHub and start a delivery of it at once.", { project, repo: z.string().describe("owner/name, as read_project has it"), title: z.string().min(1).max(256), text: z.string().max(60_000).describe("Markdown. What is wanted, and when it is done") },
      (a) => post(`/v1/issues/${a.project}`, { repo: a.repo, title: a.title, text: a.text, offer: ulid(clock().getTime()) })),
    tool("retry_delivery", "Let a delivery that waits for the owner go on. One that is ready needs a note, which says what to change.", { delivery: id, note: z.string().max(10_000).optional() }, (a) => post(`/v1/deliveries/${a.delivery}/retry`, a.note ? { note: a.note } : {})),
    tool("reopen_delivery", "Take a delivery up again that was cancelled, or whose pull request was closed. It goes on from its branch and with the same pull request, at the end of the order. The note says what to do differently and goes to the coder. A merged delivery cannot be reopened. No rule merges it afterwards: the owner taps.", { delivery: id, note: z.string().min(1).max(10_000) }, (a) => post(`/v1/deliveries/${a.delivery}/reopen`, { note: a.note })),
    tool("cancel_delivery", "Stop a delivery and its agent. Its branch and its pull request stay. reopen_delivery takes it up again.", { delivery: id }, (a) => post(`/v1/deliveries/${a.delivery}/cancel`)),
    tool("move_first", "Put a delivery before all others that wait for a runner.", { delivery: id }, (a) => post(`/v1/deliveries/${a.delivery}/first`)),
    tool("refine_issue", "Let an agent read the code and make a better text of an issue, which is there some minutes later. It can ask questions first. Nothing changes at GitHub until update_issue.", { project, number, digest }, (a) => post(`/v1/issues/${a.project}/${a.number}/refine`, { digest: a.digest })),
    tool("read_refinement", "Where a refinement is: its rounds with questions and drafts.", { refinement: id }, (a) => get(`/v1/refinements/${a.refinement}`), reads),
    tool("answer_refinement", "Answer the questions of a refinement, or say what its draft has to change.", { refinement: id, round: z.number().int().positive().describe("How many rounds read_refinement showed"), note: z.string().max(10_000) }, (a) => post(`/v1/refinements/${a.refinement}/answer`, { round: a.round, note: a.note })),
    tool("update_issue", "Give the issue of a refinement its new title and text at GitHub. What others wrote in it stays below. With start, a delivery of it begins.", { refinement: id, title: z.string().min(1).max(256), text: z.string().max(60_000), start: z.boolean() }, (a) => post(`/v1/refinements/${a.refinement}/update`, { title: a.title, text: a.text, start: a.start })),
    tool("end_refinement", "End a refinement and leave the issue as it is.", { refinement: id }, (a) => post(`/v1/refinements/${a.refinement}/end`)),
    tool("save_project", "Add a project, or save a new version of its settings. The Hub keeps all versions. A change that weakens a check, a limit or who may work on it waits for the owner's approval.", { spec: z.record(z.string(), z.unknown()).describe("The whole settings, in the form that read_project shows as spec"), reason: z.string().max(1000) }, (a) => answer(ask(hub, "POST", "/v1/projects", { spec: a.spec, reason: a.reason }))),
    tool("ask_merge", "Ask the owner to merge a pull request, of a delivery or any other. They get a card with what GitHub says of it, and one tap merges exactly the commit that it has now.", { repo: z.string().describe("owner/name"), pull: z.number().int().positive() }, (a) => tap({ kind: "merge", repo: a.repo, pull: a.pull })),
    tool("ask_merge_rule", "Ask the owner to let the Hub merge into a branch by itself, up to a risk level, or to end that. They get a card, and one tap changes it.", { repo: z.string().describe("owner/name"), base: z.string().describe("The branch"), upTo: z.enum(["L3", "L4", "off"]) }, (a) => tap({ kind: "rule", repo: a.repo, base: a.base, ...(a.upTo === "off" ? {} : { upTo: a.upTo }) })),
    tool("list_stewards", "The stewards: each looks after a group of projects, with a notebook that the agents get who plan and check a risky change there. It has the whole text and the version of each notebook, and the projects that no steward has.", {}, () => get("/v1/stewards"), reads),
    tool("save_steward", "Let projects join a steward, which is made when there is none with this name, or leave it. Their repositories are all public at GitHub or all private.", { steward, join: z.array(project).max(100), leave: z.array(project).max(100) }, (a) => post(`/v1/stewards/${a.steward}`, { join: a.join, leave: a.leave })),
    tool("ask_notebook", "Ask the owner to give a notebook another text. They get a card with what goes and what comes, and one tap saves it. A newer request for the same notebook takes the place of the one that waits, so put both into one text.",
      { steward, text: z.string().max(8_000).describe("The whole new text, short: what the owner prefers there, the goals, what was tried, what breaks often"), version: z.number().int().min(0).describe("The version that list_stewards showed, which the new text is made from") }, (a) => tap({ kind: "notebook", steward: a.steward, text: a.text, seen: a.version })),
    tool("look_now", "Let a steward look at each of its repositories, one after the other: an agent reads the code, the issues and what came of past work, and brings ideas some minutes later. list_stewards shows how many, and read_steward how the looks went.", { steward }, (a) => post(`/v1/stewards/${a.steward}/look`)),
    tool("stop_look", "End the looks of a steward that wait or run.", { steward }, (a) => post(`/v1/stewards/${a.steward}/look`, { stop: true })),
    tool("read_steward", "One steward with its last looks, what each cost, and the lines that they suggest for its notebook. Only the owner can add a line, on the page of the steward.", { steward }, (a) => get(`/v1/stewards/${a.steward}`), reads),
    tool("list_ideas", "The ideas that the looks of the stewards have brought: the open ones, best first, those for later, and the last that were decided on.", {}, () => get("/v1/ideas"), reads),
    tool("read_idea", "One idea with the whole text of the issue that it would become, what shows it, and its digest.", { idea: id }, (a) => get(`/v1/ideas/${a.idea}`), reads),
    tool("change_idea", "Put an idea away for later, decline it, open it again, or give it another title or text. Others can change it meanwhile, so read it again before you pick it.",
      { idea: id, state: z.enum(["open", "parked", "declined"]).optional(), reason: z.string().max(300).optional().describe("With declined: why, in a few words. The next looks read it"), title: z.string().min(1).max(256).optional(), text: z.string().max(60_000).optional() },
      ({ idea, ...to }) => post(`/v1/ideas/${idea}`, to)),
    tool("pick_idea", "Open the issue of an idea at GitHub with exactly the title and the text that read_idea gave, and start a delivery of it. Only when the owner has asked for this idea. One that names an issue already starts with read_issue and start_issue. Say before when a stranger wrote that issue. One that names a weakness is never opened in a public repository, also not in another way: the owner decides where it goes. When read_idea says that it is unsure, look first whether GitHub has its issue already.",
      { idea: id, digest: z.string().describe("The digest that read_idea gave. The Hub refuses when the idea has changed since") }, (a) => post(`/v1/ideas/${a.idea}/pick`, { digest: a.digest })),
    tool("pause", "Let the Hub start no new task, while those that run go on.", { reason: z.string().min(1).max(1000), minutes: z.number().int().min(1).max(1440) }, (a) => answer(ask(hub, "POST", "/v1/drain", { reason: a.reason, durationMs: a.minutes * 60_000 }, false))),
    tool("resume", "End a pause.", {}, () => answer(ask(hub, "DELETE", "/v1/drain"))),
  ];
}

/** Each session needs a server of its own. */
export const server = (hub: Hub, clock: () => Date, asked: (tap: Tap) => void) => createSdkMcpServer({ name: "constellation", alwaysLoad: true, tools: tools(hub, clock, asked) });
