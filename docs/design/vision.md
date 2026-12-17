# Product vision

Status: Approved by the owner on 2026-12-15, with the roadmap, in
[pull request 64](https://github.com/bketelsen/constellation/pull/64).

## Who it serves

One person who maintains the repositories of a GitHub organization, with coding
agents doing most of the work. They want approved work to keep moving while they
are away, and to spend their own time on decisions.

## What they should be able to do

**Approve work, walk away, come back to something to decide on.** They put a label
on an issue, or ask for a change in chat. Later there is a pull request with green
checks and a review by a model of another vendor, marked `ready-for-human`. Or
there is a plain account of what is blocked and what would unblock it. Nothing
ends in silence.

**See what needs them, on any screen.** One page, also on a phone, shows what waits
for them, what is moving and who has the next step. It shows recorded state, not an
agent's memory of it.

**Talk to one chief of staff.** The chief answers from the same records, starts work
that the owner asks for, and routes the rest. The owner does not have to manage
each agent.

**Choose from good proposals.** A steward looks after a group of repositories,
remembers what it learned there, and proposes work with evidence. Nothing that an
agent proposes starts until the owner picks it. A picked batch runs as a shift and
ends with a report.

## What it must be better at

The owner stopped using earlier tools for four reasons. Each is a requirement here:

| Why earlier tools ended | What Constellation does |
| --- | --- |
| Work stalled or got lost | Code, not an agent, owns each delivery. An open one always has a next step and a deadline, and a restart resumes it |
| The UI was poor | The "what needs me" page comes before chat and shifts, and shows the same records that the engine acts on |
| Too slow or too costly | The process grows with the risk of the change. Review rounds and time have limits, and each delivery shows its time, rounds and tokens |
| Too rigid to change | Roles, models, limits and merge rules are settings, for each project where it matters. A model program is one adapter |

## Scope

Agreed with the owner on 2026-12-15:

- Delivery on GitHub is the core: issue, code, checks, review, pull request, label.
- One owner, self-hosted, one web app on the owner's private network.
- Vendor programs (Claude Code, Codex) with the owner's own plans, and pi for API
  keys and local models.
- A change waits for the owner's merge by default. The owner can turn on automatic
  merges for a repository, a plan or a risk level
  ([ADR-0025](../adr/0025-let-the-hub-merge-only-by-a-rule-of-the-owner.md)).

Left out:

- Group chats between agents, and chats with each single agent.
- A visual workflow builder.
- Desktop and native mobile apps. The web app installs on a phone.
- Several users, billing, and hosting for others.
- Tags and releases. A person does them.

Open questions are in the [roadmap](../plans/roadmap.md#open-questions).

## References

- Decisions: [ADR-0018](../adr/0018-deliver-changes-through-a-state-machine-in-the-hub.md),
  [ADR-0019](../adr/0019-run-vendor-agent-programs-beside-pi-in-a-sandbox.md),
  [ADR-0025](../adr/0025-let-the-hub-merge-only-by-a-rule-of-the-owner.md),
  [ADR-0037](../adr/0037-let-stewards-look-in-a-sandbox-and-only-return-ideas.md)
- Beside it: [Stewards](stewards.md) (the notebook, looks and ideas are built, schedules and shifts are planned)
- Plan: [Roadmap](../plans/roadmap.md)
