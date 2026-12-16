# Web app

Living document. Rationale:
[ADR-0021](../adr/0021-serve-the-hub-on-a-tailnet-address-of-its-own.md) (its own address),
[ADR-0022](../adr/0022-pair-each-browser-and-let-events-only-signal.md) (sign-in and state),
[ADR-0018](../adr/0018-deliver-changes-through-a-state-machine-in-the-hub.md) (deliveries).
Contracts: [api.schema.json](../../schema/api.schema.json),
[events.schema.json](../../schema/events.schema.json).

**Nothing here is built yet.** The [status page](deliveries.md#the-status-page) is what the Hub
has today. Each step of [the plan](#steps) updates this document.

## Overview

One page, on a phone and on a desktop, says what needs the owner, what is moving and who has the
next step. It shows what the Hub has stored, and it can start, retry and cancel. The owner merges
on GitHub.

```
phone, desktop ──HTTPS on the tailnet──► Hub (one program)
                                          ├─ the app's files, built into it
                                          ├─ GET  what is stored
                                          ├─ POST start, retry, cancel, order
                                          └─ the event stream: "ask again"
```

## Design

### What the owner sees

**Home** has four groups, always in this order. A group that is empty takes one line.

| Group | What is in it | Order |
| --- | --- | --- |
| Needs you | Deliveries that are ready or have stopped | longest waiting first |
| Moving | All other open deliveries, with the next step and who has it. One that waits for a runner or for the limit of a plan says so, with the time of the next try | the order of the work |
| Other pull requests | Open ones that Constellation did not make, in each repository that has the App | needs a review, then by age |
| Recent | The last 10 that have ended | newest first |

- A card has the repository, the issue, the title, and one sentence about the state. A ready one
  links straight to the pull request. A stopped one shows the reason in full, because the reason
  is what the owner has to decide on.
- The first thing on the page is a sentence: `2 need you, 1 is moving`. The same number is in
  the title of the page and on the app's icon.
- **When the app is not connected,** a bar says since when, and each time on the page is the
  time of what it shows. Actions are off.
- **When the Hub drains or a runner is gone,** the page says it at the top, because work then
  stands still for a reason that no single card explains.

**A delivery's page** answers three questions from top to bottom: what is the decision, what was
done, what did it cost.

1. The state, the reason, and the actions that are possible now.
2. The open findings, and the notes of the reviews that passed.
3. The steps as a line of rounds: plan, code, checks, review, CI, the steward's check. Each has
   its result, model and time, and opens to its findings or its transcript.
4. The issue as it was approved, the plan, and the coder's text.
5. Time, rounds and tokens, for each model. Tokens are the number that the program reported; a
   plan has no price for them, so the page shows none.

**A transcript** is the events of one task: what the agent wrote, and its tool calls, folded. It
follows the end while the task runs, until the owner scrolls up.

**Starting work:** a list of the open issues of the projects. The page shows the text of the
issue, and the owner starts exactly that text: the request has the time of the last change that
the page has shown, and the Hub refuses it when the issue has changed since. The delivery says
that it was approved in the web app, and in which browser. A label on GitHub still works, and
the rules for both are the same ([Deliveries](deliveries.md#who-may-start-retry-and-cancel)).

### State on the page

The rule of [ADR-0022](../adr/0022-pair-each-browser-and-let-events-only-signal.md): the page
shows answers, and events only tell it to ask.

- One `GET` for each view has all that the view needs, read from the database at one moment, with
  that time in it.
- One event stream is open for each browser tab, with `delivery/<id>` and `project/<id>` in it.
  An event marks its view as old. The page asks again after at most one second, once for all
  events until then.
- After a reconnect, after the page was in the background, and after each action, the page asks
  for the whole view. It does not need a cursor for that, since it uses no event's content.
- The transcript is the one exception: it is made of events. It uses the cursor and the
  snapshot of [ADR-0010](../adr/0010-serve-a-state-snapshot-beside-the-event-stream.md), and
  starts again from the beginning when the Hub says that the cursor is too old.
- An action has an id that the page makes. When the answer is lost, the page asks for the
  delivery and shows where it is. It does not send the action again by itself.

### Sign-in

`hubd browser NAME` prints a link and, in a terminal, the same link as a QR code. The link opens
the page, which trades the code for a session. `hubd token revoke browser NAME` ends it, as for
a client or a runner. The rest is in
[ADR-0022](../adr/0022-pair-each-browser-and-let-events-only-signal.md).

### Notifications

- The app can be installed on a phone. An installed app can ask for notifications, and the owner
  turns them on for each browser.
- The Hub sends one when a delivery starts to need the owner: which one, and whether it is ready
  or stopped. It sends none for work that moves.
- They go through the browser's push service, encrypted for that browser. The service learns
  that there was a message, when, and for which browser.
- Several within a minute become one.

### The program

- **`web/`** is an npm workspace with TypeScript and Preact. Types come from
  [`ts/schema`](../../ts/schema), as for the sidecar. It has no other framework, and loads
  nothing from another address.
- **`make web`** builds it into a directory that git ignores, and `hubd` takes the files in at
  its own build. A `hubd` without them still starts and says so on the page, so that Go tests
  need no Node.
- The page has a strict content policy, and text of issues and agents is only ever text.
- **Tests:** the rules for state are functions without a browser, tested with `node --test`. A
  CI job runs the built app in a browser against a Hub with scripted deliveries: it cuts the
  connection, restarts the Hub, loses the answer of an action, and then compares the page with
  the database.

### Steps

Each is a pull request or a few, and leaves something that works.

1. **The address.** The Hub on the tailnet, behind a setting, with the status page as it is.
2. **The app, read-only.** Pairing, home with the first, second and fourth group, and the bar
   for a lost connection. It replaces the status page.
3. **A delivery's page,** with the transcript, time and tokens.
4. **Actions:** retry with a note, cancel, start an issue, change the order.
5. **Other pull requests** on the home page.
6. **On the phone:** installing, and notifications.
7. **Merge rules,** switched off, with an ADR of their own first.

## Operational notes

- The first start on the tailnet needs a tagged key from the owner. Without it, the Hub logs the
  link to sign in and serves loopback only until then.
- When the page does not load: is the Hub running (`systemctl status`), is its node connected
  (the Hub logs each change), and may this device reach the tag in the tailnet's policy?
- A browser that is refused sees which of the two is missing: the tailnet user or the session.

## References

- Rationale: [ADR-0018](../adr/0018-deliver-changes-through-a-state-machine-in-the-hub.md), [ADR-0021](../adr/0021-serve-the-hub-on-a-tailnet-address-of-its-own.md), [ADR-0022](../adr/0022-pair-each-browser-and-let-events-only-signal.md)
- Contracts: [api.schema.json](../../schema/api.schema.json), [events.schema.json](../../schema/events.schema.json)
- Built in: [Roadmap, Phase 4](../plans/roadmap.md#phase-4--what-needs-me)
