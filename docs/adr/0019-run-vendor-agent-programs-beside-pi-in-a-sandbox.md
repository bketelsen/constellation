# 0019 — Run vendor agent programs beside pi, each task in a sandbox

- **Status:** Accepted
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
- The repositories pin their tools in `mise.toml`, and their agent instructions and
  Makefiles assume `mise`.
- Trials on 2026-12-15, in a Debian 13 VM with Claude Code 2.1.346, Codex 0.171.0 and pi
  1.10.0, showed:
  - Each program made a real change to this repository, headless, in a bubblewrap sandbox.
  - In that sandbox alone, a command of the agent can read the sign-in of its program. Both
    vendors have a sandbox of their own for commands. It works inside ours and hid the
    sign-in, while the tests, `mise` and `git commit` still worked.
  - With an allow list of hosts as the only network, both vendor programs work. A download
    of a Go module is redirected to `storage.googleapis.com`, where anyone can own storage.
  - Four tasks at once on one sign-in all finished, also when the sign-in had to be
    refreshed at that moment, in three rounds for each vendor.
  - Codex gives a headless agent the apps that are connected to the ChatGPT account, such
    as tools that create pages and automations, unless `apps` and `plugins` are turned off.

## Decision

- **Three runtimes behind one runner interface:** Claude Code, Codex and pi. Each adapter
  starts the unmodified program, turns its output into the events of
  [events.schema.json](../../schema/events.schema.json), and returns a structured result.
  pi keeps its sidecar.
- **The sandbox is the boundary, not the gate.** Each task runs in its own bubblewrap
  sandbox on a dedicated runner machine. It sees its checkout, its temporary directory,
  the system read-only, its project's tools, and the sign-in of its own runtime. It does
  not see the runner's token, a GitHub token, other checkouts or the sign-ins of other
  runtimes.
- **The vendor's own sandbox is on inside it,** to keep the program's sign-in from the
  commands that the agent runs. A task does not start without it. Keys for pi stay in the
  sidecar's memory (ADR-0006).
- **The network of a task is an allow list of hosts,** through a proxy of the runner. The
  task has no other way out and no DNS. A project can add hosts.
- **A project's tools come from its own `mise.toml`.** Before a task, the runner installs
  the tools and the dependencies from the default branch in a sandbox that has a wider
  network, no agent and no sign-in. The task sees that cache through an overlay: what it
  writes there ends with the task. The agent programs run on a Node of their own.
- **Nothing of the owner's accounts comes along:** no connected apps, connectors or plugins.
- **Nothing outside a sandbox runs git in an agent's checkout.** Commits leave as a bundle
  that is made inside, and a clean clone reads it.
- **The gate on each tool call stays for pi.** For Claude Code and Codex, hooks may warn
  or record. No rule depends on them.
- **Sign-ins stay on the runner machine,** made there for Constellation and refreshed by
  the vendor's program. The Hub stores none.
- **Every task has a time limit.**
- **Which model does what is a setting** for each role, with an ordered list of
  fallbacks. The coder and the reviewer are always of different vendors. A plan limit
  makes a task wait or use the next model, and does not use up an attempt.

## Consequences

- Each plan is used through its vendor's own program.
- The hardening of ADR-0006, ADR-0014 and ADR-0015 covers pi only.
- The sign-in is hidden by a setting of the vendor's program, which Anthropic says is not
  a security boundary. An agent can still send data to an allowed host, such as GitHub.
  Only text that the owner approved reaches an agent.
- A task that adds a dependency may need another host, or another preparation.
- A runner needs its own sign-in for each plan, so a new runner is a manual step. A sign-in
  is used on one machine only. OpenAI's advice is stricter than what the trials allow: one
  stream of jobs for each sign-in file.
- A task can see what its program keeps beside the sign-in, such as transcripts of other
  tasks, unless the runner hides it.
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
  [Runner and sidecar](../design/runner-sidecar.md),
  [Task sandbox](../design/task-sandbox.md), [Chief](../design/chief.md), [roadmap](../plans/roadmap.md)
- Builds on: [ADR-0004](0004-ship-the-sidecar-as-a-node-single-executable.md),
  [ADR-0006](0006-supervise-each-session-and-keep-credentials-out-of-it.md),
  [ADR-0018](0018-deliver-changes-through-a-state-machine-in-the-hub.md)
