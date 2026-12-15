// Compile-time checks of the generated types, run by tsc (make test-ts).
// Each @ts-expect-error line must fail to type-check; tsc reports an unused
// one, so a type that turns too loose fails the build.
import { test } from "node:test";
import assert from "node:assert/strict";
import type { NewTask } from "@constellation/schema/api";
import type { Event, Body, ToolFinished } from "@constellation/schema/events";
import type { Message, Verdict, InitializeParams } from "@constellation/schema/sidecar";
import type { ProjectSpec } from "@constellation/schema/project";
import type { Manifest } from "@constellation/schema/plugin";
import type { Hello, Message as RunnerMessage } from "@constellation/schema/runner";
import type { Snapshot } from "@constellation/schema/snapshot";

const denied: ToolFinished = { callId: "c1", status: "denied", summary: "gate timed out", durationMs: 0 };
// @ts-expect-error "blocked" is not a tool.finished status.
const blocked: ToolFinished = { callId: "c1", status: "blocked", summary: "", durationMs: 0 };

const event: Event = {
  id: "01JF8Z5Y0Q4M3V7K2N6P9R1T3W",
  seq: 1,
  stream: "task/01JF8Z5Y0Q4M3V7K2N6P9R1T3X",
  ts: "2026-12-14T10:00:00Z",
  type: "tool.finished",
  data: denied,
};
// @ts-expect-error data must match type.
const mismatched: Body = { ts: "2026-12-14T10:00:00Z", type: "text.delta", data: denied };

const deny: Verdict = { verdict: "deny", reason: "force push" };
// @ts-expect-error the field is verdict, not decision.
const decision: Verdict = { decision: "allow" };

const init: InitializeParams = {
  protocolVersion: 1,
  cwd: "/work",
  taskId: "01JF8Z5Y0Q4M3V7K2N6P9R1T3X",
  agentId: "coder",
  model: { kind: "scripted", script: [] },
};
// @ts-expect-error protocolVersion is required.
const noVersion: InitializeParams = { cwd: "/work", taskId: "x", agentId: "a", model: { kind: "scripted" } };

const prompt: Message = { jsonrpc: "2.0", id: 2, method: "prompt", params: { text: "hi" } };
// @ts-expect-error prompt params are PromptParams.
const badPrompt: Message = { jsonrpc: "2.0", id: 2, method: "prompt", params: { cwd: "/" } };

const spec: ProjectSpec = { project: "web", owner: "acme", repo: "r", runner: { labels: ["os:linux", "tool:go"], isolation: "sandbox" } };
const anyRunner: ProjectSpec = { project: "web", owner: "acme", repo: "r" };
// @ts-expect-error runners have no kind.
const kinded: ProjectSpec = { project: "web", owner: "acme", repo: "r", runner: { kind: "docker" } };
const manifest: Manifest = { id: "x", version: "1.0.0", protocolVersion: 1, command: "x", provides: ["gate"] };

const hello: Hello = {
  runnerId: "01JF8Z5Y0Q4M3V7K2N6P9R1T3Z",
  version: "0.1.0",
  slots: 1,
  facts: { os: "linux", arch: "amd64", cpus: 8, memoryMiB: 16000, tools: { go: "1.27.5" } },
  labels: ["os:linux"],
};
// @ts-expect-error a runner cannot claim its isolation.
const trusted: Hello = { ...hello, isolation: "sandbox" };
// @ts-expect-error data must match type.
const badAck: RunnerMessage = { type: "task.ack", id: "01JF8Z5Y0Q4M3V7K2N6P9R1T3W", data: { seq: 1 } };

const snapshot: Snapshot = { cursor: null, tasks: [] };
// @ts-expect-error cursor must be a ULID or null.
const badSnapshot: Snapshot = { cursor: 42, tasks: [] };

const task: NewTask = { project: "web", agentId: "coder", model: { kind: "scripted", script: [] }, prompt: "Fix it." };
// @ts-expect-error a client names the project, the Hub has the spec.
const ownSpec: NewTask = { ...task, project: { project: "web", owner: "acme", repo: "r" } };

test("generated types are usable values", () => {
  for (const v of [event, mismatched, blocked, deny, decision, init, noVersion, prompt, badPrompt, spec, anyRunner, kinded, manifest, hello, trusted, badAck, snapshot, badSnapshot, task, ownSpec]) {
    assert.equal(typeof v, "object");
  }
});
