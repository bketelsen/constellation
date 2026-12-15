# Plan: Design and build plan

This plan holds the intent for the whole product: what Constellation is, how its parts fit together, and the phases that build it. The [roadmap](roadmap.md) tracks the current phase in detail; this document describes all of them. The control-plane service is called the **Hub** below. Last updated: 2026-12-15, with what Phase 1 settled up to PR #61.

**Which document wins:** for what is already built, the [ADRs](../README.md#decisions-adrs) (decisions), the [design docs](../README.md#design) (how it works) and the [schemas](../../schema/README.md) (exact messages) are right. If this plan disagrees with them on something built, the plan is out of date. A later phase that needs to change a built decision writes a new ADR.

**Built, planned, tentative:** a **Status** line under a section says what exists on `main`. Everything else in that section is planned, also when it is written in the present tense. A decision that is neither built nor in an ADR is tentative: it can still change, and the phase that builds it writes the ADR first.

**Evidence tags:** [ran] was measured or tested, [read] comes from documentation or source code, [inferred] is not checked yet. "The trial" is a throwaway prototype of the runner and the sidecar from 2026-12-14; its code is not in this repository.

---

## 1. Summary

A self-hosted platform for software-development agents, split CI-style:

- **Hub** (a server you run): owns all state. Org chart, conversations, mailbox, memory, task queue, concurrency limits, hooks, plugins, and the API the UI talks to.
- **Runners** (anywhere): one small program that runs on **any machine that can reach the Hub**: a laptop, a Podman or Docker container, an Incus VM, a cloud VM. The Hub doesn't know or care how the machine was made. They dial out to the Hub, lease tasks, run the agent loop next to the code, and stream events back.
- **One web UI**: React page served by the Hub, wrapped as a desktop app, also usable in a browser and as a phone PWA.

The UI is a projection of the Hub's event log. It never decides anything.

---

## 2. Goals and non-goals

### Goals
1. Desktop-first UI; web and mobile from the same code.
2. Control plane separate from execution: agents work on any machine that runs the runner and can reach the Hub.
3. **Chief of staff** talks to **owners**; owners hold several **projects** with shared **suite memory**.
4. Agents message each other and join **group chats**.
5. **Real extensibility**: script hooks, gates (build/test checks), typed plugins, and MCP.
6. **Concurrency limits** on execution tasks at several levels.

### Non-goals (for now)
- Many LLM providers on day one (start with one runtime).
- WebRTC, peer-to-peer, relays.
- Native mobile app (PWA first).
- Multi-user accounts and billing (single owner, token auth).

---

## 3. Architecture

**Status:** this is the target. Built: the event log, the project registry, the scheduler, the runner, the event stream, the command-line client and the first part of the plugin host ([Hub core](../design/hub-core.md), [Runner and sidecar](../design/runner-sidecar.md), [Command-line client](../design/cli.md), [Plugin host](../design/plugin-host.md)). Planned: the rest.

```mermaid
flowchart TB
  subgraph UI[One web UI]
    D[Desktop shell]
    W[Browser]
    P[Phone PWA]
  end
  subgraph HUB[Hub - your server]
    API[HTTP API + SSE event stream]
    ORG[Org: chief, owners, projects]
    MB[Mailbox + group chats]
    MEM[Scoped memory]
    Q[Task queue + slot limits]
    HK[Hook + plugin host]
    DB[(SQLite event log + state)]
  end
  subgraph RUN[Runners - dial out]
    R1[Laptop]
    R2[Podman / Docker container]
    R3[Incus or cloud VM]
  end
  UI <-->|HTTP + SSE| API
  RUN <-->|one WebSocket per runner| Q
```

### 3.1 Components

| Component | Responsibility | Notes |
|---|---|---|
| Hub API | REST commands, SSE event stream, auth | Snapshot + delta, resumable with `Last-Event-ID` |
| Event log | Append-only record of everything | Source of truth; UI state is derived from it |
| Org service | Agents, roles, owners, projects | Chief → owners → (optional) coders |
| Project registry | Per-project spec: runner requirements, gates, hooks, limits (section 10) | Versioned; edited with the `hub` command today, by the UI and agents later, all through one API |
| Mailbox | Threads, direct messages, group chats | Delivery receipts, loop guards |
| Routines and workflows | Triggers, scheduled runs, step graphs (section 11) | Event-sourced runs; triggers and notifiers are plugin points |
| Memory | Scoped notes and facts | global → suite (owner) → project |
| Scheduler | Task queue, leases, slot limits | Only execution tasks use slots |
| Hook host | Runs hub-side hooks and plugins | Out-of-process plugins over JSON-RPC; one extension registry (section 8.4) |
| Provider accounts | Holds provider sign-ins and API keys, refreshes sign-ins, hands out access tokens (section 4.2) | The only process that refreshes; planned for Phase 6, tentative |
| Runner | Leases tasks, runs the agent loop, runs runner-side hooks and gates | Single static binary, no runtime install |
| Tool bridge | Local tool endpoint on the runner that forwards Hub tools | `send_message`, `memory_*`, `ask_user`, `report` |
| UI | Renders events, sends commands | React + Vite + Tailwind + shadcn |

### 3.2 Where things run

| Thing | Runs on | Why |
|---|---|---|
| Chief and owner **chat turns** (planning, routing, talking) | Hub-local runner | Cheap, no code checkout, always available |
| **Execution tasks** (edit code, build, test) | Remote runner chosen by the scheduler | Needs the real filesystem and toolchain |
| Coding tools (read, edit, shell) | Runner | Next to the code |
| Hub tools (messaging, memory, approvals) | Hub, called via the runner's tool bridge | Single source of truth |
| Script hooks and gates | Runner (code checks) or Hub (policy) | Declared in the project registry (section 10) |

---

## 4. Agent runtime

- **Rule:** the runtime must expose a **before/after tool call** interception point. That is what makes hooks possible, and it is the gap in tools that wrap many CLIs.
- **Chosen:** **pi SDK** (`@earendil-works/pi-coding-agent`). Its extension gate sees every tool call; pine and pi-pocket both build on it.
- **Later:** more providers via ACP (Agent Client Protocol), using its permission requests as the interception point. Every adapter emits the **same** internal event stream (section 6).

### 4.1 Runner internals (Go supervisor + pi sidecar)

**Status:** built, as [Runner and sidecar](../design/runner-sidecar.md) describes, except the Hub tools (Phase 4) and script hooks and gates (Phase 3). Today the runner allows each tool call as long as it holds the lease.

```mermaid
flowchart LR
  HUB[Hub - Go] <-->|WebSocket<br/>runner protocol| RUN
  subgraph RUN[Runner - Go static binary]
    SUP[Supervisor:<br/>leases, heartbeats,<br/>hooks, gates,<br/>workspace checkout]
  end
  SUP <-->|stdio JSON-RPC<br/>one per task| SC
  subgraph SC[Agent sidecar - TypeScript]
    PI[pi SDK session]
    EXT[Extension:<br/>tool.before / tool.after]
    HT[Hub tools:<br/>send_message, memory_*,<br/>ask_user, report]
  end
```

- **Runner (Go):** one static binary. Owns the Hub connection, leases, heartbeats, script hooks, gates, and workspace setup (a fresh clone of the repo per task, in its own work directory). It does **not** start containers or VMs: whatever machine it runs on is the runner (section 5.2).
- **Supervisor:** the runner's own program started once more per session, between the runner and the sidecar. It kills everything the session leaves behind ([ADR-0006](../adr/0006-supervise-each-session-and-keep-credentials-out-of-it.md)).
- **Linux only, for now:** a session needs Linux (glibc, x64 or arm64). The runner does not run tasks on macOS or Windows (section 15.1).
- **Sidecar (TypeScript):** one process per running task, started by the runner. Runs a pi SDK session in the task's workspace.
  - A pi **extension** sends every tool call to the runner as `tool.before` and waits for `allow / deny / modify`, then sends `tool.after`. This is where script hooks plug in.
  - The **Hub tools** are registered as pi custom tools that call the runner, which forwards them to the Hub.
  - The sidecar converts pi's events into the shared event schema (section 6). It holds no state of its own.
- **Packaging (confirmed by the trial):** one Node single-executable app (SEA) **per platform**, built in CI from pinned versions (pi 1.10.0, Node 24.24.0). The trial build ran with no Node installed [ran]. The same `sidecar.cjs` bundle runs on plain Node 24 as dev mode and fallback.
  - Size about 145 MB per platform.
  - **Installed by root** with mode `0711`: the runner's user can run it but not read or change it. Without that, a session with model keys refuses to start, because a command of the agent could otherwise read the keys. The runner itself must not be root, and the host needs `kernel.yama.ptrace_scope` of 1 or more ([ADR-0006](../adr/0006-supervise-each-session-and-keep-credentials-out-of-it.md)).
  - Version stamped at build time (pi reads its version from `package.json` at runtime, so a bundle would report `0.0.0`).
  - Before enabling images or codemode/MCP: embed pi's lazily loaded wasm files as SEA assets.
- **Memory:** about 145-160 MiB per sidecar [ran]. Size runner slots for it (section 7).
- **pi's own `--mode rpc` was rejected** as the base: no modify verdict, no runner-provided Hub tools, fixed event shape [read].
- **Why this split:** Go keeps the long-lived, security-relevant part small and dependency-free; the TypeScript sidecar is thin (about 510 lines in the trial) and replaceable, so an ACP or other runtime adapter later is a second sidecar, not a rewrite.

### 4.2 Provider sign-ins: sign in once, on the Hub
**Status:** planned for Phase 6 and tentative (decision 5, section 15). The repository owner approved this direction on 2026-12-15. It becomes final with an ADR, after the trials of Phase 6. Nothing in this section is built, except what "State today" names.

**Rule:** the Hub holds every provider sign-in and is the only one that refreshes it. A runner gets only what it needs to call the model now. Refresh tokens never leave the Hub, so a new runner needs no login.

**Why not copy refresh tokens to runners:** OpenAI replaces the refresh token at each use, so copies on several machines sign each other out ([OpenAI: self-hosted VMs](https://developers.openai.com/siwc/token-sharing-open-source/self-hosted-vms), [token reference](https://developers.openai.com/siwc/token-sharing-open-source/token-reference)) [read]. Claude Code users report the same ([issue 103325](https://github.com/anthropics/claude-code/issues/103325)) [read: user reports].

```mermaid
flowchart LR
  U[User signs in once<br/>in the Hub UI] --> ACC[Hub: provider account<br/>encrypted, one refresh at a time]
  ACC -->|access token| A[Runner A] --> SA[Sidecar]
  ACC -->|access token| B[Runner B] --> SB[Sidecar]
```

| Provider account | Hub holds | Runner gets | Allowed on |
|---|---|---|---|
| ChatGPT plan ("Sign in with ChatGPT", pi provider `openai`) | Full sign-in; the refresh token lasts 30 days and is renewed at each refresh | Access token, 1 hour | `sandbox` and `host` |
| Claude plan (`claude setup-token`) | 1-year token, nothing to refresh | The same token | **`host` only** until the proxy below exists, because a leaked one could work for up to a year |
| API key (any provider) | The key | The key, per task | `sandbox` and `host` |

- **Separate sign-in:** made for Constellation, never a copy of the laptop's `auth.json` or Claude files. Otherwise a Hub refresh can sign the laptop out.
- **Getting a token:** the runner asks with `credential.get` (section 5) for a task it holds the lease for. The Hub checks the lease, the runner's trust and the account, refreshes if needed, and answers.
- **In the sidecar:** pi's app-owned `CredentialStore`. Its `modify` asks the runner for a current token and never runs pi's own refresh [inferred, trial 1].
- **State today:** the sidecar session can take model keys over a protected socket, but the runner program passes none yet and the Hub has no key store. Through the Hub, only the scripted model and pi's own sign-in on the runner work (section 15.1).
- **Secrecy:** the first token uses the model-key socket from Phase 1. Renewals during a session need a channel with the same protection, because that socket closes at start. Tokens never appear in environment variables, arguments, files, the event log, `pi.event` traces or logs.
- **On a 401:** ask the Hub once for a fresh token, then fail the task with "sign in again". No retry loop.
- **Hub offline:** a running session keeps its current token until it expires. It then waits for the Hub, with the normal lease rules.
- **Removing a runner** stops new tokens at once. A token it already has works until it expires; a Claude plan token must also be revoked with Anthropic.
- **Storage:** encrypted in SQLite, with the encryption key in a file outside the database, so a database backup alone holds no usable sign-in.
- **Only model providers:** git sign-ins are separate. A runner clones with the git sign-in of its own user (section 15.1).
- **Scheduling:** a task whose account isn't allowed on a runner's trust level is not leased there; the queue view says why. Projects get a `sandbox` runner unless their spec says otherwise, so Claude there needs an API key until the proxy exists.
- **Not used:** Codex app-server's `chatgptAuthTokens` mode; OpenAI marks it internal.
- **Open on Claude plans:** [Anthropic's terms](https://code.claude.com/docs/en/legal-and-compliance) describe plan sign-ins for Claude Code and its own apps and don't address a personal self-hosted tool. Its [help page](https://support.claude.com/en/articles/15036540-use-the-claude-agent-sdk-with-your-claude-plan) and pi disagree on whether the use counts against the plan or is billed as extra (trial 3).
- **Later, a proxy for `sandbox` runners:** model calls go through a proxy outside the sandbox that swaps a placeholder for the real token, as [Docker Sandboxes](https://docs.docker.com/ai/sandboxes/configuration/credentials/) does. It then lifts the Claude `host`-only limit.

---

## 5. Runner protocol (Hub ↔ Runner)

**Status:** built ([Hub core](../design/hub-core.md), [Runner and sidecar](../design/runner-sidecar.md)), except the messages whose row names a later phase.

One WebSocket per runner, opened **by the runner** with its token. The WebSocket subprotocol is the version: `constellation.runner.v2`, with `v1` still served. Exact shapes: [runner.schema.json](../../schema/runner.schema.json) ([ADR-0008](../adr/0008-connect-runners-over-a-versioned-websocket-with-fenced-leases.md), [ADR-0009](../adr/0009-harden-the-hub-against-runner-loss-and-restarts.md), [ADR-0011](../adr/0011-add-runner-protocol-v2-for-resent-offers.md), [ADR-0012](../adr/0012-end-a-task-one-heartbeat-before-its-lease.md)).

| Direction | Message | Purpose |
|---|---|---|
| R → H | `hello {runnerId, version, slots, facts, labels}` | Report what this machine is and has (section 5.2), e.g. `labels: [os:linux, arch:amd64, tool:go, gpu]` |
| H → R | `welcome {config: {heartbeatMs, slots}}` | Accept |
| H → R | `lease.offer {taskId, leaseId, attempt, leaseTtlMs, lastSeq, spec}` | Offer a task. Every later message names the **lease**, not the task |
| R → H | `lease.accept` / `lease.reject {reason}` | |
| R → H | `heartbeat {leases}` | Every 5 s by default; a lease lasts three heartbeats |
| H → R | `lease.lost {leaseId}` | Answer to any message for a lease the runner no longer holds |
| R → H | `event {leaseId, event}` → `event.ack {leaseId, seq}` | Agent events (section 6), ordered by `seq`; kept by the runner until acknowledged |
| R → H | `tool.call {leaseId, callId, name, args}` → `tool.result {callId, isError, output}` | Agent called a Hub tool. Defined; the Hub answers with an error until Phase 4 |
| R → H | `hook.result {leaseId, hook, verdict, output}` | Gate and hook outcomes. Defined; refused until Phase 3 |
| H → R | `task.cancel {leaseId}` | User or policy stop |
| R → H | `task.done {leaseId, status, summary, artifacts}` → `task.ack` | |
| R → H | `credential.get {leaseId, account, minValidSeconds}` | Ask for a current access token (section 4.2, Phase 6) |
| H → R | `credential.result {token, expiresAt}` or `{error}` | Never stored as an event, never logged |

- **Repeats are harmless:** every runner message can be sent again, and a runner takes each lease id once per connection.
- **Reconnect:** the runner resends what the Hub has not acknowledged. It buffers up to 16 MiB per lease; past that the task fails.
- **Lost lease:** only the Hub's clock ends a lease. The runner kills the task's processes **one heartbeat earlier**, so a task can be requeued without two copies running. This is a time margin, not a lock: a `git push` the server has already received can still land.
- **What a runner may write:** only the eight event types an agent turn produces. The Hub disconnects a runner that sends any other, such as `task.state`.
- **Hub address:** `https`/`wss` only, except on the same machine; redirects are not followed. `hubd` has no TLS of its own, so put a proxy in front of it.

### 5.2 Runner hosts: any machine, trust set on the Hub

**Status:** matching, trust and the fresh clone are built ([Hub core](../design/hub-core.md#scheduler), [Runner and sidecar](../design/runner-sidecar.md)). Planned: shipping the runner and `runner register` (Phase 6), Coder workspaces and auto-started runners.

A runner is **the runner program on a machine that can reach the Hub**. Podman, Docker, Incus, a cloud VM, a Coder workspace or a laptop are all the same to the Hub; there is no runner "kind".

| What | Who sets it | Examples |
|---|---|---|
| **Facts** | Runner detects at start, sends in `hello` | os, arch, CPUs, free memory, which tools of a fixed list are on `PATH` (git, go, node, podman…). Tool versions are planned: the field exists, the runner leaves it empty |
| **Labels** | Auto from facts (`os:linux`, `arch:arm64`, `tool:go`), plus free labels from the `-labels` flag | `gpu`, `big`, `team:infra` |
| **Trust** | **The Hub, when a person registers the runner** and issues its token; the runner can't change it | `isolation: sandbox` (disposable, nothing personal on it) or `host` (a real machine with your files and sign-ins); optional owner/project allow-list |

- Trust lives with the token on the Hub, because a runner could claim anything about itself. Facts and labels are hints for matching; trust is policy.
- **Toolchains are the host's job.** Want Go builds? Run the runner where Go is installed, or in a container image that has it. The project spec asks for `tool:go`; it never says how to get it.
- **Workspace:** per task, the runner makes a **fresh clone** in its own work directory and removes it when the task ends, so anything the agent did not push is gone. A cache can come later.
- **Shipping the runner:** static binaries per platform, a container image for Podman/Docker, and a systemd unit + cloud-init snippet for VMs. One `runner register` command creates the config and asks the Hub for a token.
- **Coder workspaces** as runners: a dedicated runner template whose startup script installs the runner and registers it, with the token from a Coder secret or parameter, never baked into the image. Register it as `sandbox` only if the template holds no personal sign-ins. Coder's idle auto-stop may count only interactive connections as activity, which could stop a busy runner [inferred, verify]; turn auto-stop off for that template, or use the provisioner below.
- **Auto-started runners** (spin up an Incus or cloud VM per task, stop when idle) are not core. They come later as a **provisioner** plugin point (section 8.4) that creates a machine, starts the runner on it with a one-time token, and removes it when done.
- **`sandbox` describes the machine; the runner adds no sandbox.** The agent's commands run as the runner's user and can read that user's files. Use a disposable machine, or one you trust with every task it gets, and give the runner its own user with no `sudo`.
- **Auth:** each runner has its own token, created with `hubd token runner` (trust, owners, projects and slots are set there) and revocable; UI later.

### 5.1 Sidecar protocol (Runner ↔ Sidecar)

**Status:** built ([Runner and sidecar](../design/runner-sidecar.md)), except the methods whose row names a later phase.

A separate, versioned contract from the event format in section 6, with its own JSON Schema in `schema/`. Newline-delimited JSON-RPC 2.0 over stdin/stdout, with requests in both directions.

| Direction | Method | Kind | Purpose |
|---|---|---|---|
| R → S | `initialize {protocolVersion, cwd, taskId, agentId, model, tools, gateTimeoutMs, traceRaw}` | request | Returns `{protocolVersion, piVersion, piReportedVersion, node, model, tools}` |
| R → S | `prompt {text}` | request | Runs one agent loop; returns final text |
| R → S | `shutdown` | request | Clean exit |
| S → R | `tool.before {callId, name, args}` | request | Runner answers `{verdict: allow / deny / modify, reason, args}` |
| S → R | `tool.after {callId, name, isError, output}` | notification | Executed calls only |
| S → R | `event {...}` | notification | Section 6 events |
| S → R | `pi.event` | notification | Raw pi events, only with `traceRaw: true` (debugging) |
| R → S | `abort`, `steer` | request | Phase 2 |
| S → R | `credential.get {account, minValidSeconds}` | request | Phase 6: renew an access token during a session. Over a channel protected like the model-key socket (section 4.2) |

**Contract rules** (all tested in the trial [ran]):
- **Every executed tool call is gated.** Unknown tools and args that fail schema validation never reach the gate; they return an error to the model and are reported as `tool.finished status=error`.
- **Modify args are validated like model args**, using pi's own schema check. Failure = deny.
- **Fail closed:** a runner error, an unknown verdict or a timeout (default 30 s, settable per session) blocks the call.
- **One prompt at a time** per sidecar; a second `prompt` gets error `-32001`. Follow-ups during a turn use `steer` (Phase 2).
- **stdout carries protocol frames only**; the sidecar sends all other output to stderr.
- **Any invalid message from the sidecar ends the session**, and the task fails.
- **Numbers and keys:** readers refuse repeated JSON keys and whole numbers beyond ±(2^53-1); send larger ids as text ([ADR-0005](../adr/0005-refuse-duplicate-object-members-and-out-of-range-whole-numbers.md)).
- `tool.after` only exists for executed calls; the audit trail of denials comes from `tool.finished`.

---

## 6. Event format (one schema for Hub, Runner and UI)

**Status:** the format, the generated types and the mapping of pi events are built. Today a runner sends only the eight types of an agent turn ([ADR-0008](../adr/0008-connect-runners-over-a-versioned-websocket-with-fenced-leases.md)), and the Hub adds `task.state` and `plugin.state`. The other types are defined, but nothing sends them yet. Fetching the full output of a clipped `tool.output` is planned for Phase 2.

Defined **once** as JSON Schema in `schema/` and **generated** for Go (Hub, runner) and TypeScript (sidecar, UI). CI regenerates and fails on any diff. No hand-copied types.

Every event:
```ts
{
  id: string          // ULID, stamped by the runner's Hub client (or the Hub, for its own events)
  seq: number         // per stream, no gaps; sort by this, not by id
  stream: string      // "task/<id>" from the runner, "task-state/<id>" from the Hub
  ts: string          // stamped by whoever produced the event
  type: EventType
  data: object        // typed per EventType
}
```

Core types:

| Type | Data |
|---|---|
| `turn.started` | agentId, taskId |
| `text.delta` | messageId, delta |
| `thinking.delta` | messageId, delta |
| `message.completed` | messageId, final text, stopReason |
| `tool.started` | callId, name, args (clipped). Means "requested": pi emits it **before** the gate decides |
| `tool.output` | callId, chunk (clipped, full output fetched on expand) |
| `tool.finished` | callId, status `ok / error / denied`, summary, durationMs |
| `approval.requested` | approvalId, action, risk, options |
| `approval.resolved` | approvalId, decision, by |
| `hook.ran` | hook, phase, verdict, durationMs |
| `task.state` | queued / leased / running / gated / done / failed / cancelled |
| `message.sent` | threadId, from, to, text |
| `memory.changed` | scope, key, op |
| `project.proposed` | projectId, proposalId, baseVersion, author, reason, diff, kind `tighten / weaken` |
| `project.changed` | projectId, version, author, reason, diff (section 10) |
| `ui.block` | versioned card: confirm, form, table, log, choice |
| `routine.run` | routineId, runId, scheduledFor, status, reason |
| `workflow.run` / `workflow.step` | runId, version / stepId, attempt, status, answers |
| `plugin.state` | pluginId, version, state `starting / ready / crashed / disabled`, reason |
| `turn.finished` | usage, durationMs, aborted. Derived from pi's `agent_settled` (pi's own `turn_end` fires once per model request, and `agent_end` is not final) |

**ID rule ([ADR-0013](../adr/0013-stamp-events-only-in-the-hub-client.md)):** the sidecar sends only `ts`, `type` and `data`. The runner's Hub client is the single place that adds `id`, `seq` and `stream`; a guard test enforces it.


**UI rules**
- On connect: fetch a **snapshot** of the view, then apply deltas. Built: `GET /v1/snapshot` gives the open tasks and a cursor for `Last-Event-ID` ([ADR-0010](../adr/0010-serve-a-state-snapshot-beside-the-event-stream.md)); an unknown cursor gets `reset`. On gap or reconnect: refetch the snapshot.
- The Hub sends **display-ready** blocks; the UI does no business logic.

### 6.1 How pi events map to ours
As tested in the trial, with pi 1.10.0. `sidecar/src/events.ts` holds the current mapping.

| pi event / hook | Our event | Notes |
|---|---|---|
| (sidecar, on `prompt`) | `turn.started {agentId, taskId}` | The sidecar emits it. pi has no single event for "user turn began". |
| `message_update` / `text_delta` | `text.delta {messageId, delta}` | `messageId` is assigned at assistant `message_start`. |
| `message_update` / `thinking_delta` | `thinking.delta` | Mapped; the trial's scripted model did not exercise it. |
| `message_end` (role assistant) | `message.completed {messageId, text, stopReason}` + usage accumulated | Text blocks only. |
| `tool_execution_start` | `tool.started {callId, name, args (clipped)}` | **Fires before the gate**, so it means "requested". |
| `tool_execution_update` | `tool.output {callId, chunk}` | |
| `tool_execution_end` | `tool.finished {callId, status ok\|error\|denied, summary, durationMs}` | `denied` comes from the gate's record of blocked calls. |
| `agent_settled` | `turn.finished {usage, durationMs, aborted}` | **Not** `agent_end` and not `turn_end`: pi sends `turn_end` once per model request, and `agent_end` is not final. |
| extension `tool_call` hook | `tool.before` (RPC request to the runner) | allow / deny / modify |
| extension `tool_result` hook | `tool.after` (notification) | Executed calls only. |
| `agent_start`, `agent_end`, `turn_start`, `turn_end`, `message_start`, `text_start/end`, `toolcall_start/delta/end`, user/toolResult `message_*` | dropped | They are available raw with `traceRaw: true` for debugging. |
| `queue_update`, `compaction_*`, `auto_retry_*` | not mapped yet | Map them in Phase 2 (e.g. `turn.status`). |

---

## 7. Scheduler and concurrency

**Status:** built ([Hub core](../design/hub-core.md#scheduler)), except the `gated` state (Phase 3), the limit for chat turns (Phase 4), the queue view and the settings screens (Phase 2). The table says where each limit is set today. Until then, the reason why a task waits is in its `task.state` event and in `hub tail`.

- **Task states:** `queued → leased → running → gated → done | failed | cancelled`.
- **Lease:** the Hub offers a task to a runner that matches the project's `runner` block (labels, trust, resources; section 10.2); the runner must heartbeat; a lost lease requeues the task, and it fails after its 3rd lost lease. A task that fails on the runner (bad clone, sidecar crash) is not retried.
- **Resources are reservations:** a runner has free what its `hello` says less what the projects of its running tasks ask for. Real use is not measured.
- **Defaults:** 4 tasks in total, 2 per owner, 1 per project.
- **Slot limits stack**; a task starts only if every level has a free slot:

| Level | Example | Set today in |
|---|---|---|
| Global | 4 running tasks | The limits file of `hubd serve -limits` |
| Per runner | laptop 1, build VM 3 | The runner's `hello.slots`; `hubd token runner -slots` can lower it |
| Per owner | 2 running tasks | The limits file: one default, and a value per owner |
| Per project | 1 running task | `limits.slots` of the project spec, else the default in the limits file |
| Per model provider | N **task starts** per minute | The limits file. The Hub sees task starts, not each model request; no limit by default |

- **Memory per slot:** each running task holds a pi sidecar of about 150 MiB before model or tool output grows [ran]. A runner should advertise no more than about 6 slots per free GiB.
- **Chat turns** (chief, owners talking) do **not** use execution slots; they have their own small limit.
- **Priority:** user-started > chief-delegated > scheduled. FIFO within a priority. The queue knows all three, but today every task is user-started; the others come with Phases 4 and 5.
- **UI (planned, Phase 2):** a queue view showing running / waiting tasks and *why* each is waiting ("project slot full").

---

## 8. Extensibility

**Status:** hooks, gates and MCP are planned; a project that asks for them waits in the queue (section 10.1). The first part of the plugin host is built (section 8.4).

### 8.1 Hook events
`task.queued`, `task.started`, `turn.started`, `tool.before`, `tool.after`, `message.sent`, `task.gate`, `task.finished`, `approval.requested`.

### 8.2 Script hooks (language-agnostic)
- Declared in config (global, owner, the project registry, or a `.hub/hooks.yaml` in the project repo; section 10.3 sets which wins).
- Get the event as JSON on stdin; reply with exit code and optional JSON: `{verdict: allow|deny|modify, reason, patch}`.
- `where: runner | hub`, `timeout`, `matcher` (e.g. tool name or path glob).

```yaml
hooks:
  - on: tool.before
    match: { tool: shell, command: "rm -rf *" }
    run: ./scripts/deny.sh
    where: runner
  - on: tool.after
    match: { tool: edit, path: "**/*.go" }
    run: gofmt -l .
    where: runner
```

### 8.3 Gates
- Hooks that must pass before a task can be `done`: e.g. `make test`, `make lint`, build.
- A failing gate returns the output to the agent for another attempt (with a cap), then fails the task.
- Results are stored as `hook.ran` events: deterministic evidence for reviews.
- Which gates a project has, and where they come from, is set by the project registry (section 10.3).

### 8.4 Plugins (Hub side)
**Status:** the first part is built ([Plugin host](../design/plugin-host.md), [ADR-0017](../adr/0017-run-approved-plugins-as-unsandboxed-child-processes.md)): manifests, approval with `hubd plugin approve`, start, restart and stop, event subscribers, and the call `tasks.get`. The Hub refuses a manifest that asks for anything else, such as a hook or a secret. Planned in Phase 1: the `task.queued` hook, the Go SDK and an example plugin. The other extension points come with the phases in the table.

The plugin interface comes in Phase 1, so every later feature is built on it instead of being bolted on afterwards.

**How a plugin runs**
- **A separate program**, started by the Hub, talking newline-delimited JSON-RPC 2.0 over stdin/stdout: the same pattern as the runner ↔ sidecar contract (section 5.1). Any language works, a crash cannot take the Hub down, and adding one needs no Hub rebuild.
- **Rejected:** Go's `plugin` package (needs the exact same toolchain build, Linux only, can't unload); in-process TypeScript (the Hub is Go); WASM (worth a look later for untrusted plugins, too limited for now).
- **Contract:** JSON Schema in `schema/`, generated for Go and TypeScript plugin SDKs like the event format. Each method carries `@since` / `@experimental`; CI checks the schema against the code.

**Manifest (`plugin.yaml`)**
```yaml
# an example for Phase 5: the Hub refuses `notifier` and `secrets` today
id: ntfy-notify
version: 0.1.0
protocolVersion: 1
command: ./ntfy-notify
provides: [notifier]
subscribes: [task.state]
permissions:
  hub: [tasks.read]          # Hub API calls the plugin may make
  secrets: [NTFY_TOKEN]      # names only, handed over at start
```
- **Planned:** secrets reach the plugin as environment variables at start, never a provider sign-in or key. A hook's `modify` is a JSON merge patch. Hook timeout: 5 s by default, 60 s at most.
- **Built:** the user approves the exact manifest, by its digest; any change to the file needs a new approval. The Hub refuses anything the manifest didn't declare. The approval does not cover the program's content.

**Extension points** (one registry inside the Hub)

| Point | What a plugin adds | Arrives in |
|---|---|---|
| Event subscriber | Reacts to events it subscribed to | Phase 1 |
| Hook | `allow / deny / modify` on hook events (section 8.1); fail closed on timeout | Phase 1 (`task.queued`), Phase 3 (all) |
| Gate catalog entry | Named reusable check (section 10.3) | Phase 3 |
| Tool | Agent-callable tool, routed through the tool bridge | Phase 4 |
| Repo detector | Draft spec rules for a stack (section 10.5) | Phase 4 |
| Slash command | Command in chat | Phase 4 |
| Trigger | Starts tasks, routines or workflows (webhook, schedule, GitHub event) | Phase 5 |
| Notifier | Delivers routine and workflow reports (email, ntfy, Slack) | Phase 5 |
| UI card | `ui.block` data, never plugin-shipped UI code | Phase 7 |
| Provisioner | Creates a machine (Incus, cloud, Coder workspace via its API), starts a runner on it with a one-time token, removes it when idle | Later |

- **Built-ins use the same registry.** The registry is built; nothing built in uses it yet. The Hub's own cron trigger, catalog gates and Go detector register through the same Go interfaces; external plugins go through a JSON-RPC adapter. If a built-in can't be written as a plugin, the interface is missing something.

**Lifecycle:** install (manifest approved) → start → `initialize {protocolVersion, granted}` → register → health ping. A crashed plugin restarts with backoff and is disabled after 5 crashes in a row, until the Hub starts again. Every change emits `plugin.state`.

**Trust:** plugins run on the Hub host as the Hub's user and are not sandboxed. Install only trusted ones. Running them in a container or WASM is a later option.

### 8.5 MCP
- Supported as one more tool source, attachable per agent, owner or project.

---

## 9. Org, messaging and memory

**Status:** planned for Phase 4. Today an owner is only a name in a project's spec.

### 9.1 Org model
```
Chief of staff ─┬─ Owner: Platform ─┬─ project: api
                │   (suite memory)  └─ project: cli
                └─ Owner: Infra ────┬─ project: images
                                    └─ project: incus-tools
```
- **Chief of staff:** the user's single point of contact. Turns requests into work, routes to owners, reports back.
- **Owner:** plans and checks for a suite of projects; dispatches execution tasks; keeps suite memory.
- **Coder / reviewer** (optional roles): execution agents that owners brief; can be different models.

### 9.2 Messaging
- Everything is a **thread** with members. Direct message = 2 members; group chat = N members.
- Delivery receipts and message ids (idempotent sends).
- **Loop guards:** max hops per thread chain, mention-required replies in group chats, per-agent reply budget per hour, and the chief can close a thread.

### 9.3 Memory
| Scope | Who reads | Who writes | Example |
|---|---|---|---|
| Global | everyone | chief, user | "User prefers Conventional Commits" |
| Suite (owner) | owner + its projects' agents | owner | "All infra repos use Incus project X" |
| Project | agents on that project | owner, agents (proposed) | "Integration tests need `make db-up`" |

- Storage: SQLite + FTS5 full-text search; add vector search only if retrieval proves weak.
- Each entry: scope, text, source (thread/task id), author, updatedAt.
- Agents read their scope and all scopes above it; writes outside the agent's own scope go through the owner.

---

## 10. Project registry

One place that says, for each project, **where its tasks run** and **what must pass before they count as done**. The goal: people edit it in the UI, the chief and owners edit it through tools, and both go through the same API, validation and audit trail.

**Status:**

| Part | State |
|---|---|
| Versioned specs, the matching of runners, and the pin at the first lease (10.1, 10.2) | Built: [Hub core](../design/hub-core.md#projects), [ADR-0016](../adr/0016-pin-a-task-to-its-project-version-at-the-first-lease.md) |
| Who may change what | Built: **each client token can change each project**, including its isolation, and nothing asks a second person. So give client tokens only to people, never to agents |
| Gates, the gate catalog and the resolved plan (10.3) | Planned for Phase 3; the rules follow decision 9, which is still proposed |
| Agent edits, the ratchet rule and scopes (10.4), onboarding (10.5) | Planned for Phase 4; the rules follow decision 10, which is still proposed |
| Screens (10.6) | Planned for Phase 2 |

### 10.1 Project spec
- Declarative and versioned. One JSON Schema in `schema/`, generated for Go and TypeScript like the event format (section 6).
- Each save that changes something creates a new numbered version; saving the same spec again writes nothing. A project points at its current version.
- **Nothing secret in a spec:** old versions stay readable. The Hub refuses a repo URL that holds a password.
- **Fields before their phase:** a project with `gates`, `hooks`, `secrets` or `tools.mcp` waits in the queue with a reason until the feature exists. It never runs without them.

```yaml
# example spec
project: api
owner: platform
repo: https://git.example.com/platform/api
branch: main
runner:                  # what the machine must have, not what it is
  labels: [os:linux, tool:go, tool:docker]   # all must match
  isolation: sandbox     # minimum trust: sandbox | host (section 5.2)
  resources: { memoryMiB: 2048, cpus: 2 }    # minimum free
limits: { slots: 1 }
gates:
  - use: go-test         # from the gate catalog
  - use: go-lint
    required: false      # advisory: result recorded, never blocks
  - name: integration
    run: make db-up && make test-integration
    when: done
    timeout: 15m
    maxAttempts: 2
hooks: []                # same format as section 8.2
tools: { mcp: [] }
secrets: [GIT_TOKEN]     # names only; values stay in the Hub key store
```

### 10.2 Runner assignment
**Built** ([Hub core](../design/hub-core.md#scheduler)):
- The spec's `runner` block is the lease requirement: every label present, trust allowed, enough free resources, a free slot. It works like `runs-on` in CI. The scheduler (section 7) matches it against each runner's `hello` labels and its Hub-side trust.
- `isolation: sandbox` allows only runners registered as `sandbox`; `host` also allows `host` runners such as your laptop. A spec that names no isolation gets `sandbox`.
- **`host` is not protected:** whoever has a client token can save a spec with `isolation: host` ([ADR-0016](../adr/0016-pin-a-task-to-its-project-version-at-the-first-lease.md)). The Hub cannot tell a person from a program that has the token.
- A runner's owner/project allow-list (section 5.2) can keep, say, a work laptop to one suite. It is set at registration, so a project spec cannot widen it.
- If no connected runner matches, the task waits with a reason, such as "no runner with labels os:linux, tool:go".

**Planned:**
- Only a person can choose `host`; an agent's change to it needs approval. This is the proposed decision 11 with the proposed decision 10 (Phase 4).
- A single task may ask for **more** isolation than its project, never less. Today a task cannot ask for any.

### 10.3 Gates and the gate catalog
Planned for Phase 3, except where a line says "built".

- **Gate catalog:** reusable named checks with parameters, kept on the Hub, added by the user or by plugins. Examples: `go-test` (`go test ./...`), `go-lint`, `npm-test`, `build`.
- **Gate fields:** `run`, `when` (`done`, or `tool.after` with a match), `timeout`, `required` (blocks `done`) or advisory, `maxAttempts`. Gates run on the runner, in the task's workspace.
- **Pinning (built, [ADR-0016](../adr/0016-pin-a-task-to-its-project-version-at-the-first-lease.md)):** a queued task follows its project's newest spec. Its **first lease** pins the spec and its version on the task, and every retry uses them. Later edits never change a task that has had a lease; to pick up a fix, cancel it and start a new one.
- **Resolved plan (planned):** with gates, the Hub also resolves the pinned spec into a concrete list of gates and stores it on the task. Today a task stores only the pinned spec, and nothing is resolved.
- **Agents cannot move their own goalposts (planned, decision 9, proposed):**
  - Gates come from the registry, not from the agent's working tree.
  - A repo's `.hub/hooks.yaml` is read from the **base commit** only, and it can **add** gates, never remove or loosen a registry gate. A conflicting entry is ignored and flagged.
  - The task view shows the effective plan, and where each gate came from (catalog, spec, repo).

### 10.4 Two ways to edit, one path
Planned for Phase 4 (decision 10, proposed). Today there is one way: `hub project apply`, with a client token. It records the author, the reason and the time, and emits no `project.changed` event yet.

```mermaid
flowchart LR
  UI[Person: Projects screen] --> API
  AG[Chief or owner: project tools] --> API
  DET[Repo detector] --> AG
  API[Registry API: schema validation, scope check] --> CLS{Tighten or weaken?}
  CLS -->|person, or agent tighten| APPLY[New version + project.changed]
  CLS -->|agent weaken| APPR[Approval card for the user] -->|approved| APPLY
```

- **Same path for both:** the same API, the same schema validation and the same events. Every change records author, reason and diff, and any old version can be restored as a new one.
- **Agent tools:** `project_list`, `project_get`, `project_detect` (draft from a repo scan), `project_propose` (returns "applied" or "waiting for approval").
- **Scope:** an owner edits only its own suite's projects; the chief can edit any project; people edit everything.
- **Ratchet rule.** An agent change that makes things stricter applies at once. A weakening one waits for the user's approval:

| Tighten (applies at once) | Weaken (needs approval) |
|---|---|
| Add a gate, or make an advisory gate required | Remove a gate, make a required gate advisory, or change a gate's command, timeout or attempts |
| `host` → `sandbox` | `sandbox` → `host` |
| Lower slot limits or resources | Raise slot limits or resources |
| Remove a secret or MCP tool | Add a secret or MCP tool |
| Pause a project | Create a project (first version) or archive one |

- **Unknown counts as weaken:** any field the classifier table does not list needs approval. The table is code with table-driven tests.

### 10.5 Onboarding a project: detector first, model second
Planned for Phase 4; the baseline run comes with gates in Phase 3.

1. **Detector (deterministic):** scans the repo for `go.mod`, `package.json` scripts, `Makefile` targets, `Dockerfile` or devcontainer, and CI workflow files, and writes a draft spec (required tool labels, catalog gates).
2. **Owner (model):** reads the draft and the repo, fills gaps (e.g. "integration tests need `make db-up`"), and proposes it with a reason.
3. **User:** approves the first version (creating a project always counts as weaken).
4. **Baseline run:** the Hub runs the required gates once on a clean checkout of the default branch. If they fail, the project stays paused and the result goes to the owner, so a later gate failure means the agent's change broke something, not a broken baseline.

### 10.6 UI
Planned for Phase 2; proposals come in Phase 4.

- **Projects list:** owner, required labels, isolation, gates, last baseline and gate results.
- **Spec form:** built from stock shadcn form fields and driven by the spec schema, plus a YAML view for import and export.
- **History:** versions with diff and restore.
- **Proposals:** pending agent changes with their reason and diff, and Approve / Reject (the same approval card as the chat).

---

## 11. Routines and workflows

**Status:** planned for Phase 5, after decision 13, which is still proposed. Only the event types exist in the schema.

Borrowed from OpenBot, which has both. The good parts are kept, and its weak spots (listed in 11.4) are fixed by reusing the event log, the registry's versioning and the plugin points.

- **Routine:** one saved instruction for one agent, plus one trigger. "Every weekday at 8, the infra owner checks for failed CI and reports only if something broke."
- **Workflow:** a small graph of steps (agent turns, execution tasks, checks, approvals) with typed data passed between them, plus triggers. "On a new GitHub issue: triage → coder task on the project → gates → reviewer turn → approval → post result."

### 11.1 Routines
| Field | Meaning |
|---|---|
| `target` | An agent (chief, owner) or a project (runs as an execution task under the project's spec) |
| `instruction` | Self-contained text; snapshotted into every run |
| `trigger` | `schedule` (hourly, daily, weekdays, weekly, monthly, interval ≥ 3 min, cron, once; with `timezone`), `webhook`, `event` (a Hub event, e.g. `task.state failed` on a project), `manual`, or a plugin trigger |
| `report` | `always / when-new / on-failure / never`: a structured field, not free text |
| `overlap` | `skip` (record a skipped run) or `queue-one` (keep at most one waiting) |
| `missed` | `skip` (fold into one "missed N" row) or `run-once` (catch up the newest) after Hub downtime |
| `check` | Optional script that runs first; `{"wake": false}` ends the run without an agent turn (cheap polling) |
| `active` | Paused or running |

- **Runs** are event-sourced like everything else (`routine.run` events): idempotency key `routine:<id>:<scheduledFor>`, instruction snapshot, status `queued / running / needs-attention / succeeded / failed / skipped / missed / cancelled`.
- **Agent context:** a short wrapper ("one run of routine X, local time Y, report rule Z") plus the instruction. The agent ends with an answer, `routine_no_update` (stay quiet), or `routine_report_failure(reason)`.
- **Slots:** routines on agents are chat turns (own small limit, section 7); routines on projects are execution tasks at `scheduled` priority and obey every slot limit.
- **Retries:** a provider that fails to start is retried after 5, 15 and 30 minutes; auth errors are never retried.
- **Results:** each routine has its own thread; reports also go out through notifier plugins (section 8.4). Every status change is visible in the routine's run timeline.
- **Webhooks:** `POST /hooks/<routeId>` on the Hub. Verified with HMAC over `timestamp.deliveryId.body` (timing-safe, clock-skew window) or Standard Webhooks; receipts kept 7 days for dedupe; 512 KiB body limit. The secret lives on the Hub and the agent never sees it. The Hub needs a reachable URL for this (reverse proxy or tunnel), which is a deployment choice.
- **Agent tools:** `routine_list`, `routine_create`, `routine_update`, `routine_delete`, `routine_test`, `routine_no_update`, `routine_report_failure`, `await_event`. Webhook routines and project-target routines can be created only from a turn a person started, and creating one counts as **weaken** under the ratchet rule (section 10.4): it goes to the user's approval card.

### 11.2 Workflows
**Format:** a versioned spec in `schema/` (`formatVersion`), stored with the same versioning, history, diff, restore and proposal path as project specs (section 10.4). A run freezes the version it started on. An unknown step kind blocks the run with "needs a newer Hub", never a silent skip.

| Step kind | Does |
|---|---|
| `agent` | One turn of a chosen agent with a templated prompt |
| `task` | An execution task on a project: runner, slots and gates from its spec |
| `check` | A deterministic script or catalog gate; pass/fail plus output |
| `condition` | Branch `yes / no`: a deterministic check first, an LLM yes/no only if asked |
| `approval` | Waits for the user's approval card; reject stops the run |
| `output` | Post to a thread or notifier |
| `trigger` | Same trigger kinds as routines |

- **Data between steps:** a step may declare typed **answer fields** (text, number, yes/no, list, choice). Later steps read them with `{{name}}` templates. Agents fill them with a `workflow_answer` tool; an answer that doesn't fit the fields gets one fix-up request.
- **Execution:** ready steps run in parallel within slot limits; a step runs when all its active inputs are done; condition edges deactivate the other branch. Loops need an explicit `maxIterations`.
- **Retries:** per-step `maxAttempts` with backoff (OpenBot only retries by hand), plus manual retry and "run from this step" reusing earlier answers.
- **Restarts:** a run's state is rebuilt from its events; nothing important lives only in memory.
- **Overlap:** `skip` or `queue-one`, same as routines, always recorded.
- **Sender:** steps arrive as `sender.kind: workflow` with run and step ids, never disguised as routines.
- **Agent building:** agents edit workflows through `workflow_edit` ops (`add`, `update`, `remove`, `connect`, `disconnect`) with a `baseRevision`. The tool is bound in code to one workflow id, not by prompt. Each edit is a new version; adding steps or checks is tighten, removing an approval, check or gate, or adding a `task` step is weaken (approval card).

### 11.3 UI (keep it cheap)
- Routines: list, run timeline per routine, calendar view later.
- Workflows, first: **spec form + YAML view**, and a **read-only graph** of the run (auto-laid-out, step status colours, click a step to open its task or turn). Built from the same stock components.
- A drag-and-drop canvas editor comes **later, if ever**. OpenBot's canvas alone is about 4,500 lines; it is the kind of UI cost that can sink a project like this. Agents building from chat plus the YAML view cover most needs.

### 11.4 OpenBot weak spots, and the fix here
| In OpenBot | In Constellation |
|---|---|
| Routines event-sourced, workflows in plain tables | Both on the event log; one persistence style |
| "When to notify" is free text | Structured `report` field |
| Overlap is a silent skip | `skip` or `queue-one`, always recorded |
| No automatic step retry | Per-step `maxAttempts` |
| Workflow steps sent as routine deliveries | Own `workflow` sender kind |
| Builder scope enforced only by its prompt | Tool bound to one workflow id in code |
| Some run state only in memory | Rebuilt from events after restart |
| Three graph-like features, two routine stores | One routine model, one workflow model |
| Very large files (up to 9.5k lines) | 500-line soft cap, split by feature |

---

## 12. Data model (first cut)

**Status:** the target. What exists is in [`schema.sql`](../../internal/hub/store/schema.sql), [`projects.sql`](../../internal/hub/store/projects.sql) and [`plugins.sql`](../../internal/hub/store/plugins.sql), with other names and columns in places. Today a task stores its pinned spec, not a resolved plan.

| Table | Key fields |
|---|---|
| `events` | id, stream, seq, ts, type, data |
| `agents` | id, name, role, ownerId, runtime, model, config |
| `owners` | id, agentId, name, limits |
| `projects` | id, ownerId, name, currentVersion, state (active / paused / archived) |
| `project_versions` | projectId, version, spec (JSON, validated), author, reason, ts |
| `project_proposals` | id, projectId, baseVersion, spec, kind (tighten / weaken), author, reason, state, approvalId |
| `gate_catalog` | id, name, run, params, defaults (timeout, required, maxAttempts), source (user / plugin) |
| `threads` | id, kind (dm/group/task), title |
| `thread_members` | threadId, agentId / user |
| `messages` | id, threadId, from, text, ts |
| `tasks` | id, projectId, projectVersion, pinned spec, resolved gates (planned), agentId, state, priority, runnerId, leaseUntil, attempts |
| `runners` | id, name, isolation, allowList, tokenHash (set on the Hub) · facts, labels, slots, version, lastSeen (from `hello`) |
| `memories` | id, scope, scopeId, text, source, author, updatedAt |
| `hooks` | id, scope, on, match, run, where, timeout |
| `routines` | id, target, instruction, trigger, timezone, report, overlap, missed, check, active |
| `workflows` + `workflow_versions` | id, currentVersion / spec, author, reason |
| `routine_runs`, `workflow_runs`, `workflow_steps` | projections of the run events |
| `plugins` | id, version, manifest, granted, state, crashCount, installedBy |
| `provider_accounts` | id, provider, kind (chatgpt-plan / claude-plan / api-key), label, secret (encrypted), expiresAt, state (ok / sign-in-needed), allowedIsolation |
| `approvals` | id, taskId, action, risk, decision, by |

SQLite first (WAL mode, pure Go driver, one Hub process per database; [ADR-0007](../adr/0007-keep-hub-state-in-sqlite-through-a-pure-go-driver.md)). The event log is append-only and has no clean-up yet. Postgres only if several Hubs or heavy concurrency ever appear.

---

## 13. UI

**Status:** planned for Phase 2; the desktop shell for Phase 6.

### 13.1 Stack
- React + Vite + Tailwind + **stock** shadcn components, themed through design tokens only.
- Markdown streaming: Streamdown (handles half-finished markdown).
- Desktop: a shell around the same page. **Electron** is the tentative choice (decision 4). Mobile: PWA (installable web app).
- Platform differences go through one typed `Bridge` interface (notifications, file pickers, keychain), with optional members per shell.

### 13.2 Screens
| Screen | Shows |
|---|---|
| Chief chat | Main conversation with the chief of staff; approvals inline |
| Org | Owners → projects, their memory, limits, hooks |
| Projects | Registry list (owner, required labels, gates, last gate result); spec form; version history with diff and restore; pending agent proposals (section 10.6) |
| Threads | Agent DMs and group chats (read-only or join) |
| Task board | Queue, running, gated, done; why a task waits |
| Task view | Live transcript: text, thinking, folded tool calls, hook/gate results |
| Runners | Connected runners, slots, labels, health, revoke |
| Settings | Limits, provider accounts (sign in, state, expiry, sign out; section 4.2), plugins, hooks |

### 13.3 Rules that keep the UI healthy
1. The UI only renders events; no business logic.
2. Every component built first in **Storybook** from **recorded event files**.
3. A **scripted fake model** drives end-to-end tests (deterministic, free).
4. Streaming: update only the active message, flush once per animation frame.
5. A one-page `DESIGN.md`: sizes, spacing, "which component for what".
6. Files capped around **500 lines**; split state by feature, not one global store file.

---

## 14. Build plan

Each phase is usable on its own and ends with checks that can be run, not judged.

### Phase 1: Hub, one runner, one agent (no UI)
- **Trial: done 2026-12-14.** All 4 checks passed: stdio JSON-RPC, the tool gate, event mapping, and the single executable on a host without Node.
- **Implements:** [Hub core](../design/hub-core.md), [Runner and sidecar](../design/runner-sidecar.md), [Command-line client](../design/cli.md), [Plugin host](../design/plugin-host.md). Contracts: [events.schema.json](../../schema/events.schema.json), [sidecar.schema.json](../../schema/sidecar.schema.json), [runner.schema.json](../../schema/runner.schema.json), [project.schema.json](../../schema/project.schema.json), [api.schema.json](../../schema/api.schema.json), [snapshot.schema.json](../../schema/snapshot.schema.json), [plugin.schema.json](../../schema/plugin.schema.json).
- Hub (Go): event log, tasks table, scheduler with slot limits, runner WebSocket, SSE stream, token auth.
- Runner (Go) + sidecar (TS): hello / lease / heartbeat / events / done; runs a pi session on a local checkout; stamps event ids (ULID) and `seq`.
- `schema/` with JSON Schema for the event format (section 6) **and** the sidecar protocol (section 5.1), with generators for Go and TypeScript.
- Per-platform sidecar SEA built in CI from pinned pi and Node versions.
- pi-ai's scripted `fauxProvider` as the test model for contract tests (no network, no credentials).
- CLI client (Go): `hub task new`, `hub tail <task>`, `hub project apply`, `hub project get`. List and cancel commands come later.
- Registry core (section 10): project spec JSON Schema in `schema/`; `projects` + `project_versions`; `hub project apply -f project.yaml` and `hub project get`; the scheduler leases by the spec's `runner` block, and the first lease pins the spec on the task. The resolved plan comes with gates in Phase 3.
- Plugin host skeleton (section 8.4): extension registry, `plugin.yaml` manifest, JSON-RPC stdio host with `initialize`, restart with backoff; event subscriber and `task.queued` hook points; plugin schema in `schema/` with a Go SDK.
- **Progress, 2026-12-15:** schemas, Hub core, runner, sidecar, CLI, registry and the first part of the plugin host are merged, main CI is green. Open: the `task.queued` hook, the Go SDK, the example plugin, and the real-model and no-Node runs. Ticks below: the named test exists and main's CI passed [read].
- **Done when:**
  - [x] Trial: deny/modify gate, event mapping, and SEA on a host without Node [ran].
  - [ ] An example plugin receives `task.state` events, and its `task.queued` hook can deny a task (test).
  - [ ] A plugin that hangs past its timeout counts as deny; one that crashes is restarted, then disabled after N crashes, and the Hub keeps running (test).
  - [x] A plugin call outside its granted manifest permissions is refused (test).
  - [ ] One real-model run passes the same gate and event tests (not done in the trial).
  - [ ] The SEA is rerun on a host without Node after the trial's gate fix (the trial's Incus run predates it).
  - [x] A task started from the CLI runs on a runner and streams events to `hub tail` (scripted model; not yet tried outside the tests and CI).
  - [x] With global limit 1, a second task waits in `queued` until the first finishes (test).
  - [x] Killing the runner mid-task requeues the task after the lease timeout (test).
  - [x] Event schema is defined once and generated for Hub, runner and CLI (CI check).
  - [x] A project needing `tool:podman` waits with reason "no runner with labels tool:podman" while only a runner without it is connected, and starts when one connects (test).
  - [x] A `sandbox` project never leases to a runner registered as `host`, even if that runner's `hello` claims more (test).
  - [x] Editing a project spec mid-task leaves the running task on its pinned `projectVersion` (test).
  - [x] An invalid spec is rejected with the schema error, and no version is written (test).

### Phase 2: UI
- **Implements:** a UI design doc, to be written first. It builds on the [event stream](../design/hub-core.md#event-stream) and the [snapshot](../design/hub-core.md#snapshot) of the Hub. Contracts: [events.schema.json](../../schema/events.schema.json), [snapshot.schema.json](../../schema/snapshot.schema.json), [api.schema.json](../../schema/api.schema.json), [sidecar.schema.json](../../schema/sidecar.schema.json).
- Recorded event fixtures + scripted fake model (pi-ai `fauxProvider`).
- Map pi's `queue_update`, compaction and retry events (e.g. `turn.status`); add `abort` and `steer` to the sidecar protocol.
- Storybook: session list, message list, message (text/thinking/tool), tool fold, approval card, composer, task board, projects list, project spec form, version diff.
- Wire to SSE with snapshot + delta and reconnect. Serve as PWA.
- **Done when:**
  - [ ] Every component has stories at 360 px and 1280 px, light and dark.
  - [ ] An end-to-end test with the fake model shows a full turn including a tool call and an approval.
  - [ ] Dropping and restoring the connection mid-stream leaves the transcript correct (test).

### Phase 3: Hooks and gates
- **Implements:** a design doc for hooks and gates, to be written first, with an ADR for decision 9. It changes [Hub core](../design/hub-core.md#scheduler), [Runner and sidecar](../design/runner-sidecar.md#design) and [Plugin host](../design/plugin-host.md). Contracts: [project.schema.json](../../schema/project.schema.json) (`gates`, `hooks`), [runner.schema.json](../../schema/runner.schema.json) (`hook.result`), [events.schema.json](../../schema/events.schema.json) (`hook.ran`), [plugin.schema.json](../../schema/plugin.schema.json) (`hook`).
- Script hooks on runner and Hub; `.hub/hooks.yaml` per project; gates before `done`.
- Gate catalog; gates resolved from the registry at lease time; repo file read from the base commit and add-only; baseline gate run for new projects (section 10).
- **Done when:**
  - [ ] A `tool.before` deny hook blocks a matching shell command (test).
  - [ ] A failing `make test` gate sends output back to the agent, and fails the task after N attempts (test).
  - [ ] Hook runs appear as `hook.ran` events in the task view.
  - [ ] An agent that deletes a gate from `.hub/hooks.yaml` in its working tree still has that gate run before `done` (test).
  - [ ] A repo file that tries to remove or loosen a registry gate is ignored for that gate and flagged in the task view (test).

### Phase 4: Org, messaging, memory
- **Implements:** a design doc for org, messaging and memory, to be written first, with ADRs for decisions 10 and 11. It changes [Hub core](../design/hub-core.md#projects), [Runner and sidecar](../design/runner-sidecar.md#design) and [Plugin host](../design/plugin-host.md). Contracts: [runner.schema.json](../../schema/runner.schema.json) (`tool.call`), [events.schema.json](../../schema/events.schema.json) (`message.sent`, `memory.changed`, `project.proposed`, `project.changed`), [project.schema.json](../../schema/project.schema.json).
- Chief, owners, projects; tool bridge for `send_message`, `memory_*`, `ask_user`; threads and group chats; loop guards; scoped memory.
- Registry agent tools (`project_list`, `project_get`, `project_detect`, `project_propose`), the tighten/weaken classifier, and the repo detector (section 10.4-10.5).
- **Done when:**
  - [ ] The chief delegates to an owner, the owner dispatches an execution task, and the result comes back to the chief (scripted test).
  - [ ] A group chat with 3 agents stops at the hop limit (test).
  - [ ] A project agent can read suite and global memory but not another suite's (test).
  - [ ] An agent proposal that adds a gate applies at once; one that removes a required gate waits for the user's approval and changes nothing until approved (test).
  - [ ] Every change in the classifier's table (section 10.4) is sorted as tighten or weaken as listed (table-driven test).
  - [ ] The detector turns fixture repos (Go, Node, Makefile, mixed) into the expected draft specs (golden-file tests).
  - [ ] An owner cannot propose changes to another owner's projects (test).

### Phase 5: Routines and workflows
- **Implements:** a design doc for routines and workflows, to be written first, with an ADR for decision 13. It changes [Hub core](../design/hub-core.md#new-tasks) and [Plugin host](../design/plugin-host.md). Contracts: [events.schema.json](../../schema/events.schema.json) (`routine.run`, `workflow.run`, `workflow.step`), [plugin.schema.json](../../schema/plugin.schema.json) (`trigger`, `notifier`). The workflow spec needs a new schema.
- Routines (section 11.1): schedule, webhook, event and manual triggers; `report`, `overlap`, `missed` and `check`; run timeline; agent tools; built-in schedule trigger registered as a plugin point.
- Workflows (section 11.2): spec with versions and proposals; step kinds `agent`, `task`, `check`, `condition`, `approval`, `output`; answer fields; per-step retries; read-only run graph and YAML view.
- **Done when:**
  - [ ] A schedule routine fires at the right local time across a DST change, and a missed window under `missed: skip` leaves one "missed N" row (test with a fake clock).
  - [ ] A `check` that answers `{"wake": false}` ends the run with no agent turn (test).
  - [ ] A second fire while a run is open is recorded as skipped (`skip`) or waits as one queued run (`queue-one`) (test).
  - [ ] A webhook with a bad signature gets 401, a replayed delivery id is deduped, and a good one starts one run (test).
  - [ ] A workflow `agent → task → check → approval → output` runs end to end with the fake model; the `task` step obeys project slots and gates (scripted test).
  - [ ] Killing the Hub mid-run and restarting resumes the workflow from its events (test).
  - [ ] An agent's `workflow_edit` on a different workflow id is refused in code (test).

### Phase 6: Runner packaging, provider sign-ins and the desktop shell
- **Implements:** design docs for provider sign-ins and for the desktop shell, to be written first, with ADRs for decisions 4 and 5. It changes [Hub core](../design/hub-core.md#tokens) and [Runner and sidecar](../design/runner-sidecar.md#installing-the-sidecar), and builds on [ADR-0006](../adr/0006-supervise-each-session-and-keep-credentials-out-of-it.md). Contracts: [runner.schema.json](../../schema/runner.schema.json) and [sidecar.schema.json](../../schema/sidecar.schema.json); neither has `credential.get` yet.
- Runner shipping (section 5.2): per-platform binaries, a container image, a systemd unit and cloud-init snippet, `runner register`.
- Provider sign-ins on the Hub (section 4.2): accounts, refresher, `credential.get`, sidecar `CredentialStore`, Settings page. **Trials first,** because the design depends on them:
  1. A custom `CredentialStore` with a fake Hub: expiry, 401, Hub offline, two runners at once. No real account.
  2. One real ChatGPT sign-in, with two runners working past the one-hour expiry. Needs the owner to sign in.
  3. One small Claude plan run through pi; the owner checks where it is billed. Needs the owner's token.
- Desktop shell, tentatively Electron (decision 4), with the `Bridge` interface (token held by the main process, never the page).
- **Done when:**
  - [ ] A newly registered runner with no sign-in on it completes a task on a ChatGPT plan.
  - [ ] Two runners that ask at the same moment for an expired account cause exactly one refresh, and both get a working token (test with a fake provider).
  - [ ] A session that outlives its access token continues with a renewed one (test with a fake clock).
  - [ ] No refresh token is ever sent to a runner, and no token of any kind appears in events, logs, arguments or environment (test scans for planted values).
  - [ ] A runner without the task's lease, or a removed runner, is refused a token (test).
  - [ ] A task on a Claude plan account is never leased to a `sandbox` runner, and the queue says why (test).
  - [ ] The same task runs unchanged on a laptop, in a Podman container and in an Incus VM, picked only by labels and trust (test per host).
  - [ ] `runner register` on a fresh Linux machine ends with a connected runner that can take model keys: own user, sidecar installed by root, `ptrace_scope` checked (section 4.1).
  - [ ] The desktop app is the same page as the web UI, with no forked components.

### Phase 7: Plugin API v1 (stable)
- **Implements:** [Plugin host](../design/plugin-host.md). Contracts: [plugin.schema.json](../../schema/plugin.schema.json), [events.schema.json](../../schema/events.schema.json) (`ui.block`).
- The interface has existed since Phase 1, and each phase added its extension points. This phase freezes v1: `ui.block` cards, a TypeScript SDK, install/approve UI in Settings, docs, and removing `@experimental` from what is ready.
- **Done when:**
  - [ ] An example plugin adds a tool, a hook, a gate and a card, installed without a Hub rebuild.
  - [ ] Every built-in extension (cron trigger, catalog gates, detectors) is registered through the same registry (test lists them).
  - [ ] The plugin schema is checked against the code in CI, and a v1 plugin built in Phase 1 style still loads (compatibility test).

### Later / ideas
- More providers via ACP. Per-provider rate limits in the UI. Optional reviewer role with cross-model review. Native mobile shell (Capacitor) if the PWA falls short.

---

## 15. Decisions

| # | Decision | Choice | Status | Why |
|---|---|---|---|---|
| 1 | Agent runtime | **pi SDK** | Built; [ADR-0004](../adr/0004-ship-the-sidecar-as-a-node-single-executable.md) packages it | Extension gate on every tool call |
| 2 | Hub language | **Go** | Built; [Hub core](../design/hub-core.md) | Contract is the generated schema |
| 3 | Runner packaging | **Go static binary + bundled TypeScript pi sidecar** (section 4.1) | Built; [ADR-0004](../adr/0004-ship-the-sidecar-as-a-node-single-executable.md) | Shares protocol code with the Hub; one binary for any host; runtime stays swappable |
| 4 | Desktop shell | **Electron** | **Tentative:** no ADR yet, not built (Phase 6) | Same page as web and PWA |
| 5 | Secrets (revised 2026-12-15) | **Provider sign-ins and API keys both live on the Hub, the only one that refreshes; runners get access tokens or keys per task** (section 4.2) | **Tentative:** no ADR yet, not built (Phase 6, after its trials) | Sign in once; new runners need no login; copied refresh tokens sign each other out |
| 6 | Database | **SQLite (WAL)** | Built; [ADR-0007](../adr/0007-keep-hub-state-in-sqlite-through-a-pure-go-driver.md) | Postgres only if needed later |
| 7 | Sidecar delivery (from the trial) | **Per-platform Node SEA**, pinned pi 1.10.0 and Node 24.24.0; `sidecar.cjs` on Node 24 as dev mode and fallback | Built; [ADR-0004](../adr/0004-ship-the-sidecar-as-a-node-single-executable.md) | Ran with no Node installed; fastest start (~240 ms); one artifact, one hash |
| 8 | Event ids (from the trial) | **The runner's Hub client stamps ULID `id`, `seq` and `stream`**, nothing else does ([ADR-0013](../adr/0013-stamp-events-only-in-the-hub-client.md)) | Built; [ADR-0013](../adr/0013-stamp-events-only-in-the-hub-client.md) | One place orders each stream; sidecar stays stateless |
| 9 | Project config authority | **Hub registry is the source of truth**; repo `.hub/hooks.yaml` can only add, read from the base commit | **Proposed.** The registry is built; the rule for the repo file is not (Phase 3) | Agents cannot weaken their own checks |
| 10 | Agent edits to the registry | **Ratchet:** stricter changes apply at once; weaker ones need the user's approval | **Proposed.** Not built (Phase 4) | Agents stay useful at setup without lowering the bar |
| 11 | Default isolation | **`sandbox`** (runners registered as disposable) for new projects; `host` is opt-in by a human | **Proposed.** The `sandbox` default is built; "only a person picks `host`" is not (Phase 4) | Safe default; the laptop is a deliberate choice |
| 12 | Hub plugins | **Out-of-process, JSON-RPC over stdio, manifest with granted permissions; interface from Phase 1** | **Accepted;** [ADR-0017](../adr/0017-run-approved-plugins-as-unsandboxed-child-processes.md). The first part is built; hooks and the other extension points are not | Any language, crash-isolated, no rebuild; same pattern as the sidecar |
| 13 | Routines and workflows | **Borrow OpenBot's model; both event-sourced; structured report/overlap fields; workflows versioned like project specs; YAML + read-only graph before any canvas** | **Proposed.** Not built (Phase 5) | Proven model, minus its weak spots; keeps UI cost low |
| 14 | Runner hosts (2026-12-15) | **Any machine that runs the runner and reaches the Hub**; no runner kind; match by labels; trust set on the Hub at registration | Matching and trust are built; [Hub core](../design/hub-core.md#scheduler). Packaging is not (Phase 6) | Podman, Incus, cloud VM and laptop are all the same; the runner stays simple |

**Tentative** means that the owner chose the direction, but no ADR records it and it can still change; the phase that builds it writes the ADR first. **Proposed** means that the owner has not confirmed it yet (question D below), also where a part is already built. Decisions made while building are in the [ADRs](../README.md#decisions-adrs), from 0004 on.

### 15.1 Open questions
The repository owner decides these. An answer that changes the architecture becomes an ADR.

| # | Question | Today | Recommendation |
|---|---|---|---|
| A | When do Hub-held **API keys** reach runners? | No phase before 6 builds it. Until then a real model needs pi's own sign-in on the runner | Build the API-key part right after Phase 1; keep plan sign-ins in Phase 6 |
| B | **macOS and Windows runners?** | Sessions need Linux; a Mac or Windows laptop needs a Linux VM or container | Stay Linux-only for now; decision 14 then means "any Linux machine" |
| C | **Git sign-in** for private repos on new runners | Each runner uses the git sign-in of its own user, so a new runner still needs one | Hand out a short-lived git token per task, in the same phase as A |
| D | Decisions 9, 10, 11 and 13 | Proposed, not confirmed one by one. Parts of 9 and 11 are built; the controls in 9, 10 and 11 that limit agents are not | Confirm as they are |

---

## 16. Risks

| Risk | Mitigation |
|---|---|
| UI drift and breakage (the part most likely to fail) | Generated schema, Storybook-first, fake model, snapshot + delta |
| Agents chatting in loops | Hop limits, mention-required replies, reply budgets |
| God files (seen in all three reference projects) | 500-line soft cap, split by feature |
| Runtime lock-in | One internal event stream; adapters translate into it |
| pi SDK changes or bundling issues | Pin the pi version; sidecar stays thin; Node 24 fallback on runner hosts |
| pi's wasm files (images, codemode) missing from the SEA | Embed them as SEA assets before enabling those features; retest images with a real vision model |
| In the SEA, `process.execPath` is the sidecar itself, so pi code that spawns "node" re-runs it [inferred] | Audit before enabling subagents or codemode |
| SEA is glibc-only; `postject` is still alpha | Separate musl build if Alpine hosts matter; recheck when the Node pin moves |
| The agent's commands run as the runner's user | Disposable or trusted hosts only; own user, no `sudo`; keys kept out of environment, files and core dumps ([ADR-0006](../adr/0006-supervise-each-session-and-keep-credentials-out-of-it.md), [ADR-0014](../adr/0014-lock-the-session-core-limit-with-seccomp.md), [ADR-0015](../adr/0015-close-session-protocol-pipes-with-sockets.md)) |
| Runner security | Per-runner tokens, outbound-only connections, trust set on the Hub at registration, not claimed by the runner; `sandbox` runners for untrusted work |
| The Hub will hold every provider sign-in (tentative, decision 5) | Encrypted, with the key outside the database; refresh tokens never leave the Hub; tokens never in events or logs |
| A model token leaks from a runner | ChatGPT tokens last 1 hour; Claude plan tokens only on `host` runners until the proxy exists |
| A provider changes its sign-in or disallows this use | API keys always work as the fallback; accounts are one swappable part |
| An agent weakens its own gates to finish a task | Planned (decisions 9 and 10, proposed): gates come from the registry, pinned at lease time; repo file is add-only from the base commit; weakening needs the user's approval. Until then: no client token for agents |
| Tighten/weaken misclassified, letting a weakening change through | Planned: the classifier is a fixed table with table-driven tests; any field not in the table counts as weaken |
| A plugin hangs, crashes or misbehaves | Timeouts fail closed; restart with backoff, then disable; permissions limited to the manifest |
| Plugin API churns before it settles | Everything `@experimental` until Phase 7; schema versioned; compatibility test |
| Plugins are not sandboxed on the Hub host | Install only trusted plugins; container or WASM isolation later |
| Registry spec and repo file drift apart | The UI shows the merged, effective plan per task, with each gate's source |

---

## 17. Reference projects (patterns borrowed)

| Pattern | From |
|---|---|
| DB as truth, UI as projection; versioned `uiBlock` cards; lazy tool discovery; mailbox for agent messaging | [OpenBot](https://github.com/nightly-labs/openbot) |
| Server-side projection into display-ready blocks; SSE with fallback; scripted fake model; versioned public types file | [pi-pocket](https://github.com/TannerMidd/pi-pocket) |
| One page in many shells via a typed `Bridge`; SSE with replay; cheap streaming render; stock shadcn with tokens; one gate for every tool call | [pine](https://github.com/pmndre/pine) |

---

## References

- Implements: [Hub core](../design/hub-core.md), [Runner and sidecar](../design/runner-sidecar.md), [Command-line client](../design/cli.md), [Plugin host](../design/plugin-host.md), [schema/README.md](../../schema/README.md). Later phases have no design docs yet; each one adds its own.
- Current phase: [roadmap, Phase 1](roadmap.md#phase-1--hub-one-runner-one-agent)
