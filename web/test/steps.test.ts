import assert from "node:assert/strict";
import { test } from "node:test";
import type { Delivery, DeliveryResult, DeliveryTaskRun } from "@constellation/schema/api";
import { codings, costs, duration, rounds, tokens } from "../src/steps.ts";
import { Transcript } from "../src/transcript.ts";

const time = (minute: number) => new Date(Date.UTC(2026, 11, 16, 12, minute)).toISOString();
const task = (id: string, step: DeliveryTaskRun["step"], round: number, from: number, to?: number, more: Partial<DeliveryTaskRun> = {}): DeliveryTaskRun => ({
  id, step, round, state: to === undefined ? "running" : "done", model: step === "review" ? "codex/b" : "claude/a", createdAt: time(from), startedAt: time(from),
  ...(to === undefined ? {} : { endedAt: time(to) }), tokens: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 100 }, tokensComplete: to !== undefined, ...more,
});
const result = (kind: DeliveryResult["kind"], at: number, passed: boolean, taskId?: string, notes = 0): DeliveryResult => ({
  kind, passed, at: time(at), findings: Array.from({ length: notes }, () => ({ title: "x", detail: "" })), ...(taskId ? { taskId } : {}),
});
const delivery = (tasks: DeliveryTaskRun[], results: DeliveryResult[]): Delivery => ({
  at: time(60), app: "", approvedBy: "ann", body: "", base: "main", branch: "b", findings: [], notes: [], tasks, results,
  summary: { id: "d", project: "web", repo: "acme/web", issue: 1, title: "T", createdAt: time(0), updatedAt: time(50), status: { state: "coding", waitsFor: "task", round: 2 } },
});

test("each task and each result is there once, in the round that it belongs to", () => {
  const d = delivery(
    [task("p", "plan", 0, 0, 1), task("c1", "code", 1, 1, 10), task("r1", "review", 1, 12, 14), task("lost", "code", 2, 20, 21, { state: "failed", reason: "lease 3 of 3 lost" }), task("c2", "code", 2, 22)],
    [result("plan", 1, true, "p"), result("code", 10, true, "c1"), result("checks", 11, true), result("review", 14, false, "r1", 2), result("ci", 15, true, undefined, 1)],
  );
  assert.deepEqual(rounds(d).map((r) => [r.round, r.steps.map((s) => `${s.name}: ${s.outcome}`)]), [
    [0, ["Plan: done"]],
    [1, ["Code: done", "Checks: passed", "Review: asks for changes", "CI: passed, 1 note"]],
    [2, ["Code: failed", "Code: running"]],
  ]);
  assert.equal(rounds(d)[2]!.steps[0]!.good, false);
});

test("a task can have more than one result, and a check can end when the next round begins", () => {
  const commit = (r: DeliveryResult, head: string): DeliveryResult => ({ ...r, head: head.repeat(40) });
  const d = delivery(
    [task("c1", "code", 1, 0, 10), task("c2", "code", 2, 12, 20), task("c3", "code", 1, 40, 50), task("wait", "review", 1, 51, undefined, { state: "queued" })],
    [commit(result("pushed", 10, true, "c1"), "a"), commit(result("code", 10, false, "c1", 1), "a"), commit(result("checks", 12, false), "a"),
      commit(result("code", 20, true, "c2"), "b"), commit(result("pushed", 30, true), "c"), commit(result("ci", 45, true), "b"), result("checks", 51, true)],
  );
  assert.deepEqual(rounds(d).map((r) => [r.round, r.again, r.steps.map((s) => `${s.name}: ${s.outcome}`)]), [
    [1, false, ["Code: not done", "A commit that the coder did not report: found on GitHub", "Checks: failed"]],
    [2, false, ["Code: done", "A commit from somebody else: its work starts again", "CI: passed"]],
    [1, true, ["Code: done", "Checks: passed", "Review: queued"]],
  ]);
  assert.equal(codings(d), 3);
  // After a retry the first round has the same number, and a round can keep the commit of another.
  const retried = delivery(
    [task("c1", "code", 1, 0, 10), task("r1", "review", 1, 11, 12), task("c2", "code", 1, 20, 21, { state: "failed" }), task("c3", "code", 1, 22, 30), task("c4", "code", 2, 40, 41)],
    [commit(result("code", 10, true, "c1"), "a"), commit(result("checks", 11, true), "a"), commit(result("review", 12, true, "r1"), "a"),
      commit(result("code", 30, true, "c3"), "b"), commit(result("checks", 40, false), "b"), commit(result("code", 41, true, "c4"), "b"), commit(result("checks", 42, true), "b")],
  );
  assert.deepEqual(rounds(retried).map((r) => [r.round, r.again, r.steps.map((s) => `${s.name}: ${s.outcome}`)]), [
    [1, false, ["Code: done", "Checks: passed", "Review: passed"]],
    [1, true, ["Code: failed", "Code: done", "Checks: failed"]],
    [2, true, ["Code: done", "Checks: passed"]],
  ]);
  assert.equal(codings(retried), 3);
  // Every result is there without any task too.
  assert.deepEqual(rounds(delivery([], [result("pushed", 1, true), result("ci", 2, false)])).map((r) => r.steps.length), [2]);
});

test("what it took, for each model", () => {
  const waits = task("w", "review", 2, 50, undefined, { state: "queued" });
  delete waits.startedAt;
  assert.deepEqual(costs(delivery([task("a", "code", 1, 0, 10), task("b", "review", 1, 10, 12), task("c", "code", 2, 50), waits], [])), [
    { model: "claude/a", tasks: 2, ms: 20 * 60_000, tokens: 200, complete: false },
    { model: "codex/b", tasks: 1, ms: 2 * 60_000, tokens: 100, complete: true },
  ]);
});

test("short texts for numbers", () => {
  assert.deepEqual([4_000, 252_000, 5_400_000].map(duration), ["4 s", "4 min 12 s", "1 h 30 min"]);
  assert.deepEqual([tokens(12, true), tokens(81_234, false), tokens(999_700, true), tokens(1_230_000, true), tokens(1_501, true), tokens(1_501, false), tokens(1_290_000, false)],
    ["12 tokens", "at least 81 k tokens", "1.0 M tokens", "1.2 M tokens", "2 k tokens", "at least 1 k tokens", "at least 1.2 M tokens"]);
});

test("a transcript from its events", () => {
  const t = new Transcript();
  const say = (type: string, data: Record<string, unknown> = {}) => t.apply({ ts: time(0), type, data });
  const all = () => t.items.map((i) => (i.kind === "turn" ? "turn" : i.kind === "text" ? i.text : `${i.name}(${i.args})=${i.status}:${i.output}`));
  say("turn.started");
  say("text.delta", { messageId: "m1", delta: "Hel" });
  say("text.delta", { messageId: "m1", delta: "lo" });
  say("tool.started", { callId: "1", name: "sh", args: { command: "ls" } });
  say("tool.output", { callId: "1", chunk: "a" });
  assert.deepEqual(all(), ["turn", "Hello", "sh(ls)=:a"]);
  say("message.completed", { messageId: "m1", text: "Hello." });
  say("message.completed", { messageId: "m2", text: "" });
  say("tool.finished", { callId: "1", status: "ok", summary: "a\nb", durationMs: 3 });
  // Another attempt uses the same ids again.
  say("turn.started");
  say("tool.started", { callId: "1", name: "sh", args: { command: "pwd", dir: "/" } });
  say("message.completed", { messageId: "m1", text: "Again." });
  say("something.new", { text: "x" });
  assert.deepEqual(all(), ["turn", "Hello.", "sh(ls)=ok:a\nb", "turn", `sh(${JSON.stringify({ command: "pwd", dir: "/" }, null, 1)})=:`, "Again."]);
});
