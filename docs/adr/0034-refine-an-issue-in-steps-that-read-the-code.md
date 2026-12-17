# 0034 — Refine an issue in steps that read the code

- **Status:** Accepted
- **Date:** 2026-12-16

## Context

- The owner wants a button "Refine" on the page of an issue: an agent chats with the owner about the
  issue and ends with a better text of it. A change of a low risk gets no plan, so its coder has
  nothing but that text ([Refining an issue](../design/chief.md#refining-an-issue)).
- The agent has to read the code, or it asks the owner what the repository already says.
- [ADR-0030](0030-let-the-chief-read-and-prepare-and-the-owner-tap.md) gives the chief text of every
  project, and therefore no files, no shell and no checkout. Its program runs beside the slots of a runner, and answers in seconds.
- [ADR-0019](0019-run-vendor-agent-programs-beside-pi-in-a-sandbox.md) and
  [ADR-0020](0020-give-a-runner-github-access-for-one-lease.md) have built what reads code: a step of a
  delivery gets a sandbox with a checkout, the project's tools and its network, and only a coding step gets
  access to push. A plan is such a step that changes nothing.
- Reading a repository takes minutes. An owner who has asked for it leaves the page.
- Most repositories are public, and many issues were written by somebody else. What such a text says
  can mislead an agent. ADR-0018 therefore lets no text reach an agent that the owner has not approved.
- GitHub keeps the older versions of an issue's text. It cannot change a text only on the condition that it is
  still the one that somebody has read.
- The owner decided on 2026-12-16: an issue that somebody else wrote can be refined too, and the words of
  its author stay below the new text.

## Decision

- **Each answer of the agent is a step of a new kind, `refine`.** It is a task like a plan: with a lease, a slot, a
  sandbox and a checkout of the base branch. The agent is not the chief, and knows one issue and one
  repository.
- **It can change nothing.** The Hub gives its runner access to read the repository and never to push, and
  what it commits ends with the sandbox. Its result is either questions for the owner or a draft of the title and the text.
- **The conversation is in the Hub.** Each step starts fresh, with the issue as it was at the owner's tap, what was said so
  far, and the newest draft. The owner answers on the issue's page, also to a draft.
- **"Refine" is an approval to read.** The request has the digest of the text that was on the screen, as a start
  has, so no agent reads a text that the owner has not seen.
- **Only the owner's tap changes the issue,** with "Update" or "Update and start", in a paired browser. The request has the
  digest of the issue that the refinement began with and the words on the screen. The Hub reads the issue right before it changes it,
  and changes nothing when somebody else has.
- **The words of somebody else stay.** The Hub, and not the agent, puts them below the new text as a quote with the name of their author.
  The page shows the whole text before the tap. It does not quote the words of the owner or of the App.
- **The steps run before the waiting steps of deliveries,** because the owner waits for them. They take no work
  off a runner that has begun.
- **The models are those for plans.** It is the same kind of work, and there is no new setting.

## Consequences

- There is no second way to get code to an agent, and no new place with a sign-in. Limits of plans, lost runners, drains and
  costs work as for every task.
- An answer takes minutes, and waits for a free slot. When all runners are coding, that can be long, and the page says what it waits for.
- The agent reads a text of a stranger together with the code, as a planner does, with the network of the project. At worst it
  returns a misleading draft. The owner reads all of it before the tap, and it is then worth as much as an issue that a
  stranger wrote.
- A change by somebody else in the moment between the Hub's look and its change is overwritten. GitHub's history of the text
  still has it.
- Runners from before this do not know the kind. They do not say that they can do it, so the Hub gives them no such step.
- The text at GitHub changes under the name of the App.

## Alternatives considered

- **The chief with a checkout:** one chat for all. But it has the records of all projects, and a checkout with
  commands and a network is a way out for them.
- **A chief's turn with the files of one project, without a slot:** faster when the runners are busy. But it needs the fetch, the checkout, the
  tools and the limits a second time, outside of what the scheduler counts.
- **Files through GitHub's API as tools of the Hub:** no checkout. But an agent reads dozens of files and searches them, and the
  Hub would read every repository for it.
- **A delivery that begins with a refinement:** the engine moves it already. But there is nothing approved to deliver yet, and the issue's
  text changes in the middle.
- **A comment with the better text:** nobody's words change. But the agents get the title and the text of the issue, and no comments.
- **No refinement of issues of others:** simpler, but those are the ones that lack the most. The owner decided against it.

## References

- Shapes: [Chief](../design/chief.md#refining-an-issue), [Deliveries](../design/deliveries.md), [Task sandbox](../design/task-sandbox.md), [Web app](../design/web-app.md), [Hub core](../design/hub-core.md), [Stewards](../design/stewards.md), [Roadmap](../plans/roadmap.md#phase-5--the-chief)
- Builds on: [ADR-0018](0018-deliver-changes-through-a-state-machine-in-the-hub.md), [ADR-0019](0019-run-vendor-agent-programs-beside-pi-in-a-sandbox.md), [ADR-0020](0020-give-a-runner-github-access-for-one-lease.md), [ADR-0030](0030-let-the-chief-read-and-prepare-and-the-owner-tap.md)
