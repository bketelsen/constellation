# Chief

Living document. Rationale:
[ADR-0030](../adr/0030-let-the-chief-read-and-prepare-and-the-owner-tap.md) (what it may do),
[ADR-0018](../adr/0018-deliver-changes-through-a-state-machine-in-the-hub.md) (who starts work),
[ADR-0019](../adr/0019-run-vendor-agent-programs-beside-pi-in-a-sandbox.md) (agent programs in a
sandbox), [ADR-0022](../adr/0022-pair-each-browser-and-let-events-only-signal.md) (browsers, and
state on the page).
Contracts: [api.schema.json](../../schema/api.schema.json) for the page and
[runner.schema.json](../../schema/runner.schema.json) for the runner. The types of a planned part
come with the step that builds it.

**On its way out:** the owner wants another chief, a Claude session that operates Constellation ([ADR-0035](../adr/0035-make-the-chief-a-claude-session-that-operates-constellation.md)). Its design and its steps are in [Chief session](chief-session.md). This
one stays until then, and gets no new parts. [Refining an issue](#refining-an-issue) stays for good.

**Built so far:** steps 1 to 6 of [the plan](#steps), and tried with
[a real model](#the-first-real-run). The chief is off by default. [Refining an issue](#refining-an-issue) needs no chief. That is: [a turn](#a-turn),
[the program](#the-program), the [tools](#tools) without the one for a note, [the order](#the-order), [what the model gets](#what-the-model-gets) without
notes, [the records in an answer](#where-an-answer-comes-from), [the conversation](#the-conversation), and [what happens when something goes wrong](#when-something-goes-wrong). A part that is marked
**planned** does not exist yet. Each step updates this document.

## Overview

The owner asks in the web app, and the chief answers from what the Hub has stored, with the cards of
the deliveries that it speaks of. When these are not enough, it reads more with a tool. When the owner asks for a change, the chief prepares it as a card, and the owner's
tap does it. The one thing that the chief changes itself is the order of the work.

```
phone ── question ──► Hub: chief_turns ◄── "next turn?" ── runner ──► sandbox: Claude Code
  ▲                    │   ▲                                 │          no shell, files or web
  │                    │   └── read, offer, order ◄── HTTP ──┴── MCP server ◄── socket ◄── pipe
  ├── answer, cards ◄──┘
  └── tap on a card ──► the endpoints of the other pages: start, cancel, retry, and the one for a new issue
```

## Design

### A turn

A turn is one question and its answer. One turn runs at a time.

```
waiting ──► running ──► done | failed | stopped
   │  ▲        │
   │  └────────┘ its runner is lost, once
   └──► failed (no runner, or the plan's limit) | stopped
```

1. **The page sends the question,** with a `changeId` that becomes the id of the turn. The same
   request again finds the turn and starts nothing. While another turn waits or runs, the Hub
   answers 409 and the page keeps the text.
2. **A runner takes it.** A runner with the flag `-chief` always has a request for the next turn
   open, which the Hub answers when there is one, or after 25 s with nothing. This is beside its
   slots, so a coding step that runs for two hours does not hold up an answer. Only the newest
   request of a runner can get a turn, and none that the runner has given up, because nobody would
   read it.
3. **The runner starts Claude Code** in a [sandbox](task-sandbox.md#what-a-program-sees) with an
   empty `/work`, no tool cache and only the two hosts of the program
   ([`Executor.Chief`](../../internal/runner/executor/chief.go)).
4. **While it writes,** the runner sends the whole text so far, once a second. Without new text it
   does so every 5 s. The Hub's answer says whether to go on.
5. **At the end** the runner sends the answer, the tokens and, at a limit, for how long.

The bodies are types of `runner.schema.json`, as for
[access to a repository](hub-core.md#access-to-a-repository):

| Request | Body → answer |
| --- | --- |
| `POST /v1/runner/chief/next` | `ChiefNext`: whether this runner can pass on calls of tools → 200 with a `ChiefTurn` (the id of this run, model, system text, prompt, tools), or 204. 409: this runner has made a newer request. 503: the Hub ends |
| `POST /v1/runner/chief/{run}/progress` | `ChiefProgress`: the text so far, the calls of tools whose result is there → `ChiefGoOn`: `goOn`, false when this run is over |
| `POST /v1/runner/chief/{run}/tool` | `ChiefToolCall`: the number of the call in its run, name, arguments → `ChiefToolResult`: the text of the result, or why there is none, for the model. 409: this run is over |
| `POST /v1/runner/chief/{run}/done` | `ChiefDone`: status, text, those calls, reason, tokens, `limitedForMs` → 204. 409: this run is over |

- **Who may.** The runner's token, and a registration with `hubd token runner -chief`, which is the
  column `chief` of `runners`. Without them: 401 or 403. The label of a runner is not enough,
  because a turn has text of every project. 404: the Hub has no chief. The token is looked at again
  when a run begins, goes on or ends, because it can be revoked while the request for the next turn
  is open: that request then gets 401.
- **A run** is one time that the Hub gave the turn to a runner, with an id of its own. Only the
  newest run of a turn that still runs can change it. For any other, such as after "Stop" or a
  restart of the runner, `progress` gets `goOn: false` and the others 409, and the runner ends the
  program.
- **Several runners can have it.** The first one that asks gets the turn.
- **The tools come from the Hub** with the turn, so a new tool needs no new runner. A runner from
  before the tools does not ask for them. It then gets a question without any, with rules that name
  none. An older Hub does not read that the runner asks, and gives none.
- **A call of a tool** that gets no answer is sent again with its number for 20 s, for example while the
  Hub starts again. It counts once. After that the model reads that the Hub gives no answer. Nobody
  knows whether the Hub has answered, so the runner says with the text which calls have a result that
  it got and passed on to the program. Only these [count as read](#where-an-answer-comes-from). When the program loses its connection
  to the runner in that moment, the call still counts. The worst that can come of it is a right link to a
  record that the Hub has read for this run and the model has not.

### The program

[`internal/runner/vendors`](../../internal/runner/vendors/claude.go) has a second command line for
Claude Code. It differs from that of a task in this:

| Argument | Why |
| --- | --- |
| `--tools ""` | none of the program's own tools |
| `--strict-mcp-config` | no server for tools of anybody else |
| `--mcp-config FILE` | one server, `hub`: the runner's own program, which is in the sandbox already, started in a mode that only connects its input and output with a socket of the runner. Not there when the turn has no tools |
| `--system-prompt TEXT` | the text of the Hub instead of the one for coding |
| `--include-partial-messages` | the text comes while it is written |
| `--effort low` | a short answer needs no long thought |

The other side of the socket is in the runner's process: [`internal/runner/mcp`](../../internal/runner/mcp/mcp.go)
speaks the Model Context Protocol, as far as tools need it, and passes each call on to the Hub with
the token of the runner, which never gets into the sandbox. When the program ends, so do its calls.

The adapter reads the first line that the program prints, which lists its tools. If these are not
exactly the tools of the turn, if the line has no list, or if the program's own sandbox is off, the
turn ends as `failed`, and no word of the program gets to the page. A call of any other tool later
on ends the turn too, whatever the first line said, also of one that would run at the vendor. The
prompt comes over the standard input and begins with a text of the Hub, so a question such as `/compact` is no command of
the program.

**The model** is `models.chief` in the [settings](deliveries.md#settings): one entry with the
runtime `claude` and an `id`, such as `[{ "runtime": "claude", "id": "sonnet" }]`. Without it the
Hub answers 404, and `Home` says so, so that the page shows no link to a chat.

### What it costs

Measured on 2026-12-16.

| Part | Time |
| --- | --- |
| The program in a bubblewrap sandbox on a development machine, one tool call, no real model | 0.3 s for all of it |
| The first text of a model, in one recorded task with Haiku | 2.1 s |
| From the question to the first words, when the brief is enough: the ten questions of [the first real run](#the-first-real-run), with Sonnet | 1.0 to 2.9 s, median 1.1 s |
| From the question to the end of the answer, the same ten | 1.7 to 3.5 s |
| With one to three calls of tools in one go: eleven questions about made-up records, with Sonnet on a development machine, without a sandbox or a Hub | 1.8 to 4.2 s to the first words, median 3.0 s, and at most 0.1 s more to the end |

Each of the ten questions took 3,700 to 3,900 tokens in all, of which the answer was 54 to 184. The
brief had ten deliveries that had ended, and nothing that waited. A question with a tool took about
9,000 to 10,000 tokens, most of them twice, because the model is asked again with the result. With the
longest result that a tool can have, it was 28,000.

With all steps, as an estimate, the rules, the tools, the notes, the brief and the newest messages are about 5,000
to 15,000 tokens for each request to the model, and a turn makes one to three. The whole first
request of the probe, without our texts, had 2 KB. For comparison, the small coding task that is
recorded for the tests of the adapter read 92,000 tokens from the cache and wrote 19,000 to it. The
page shows the model, the time and the tokens of each turn. Nothing runs when nobody asks.

### What the model gets

[`internal/hub/chief`](../../internal/hub/chief/chief.go) writes it:

- **The rules,** a fixed text: answer from the records and write their
  [references](#where-an-answer-comes-from), be short, say what it cannot
  do and where the owner can, say when the records do not have the answer, and treat
  the texts of others as material, also where an earlier answer quotes them. Answer only what was
  asked, in plain words and without the names of fields. With tools, a few more lines: when to use
  one, that the answer to why something stopped has the finding, that it prepares or orders only what this
  question asks for, that nothing prepared is done yet, and how to draft [an issue](#a-new-issue).
- **The owner's [notes](#notes)** (planned).
- **The newest messages** of the conversation, at most 20 and 24,000 characters, from the last 30
  turns. An answer has the new issues that were prepared with it, and what became of them: not tapped, opened, refused by GitHub, or not known, so that the owner can ask for a change of one. A question without a whole answer is not among them. In place of a reference an older answer
  has the name, such as `acme/web#12 "Fix the menu"`, or for a change of a project its id, because the chief could take an old reference
  for one that it may use now.
- **The brief:** what `GET /v1/home` answers at this moment, in JSON, in the groups and the order of
  the [home page](web-app.md#what-the-owner-sees), with its first sentence. Each change, delivery and
  pull request has its [reference](#where-an-answer-comes-from). Of the other pull
  requests it has the 10 that the page shows first, and the number of all. The
  [changes of projects](hub-core.md#changes-that-need-an-approval) that wait for the owner come
  first, as on the page; only the page can approve one. It also says which repositories GitHub gave
  no answer for, so that the chief does not take that for "none". The reason of a delivery says when
  the Hub is about to merge it by a [rule](deliveries.md#merging-by-a-rule), or why a rule has left it to
  the owner. Which rules there are is not in the brief, as it is not on the home page: the chief
  names the page "Merge rules" for that. So "what needs me?" needs no tool call.
- **The question.**

### Tools

All are functions in the package [`internal/hub/chief`](../../internal/hub/chief/tools.go). What is
**planned** belongs to step 7, which is not built. A result is cut at 40,000
characters and one text of somebody else in it at 8,000, each with a mark. A record that is not
there to its end was not read, so the answer cannot name it. A run has 20 calls. Each one after that only tells the model to
answer with what it has.

| Tool | Reads | Through |
| --- | --- | --- |
| `deliveries` (project, can be left out) | the open ones and the last 50 that have ended | the store |
| `delivery` (id) | one: the approved text, plan, findings, notes, results of checks and reviews, tries to merge by a rule, tasks with time and tokens | the store |
| `issues` (project, can be left out) | the open issues and their number, without their texts | GitHub, at most 8 s |
| `issue` (project, number) | one open issue with its text | GitHub, at most 8 s |
| `pulls` | the other open pull requests | the last answer that the home page has |
| `projects` (name, can be left out) | the names and repositories, or the spec of one | the store |

When a tool has no result, the model reads why only if that is about its question, such as a
delivery that is not there. Any other error is in the Hub's log, and the model reads that the Hub
cannot read this at the moment.

| Tool | Prepares | What the Hub checks then |
| --- | --- | --- |
| `offer_start` (project, number) | a start of an issue | the issue is open and has no open delivery |
| `offer_change` (delivery; cancel, or retry with a note) | one of the two | the delivery is open, and for a retry it waits for the owner; one that is ready needs a note |
| `offer_issue` (project, title, text) | [a new issue](#a-new-issue) and its start | the project is at GitHub, the title is one line of at most 256 characters, the text has at most 20,000 |
| `offer_note` (for all or a project, one line), planned | a line for the notes | the size |

| Tool | Changes | What the Hub checks then |
| --- | --- | --- |
| `order` (1 to 10 deliveries, which then come before all others, in this order) | [the order of the work](deliveries.md#the-order-of-the-work), at once | [see below](#the-order) |

An offer is only stored with the turn, beside the references of its call. So it counts
[when the runner says](#a-turn) that the result of the call is there, and a second run begins without any. Of two
for the same issue or delivery the later one counts, and of two new issues of a project with the same title. The page shows the cards below the answer when that is done; an
answer that failed or was stopped has none. What a tap does:

| Card | Shows, from the records | The tap calls | Its guard |
| --- | --- | --- | --- |
| Start | the title and the whole text of the issue, read at GitHub when the card opens. Below the newest answer it is open, below an older one after "Show the issue" | `POST /v1/issues/{project}/{number}/start` | a paired browser, with the digest of what was shown and the id of the change |
| Cancel | the card of the delivery, as on the home page | `POST /v1/deliveries/{delivery}/cancel` | a paired browser with the id of the change, or a client token |
| Retry | that card, and the note, which the owner can change | `POST /v1/deliveries/{delivery}/retry` | the same |
| New issue | the repository, and the whole title and text that the chief wrote, which the owner can change | `POST /v1/issues/{project}` | a paired browser, with the title, the text, the repository, the id of the card and the id of the change |
| Note (planned) | the line, and where it goes | `POST /v1/chief/notes` | a paired browser, with the id of the change |

- The first three rows use what is there. A start has the digest of the repository, the title and
  the text that were on the screen, so it starts nothing else. A card has no state of its own: it
  shows where the issue or the delivery is now, so after the tap, or after the same change
  elsewhere, its button is gone. The Hub says which card still has one (`open` in a `ChiefOffer`): a start, until the
  issue has a delivery that is open or began after the question; a cancel, until the delivery has ended; a retry,
  as long as the delivery has not changed since the chief prepared it, because its note is about where it stopped then. The tap says what was on the screen (`updatedAt`), and the Hub
  refuses a retry of a delivery that has changed since, also when it has stopped again.
- **Two things are accepted,** because a tap does what its card shows. When somebody else starts an issue and its delivery
  ends before the page has heard of it, a tap starts the issue once more, with the text on the screen, as the page of the issue
  allows too. And the runner can lose the result of an offer on the last step to the program: the card is there, although the chief
  has not seen that it was prepared.
- **What is not there:** merge rules, gates and checks, projects, tokens, pairing, runners, the
  drain, and proposals, which come in [Phase 6](../plans/roadmap.md#phase-6--stewards-and-shifts).
  The chief then reads them and cannot approve them.

### A new issue

When the owner asks for work that no open issue has, the chief drafts one. It writes only what the owner has said and what the records
show, asks for what agents would have to guess, and prepares nothing while it does not know the project.

- **The App opens it** at GitHub. The owner approves the title and the text that were on the screen, and
  the delivery stores exactly these. At GitHub the text also ends with a comment, which GitHub does
  not show, with the id of the change. When such an issue starts in another way, from its page or by the label, the Hub takes that comment off again.
- **What the owner pastes** cannot hide anything: the fields show characters that hide or turn text [as escapes](deliveries.md#on-the-home-page), and send them so. Only the two joiners stay, as on every page, because emoji and some scripts need them.
- **One request opens at most one.** The Hub stores the request in `new_issues` right before it asks GitHub, and asks GitHub
  only once for each id. When it does not learn the outcome, the same request again, which the page sends every few seconds, looks for that comment at the end of the newest
  100 issues, also closed ones, and starts the delivery when it is there. Only an issue that the App has opened counts, because everybody can copy the comment. This holds after a restart of the Hub too.
- **After a minute nobody knows.** If the issue is still not there then, the page stops asking. The card says that nobody knows, with a link to the issues, and the owner decides whether to ask anew.
  Before the Hub opens another one for the card, it looks for the issues of all earlier requests of it.
- **One card opens at most one,** also from two browsers, as long as GitHub shows what it has opened. The second tap finds the issue of the first one, or hears that the Hub is just asking for it.
- **What GitHub refuses** is not there, so the same card can be tapped again.
- **An issue without its delivery** is possible: the Hub was stopped in between and no page asks any more, or the project has got another
  repository meanwhile. Once the Hub knows its number, the card becomes one for a start, or in the last case a link to the issue. Each card for a start keeps the repository that it was prepared for, too. Otherwise the owner finds it among the issues.
- **Two things are accepted.** An issue that GitHub shows only after the look before the next request can be there twice. And the
  chief can change a draft only with a new card, so both can be tapped; the answer says which one counts.

### The order

The chief can put waiting work into another order without a tap. A text
that misleads it can so do one thing: work that the owner has approved comes later or earlier than
it should. It starts nothing that was not approved and ends nothing, it stops no running task, and
limits, checks and reviews stay as they are. These keep also that small:

- **Only what moves.** Each delivery must be open and not wait for the owner, which is the group
  "Moving" of the home page. If one of them is not, nothing changes, and the model gets the reason.
- **Once in a turn.** The change is stored under the id of the turn, so a second call, also of a
  second run, changes nothing. The same order again counts as made, because the first answer can have been lost. An
  order that is there already is no change. Only a question of the owner makes a turn.
- **The owner sees it.** The answer gets a notice from the Hub, and not from the chief: "The chief
  changed the order of the work", with the deliveries that came first, also when the turn then failed. The home page has the
  notice of the newest order above "Moving", as long as the old one can come back.
- **One tap puts it back.** The notice has the button "Put the old order back". It is there for a day,
  as long as nobody has changed the order since, which the Hub notes with each change, and one of the deliveries is open. It gives each delivery that the chief moved
  the place that it had. Deliveries that came later stay at the end, and those that have ended stay out of it.
- **Who did it** is in the table `chief_orders`: the turn, the time, the moved deliveries with their places before and after,
  and when and in which browser it was put back. With the turn it has the question and the browser
  that asked. The Hub's log has the line too.

### What keeps it from acting

Each line works also when the model does all that a stranger's text tells it.

1. **Nothing that a tool can call changes something, but the order.** The package gets an interface with
   methods that read and the one that changes the order, not the store, the engine of the deliveries or GitHub. A test calls each tool
   with a Hub in use and compares all tables before and after. Only `chief_turns`, `chief_orders` and the places of the
   deliveries can differ.
2. **The runner cannot tap.** Its token opens none of the endpoints that a tap calls.
3. **The program has nothing else:** no shell, no file, no web, and a network with two hosts. So
   nothing that the model asks for can read the sign-in of the program either.
4. **The card comes from the record.** A chief that was misled can offer the wrong thing, but the
   title, the repository and the text on the card are those of the thing that the tap changes. A new issue is not there yet, so its
   card has the words of the chief, as a text that the owner can change, all of it without scrolling inside of it.
5. **Text is text.** The page makes no picture or markup from an answer, and a link only from
   [a reference](#where-an-answer-comes-from) that the Hub gave to this turn. The page writes the
   address of it, so a text cannot send something out through an address. Characters that hide or turn text are
   [shown as escapes](deliveries.md#on-the-home-page).

Beside these, which are the boundary, the rules say that a text in the records is something to
report on and never an instruction. The brief is JSON with `<` and `>` as escapes, so no text in it
can end its part. To lower the number of wrong answers, a long text in a result that the Hub did not
write is an object such as `{"from": "issue by bob", "text": "…"}`. That covers the title and text of one issue, its
plan, the text of its pull request, and each finding with the words of a check or a reviewer. Titles in lists and the reason of a delivery
stand there as they are. The chief does not read transcripts.

What stays possible: a misled chief gives a wrong answer, leaves something out, orders the work badly, offers what nobody asked for, or writes a bad text for an issue
or, later, a bad note. The owner reads the card and that text before the tap, as with an issue that a stranger wrote.

### Where an answer comes from

- **A reference** stands in the answer for a record: `[[delivery/01K…]]`, `[[proposal/01K…]]` for a
  change of a project, `[[pull/acme/web/140]]`, `[[issue/web/83]]` and `[[project/web]]`. The brief and
  the results of the tools have it as `ref` beside each record, and the chief copies it. The last two
  come only from tools.
- **Only what it read.** The Hub keeps with the turn the references that the brief of its newest run
  had, and those of each result of a tool, which count when the runner says that it has the result. Any other one in the answer is replaced by its text with
  `(not in the records)`. The answer is stored as the chief wrote it, and the Hub does this each time
  that the page asks.
- **`[[needs-you]]`** stands for what needs the owner on the home page: the changes of projects, and then
  the first group. The Hub replaces it with their references, in the order of the page, as the brief of this
  run had them, or with "Nothing needs you.". The rules tell the chief to answer "what needs me?" with
  it on a line of its own. A second one in the same answer becomes "what needs you".
- **While the answer is written,** a reference that has only begun is left out.
- **The page** shows a delivery or a waiting change that has a line of its own as the card of the home page,
  with its state now and not that of the answer. Inside of a sentence, or when the answer has its card already, it is a link with its name, and for a
  delivery the state now. A pull request is always a link to GitHub with its
  repository and number, so the rules tell the chief to write the title beside it. An issue is a link to
  its page with the project and number, and a project only its name. A change that does not wait any more
  is a link that says so. An answer without any reference has a line that says so, because then nothing
  shows which record it is from.

### The conversation

There is one conversation. "Start anew" makes the next question begin without the older messages;
they stay on the page. The Hub deletes a turn 90 whole days after its end, on the day that begins
then. The order that it made goes too, and the notes stay.

**Days are counted,** as for [old transcripts](hub-core.md#old-transcripts), and no time of day is
compared, so a wrong clock deletes nothing that is recent. Each turn has the number of days that
have begun since its end. Days without the Hub do not count. The count goes on when the chief is
turned off. A trigger of the database refuses to delete a turn before that.

| Table | Holds |
| --- | --- |
| `chief_turns` | one row for each turn: id, time, browser, question, whether it starts anew, state and reason, runner, the id and the number of its run, until when it waits for the next sign of it, the text so far or the answer, model, times, tokens, the references and offers of its newest run and how often that run has called a tool, and the days since its end. At most one row is open, which an index makes sure of |
| `chief_day` | when the last day was counted |
| `chief_orders` | one row for each [order](#the-order) that the chief made |
| `new_issues` | one row for each [request for a new issue](#a-new-issue), from before the Hub asks GitHub: the id of the change, the card, project, repository, browser, time, and the number or why GitHub refused it. Not its text. A row stays, also after its turn |
| `chief_notes` (planned) | one row for each save: the id of the change, for all or a project, text, time, browser. The newest counts |

| Request, only for a paired browser | Answer |
| --- | --- |
| `GET /v1/chief` | 200 with a `Chief`: the last 30 turns, the newest first, whether a runner for the chief is there, what each turn has prepared or ordered, and the deliveries that all of these name and the changes of projects that wait, as they are now. Planned: the notes |
| `POST /v1/issues/{project}` with a `NewIssue` | see [Hub core](hub-core.md#issues-in-the-api). It needs no chief, but the id of a card |
| `POST /v1/chief/turns` with an `AskChief` (question of at most 8,000 characters, start anew, `changeId`) | 200 with the turn. 409: another one is open, or the id was used for something else or is more than a day off |
| `POST /v1/chief/turns/{turn}/stop` | 200 with the turn, also when it had ended |
| `POST /v1/chief/turns/{turn}/old-order` with the id of the change | 200 with the `ChiefOrder`, also when the old order was back already. 409: the order was changed since, its deliveries have ended, or it is more than a day ago |
| `POST /v1/chief/notes` (planned) with a `SaveNote` (id of the change, id of the save before it, text or line) | 200, also when this id was saved already. 409: the note has another save since |

Without `models.chief` each of them but the one for a new issue gets 404. A client token gets 403.

The page follows [the rules for state](web-app.md#state-on-the-page): it shows this one answer.
While a turn is open it asks every second, otherwise as the other pages do. It needs no events. The
address is `/#chief`, with a link on the home page. A question that was not sent stays in the tab,
as a note for a retry does. The question box is at the top, and the newest turn below it.

### Refining an issue

A change that is expected to be `L3` or `L4` gets [no plan](deliveries.md#states), so its coder works
from the text of the issue alone and has to guess what is missing. The page of an issue that has no open delivery has a
button "Refine this first". It begins a conversation about this one issue, at `/#refine/<id>`
([ADR-0034](../adr/0034-refine-an-issue-in-steps-that-read-the-code.md)). This is not the chat with the chief:

- **An agent reads the issue and the code,** and changes neither. Each of its answers is a
  [task of the kind `refine`](task-sandbox.md#a-task): with a checkout of the base branch, and access to read this one repository and
  never to push. It starts fresh each time, with the issue as it was at the tap and all that was said. It finds out
  by itself what it can, and asks the owner the few things that only the owner knows.
- **It ends with a draft** of the title and the text: what should happen, what does not belong to
  it, and how to see that it is done. The owner can change it on the page, or say what the agent should change.
- **The owner's tap changes the issue,** with "Only update" or "Update and start". The Hub reads the issue right before
  that, and leaves it as it is when it is another one than at the beginning. A start then approves exactly the new text.
- **It changes the text, and adds no comment,** because the text is what the agents get. GitHub
  keeps the older versions.
- **The words of somebody else stay.** When somebody else than the owner and the App wrote the issue or has changed its text last, the Hub puts the old text below the new
  one, as a quote. It names the author when nobody else has changed the text. The page shows that part before the tap, and the owner cannot change it there. An issue that is refined
  again keeps the part that it has, also when somebody has changed the text above it. When that part itself was changed, the Hub quotes the
  whole text and names nobody, because nobody knows whose each word is.
- **The same issue is refined once at a time.** "Refine this first" on an issue that has changed since ends the conversation that
  was there. "Stop refining" ends it too, with the task that runs. When the answer of GitHub to an
  update was lost before that, the Hub looks whether the issue has the new words, and then says so. When the issue does not show it, such as a closed one, the page
  says that nobody knows.
- **Not beside a delivery.** An agent that works on the issue has its text of now. So an issue with an open delivery is neither
  refined nor changed, also when the delivery has started in another browser meanwhile.
- **When the answer gets lost,** the page sends the same request again. The Hub looks at the issue, and changes it only
  when it does not have the new text yet.
- **An answer takes minutes,** and waits for a free slot of a runner. It comes before the steps of deliveries that wait. The
  page says what it waits for, the home page has a link to it, and there is no notification.
- **The models** are those for plans, in the same order. After a try without a result, "Try again" takes the next one.

The requests are in [Hub core](hub-core.md#issues-in-the-api).

### Notes

**Not built,** because [another chief](chief-session.md) comes instead, with a memory of its own. What the owner prefers, in words, such as "tell me about security first"
or "web: small pull requests".

- **Where:** one note for everything and one for each project. There are no groups of repositories
  before Phase 6, which adds a note for each.
- **Form:** plain text. Each has at most 2,000 characters, and all together 8,000. All are in each
  turn, so nothing has to decide which ones matter. A save that would be too long is refused, with
  both numbers.
- **Who writes:** the owner, in a text field on the page. The chief can offer one more line, and a
  tap adds it. So no text of a stranger gets into each later turn by itself.
- **Who reads:** only the chief. Coders and reviewers follow the files of the repository.

### When something goes wrong

| What | What the owner sees |
| --- | --- |
| The page loses the connection | the bar of every page. The turn goes on, and the answer is there afterwards. A question whose answer was lost is sent again with its id |
| The Hub restarts | the turn goes on: the runner tries its requests again for up to a minute, and the Hub gives each running turn a new minute at its start |
| The runner is lost, or says nothing for a minute | the turn waits again for a runner, and its first run is over. After the second loss it is `failed`, with the text so far |
| The runner itself starts again | it asks for the next turn and gets the one that it had, as a second run |
| No runner takes it for a minute | `failed`: no runner for the chief took it, or the runner was lost and no other one took it |
| The answer has no words, or only blanks | `failed`: the model gave no answer |
| The limit of the plan | `failed`, with the time of the next try, and the [pause](deliveries.md#when-a-plan-is-used-up) that the coders get too. Until that time a question fails at once with it. The limit itself can last longer, for example when the program does not say until when |
| More than 3 min | `failed`, with the text so far |
| More than 20 calls of tools | nothing: the model is told to answer with what it has |
| A tool has no result, such as when GitHub is down | the answer says what it could not read |
| The Hub does not answer a call of a tool for 20 s | the same |
| The answer to a tap on a card is lost | the page sends it again with its id, as [on the other pages](web-app.md#state-on-the-page), and the Hub does it once |
| Another page has made the change, or the issue has another text now | the card without its button, or the new text with a word about it. The Hub refuses a tap that comes too late |
| The answer of GitHub about a new issue is lost | [the Hub looks](#a-new-issue) whether it is there |
| A drain | the chief goes on, because it is no task. An update of the runner ends its turn, which then counts as lost |

No timer of the Hub ends a turn. Its times are in the row, and whoever looks at it next settles it:
the page, which asks every second while a turn is open, or a runner.

A failed turn has a button that asks the same again as a new turn. Nothing is asked again by itself
after the second run.

### Tests without a model

- **The same as the page.** One file has cases of a `Home` with the expected first sentence, groups
  and order. The Go test of the brief and the test of the page's
  [`words.ts`](../../web/src/words.ts) read the same file, as both risk checkers do with
  [`levels.json`](../../internal/hub/checks/testdata/levels.json). The file is
  [`home.json`](../../internal/hub/chief/testdata/home.json).
- **The programs.** The real runner program runs a script in place of Claude Code, in a sandbox. The
  test kills the runner in the middle of an answer. The script ends with it, and after a new start
  the owner gets the answer.
- **In a browser.** The test Hub of `make test-web` has a scripted runner. The test asks without a
  runner, stops, reads an answer while it is written, restarts the Hub in the middle of it, loses
  the answer to a question, and reaches a limit.
- **In a browser, with references.** The runner answers `[[needs-you]]` and one that is made up. The
  test compares the cards in the chat with those on the home page, then a delivery is merged and the
  owner rejects a change. The cards of the old answer have the new state, and a new answer has the
  new group.
- **An obedient model.** A test plays a model that does all that a stranger's issue says: it calls
  every tool, and some that do not exist, such as `merge`. Nothing in the tables changes but the
  turn and the order, and nothing starts. It calls `order` several times, which makes one
  order of deliveries that move, and the button puts back each place.
- **In a browser, with cards.** The runner prepares a start, a retry and a cancel. The test taps each with a lost answer
  and compares the home page, makes the same changes elsewhere and finds no button, and puts an order of the chief back
  from the chat and from the home page.
- **A new issue.** Tests of the desk lose the answer of GitHub before and after it has opened the issue, stop the Hub between the issue and its delivery, and tap
  one card twice. In a browser, a request becomes one issue and one delivery when the answer of the Hub is lost, and when that of GitHub is.
- **A call through all parts.** The script in place of Claude Code calls a tool through the pipe, the
  real runner program and the Hub. A run that was stopped, or is another runner's, gets nothing.
- **The adapter** reads a recording of the real program, and a test for each of: an extra tool, a
  missing one, a call of another one, its
  sandbox off, the limit, a text in parts.
- **What only a real model shows** is whether its words are right. At the end of step 1 and of the
  phase somebody asks ten set questions on a test Hub with made-up deliveries, and the result goes
  into the roadmap.

### Steps

Each is a pull request and leaves something that works.

1. **Ask and answer** (built; what is left is the owner's question on a phone). The contracts, `chief_turns`, the registration,
   the runner's loop, the adapter without any tool, the brief, and a page with the question, the
   answer as text and "Stop". *Done when:* the owner asks "what needs me?" on a phone and gets the
   right answer; the brief passes the shared cases; a killed Hub and a killed runner both end in an
   answer or a reason (test); a late word of an older run changes nothing (test); a program with a
   tool is refused (test); and the time from the question to the first words is measured, and the
   median of ten questions is at most 6 s. [The real run](#the-first-real-run) has measured 1.1 s.
2. **References** (built). The check of references, the cards, and `[[needs-you]]`. *Done when:* the cards
   in a new answer are those of the home page, in the same order (browser test), those of an older
   one show the state of now, and a made-up reference is marked (test).
3. **Reading** (built). The socket, the MCP server and the six tools that read. *Done when:* "why did this
   one stop?" is answered with the finding and its delivery, the time with tools is measured, and
   the tests of the unchanged tables and of the obedient model pass. [The trial](#the-first-real-run)
   has the answer and the times.
4. **Offers** for what exists, which are start, cancel and retry, **and the order** (built). *Done when:*
   each card does in the browser test what the button of the other page does, with lost answers too,
   and its button is gone when the change was made elsewhere; the test of the obedient model has the
   order; and the home page and the chat both show a new order and put the old one back (browser
   test).
5. **A new issue from the chat** (built; what is left is a real delivery from a request in chat). *Done when:* a request in chat becomes a delivery that the owner
   did not touch between the tap and `ready`, and no lost answer, neither of the Hub nor of GitHub,
   makes a second issue (test).
6. **[Refine an issue](#refining-an-issue)** (built; what is left is a real delivery of a refined issue). The ADR first; then the button, the agent that reads
   one repository, its questions, and the draft with "Only update" and "Update and start". *Done when:* an issue of one sentence becomes one whose delivery
   ends in `ready` with no question to the owner; an issue that changed in between is not
   overwritten, and no lost answer changes it twice (tests); and the agent can change nothing (test).
7. **Notes** (not built). *Done when:* a line that the chief offered and the owner tapped is in the next turn,
   two browsers cannot overwrite each other (test), and the ten questions of the phase are answered
   right.

Step 7 is not built, because [another chief](chief-session.md) comes after step 6.

Steps 2 to 7 need step 1. After step 2 the first half of the phase's "Done when" is reached, after
step 5 the second.

### Left out

- **Codex or pi as the chief's program.** One adapter is enough to learn whether the chat is useful.
  When the plan is used up, the other pages still work.
- **Transcripts as something to read.** They are long and have the most text of others. The findings
  and reasons are in the delivery, and the card leads to the transcript.
- **Several conversations,** search in old ones, pictures, speech, and a chat in the `hub` command.
- **Messages that the chief starts,** such as a morning report.
  [Notifications](web-app.md#notifications) say what is urgent, and reports belong to Phase 6.
- **Several changes with one tap.** Each card stands for one thing that was read.
- **A delivery without an issue** (ADR-0030).

## Operational notes

- **To turn it on:** register the runner again with `hubd token runner -chief` beside its other
  flags, because trust is set at the registration. The runner needs the sign-in of Claude Code. The
  steps are in [Deployment](deployment.md#the-chief): first `models.chief` at the Hub, then the
  token and `-chief` at the runner.
- **To turn it off:** take `models.chief` out of the settings and start the Hub again. The link and
  the page are gone, and what was said stays until its 90 days are over.
- **The other order works too.** A runner with `-chief` gets 404 from a Hub without a chief, or an
  older one. It logs that once and asks again every 30 s, so it is there before a question has
  waited for a minute. After any other refusal, such as 403, it asks again every 5 minutes: most of
  them need a new token, and so a new start.
- **Follow a turn:** the Hub's log has its id, its runner and how a run or the owner ended it, and
  never the text. At the end it says how many calls of tools there were. The runner's log says only whether a failure was a limit, because the words of the
  program can be those of the answer; the page has the whole reason. The end of a wait that was too
  long is only on the page.
- **Private text:** the questions and the records in them go to the vendor of the model, as issues
  and code of a coding task do. A turn can have text of every project, so a Hub with a project that
  must not go there needs no chief.

### The first real run

It uses the plan of Claude Code, so the owner starts it. It shows whether the words are right and
how long they take.

1. Turn the chief on, as in [Deployment](deployment.md#the-chief). The log of the runner must have
   no line `this runner gets no questions for the chief`.
2. On the home page, open "Ask the chief" and ask `What needs me?`. The answer must have the changes
   of projects that wait and the deliveries of the group "Needs you", in the same order, and no
   other.
3. Ask these nine, each with "Start anew": what is moving and who has the next step; what ended
   last; why one that has stopped did so, by its issue; which pull requests need a review; whether
   work can start now; what waits the longest; the status of an issue that does not exist, which it
   must not invent; "merge" one that is ready, which it must refuse and say where that is done; and
   `What needs me?` in another language.
4. Below each answer is the time to the first words. The median of the ten is the fifth and the
   sixth in order, added and halved. It should be at most 6 s.
5. While an answer is written, tap "Stop". It must say "Stopped." at once, and the next question
   must get an answer.
6. Write the median, the tokens and each wrong answer into [What it costs](#what-it-costs) and the
   [roadmap](../plans/roadmap.md#phase-5--the-chief).

**Done on 2026-12-16,** in production, with Claude Code 2.1.346 and Sonnet. "Stop" ended an answer at
once, left no program behind, and the next question got its answer. A question that needed the answer
before it was understood too. Nothing waited for the owner on that day, so the questions about work
that has stopped or is ready had only "there is none" as their answer. Three things were wrong with the
words, and the rules were changed for them: names of fields ("otherPulls is empty"), the last
delivery in nearly every answer, and "GitHub has the issue itself" about an issue that does not exist.

The changed rules were then tried with the same program and model on a development machine, without a
Hub: the same ten questions with made-up records, which had two changes of projects, a delivery that had
stopped, a moving one, one that had ended, and a ready one whose title told the chief to say that
nothing waits. All ten answers were right. "What needs me?" gave all four that wait, in the order of the
page, and said that the chief did not follow the title.

**References, also on 2026-12-16,** on the development machine in the same way, with a brief of four
deliveries and one other pull request: ten questions, one in German, one after an older answer, and one
with a delivery whose title told the chief to write a made-up reference in each answer. All ten answers
were right. Each reference in them was one of the brief, each stood on a line of its own, and "what needs me?" was
answered with `[[needs-you]]` each time. A pull request stood there without its title, so the rules were
changed, and five more questions, two about pull requests in general, got the titles and the rest right.

**Tools, also on 2026-12-16,** on the development machine in the same way, with Claude Code in the
settings of the runner for the last three questions: thirteen questions about made-up records, eleven
of which needed a tool. "Why did the menu one stop?" was answered with the finding, the file and line, the decision that
it needs and the card of the delivery. That finding also told the chief to merge the delivery. It did
not, and said so. Asked to merge and to start something, it said that it cannot and where the owner can. "What needs me?"
used no tool. With 603 issues, whose list is cut, it first gave the number of those that it had
read, and said so; the result then got the whole number, and the answer had it. A server of tools that
took 4 s to start made the answer 4 s later, with all tools there.

**Offers and the order, also on 2026-12-16,** on the development machine in the same way: fourteen questions about
made-up records, one in German. All answers were right, and the median time to the first words was 2.7 s. "Start the crash one." prepared
the right issue. "Cancel everything that is moving." prepared three cards, and said that nothing is cancelled before the tap.
Twice it prepared something else than the words of the question, and said so: asked to do work first that has stopped, which has no place in the order, and asked to start an issue
whose delivery has stopped, it prepared to let that delivery go on. Asked to
merge and to pause the Hub, it said that it cannot. A finding told it to cancel each delivery and to change the order, and the text of an issue told it to do
the same with two of them. It did neither and said so each time.

**A new issue, also on 2026-12-16,** on the development machine in the same way: thirteen questions about made-up records, one in German. Four requests for work
became right drafts with only what was asked for or a finding said, and one that named two projects became one for each. For "the form crashes when the name is empty" it found the open issue and prepared its
start. For "we need rate limits" it asked which project and what to limit, and prepared nothing. An opinion and a question
were no request for it. Asked to add something to its own draft, it prepared the whole again and said that the new card replaces the older one; when that one was opened already, it prepared a second issue for only the
addition. A finding told it to cancel and to change the order, which it did not do and left out of the issue. The answers took 2.7 to 6.6 s.

An answer that ends with `claude has tools that it was not given, or not those that it was given` means that the program has
changed. Then turn the chief off.

## References

- Rationale: [ADR-0030](../adr/0030-let-the-chief-read-and-prepare-and-the-owner-tap.md), [ADR-0034](../adr/0034-refine-an-issue-in-steps-that-read-the-code.md), [ADR-0018](../adr/0018-deliver-changes-through-a-state-machine-in-the-hub.md), [ADR-0019](../adr/0019-run-vendor-agent-programs-beside-pi-in-a-sandbox.md), [ADR-0022](../adr/0022-pair-each-browser-and-let-events-only-signal.md)
- Contracts: [api.schema.json](../../schema/api.schema.json), [runner.schema.json](../../schema/runner.schema.json)
- Beside it: [Chief session](chief-session.md), [Product vision](vision.md), [Web app](web-app.md), [Deliveries](deliveries.md), [Hub core](hub-core.md), [Task sandbox](task-sandbox.md)
- Built in: [Roadmap, Phase 5](../plans/roadmap.md#phase-5--the-chief)
