# 0019 — Run vendor agent programs beside pi, each task in a sandbox

- **Status:** Proposed
- **Date:** 2026-12-15

## Context

- A session runs pi only, and the runner answers each tool call
  ([ADR-0006](0006-supervise-each-session-and-keep-credentials-out-of-it.md)). The
  agent's commands run as the runner's user, with no sandbox: they can read that user's
  files and the checkouts of other tasks.
- The owner has Claude and ChatGPT plans, API keys and a local model server.
- Anthropic's [terms](https://code.claude.com/docs/en/legal-and-compliance) tie plan
  sign-ins to its own applications. They let a user sign in to the unmodified Claude Code
  with their own plan, and do not name a personal, self-hosted orchestrator. A headless
  run (`claude -p`) counts against the
  [plan's limits](https://support.claude.com/en/articles/15036540-use-the-claude-agent-sdk-with-your-claude-plan).
- OpenAI [recommends API keys](https://learn.chatgpt.com/docs/auth/ci-cd-auth) for
  automation and describes a plan sign-in as the advanced case. One sign-in file serves
  one machine or one serial stream of jobs, because it changes at each refresh.
- Both programs have hooks before a tool call. OpenAI calls its hooks a
  [guardrail](https://learn.chatgpt.com/codex/hooks), not a complete boundary. Claude
  Code lets the call through by default when a
  [hook](https://code.claude.com/docs/en/hooks) fails or times out.

## Decision

- **Three runtimes behind one runner interface:** Claude Code, Codex and pi. Each adapter
  starts the unmodified program, turns its output into the events of
  [events.schema.json](../../schema/events.schema.json), and returns a structured result.
  pi keeps its sidecar.
- **The sandbox is the boundary, not the gate.** Each task runs in its own bubblewrap
  sandbox on a dedicated runner machine. It sees its checkout, its temporary directory,
  the toolchain read-only, and the sign-in of its own runtime. It does not see the
  runner's token, a GitHub token, other checkouts or the sign-ins of other runtimes.
- **The gate on each tool call stays for pi.** For Claude Code and Codex, hooks may warn
  or record. No rule depends on them.
- **Sign-ins stay on the runner machine,** made there for Constellation and refreshed by
  the vendor's program. The Hub stores none.
- **Every task has a time limit.**
- **Which model does what is a setting** for each role, with an ordered list of
  fallbacks. The coder and the reviewer are always of different vendors. A plan limit
  makes a task wait or use the next model, and does not use up an attempt.

This decision becomes final, or changes, with the results of the trials in
[Phase 2](../plans/roadmap.md#phase-2--trials).

## Consequences

- Each plan is used through its vendor's own program.
- The hardening of ADR-0006, ADR-0014 and ADR-0015 covers pi only.
- A command of the agent may be able to read the sign-in of its own runtime, and the
  network is open to it. The trials measure this. Until it is closed, only text that the
  owner approved reaches an agent.
- A runner needs its own sign-in for each plan, so a new runner is a manual step.
- Codex tasks that share a sign-in may have to run one at a time.
- The programs change often. Their versions are pinned, and each adapter has recorded
  output as a test.
- A change of a vendor's terms can end the use of a plan. API keys remain.

## Alternatives considered

- **pi only:** one gate for all, but whether a Claude plan may be used through it, and
  how that is billed, is unclear.
- **Vendor programs only:** less code, but no path to local models and other providers.
- **A new Incus instance for each task:** stronger, but slower to start, and it needs
  image upkeep and more memory. It can come later as another kind of runner.
- **Provider sign-ins on the Hub:** one sign-in for all runners, but the Hub would have to
  refresh sign-ins that belong to the vendors' programs.

## References

- Shapes: [vision](../design/vision.md),
  [Runner and sidecar](../design/runner-sidecar.md), [roadmap](../plans/roadmap.md)
- Builds on: [ADR-0004](0004-ship-the-sidecar-as-a-node-single-executable.md),
  [ADR-0006](0006-supervise-each-session-and-keep-credentials-out-of-it.md),
  [ADR-0018](0018-deliver-changes-through-a-state-machine-in-the-hub.md)
