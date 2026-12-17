# 0037 — Let stewards look in a sandbox and only return ideas

- **Status:** Accepted
- **Date:** 2026-12-17

## Context

- The owner wants agents that propose work for a group of repositories and learn about it, and wants to pick from that what runs as a batch
  ([vision](../design/vision.md#what-they-should-be-able-to-do)). What an agent proposes starts only when the owner picks it
  ([ADR-0018](0018-deliver-changes-through-a-state-machine-in-the-hub.md)).
- Until now a "steward" is only the name of two steps of a delivery at `L1` and `L2`: the plan and the last check. Each starts fresh and
  remembers nothing.
- Since [ADR-0035](0035-make-the-chief-a-claude-session-that-operates-constellation.md) the owner talks with one chief, which has a memory, reads code and starts
  work without a tap. The owner does not want to manage more agents than this one.
- Somebody has to look for work while nobody watches. What they read there has texts of strangers in it, and no instruction reliably keeps a model from
  following one.
- [ADR-0034](0034-refine-an-issue-in-steps-that-read-the-code.md) has built a step that reads the code of one repository in a sandbox, can push
  nothing, and returns a result in a fixed form.
- Most of the repositories are public. An issue there can be read by everybody from the moment that it is opened.
- A "proposal" in the Hub is already a change of a project that waits for an approval.

## Decision

- **A steward is no agent that one talks with.** It is a record in the Hub: a name, a group of projects, a notebook and a schedule. The owner talks with the chief.
- **It looks in steps of a new kind, `look`,** each at one repository: a task like a plan, on a runner, in a sandbox with a checkout of the base branch, with access to read and never
  to push. It starts fresh, with the notebook and the facts of the Hub about this repository.
- **All that a look can do is return a result:** ideas, lines that it suggests for the notebook, and which of the older ideas are not so any more. The Hub stores them, and nothing starts.
- **The Hub keeps the issues of strangers out of a look.** It gives the text of an issue when the owner or the App wrote it and changed it last, and of the others the number, the title and the author.
- **An idea stays in the Hub** until it is picked. It is no issue at GitHub before that.
- **The owner picks, on the page or in the chat.** The chief has tools that read the ideas and pick them, as it starts an issue today: when the owner asks
  for it, with the mark that it was the chief, and so without a merge by a rule. The end of a look does not wake the chief.
- **Several that are picked together are a shift.** The Hub starts them one after the other as deliveries, within limits, and has the report of it from its own records.
- **The notebook goes to the looks and to the steward's two steps of a delivery.** Only a paired browser changes it. The chief and a look suggest, and a tap takes it,
  because the notebook shapes each later plan. So no text of a stranger gets in there that the owner has not read.
- **A steward is for public repositories or for private ones,** and stays so, because a notebook would carry what it knows of the private ones into the texts of public pull requests. The Hub looks at the repository each time before an
  agent gets the notebook.

## Consequences

- A look itself can start no work, change no issue and push nothing, whatever its model does. The limits, the lost runners and the costs are those of every other task.
- The chief reads the ideas, and can pick one. Only its instructions say that the owner has to ask for it, and the Hub cannot tell. So an idea that a stranger's text has shaped can mislead the chief, when the owner talks with it
  about the ideas, into starting one. That is the same risk as with each issue that the chief reads, which ADR-0035 accepts: it can be stopped, it is in the records as done by the chief, and nothing of it is merged without a tap.
- A misled look can return a bad idea, or suggest a bad line for the notebook. The owner has to read both. A bad line that was taken misleads each later plan, until somebody removes it.
- "Remember that for updex" in the chat needs a tap, although it can be undone.
- The sandbox has the network of the project, so a look can read the text of a stranger's issue by itself, although it is told not to. And somebody who may write to the repository can change an issue of the owner, whose next change then hides that.
- Looks use up the same plan as the coding agents, also when nobody picks anything. So a full list of ideas stops them.
- The runners, the Hub, the page and the chief all learn something new. Runners from before this get no looks.
- An idea that names a weakness must not become an issue of a public repository. The look marks it, the Hub then does not open one, and the mark can be missing.
- A repository that becomes public while a delivery runs can get a plan into its pull request that an agent wrote with the notebook of a private steward. The Hub cannot take that back. Who makes a repository
  public has to end its deliveries first.

## Alternatives considered

- **The chief looks for work itself, on a schedule:** the least to build. But it would read all of that unattended with a shell, its sign-ins and the right to start work. Then
  only its instructions keep it from starting its own ideas, and its conversation fills up with code.
- **A helper of the chief in the same service:** a conversation of its own. But it has the same user, the same token and the same shell.
- **A steward that one can talk with:** one more agent for the owner to manage. The [vision](../design/vision.md#scope) leaves that out.
- **Ideas as issues with a label:** no new list. But each thought of an agent would be public, the repositories would fill up with issues that nobody has asked for, and so would a weakness.
- **The notebook as a file in each repository:** versions and reviews come for free. But each line needs a pull request, a group has no place for it, and what every coder has to know
  belongs to the instructions of the repository already.
- **The chief writes the notebook:** no tap. But a text that misleads it once would then stay in each later plan, and nobody would have read it.
- **The Hub wakes the chief with each new list:** it could rank them before the owner comes. But then it would act unattended on texts that a stranger may have shaped, with the right to
  pick them.
- **A tap for each idea that the chief picks:** the Hub would then know that the owner has seen it. But the chief starts an issue without one today, and the owner decided that only what cannot be undone
  needs a tap. It can be added later at one place.

## References

- Shapes: [Stewards](../design/stewards.md), [Deliveries](../design/deliveries.md), [Chief session](../design/chief-session.md), [Task sandbox](../design/task-sandbox.md), [Web app](../design/web-app.md), [Hub core](../design/hub-core.md), [Vision](../design/vision.md), [Roadmap](../plans/roadmap.md#phase-6--stewards-and-shifts)
- Builds on: [ADR-0018](0018-deliver-changes-through-a-state-machine-in-the-hub.md), [ADR-0019](0019-run-vendor-agent-programs-beside-pi-in-a-sandbox.md), [ADR-0020](0020-give-a-runner-github-access-for-one-lease.md), [ADR-0034](0034-refine-an-issue-in-steps-that-read-the-code.md), [ADR-0035](0035-make-the-chief-a-claude-session-that-operates-constellation.md)
