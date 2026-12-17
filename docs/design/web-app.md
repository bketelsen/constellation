# Web app

Living document. Rationale:
[ADR-0021](../adr/0021-serve-the-hub-on-a-tailnet-address-of-its-own.md) (its own address),
[ADR-0022](../adr/0022-pair-each-browser-and-let-events-only-signal.md) (sign-in and state),
[ADR-0024](../adr/0024-notify-the-owner-through-the-browsers-push-service.md) (notifications),
[ADR-0025](../adr/0025-let-the-hub-merge-only-by-a-rule-of-the-owner.md) (merge rules),
[ADR-0031](../adr/0031-let-the-owner-approve-what-weakens-a-project.md) (changes of projects),
[ADR-0018](../adr/0018-deliver-changes-through-a-state-machine-in-the-hub.md) (deliveries),
[ADR-0026](../adr/0026-remove-only-the-transcripts-of-work-that-ended-long-ago.md) (old transcripts),
[ADR-0038](../adr/0038-let-a-cancelled-or-closed-delivery-go-on-from-its-branch.md) (reopen).
Contracts: [api.schema.json](../../schema/api.schema.json),
[events.schema.json](../../schema/events.schema.json).

**Built so far:** all steps: the [address](hub-core.md#the-address-on-the-tailnet), the
[pairing](hub-core.md#browsers), the [home page](hub-core.md#the-home-page) with all other open pull requests, the page of a
[delivery](hub-core.md#deliveries-in-the-api), where the owner can retry and cancel it, and the
[open issues](hub-core.md#issues-in-the-api), where the owner starts one, [notifications](#notifications), the [merge rules](#merge-rules) and the [log of the Hub](#the-log). Beside the steps, the owner
[approves changes of projects](#what-the-owner-sees), and there are the first four steps of [the chief](chief.md), which is
off by default.

## Overview

One page, on a phone and on a desktop, says what needs the owner, what is moving and who has the
next step. It shows what the Hub has stored, and it can start, retry and cancel, and approve a change of a project. The owner merges
on GitHub, taps a merge that [the chief asks for](chief-session.md#what-needs-a-tap), or lets the Hub merge by a [rule](#merge-rules).

```
phone, desktop ──HTTPS on the tailnet──► Hub (one program)
                                          ├─ the app's files, built into it
                                          ├─ GET  what is stored
                                          ├─ POST start, retry, cancel, order, approve, merge rules
                                          └─ the event stream: "ask again"
```

## Design

### What the owner sees

**Home** has four groups, always in this order. A group that is empty takes one line.

| Group | What is in it | Order |
| --- | --- | --- |
| Needs you | Deliveries that are ready or have stopped | longest waiting first |
| Moving | All other open deliveries, with the next step and who has it. One that waits for a runner or for the limit of a plan says so, with the time of the next try when the Hub knows one | the order of the work |
| Other pull requests | Open ones that no open delivery has, in the repository of each project | those that need a review, then the others, each oldest first |
| Recent | The last 10 that have ended | newest first |

- **Refining** is a short list below "Needs you", and is there only when an agent [refines an issue](chief.md#refining-an-issue):
  its title, and whether the agent works, asks or has a draft. It does not count as work that needs the owner, and the
  list of open issues says the same beside the issue.
- A card has the repository, the issue, the title, and one sentence about the state. A ready
  one links straight to the pull request, and says why the Hub has not merged it when a rule would have. A stopped one shows the reason in full, because the
  reason is what the owner has to decide on.
- **Another pull request** has one line: its title, which links to GitHub, who opened it and when,
  whether it needs a review, and its checks. A draft needs none. The page shows 10 and has a
  button for all.
  - They come from the projects' repositories only, because a project is how the owner says that a
    repository belongs to this Hub. Anybody could give the App another one.
  - One of a delivery that was cancelled is among them, because it stays open and somebody has to
    close it, or take the delivery up again.
  - The Hub reads them [in the background](hub-core.md#the-home-page), so the group has a time
    of its own. One that was merged a moment ago can still be there for a minute or two.
  - They do not count as work that needs the owner, in the sentence at the top or in the title.
- **The chief asks** has a card for each thing that [needs a tap](chief-session.md#what-needs-a-tap): a merge, a merge rule or another text of a notebook. It comes first, only when there are some, and they count as work that needs the owner.
- **Changes of projects** that [need an approval](hub-core.md#changes-that-need-an-approval) come before these
  groups, oldest first, and only when there are some. Each says which project it is, what it allows
  more, and who asked.
- The first thing on the page is a sentence: `2 need you, 1 is moving`. It counts these cards and changes too. The
  same number is in the title of the page. The number on the app's icon counts deliveries only, as
  [a notification](#notifications) sets it.
- **When the app is not connected,** a bar says since when, and each time on the page is the
  time of what it shows. Actions are off. The bar is over the lower end of the screen, so it
  moves nothing under a finger when it comes or goes.
- **When the chief has changed [the order](chief.md#the-order),** a notice above "Moving" says so, with a button that puts
  the old one back.
- The way to a new issue is [the chief](chief.md#a-new-issue): the owner asks for the work, reads the draft and taps it.
- **When no runner is connected, or the Hub drains** ([issue
  104](https://github.com/bketelsen/constellation/issues/104)), the page says it at the top,
  because work then stands still for a reason that no single card explains.

**The chat,** `/#chat`, is there when [the Hub knows a service of the chief](chief-session.md#between-the-page-and-the-service), and then takes the place of the chief's page. It
follows the conversation as its events come, keeps what was typed and not sent, and shows the tool calls folded. It stays at the end while an answer grows, and a message that the owner sends brings the view back to the end; once the owner scrolls up it leaves the view alone, and the "Scroll to end" button brings them back. At its end are the cards of what the chief asks the owner for, and the changes of projects that wait; the view goes to the end of them whole, because [a card shows its text without scrolling inside of it](chief.md#what-keeps-it-from-acting).

**The chief's page,** `/#chief`, is there when [the Hub has a chief](chief.md#the-program). The owner asks a
question and reads the answer while it is written. A delivery or a waiting change of a project
that has a line of its own in the answer is there as the card of the home page, with its state now, and any other record as
[a link](chief.md#where-an-answer-comes-from). Below the answer are [the cards](chief.md#tools) of what the chief has prepared, each with
the button of the other page and the text of an issue or a note, and the notice of a new order. The page says when the question waits, when no
runner is there, and why there is no answer, and it can stop one. [Chief](chief.md#when-something-goes-wrong)
has each case.

**A delivery's page** answers three questions from top to bottom: what is the decision, what was
done, what did it cost.

1. The state, the reason, and the actions that are possible now.
2. The open findings, the notes of the reviews that passed, and what a merge rule did.
3. The steps as a line of rounds: plan, code, checks, review, CI, the steward's check. Each
   has its result, model, time and tokens, and opens to its findings and its transcript. A
   task that failed or was tried again has a line too.
4. The issue as it was approved, the plan, and the coder's text.
5. Time, tasks and tokens for each model, and the number of coding rounds. Tokens are the sum
   over all tasks of the delivery, also those that failed or were tried again, as the agent
   programs reported them. When a task reported none, the page says `at least`, and so it does when one attempt at a task
   ended without a report, for example since its runner was lost. It shows no price, because a
   plan has none.

Its address is `/#delivery/<id>`, so the Hub serves the same file for it, and the way back is
that of the browser.

**The page of a change of a project,** at `/#proposal/<id>`, has the reason in the words of the client and
marked as these, what the change allows more, and all that changes, line by line. A line that is added or
removed has its color as a whole and its sign in a column of its own, with a word for screen readers. Where the screen
breaks it, the rest is deeper than its beginning. The owner approves exactly that or rejects it. When
the client asks for something else meanwhile, or the project gets another version, the page says so
and has no buttons any more, and the Hub refuses a click that came before. There is no notification for these
changes.

**A transcript** is the events of one task: what the agent wrote, and its tool calls, folded. It
follows the end while the task runs, until the owner scrolls up. It says where an agent starts,
because a task that was tried again has more than one. When the Hub has
[removed it](hub-core.md#old-transcripts), because the work ended long ago, the page says so in its place. The
time and the tokens of the task stay.

**Starting work:** a list of the open issues of the projects. A project whose issues cannot be read
has the reason in its place, and the others are there all the same. The page of an issue shows its
repository, its title and its text, and the owner starts exactly that:

- The request has a digest of the three, as the Hub sent it. The Hub reads the issue again, and
  refuses the start when the digest is another one. A time would not do, because GitHub's has
  only whole seconds.
- The approval is stored as the owner's, with the id of the request as its key, and with the
  browser beside it. All other rules are those of the label
  ([Deliveries](deliveries.md#who-may-start-retry-and-cancel)). An issue that has an open
  delivery, for example since a label came first, starts nothing, and the page shows that
  delivery.
- When the issue changes while the owner reads it, or the project gets another repository, the page
  says so and keeps what is on the screen, until the owner asks for the new one. Nothing can be
  started before that. When there is no such open issue any more, the page says only that. A page
  from before an update of the Hub can have a digest of another form: its start is refused, and the
  page loads itself again with the issue as it is now.

- **"Refine this first"** is for an issue that says too little. It leads to a page of its own, at `/#refine/<id>`, where
  an agent that has read the code asks questions and writes a draft
  ([Chief](chief.md#refining-an-issue)). It reads only what the Hub has stored, so it follows the events. The owner's tap there changes the issue at GitHub, and starts it if they want. A title or a text that
  the owner has changed stays in the tab until then, and characters that nobody sees are shown in the fields as they are in all texts.

**Other actions:**

- **Retry,** with a note or without; one that is ready needs a note. Answering an agent that
  asked something is a retry with a note. The page says that it starts a full set of rounds.
- **Cancel** asks once more, and says that the pull request stays open.
- **Take it up again** is on the page of a delivery that is `cancelled` or `closed`: a field for the note, which is required, and the button. It continues on the same branch and the same pull request ([ADR-0038](../adr/0038-let-a-cancelled-or-closed-delivery-go-on-from-its-branch.md)). A merged delivery has nothing. A merge rule may merge the delivery afterwards, because the owner's own browser asked.
- **Order:** each open delivery has a place, which is stored, and a new one goes to the end.
  The card of each one that moves, but the first, has "Do this first". When several tasks of deliveries could start, the one whose delivery comes first does. Tasks
  that are not part of a delivery keep their place by age. The scheduler and the snapshot use
  the same rule ([ADR-0010](../adr/0010-serve-a-state-snapshot-beside-the-event-stream.md)).
  The limits stay as they are, and a running task is never stopped for another.

### Merge rules

([ADR-0025](../adr/0025-let-the-hub-merge-only-by-a-rule-of-the-owner.md))

The home page links to a page of their own, `/#rules`. It has each branch that a project at GitHub delivers to, and
says what the Hub merges there by itself: nothing, until the owner turns a rule on.

- The owner chooses `L4`, or `L3 and L4`. The page then says what that means, and asks once more. `L1` and `L2` are not offered.
- While the page has no fresh answer, or does not know what came of a request, it does not say that the Hub merges nothing.
- A rule that is on says since when, and which browser turned it on. One click turns it off, without another question. When the page
  shows it as off, the Hub merges nothing by it any more, except what GitHub was asked for and has not answered. Another page that is open shows a change at its next question, within 30
  seconds, and cannot turn a rule on before that.
- A rule whose branch no project has any more is still there, so that it can be turned off. A project that comes to that branch
  needs [an approval](hub-core.md#changes-that-need-an-approval), which names the rule.
- The page of a delivery has a part about each commit that a rule took up.

**On a phone and without a mouse:**

- A page is never wider than the screen. Where a finger is used, each button and
  each link can be hit on 44 pixels of height, when text has its usual size. A mouse keeps the shorter lines.
- The page keeps clear of the edges that a phone needs for itself.
- Each text has a contrast of at least 4.5 to 1, in light and in dark, also a button that is off.
- A page that is opened from another one gets the focus on its main heading, so that a screen
  reader says where it is. "Cancel", "No" and "Show all" go away when they are pressed, and give the focus to what
  comes instead.

### Stewards

The home page links to `/#stewards`, which has each [steward](stewards.md#a-steward) and a form for a new one. `/#steward/NAME` has its [notebook](stewards.md#the-notebook), its [looks](stewards.md#a-look) and its repositories. `/#ideas` has the [ideas](stewards.md#an-idea) of all of them, and `/#idea/ID` one, with the button that starts it. The home page has their number below "Needs you".

- **The notebook is changed in place.** What the owner has typed stays in the tab, with the version that it was made from. When another version comes meanwhile, such as by a tap, the page shows it and saves nothing until the owner says that
  theirs takes its place.
- **An idea starts below its whole text,** which the owner can change. When it gets another text meanwhile, the page keeps what they read, and the button is off until they ask for the new one. An idea for an open issue shows that issue as GitHub has it now, with its own button.
- **A repository that does not get the notebook** says why. The Hub asks GitHub for that each time the page is loaded.

### The log

The home page links to `/#logs`, which shows the log of `hubd` as [`GET /v1/logs`](hub-core.md#the-log-of-hubd) streams it: the newest 100 lines when it opens, then each new line, newest first. The page keeps at most 1000. The Pause button ends the stream, and the Resume button opens it again after the last line that the page has, so nothing is missed while it waited, as far as the Hub still keeps it. The page says when the Hub refuses the stream (for a browser that is not paired, or whose session ended, it says to pair again) or is gone, and it does not say "Streaming" then. The page has no view and takes no signals: it reads its own stream.

### State on the page

The rule of [ADR-0022](../adr/0022-pair-each-browser-and-let-events-only-signal.md): the page
shows answers, and events only tell it to ask.

- **One answer for each view.** One `GET` has all that the view needs, read from the database
  at one moment, with that time in it. Which runners are connected is not in the database, so
  the Hub adds that from its memory, and the other pull requests too, which have a time of their own.
- **When it asks:** when the view opens, at a signal, after each action, when the page comes
  back to the front, after a reconnect, 5 seconds after a request without an answer, and every 30
  seconds in any case. So a signal that is
  lost, or a change that has none, such as a runner that is gone, shows at the next request.
- **Signals** are the events of the streams `delivery/…`, `task-state/…`, `project/…`, `tap/…` and `steward/…`, also
  of ones that are new, from the end of the log on. The page opens the stream before its first `GET`, so nothing falls between the
  two. Signals within one second become one request. The pages about issues have no
  signals, because each of their answers is a question to GitHub.
- **One request at a time for each view.** It ends after 10 seconds without an answer. A
  signal, or the interval, that comes while a request runs leads to one more after it. An
  answer that is older than the one on the page is dropped.
- **Fresh or not:** when the last good answer is older than 45 seconds, the page is not
  connected. It shows the bar, and the actions are off until a new answer has come.
- **Only the tab in front has a stream.** The others close theirs, because a browser allows
  only a few connections to one address.
- **Actions** carry an id from the page. When the answer is lost, the page sends the same
  request with the same id until it has the outcome, which can be a new delivery. The Hub does
  it once. After a lost answer, only a Hub that has looked for the id can refuse (409 or 502);
  with any other answer the page asks again. After an hour the page gives up, and says that it
  does not know the outcome. While an outcome is open, and for a minute after the last key in the
  field for a note, the page does not load itself again for a new version of the app. The tab keeps
  an open request with its id, and a note that was not sent. A page that is loaded again in it goes
  on with both.
- **A transcript** is the stream `task/<id>` from its first event, like `hub tail`. It goes on
  after the last event that the page has, also when the stream was silent for 45 seconds. The
  answer for the delivery has the number of the last event of each task. Until the page has
  that event, it says that the transcript is not complete. It has a stream only while it is
  open and not complete, or its task runs, and tries again after 30 seconds when the Hub refuses
  it. When the Hub does not know that event any more, or has removed something after it, the page starts from the first one again and
  replaces what it had.

### Sign-in

`hubd browser NAME` prints a link and, in a terminal, the same link as a QR code. The link is for
the tailnet address when the Hub has one, and for loopback with `-local`. It opens
the page, which trades the code for a session. `hubd token revoke browser NAME` ends it, as for
a client or a runner. How the Hub checks a browser is in [Browsers](hub-core.md#browsers), and the
rest is in
[ADR-0022](../adr/0022-pair-each-browser-and-let-events-only-signal.md).

### Notifications

([ADR-0024](../adr/0024-notify-the-owner-through-the-browsers-push-service.md))

- The last part of the home page turns them on for this browser, with one click and the browser's own
  question. A first notification says that it works; when the push service does not take it, they
  are off and the page says why.
- On an iPhone only an app on the home screen can have them, and the page says so. An app that was
  installed may have the session of its browser or need a pairing of its own. Each turns its
  notifications on for itself.
- The Hub sends one when a delivery starts to need the owner: which one, whether it is
  ready or has stopped, and why it has stopped. It sends none for work that moves. A click opens the
  delivery, in the page that is open or in a new one.
- After one, the next comes a minute later at the earliest, unless the Hub starts again, with all that has begun to wait in
  between. One that does not wait any more is not in it. For several, it has the titles of the first 4
  without the reasons, and a click opens the home page.
- The page looks again whether they are on when it comes back to the front. When it cannot know, it
  says so. A browser that was paired anew by another name can still get them from before; then
  the page offers to end that or to turn them on for the new name.
- They go through the browser's push service, encrypted for that browser. The service learns
  that there was a message, when, and for which browser.
- The number of deliveries that need the owner is on the app's icon, where the browser can do that. A
  notification sets it, and so does the home page. While the page is closed, it stays as it is when a delivery
  stops waiting, until the next notification.
- When and how often the Hub tries is in [Hub core](hub-core.md#notifications).

### The program

- **`web/`** is an npm workspace with TypeScript and React
  ([ADR-0036](../adr/0036-build-the-web-app-with-react-and-shadcn-ui.md)). Types come from [`ts/schema`](../../ts/schema), as for the sidecar. It loads
  nothing from another address.
- **Styles** are in `app.css`, which the command of Tailwind CSS builds. The chat is made from components of shadcn/ui in
  [`components/ui`](../../web/src/components/ui/README.md). All other pages have a style of their own, which counts only below the class `page`.
- **The Hub compresses** the script and the styles for a browser that can read that, when it starts.
- **`make web`** builds it into a directory that git ignores, and `hubd` takes the files in at
  its own build. A `hubd` without them still starts and says so on the page, so that Go tests
  need no Node.
- **`sw.js`** is the service worker. A browser gets it when its notifications are turned on. It only shows them: it
  keeps no files and answers no requests, so the page never comes from an old copy.
- `icon.mjs` draws the icon for a phone's home screen from `icon.svg` at each build, because the
  repository holds no binaries.
- **The footer** of every page says which version of `hubd` serves it. `hubd` writes its own version (set by
  `scripts/release.sh`, `0.0.0-dev` otherwise) into the `hubd-version` meta tag of the page, and
  that version is part of the page's tag and of the `app` version that every answer carries, so a browser gets the page again after an update, and an open tab loads itself again.
- The page has a strict content policy, and text of issues and agents is only ever text.
- **Tests:** the rules for state are functions without a browser, tested with `node --test`.
  `make test-web`, which CI runs, drives the built app in a browser against a Hub whose deliveries
  do what the test says. It cuts the connection with and without a close, restarts the Hub, changes
  deliveries while it is away, follows a transcript over a restart, and ends the session. After
  each step it compares the page with what the Hub has stored. With the actions come lost answers
  of a start and of a retry. A notification is given to the browser directly, because a test has no
  push service; the test of the Hub reads the messages as a browser does, and has the example of
  the standard. On a screen of 375 pixels a test opens each kind of page and checks its width, what
  a finger can hit, and the focus.

### Steps

Each is a pull request or a few, and leaves something that works.

1. **The address** (built). The Hub on the tailnet, behind a setting.
2. **The app, read-only** (built), on the tailnet address and on loopback. Pairing, home with the
   first, second and fourth group, and the bar for a lost connection.
3. **A delivery's page** (built), with the transcript, time and tokens.
4. **Actions:** retry with a note, cancel, start an issue, change the order. Built.
5. **Other pull requests** on the home page (built).
6. **On the phone** (built): installing, and notifications.
7. **Merge rules** (built), switched off until the owner turns one on.

## Operational notes

- The first start on the tailnet needs a few things from the owner, see
  [the address on the tailnet](hub-core.md#the-address-on-the-tailnet).
- When the page does not load: is the Hub running (`systemctl status`), is its node on the
  tailnet (the Hub logs `listening on the tailnet`), and may this device reach the tag in the tailnet's policy?
- A browser that is refused sees which of the two is missing: the tailnet user or the session.

## References

- Rationale: [ADR-0038](../adr/0038-let-a-cancelled-or-closed-delivery-go-on-from-its-branch.md), [ADR-0037](../adr/0037-let-stewards-look-in-a-sandbox-and-only-return-ideas.md), [ADR-0036](../adr/0036-build-the-web-app-with-react-and-shadcn-ui.md), [ADR-0035](../adr/0035-make-the-chief-a-claude-session-that-operates-constellation.md), [ADR-0034](../adr/0034-refine-an-issue-in-steps-that-read-the-code.md), [ADR-0018](../adr/0018-deliver-changes-through-a-state-machine-in-the-hub.md), [ADR-0021](../adr/0021-serve-the-hub-on-a-tailnet-address-of-its-own.md), [ADR-0022](../adr/0022-pair-each-browser-and-let-events-only-signal.md), [ADR-0024](../adr/0024-notify-the-owner-through-the-browsers-push-service.md), [ADR-0025](../adr/0025-let-the-hub-merge-only-by-a-rule-of-the-owner.md), [ADR-0031](../adr/0031-let-the-owner-approve-what-weakens-a-project.md), [ADR-0026](../adr/0026-remove-only-the-transcripts-of-work-that-ended-long-ago.md)
- Contracts: [api.schema.json](../../schema/api.schema.json), [events.schema.json](../../schema/events.schema.json)
- Beside it: [Stewards](stewards.md), [Chief](chief.md), the chat of Phase 5, and [Chief session](chief-session.md), which replaces it
- Built in: [Roadmap, Phase 4](../plans/roadmap.md#phase-4--what-needs-me)
