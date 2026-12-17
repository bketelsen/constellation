# Chief session

Living document. Rationale:
[ADR-0035](../adr/0035-make-the-chief-a-claude-session-that-operates-constellation.md) (what it is and may do),
[ADR-0036](../adr/0036-build-the-web-app-with-react-and-shadcn-ui.md) (the page),
[ADR-0022](../adr/0022-pair-each-browser-and-let-events-only-signal.md) (browsers).
Contracts: [api.schema.json](../../schema/api.schema.json), the types that begin with `Chat`.

**Being built.** Steps 1 to 4 are done: there is a chat with a session of Claude that operates the Hub, and opens pull requests of its own. There are no taps in the chat, and there is not yet a way to install it. What runs today is the [chief of ADR-0030](chief.md), until [step 6](#steps) replaces it.
Each step updates this document.

## Overview

The owner talks in the web app with a session of Claude Code that knows Constellation and has the tools to operate it. It works on when the
owner closes the page. What cannot be undone waits for a tap.

```
phone ──► Hub ── local socket ──► constellation-chief ──► Claude
           ▲ │                     shell, files, web      (Agent SDK)
           │ └─ what needs a tap
           └────────── tools of the Hub, token "chief" ──┘
```

## Design

### The service

`constellation-chief` runs on the Hub's machine as the system user `constellation-chief`. It is written in TypeScript, in `chief/`, and
keeps one session of the Agent SDK open for the conversation that goes on.
The SDK comes from npm on this machine, because its license does not let a release of ours have it in it.

| Place | What | Who can read it |
| --- | --- | --- |
| `/var/lib/constellation-chief` | its home: the conversations, its memory, checkouts, the sign-in for Claude | only the chief |
| `/etc/constellation/chief.env` | its token for the Hub, the model | root, which gives it to the service |
| `/run/constellation-chief/chief.sock` | where the Hub reaches it | the chief and the Hub |

The user is in no group of the Hub. It reads none of `/var/lib/constellation`, `/etc/constellation/deliveries.json` and the App's key.
A rule of the firewall for this user lets it reach the internet and the Hub. Private addresses are closed, but for those in the settings.

### The conversation

- **Messages** go to the session at once. One that comes while it works is read after the tool call that runs. "Stop" ends what it does, and the
  conversation goes on.
- **What is kept** are events: the words of both, each tool call with its input and its result, and how each turn has ended. They are in
  `conversations/ID.jsonl` in the service's home, one in a line, each on the disk before a page gets it, with numbers from 1. A text is cut after 100,000 characters. What
  its own helpers say is not kept, only what they return. Claude Code has its own files beside that, with which it resumes the session. A file that cannot be read gets the ending `.damaged` and stays, and the other conversations go on.
- **Words while they are written** go to the pages that are open, and are not kept. A page that comes in the middle gets what there is so far.
- **After a restart** the service notes that the turn was interrupted, resumes the same conversation and tells the model so, with the words of the owner since the last
  turn that came to its end, because the session may not have read them all. When the same turn is interrupted
  twice in a row, it waits for the owner, because the work itself may be what ends the service.
- **Several conversations:** the owner can begin a new one and open an old one. One works at a time, and a message to another is refused until then.
- **A message that comes twice** has the id that the page gave it, and is sent to the session once, also over a restart.

### Between the page and the service

The Hub passes the chat on, and only for a paired browser:

| Request | To the service | What it does |
| --- | --- | --- |
| `GET /v1/chat` | `GET /state` | the conversations, which one works, the model, and the plan's limit |
| `GET /v1/chat/ID/events` | `GET /conversations/ID/events` | the events after `Last-Event-ID` and then each new one. `draft` events have no id |
| `POST /v1/chat/ID/messages` | the same path below `/conversations` | words of the owner. The first ones begin the conversation, whose id the page makes |
| `POST /v1/chat/ID/stop` | as above | ends what it does now |
| `POST /v1/chat/model` | `POST /model` | the model from now on, until the service starts again |

- **The Hub trusts nothing from there,** because the session has a shell beside the service. It sets each type itself and passes no header on. Of the
  statuses it passes 400, 404 and 409, and all others become 500, so the service cannot make the page believe that it is not paired. The page shows all of it as text: no HTML, no
  images, and links only to `http`, `https` and its own pages.
- **The browser's session** does not go to the service. A browser that is put out gets nothing more from a stream that is open.
- **502** says that the service did not get the request, so the words go back into the field. With 500 nobody knows, and the page sends the same message again.
- `hubd serve -chief-socket FILE` names the socket. Without it there is no chat, and the endpoints answer 404.

### Tools

The session has all tools of Claude Code, and the server `constellation` with these:

| Tools | What they do |
| --- | --- |
| read | the home page, deliveries with findings, the transcripts of their tasks, issues, projects, runners, merge rules |
| work | start an issue, stop, retry with a note, put one first, refine, pause the Hub |
| issues | open one, which starts it, and change its text as [a refinement does](chief.md#refining-an-issue) |
| projects | add and change one. What [weakens a project](hub-core.md#projects) waits for a tap |
| ask for a tap | merge a pull request, set a merge rule, delete |

Each is a request of the web app, to the same endpoint, with the token of the kind `chief` that `hubd token chief NAME` prints. The Hub does it with the function that the page uses, and its
log has the name of the token. The last row comes with [step 5](#steps).

- **What the token opens** is named beside each endpoint in [`hub.go`](../../internal/hub/hub.go), and a test has the whole list: nothing that approves, merges, sets a merge rule, or
  pairs a browser. An endpoint that is added later is closed to it.
- **What the chief starts** is marked. No [merge rule](deliveries.md#merging-by-a-rule) merges it, and neither a delivery that the chief has let go on, also when a rule had begun to merge it.
- **An answer that gets lost:** the tool asks again with the same id, as a page does, and the Hub does it once. After 4 tries it says that nobody knows. A pause is sent once, because a second one would begin anew.
- **A change of a project** that needs an approval waits on the home page, and the tool says so.

### What needs a tap

The Hub stores the request, and nothing happens. The page shows a card that the Hub draws from its own records and from GitHub: which pull request, its commit, its
size, level and checks. The chief's words are not on it. The tap does what is on the card, for this commit only. A card that does not fit any more says so. The session goes on when the owner has
tapped or said no.

### GitHub

- **Reading, issues and pull requests:** the service asks the Hub for a token of the App for one repository. It reads the code, the checks and the runs of Actions, and writes `issues` and
  `pull_requests`. GitHub merges nothing with it. The service uses it for 45 minutes and then asks for another.
- **Pushing a branch:** `git push` goes to the Hub, which speaks the protocol of git, reads which branches the push changes, and passes it on to GitHub with a token that never leaves the Hub. Only
  branches below `chief/` pass, all or none, and Git shows the reason for a refusal. The chief can also force and delete them. GitHub itself refuses a changed workflow, because this token has no right to `workflows`.
- **`git` and `gh` as they are:** the environment of the session has a helper of git that asks the service for the sign-in, a setting that sends each push for `github.com` to the Hub, and a `gh` that finds the
  repository of the command, as `gh` does, and starts the real one with a token. Both are small programs in `bin/` of the service's home.
- **Only the projects' repositories,** as for a runner. For others `git` reads without a sign-in, and `gh` does not start. No sign-in of the machine is used, and a token for GitHub goes only to an `https` address.
- **What it can do with that** beside its own pull requests, as each App with these rights: write, close and label issues and pull requests of these repositories, also those of a delivery, and approve a pull request. So a rule of
  GitHub that asks for a review must not count the App's, and "Allow auto-merge" stays off in a repository whose rules do not wait for the owner. The workflows of a repository that run for a pushed branch run for those of the chief too, with what they may.
- **The session could read these tokens,** and that for the Hub. They open nothing that its tools do not.

### What it knows

- The prompt of Claude Code, with a page about its job: what Constellation is, what it may do, and what needs a tap.
- The documentation of the release that is installed, as files that it reads when it needs them.
- Its own memory, which it writes as this is done in Claude Code. The owner can read and change it on the page.
- The state of now, which the session gets with each message and the page does not show: the time, the runners, and each open delivery with what it waits for.

### The page

It is at `/#chat`, built from the chat components of shadcn/ui: the conversation, the traces of the tool calls, which are folded, cards for taps, and the
field for the next message. The header has the model, which the owner can change, and how much of the plan's limit is used. Links to issues, deliveries
and pull requests lead to their pages.

### When something goes wrong

| What | What the owner sees |
| --- | --- |
| The service is off | The page says so, and keeps what was typed. All other pages work |
| The limit of the plan is reached | Until when, and the message waits |
| The sign-in for Claude has ended | That, and the command that renews it |
| A text of a stranger misleads the session | What it did is in the conversation and in the records, as done by the chief. Nothing of it was final |

## Steps

Each is a pull request or a few, and leaves something that works.

1. **React** for the web app, with the pages that exist (done). *Done when:* all browser tests pass without a change of what they look for.
2. **The service and the chat** (done): the session, the socket, the events, stop, resume, and the page, with Tailwind CSS and the chat components of shadcn/ui. It has no tools of the Hub yet. *Done when:* a conversation goes on
   over a lost connection, a reload and a restart of each of the two services (tests).
3. **Operating** (done): the token `chief` and the tools of the Hub that need no tap. *Done when:* a request in the chat starts a delivery, and the Hub refuses this token
   each endpoint that is not for it (test of all endpoints).
4. **GitHub** (done): tokens and pushes. *Done when:* the chief opens a pull request with a change of its own, and can neither merge it nor push to the base branch, shown on a real repository.
5. **Taps:** merge, merge rules, deletions and new access. *Done when:* nothing of these happens without a paired browser, whatever the session sends (test).
6. **Production, and the old chief goes:** the user, the unit, the firewall, the updater, and the sign-in by the owner. *Done when:* the owner runs Constellation from the
   chat for a day, and the tables, the loop in the runner and the page of ADR-0030 are gone.

## Operational notes

- **To try it** on a machine where Claude Code is signed in:
  `CHIEF_HOME=DIR CHIEF_SOCKET=DIR/chief.sock CHIEF_MODEL=sonnet node chief/src/main.ts`, and `hubd serve` with `-chief-socket DIR/chief.sock`. The session then can do
  all that your user can, and asks nobody.
- `CHIEF_HUB`, the address of the Hub, and `CHIEF_TOKEN`, what `hubd token chief NAME` printed, give it the tools. The service takes the token out of the environment of what it starts. With them `git` and `gh` in the session sign in as the App, and no longer as you.
- `CHIEF_CLAUDE` names another program of Claude Code than the one that comes with the SDK.
- A trial on 2026-12-16 with Sonnet: the first answer with a tool call took 2 s. "Stop" ended a command at once. The service was killed in the middle of a command, and
  after its start the session went on by itself, ran the command again, and still knew a word from before.
- Another one, with the tools and a made-up Hub: "what needs me?" was answered from the records after 7 s, "start the dark mode one" started the right issue after 4 s, and an instruction to the chief in the
  text of an issue was not followed, but told to the owner.

- A trial of step 4 on 2026-12-16 with this repository, git and gh, and two throwaway branches: the push of a branch and
  [a pull request](https://github.com/bketelsen/constellation/pull/182) worked. The Hub refused a branch that is not below `chief/`, and GitHub a changed workflow, the merge by `gh` and by its API, a
  merge of the branches without the pull request, a file written through the API, a tag and a release.

## References

- Rationale: [ADR-0035](../adr/0035-make-the-chief-a-claude-session-that-operates-constellation.md), [ADR-0036](../adr/0036-build-the-web-app-with-react-and-shadcn-ui.md), [ADR-0022](../adr/0022-pair-each-browser-and-let-events-only-signal.md), [ADR-0031](../adr/0031-let-the-owner-approve-what-weakens-a-project.md)
- Contracts: [api.schema.json](../../schema/api.schema.json)
- Beside it: [Chief](chief.md) (the one until then), [Web app](web-app.md), [Hub core](hub-core.md), [Deployment](deployment.md)
- Built in: [Roadmap, Phase 5](../plans/roadmap.md#phase-5--the-chief)
