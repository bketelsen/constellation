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
  steps: Step[];
}

function outcome(result: DeliveryResult): string {
  const { kind, passed, findings } = result;
  if (kind === "pushed") return "its work starts again";
  if (kind === "plan" || kind === "code") return passed ? "done" : "not done";
  if (!passed) return kind === "review" || kind === "accept" ? "asks for changes" : "failed";
  return findings.length === 0 ? "passed" : findings.length === 1 ? "passed, 1 note" : `passed, ${findings.length} notes`;
}

/** Each task and each result once. A result without a task belongs to the round of the last task before it. */
export function rounds(d: Delivery): Round[] {
  const steps: (Step & { round?: number })[] = d.tasks.map((task) => {
    const result = d.results.find((r) => r.taskId === task.id);
    return {
      key: task.id, name: names[task.step], at: task.createdAt, task, result, round: task.round,
      outcome: result ? outcome(result) : task.state, good: result?.passed ?? (task.state === "failed" ? false : undefined),
    };
  });
  const known = new Set<string | undefined>(d.tasks.map((t) => t.id));
  d.results.forEach((result, i) => {
    if (!result.taskId || !known.has(result.taskId)) {
      steps.push({ key: `result-${i}`, name: names[result.kind], at: result.at, result, outcome: outcome(result), good: result.passed });
    }
  });
  steps.sort((a, b) => Date.parse(a.at) - Date.parse(b.at));
  const all: Round[] = [];
  for (const { round, ...step } of steps) {
    const now = round ?? all.at(-1)?.round ?? 0;
    if (all.at(-1)?.round !== now) all.push({ round: now, steps: [] });
    all.at(-1)!.steps.push(step);
  }
  return all;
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
  const short = n < 1_000 ? `${n}` : n < 999_500 ? `${Math.round(n / 1_000)} k` : `${(n / 1_000_000).toFixed(1)} M`;
  return `${complete ? "" : "at least "}${short} tokens`;
}
