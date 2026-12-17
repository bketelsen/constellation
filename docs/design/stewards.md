# Stewards

Living document. Rationale: [ADR-0037](../adr/0037-let-stewards-look-in-a-sandbox-and-only-return-ideas.md).
Contracts: [api.schema.json](../../schema/api.schema.json) has the stewards, their notebooks, looks and ideas, and [runner.schema.json](../../schema/runner.schema.json) what a look returns. The types for shifts come with [their step](#steps).

**Steps 1 and 2 of 4 are built:** [stewards](#a-steward), their [notebook](#the-notebook), [looks](#a-look) that somebody asks for, and [ideas](#an-idea), of which one can be [picked](#to-pick). Schedules and [shifts](#a-shift) are planned. The owner approved the design on 2026-12-17.

## Overview

A steward looks after a group of repositories. It reads them at set times, returns ideas for work, and has a notebook of what was learned there. The owner picks ideas,
on the page or in the chat with [the chief](chief-session.md). Several that are picked together run as a shift and end with a report.

```
schedule ──► look ──► ideas ──► the owner picks ──► shift ──► deliveries ──► report
              ▲ │                (page or chat)                    │
              │ └─ suggested lines ─ tap ─► notebook ◄── owner     │
              └──────────────────────────┴──► plan and last check ◄┘
```

Nobody talks with a steward. The chief knows its ideas and its notebook, and answers for it.

## Design

### A steward

| Field | For example | What it is |
| --- | --- | --- |
| name | `desktop` | also its address on the page |
| projects | `updex`, `chairlift` | a project has at most one steward |
| kind | public | whether its repositories are public or private at GitHub. It never changes |
| schedule (planned) | Sunday, 02:00, `Europe/Berlin` | days and a time, or none. Then it looks only when somebody asks |
| notebook | | [see below](#the-notebook) |

The owner and the chief create it and change its projects. Nobody removes one: without a project it does nothing. The Hub keeps at most 50. It gives an agent no new access. Only the owner changes the [notebook](#the-notebook).

A project of the other kind cannot join. The Hub asks GitHub for the kind when a project joins, when it puts a step that gets the notebook into the queue, and before an idea becomes an issue. A repository that has become public, or private, gets no look, its ideas
cannot be picked, the next steps of its deliveries go without the notebook, and the page of the steward says so. While GitHub does not answer, such a step waits, and after the [limit for an event](deliveries.md#one-next-step) the delivery needs the owner.
A step that is in the queue already keeps the notebook that it has. What an agent has written before that stays in the delivery, so the deliveries of a repository should end before it becomes public.

### A look

A look reads one repository. A steward with two projects makes two looks, one after the other, and the second one gets the ideas of the first.

- **It is a task of the kind `look`,** with the sandbox, the checkout and the access of a [plan](task-sandbox.md#a-task). It stands at the end of the queue, after every other task. One that
  has begun is not stopped for a delivery, which then waits for its slot for some minutes. The time limit of the project counts. [`looks.go`](../../internal/hub/delivery/looks.go) makes these tasks, in a loop
  beside that of the deliveries, so a slow answer of GitHub to a look holds up none of them.
- **The models** are `models.look` in the [settings](deliveries.md#models), and those for plans without it.
- **When it is due:** when the owner or the chief asks for one now, or (planned) at the time of the schedule. A time that passed while the Hub was off or drained is made up for once. One that has
  not begun after 24 hours is dropped, also when its task is still in the queue. While GitHub does not answer, the Hub asks again each minute.
- **When there is none,** and the page says why: the steward has 20 open ideas already, or the repository is not any more [of the kind](#a-steward) of the steward. With the schedule (planned) also when nothing is new in the repository since the last look that had a result: no commit on the base branch, no issue, no idea that the owner has decided on, no delivery that has ended or stopped, and no check on the base branch that fails now and did not then.
- **A project that gets another repository or leaves the steward** while its look runs gets nothing from it, and neither does a repository that has become public or private meanwhile.
- **A look that fails** is tried once more with the next model. After that the page says why, and nothing happens until the next one. One whose task somebody has cancelled is not tried again. It never needs the owner.

What it gets from the Hub:

| What | How much |
| --- | --- |
| the notebook | all of it |
| the open issues | number, title, author. The text only when the owner or the App wrote it and changed it last, which is all that GitHub tells without more requests. One that was [refined](chief.md#refining-an-issue) counts too, while it has the text that the owner approved |
| the open pull requests | number, title, author, checks |
| the last 20 deliveries of the repository | how each ended, its rounds, the titles of the findings, why it needed the owner. None that began while the project had a steward of the other kind |
| the newest run of CI on the base branch | which checks failed |
| its open ideas and those for later, the open ones of the other repositories of the steward, and those that were declined in the last 180 days | title and text, or title and reason. Never one of a steward of the other kind |

Everything in this that somebody else wrote is marked as such. It looks for what is broken, for what costs rounds again and again, for what the owner's issues ask for, and for what is missing to reach the goals in the
notebook. It returns at most 5 ideas, the best ones, and none is a good answer too.

**What the Hub takes from it** is what the table below has, and nothing else: at most 5 ideas and 3 lines, all others are left out. An issue counts only when it is one of those that the look was told of, with the title from GitHub. An older idea is gone only when it is an
open one of this repository. Hidden characters become [escapes](deliveries.md#on-the-home-page). A test lets a model return all that it could think of, and compares every table of the Hub before and after.

### An idea

| Field | What it is |
| --- | --- |
| title, text | the issue that it would become: what should happen, what does not belong to it, how to see that it is done |
| issue | instead of a text, an open issue that should be next |
| why | the benefit, in one or two sentences |
| evidence | words, with a place in the code or the number of an issue or a pull request. The Hub makes the links itself, and only into the repository that was read, at the commit that was read |
| benefit, size | `high`, `medium` or `low`, and `S`, `M` or `L` |
| names a weakness | that the text would tell a stranger how to do harm |

| State | What it means | Goes to |
| --- | --- | --- |
| open | it waits for the owner | all others |
| picked | it has a delivery, or waits for one in a shift | open, when the shift ends without having started it |
| parked | later. It stays out of the list, and has no end | open, declined |
| declined | no, with a reason in a few words, which the next looks read | open |
| gone | a look said that it is not so any more, or nobody has picked it for 60 days, which the Hub sees when the steward is to look again | open |

- **Order:** benefit, then the smaller size, then age. The chief can say another one in the chat, with its reasons.
- **Twice the same:** a look has the older ideas and leaves them out. The Hub refuses one with the same title or issue as an open one. The chief or the owner declines what is left.
- **The owner and the chief can change the title and the text** before the pick, but not after the Hub has asked GitHub to open the issue.
- **One that names a weakness** becomes no issue of a public repository. It has no button to pick it, and says why. The owner decides where it goes.

### To pick

One idea that is picked is a delivery at once. The Hub opens its issue as [for a new issue of today](chief.md#a-new-issue), with exactly the text on the screen, and starts it. Nobody can pick an idea twice. When the answer of GitHub is lost, the Hub looks for the issue first,
as there, and after some minutes says that nobody knows: then look at GitHub before you ask again. The Hub asks GitHub at each pick whether the repository is still [of the kind](#a-steward) of the steward. For an idea with
an issue the owner reads that issue first, and then it starts [as each issue](deliveries.md#who-may-start-retry-and-cancel). Whenever an issue of an idea starts, also by the label or from the list of issues, the idea is picked.

When the owner tells the chief "do 1 and 3", the chief reads both texts and picks them with its tool, which has the digest of the text that it read, so one that has changed since is not picked. It says before that when one of them is an issue that a stranger wrote.
A delivery from its pick is [marked as each start of the chief](chief-session.md#tools).

### A shift

A shift is a list of ideas and open issues in an order that the owner has picked, from one or several stewards.

- **One after the other for each repository:** the next one of a repository starts when its last one is `ready`, needs the owner or has ended. So two changes of a shift are seldom written at the same time in one repository. It happens when an earlier one
  goes on again, such as after a retry, and a conflict then goes to the coder. Several repositories run beside each other, within the [slots](hub-core.md#scheduler).
- **It stops starting** in a repository that has 3 pull requests of this shift that wait for a merge, and everywhere at the time that the owner can name, such as 07:00. What runs then goes on.
- **The issue of an idea is opened only when its turn comes.** What is approved is the text at the pick. An open issue that has changed since then is not started.
- **One that stops** for the owner does not hold up the others.
- **A shift ends** when nothing of it runs any more and nothing more can start. What was not started goes back to the list of ideas.
- **Merging** stays as it is: the owner, a tap, or a [merge rule](deliveries.md#merging-by-a-rule) for a browser's pick. There is no rule for one shift.

**The report** is a page of the Hub from its own records. For each item it says ready, merged, blocked with the reason, or not started with the limit, and for all together the time and the tokens. The
owner gets [a notification](web-app.md#notifications) when it is there. When the shift was picked in the chat, that conversation gets a note with the states and goes on, as [after a tap](chief-session.md#what-needs-a-tap).
The note has no text of an idea or a finding.

### The notebook

One plain text for each steward, with at most 8,000 characters: what the owner prefers there, the goals, what was tried, what breaks often. It is in the prompt of each look, and
of [the steward's plan and last check](deliveries.md#what-each-agent-knows) of a delivery in one of its projects.

- **Only the owner changes it,** on the page. The Hub keeps the older versions, of which the page shows the last 10. A text that was made from an older version is refused, so nobody overwrites what they have not seen.
- **A task that has begun** keeps the notebook that it got. The next step has the new one.
- **A look suggests lines,** at most 3. They stand below the notebook with the repository that they come from, and go in, at its end, or away with a tap in a paired browser. At most 10 wait for each steward: older ones keep their place, and one that the notebook has, that waits already or that the owner has put away does not come again.
- **The chief suggests a change** when the owner says "remember that for updex", or when it has learned something. That is a card with what goes and what comes, [as for all that needs a tap](chief-session.md#what-needs-a-tap). The card is never cut.
- **The coder and the reviewer do not get it.** What each of them has to know belongs to the instructions of the repository. To move it there is a good idea for a look to have.
- **It is not the memory of the chief,** which has what the owner prefers for all work. The chief reads the notebooks when a question is about a repository.

### The chief

Its [tools](chief-session.md#tools) get these. Each is a request of the page, with the same checks. What they say about schedules and shifts is planned.

| Tool | What it does |
| --- | --- |
| read the stewards | projects and notebook. Of one steward also the suggested lines and the last looks, and later the schedule |
| read the ideas | the list, and one with its whole text |
| change an idea | park, decline with a reason, open again, change the text |
| pick | one, and later several in an order as a shift, with a time at which it stops starting |
| make or change a steward | projects, and later the schedule |
| ask to change a notebook | a card for the owner |
| look now, or stop looking | one steward |

- What its session [gets with each message](chief-session.md#what-it-knows) has the number of open ideas of each steward, and later the shift that runs.
- It picks only when the owner has asked for it. That is an instruction, and the Hub does not check it, as for each start today. [What can come of it](../adr/0037-let-stewards-look-in-a-sandbox-and-only-return-ideas.md#consequences) is accepted.

### The page

Shifts and schedules are planned. The rest is there.

- **Home** has one line "5 ideas" below what needs the owner, and later the shift that runs with its progress. Ideas do not count as work that needs the owner, and nobody is notified of them.
- **Ideas,** `/#ideas`: the list, with the project, why, benefit and size, then those for later, and the last 20 that were decided on. An idea opens to its text and evidence, at `/#idea/ID`. The buttons are "Do this", "Later" and "No", which asks for a reason. A text that has changed
  since the page was opened takes the place of what the owner reads only when they ask for it, and until then the button is off. Planned: with several
  selected, "Start 3 as a shift" opens one page with the whole text of each, in their order, and the button that starts them is at its end. So nothing starts from the page whose text was not on it.
- **The stewards,** `/#stewards`: each with its projects, and a form for a new one. The home page links to it.
- **A steward,** `/#steward/NAME`: the notebook with its older versions, what the chief asks to change in it, the suggested lines, "Look now" and "Stop looking", the last 10 looks with
  their costs and transcripts, the repositories, and why one does not get the notebook. Planned is the schedule.
- **A shift,** `/#shift/ID`: its items while it runs, and the report after.

Texts of agents are shown as everywhere: [as text, with hidden characters as escapes](deliveries.md#on-the-home-page).

## Steps

Each is a pull request or a few, and leaves something that works.

1. **The notebook** (built, and waits for its first real use): stewards, their page, the tools of the chief, and the notebook in the plan and the last check. *Done when:* a plan of a real delivery follows a line of the notebook that stands nowhere else.
2. **Looks and ideas** (built, and waits for its first real look): the step `look` when somebody asks for one, the list, the pick of one idea, and the suggested lines. *Done when:* one look at each of two real repositories returned ideas, and one of them that the owner picked is `ready`; and
   with a model in the look that does all that a stranger's text tells it, nothing but ideas and suggested lines has changed (test).
3. **The schedule,** with all the reasons for no look. *Done when:* a look came by itself at its time, and a full list stopped the next one.
4. **Shifts** with their limits and the report. *Done when:* what [Phase 6](../plans/roadmap.md#phase-6--stewards-and-shifts) asks for.

The first stewards: one for Constellation, and one for updex and chairlift. Each looks once a week, with Sonnet.

## Operational notes

- **What a look costs** is not known yet. The nearest number is the plan for [issue 186](https://github.com/bketelsen/constellation/issues/186) on 2026-12-17 with Sonnet: 73 seconds and 298,000 tokens, of which 234,000 were read from the cache. A look reads more than that.
  Step 2 measures it, before there is a schedule.
- **Why a look failed** is on the page of the steward, with the transcript of each try. The log of the Hub has a line when one begins and ends.
- **A runner from before this step** gets no look, and the page says that one needs an update ([label](task-sandbox.md#a-task) `step:look`).
- **To stop all looks,** take away the schedules (planned). "Stop looking" on the page of a steward ends those that wait or run, and so does the chief. `hub task cancel` ends the one that runs, and the next one then begins.

## Left out

- A chat with a steward, and a page where agents talk with each other.
- Standing approvals, such as for updates of dependencies. They are an idea [for later](../plans/roadmap.md#later--ideas).
- A look over several repositories at once.
- Merging all changes of one shift by one tap or rule. The roadmap has it [for later](../plans/roadmap.md#later--ideas).

## References

- Rationale: [ADR-0037](../adr/0037-let-stewards-look-in-a-sandbox-and-only-return-ideas.md), [ADR-0018](../adr/0018-deliver-changes-through-a-state-machine-in-the-hub.md), [ADR-0034](../adr/0034-refine-an-issue-in-steps-that-read-the-code.md), [ADR-0035](../adr/0035-make-the-chief-a-claude-session-that-operates-constellation.md)
- Contracts: [api.schema.json](../../schema/api.schema.json), [runner.schema.json](../../schema/runner.schema.json), [events.schema.json](../../schema/events.schema.json)
- Beside it: [Vision](vision.md), [Deliveries](deliveries.md), [Chief session](chief-session.md), [Task sandbox](task-sandbox.md), [Web app](web-app.md), [Hub core](hub-core.md)
- Built in: [Roadmap, Phase 6](../plans/roadmap.md#phase-6--stewards-and-shifts)
