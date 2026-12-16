# 0030 — Let the chief read and prepare, and the owner tap

- **Status:** Proposed
- **Date:** 2026-12-16

## Context

- [Phase 5](../plans/roadmap.md#phase-5--the-chief) is a chat with one chief of staff in the web
  app. It answers from the Hub's records, and it can start work that the owner asked for, change the
  order and stop work. It cannot approve a proposal, change a merge rule or skip a check.
- Most of the repositories are public. Anybody can write the title of an issue or of a pull request
  there, and the chief reads them. No prompt reliably keeps a model from following a text that it
  reads.
- [ADR-0018](0018-deliver-changes-through-a-state-machine-in-the-hub.md) says that only the owner
  starts coding work, and that what an agent proposes waits for the owner.
  [ADR-0022](0022-pair-each-browser-and-let-events-only-signal.md) makes a start in a paired browser
  an approval of the exact title and text that were on the screen.
- The owner has subscriptions and no API billing, and does not want an expensive model by default.
  The sign-ins are on the runners, and the Hub has none
  ([ADR-0019](0019-run-vendor-agent-programs-beside-pi-in-a-sandbox.md)).
- A task needs a project, a checkout and a free slot. A coding step can hold a runner's only slot
  for two hours. A question in a chat wants an answer in seconds, and has no project.
- The event log is append-only, so nothing in it can be deleted because the owner asks for it.
- A probe on 2026-12-16 ran Claude Code 2.1.346 in a bubblewrap sandbox against a local server that
  played the model. With no tools of its own and one MCP server of ours, the program said that it
  had only our tool, its own sandbox was on, the MCP server reached a Unix socket, and the text came
  in parts. The whole turn with one tool call took 0.3 s on a development machine, without the time
  of a model.

## Decision

- **The chief changes nothing.** It reads records, and it can prepare an action, which is an
  *offer*. The page shows an offer as a card with a button, and draws it from the Hub's records and
  not from the chief's words. Only the owner's tap does it, through the same endpoints and rules as
  the buttons on the other pages.
- **The Hub enforces this by what it has.** The chief's tools are functions of the Hub that get an
  interface without any method that changes something. There is no tool and no kind of offer for a
  proposal's approval, a merge rule, a check, a project, a token or a drain.
- **A turn is one run of Claude Code on a runner,** in the sandbox of ADR-0019, with none of the
  program's own tools: no shell, no files and no web. Its tools are those of the Hub, which it
  reaches through the runner.
- **The model is named in the settings,** like every other one. Without it there is no chief.
- **A turn is not a task.** It has a table of its own, no project, no checkout and no slot. A runner
  asks the Hub for the next turn over HTTP, beside its tasks, and one turn runs at a time. Only a
  runner that was registered for it gets turns, because a turn has text of every project.
- **The conversation is in the Hub,** not in the program. Each turn starts fresh, with the newest
  messages, the owner's notes, and what the home page shows at that moment.
- **The conversation is not in the event log,** so that it can be deleted.
- **An answer names the records that it comes from.** The Hub accepts only those that it gave to
  this turn, and the page shows each with its state now.
- **Nothing runs unless the owner asks.** The chief has no turns of its own.

## Consequences

- A text of a stranger can make the chief say something wrong. It cannot make it do anything. What
  stands between such a text and a change is the owner, who reads the card before the tap.
- Each change takes one tap, also when the owner has just asked for it in words.
- The chief shares the plan's limit with the coders. At the limit it says until when, and all other
  pages work without it.
- A turn can be run again after a runner was lost, because it has no side effects. Each run has an
  id, so that a late word of the older one changes nothing.
- The runner protocol and the scheduler do not change. The Hub gets a second, smaller way to give
  work to a runner.
- A runner has to be registered again before it can take turns.
- A request in chat that has no issue yet becomes an issue at GitHub, which is public in a public
  repository.

## Alternatives considered

- **Tools that change something at once:** no tap, as the roadmap's text can be read. But then a
  title in a public repository is one model's mistake away from a start or a cancel.
- **A tap only after the chief has read a stranger's text:** the home page has such titles, so
  nearly every turn would need it, and the rule would be hard to see.
- **A model API called by the Hub:** faster to build and to answer, but it needs an API key and puts
  it beside the key of the GitHub App.
- **A turn as a task:** leases, events and limits are there already. But a task needs a project,
  waits behind coding steps and drains, and is tried again by itself. Each of these would need an
  exception in the code that keeps deliveries safe.
- **A session that stays open between messages:** it saves the start, which is short, and keeps the
  conversation where a restart loses it.
- **pi in its sidecar:** the runner already answers for each of its tool calls, but it needs an API
  key or a local model.

## References

- Shapes: [Chief](../design/chief.md), [Web app](../design/web-app.md), [Roadmap](../plans/roadmap.md#phase-5--the-chief)
- Builds on: [ADR-0018](0018-deliver-changes-through-a-state-machine-in-the-hub.md), [ADR-0019](0019-run-vendor-agent-programs-beside-pi-in-a-sandbox.md), [ADR-0022](0022-pair-each-browser-and-let-events-only-signal.md)
