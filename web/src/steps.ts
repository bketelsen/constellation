// The steps of a delivery in the order of the work, and what they cost.
import type { Delivery, DeliveryResult, DeliveryTaskRun } from "@constellation/schema/api";

const names: Record<DeliveryResult["kind"], string> = {
  plan: "Plan",
  code: "Code",
  checks: "Checks",
  review: "Review",
  accept: "Steward's check",
  ci: "CI",
  pushed: "A commit from somebody else",
};

export interface Step {
  key: string;
  name: string;
  /** How it ended, or what it does now. */
  outcome: string;
  good?: boolean;
  task?: DeliveryTaskRun;
  result?: DeliveryResult;
  at: string;
}

export interface Round {
  round: number;
  /** The rounds began again with the first one, as they do when the owner lets a delivery go on. */
  again: boolean;
  steps: Step[];
}

function outcome(result: DeliveryResult): string {
  const { kind, passed, findings, taskId } = result;
  if (kind === "pushed") return taskId ? "found on GitHub" : "its work starts again";
  if (kind === "plan" || kind === "code") return passed ? "done" : "not done";
  if (!passed) return kind === "review" || kind === "accept" ? "asks for changes" : "failed";
  return findings.length === 0 ? "passed" : findings.length === 1 ? "passed, 1 note" : `passed, ${findings.length} notes`;
}

/**
 * Each task and each result once. A result belongs to the round of its task. One without a task
 * belongs to the round that made its commit, and without that to the last round that had begun.
 */
export function rounds(d: Delivery): Round[] {
  const all: Round[] = [];
  const ofTask = new Map<string, Round>();
  const left = new Set(d.results);
  for (const task of d.tasks) { // the Hub has them in their order
    const before = all.at(-1);
    if (before?.round !== task.round) all.push({ round: task.round, again: before !== undefined && task.round < before.round, steps: [] });
    const round = all.at(-1)!;
    ofTask.set(task.id, round);
    const result = d.results.find((r) => r.taskId === task.id && r.kind === task.step);
    if (result) left.delete(result);
    round.steps.push({
      key: task.id, name: names[task.step], at: task.createdAt, task, result,
      outcome: result ? outcome(result) : task.state, good: result?.passed ?? (task.state === "failed" ? false : undefined),
    });
  }
  const ofCommit = new Map<string, Round>();
  for (const { taskId, head } of d.results) {
    const round = ofTask.get(taskId ?? "");
    if (round && head && !ofCommit.has(head)) ofCommit.set(head, round);
  }
  d.results.forEach((result, i) => {
    if (!left.has(result)) return;
    const begun = all.filter((r) => Date.parse(r.steps[0]!.at) < Date.parse(result.at));
    let round = ofTask.get(result.taskId ?? "") ?? ofCommit.get(result.head ?? "") ?? begun.at(-1) ?? all[0];
    if (!round) all.push((round = { round: 0, again: false, steps: [] }));
    const name = result.kind === "pushed" && result.taskId ? "A commit that the coder did not report" : names[result.kind];
    round.steps.push({ key: `result-${i}`, name, at: result.at, result, outcome: outcome(result), good: result.passed });
  });
  // A check that ends makes the next task at the same time, so it comes first then.
  for (const { steps } of all) steps.sort((a, b) => Date.parse(a.at) - Date.parse(b.at) || Number(!!a.task) - Number(!!b.task));
  return all;
}

/** How often a coder has begun, over all retries of the owner. */
export function codings(d: Delivery): number {
  return rounds(d).filter((r) => r.steps.some((s) => s.task?.step === "code" && s.task.startedAt)).length;
}

export interface Cost {
  model: string;
  tasks: number;
  ms: number;
  tokens: number;
  complete: boolean;
}

/** Time and tokens of all tasks, for each model. A task that runs counts until the time now. */
export function costs(d: Delivery): Cost[] {
  const all = new Map<string, Cost>();
  for (const t of d.tasks) {
    if (!t.startedAt) continue; // it has cost nothing
    const model = t.model || "unknown model";
    const cost = all.get(model) ?? { model, tasks: 0, ms: 0, tokens: 0, complete: true };
    cost.tasks++;
    cost.ms += Math.max(0, Date.parse(t.endedAt ?? d.at) - Date.parse(t.startedAt));
    cost.tokens += t.tokens.total;
    cost.complete &&= t.tokensComplete;
    all.set(model, cost);
  }
  return [...all.values()];
}

/** A length of time, such as "4 min 12 s". */
export function duration(ms: number): string {
  const s = Math.round(ms / 1000);
  if (s < 60) return `${s} s`;
  if (s < 3600) return `${Math.floor(s / 60)} min ${s % 60} s`;
  return `${Math.floor(s / 3600)} h ${Math.floor((s % 3600) / 60)} min`;
}

/** A number of tokens, such as "at least 1.2 M tokens". */
export function tokens(n: number, complete: boolean): string {
  const near = complete ? Math.round : Math.floor; // "at least" must be true
  const short = n < 1_000 ? `${n}` : n < 999_500 ? `${near(n / 1_000)} k` : `${(near(n / 100_000) / 10).toFixed(1)} M`;
  return `${complete ? "" : "at least "}${short} tokens`;
}
