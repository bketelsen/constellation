# Chief session

Living document. Rationale:
[ADR-0035](../adr/0035-make-the-chief-a-claude-session-that-operates-constellation.md) (what it is and may do),
[ADR-0036](../adr/0036-build-the-web-app-with-react-and-shadcn-ui.md) (the page),
[ADR-0022](../adr/0022-pair-each-browser-and-let-events-only-signal.md) (browsers).
Contracts: [api.schema.json](../../schema/api.schema.json). The types come with the step that builds them.

**Being built.** Step 1 is done: the web app uses React. What runs today is the [chief of ADR-0030](chief.md), until [step 6](#steps) replaces it.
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
- **What the page gets** are the events of the session: text as it is written, each tool call with its result, the tokens, and the state of
  the plan's limit. The service numbers them, and a page that was away gets those that it has not seen.
- **After a restart** the service resumes the same conversation. A tool call that ran is told to the model as interrupted.
- **Several conversations:** the owner can begin a new one and open an old one. One works at a time.
- **A message that comes twice** has the id of the page's request, and is sent to the session once.

### Tools

The session has all tools of Claude Code, and the server `constellation` with these:

| Tools | What they do |
| --- | --- |
| read | the home page, deliveries with findings and transcripts, issues, projects, runners, rules, the log of the Hub |
| work | start an issue, stop, retry with a note, change the order, refine |
| issues | open one, and change its text as [a refinement does](chief.md#refining-an-issue) |
| projects | add and change one. What [weakens a project](hub-core.md#projects) waits for a tap |
| ask for a tap | merge a pull request, set a merge rule, delete |

Each is a request to the Hub with the token of the kind `chief`. The Hub does it with the function that the page uses, and notes that
the chief has done it and for which message.

### What needs a tap

The Hub stores the request, and nothing happens. The page shows a card that the Hub draws from its own records and from GitHub: which pull request, its commit, its
size, level and checks. The chief's words are not on it. The tap does what is on the card, for this commit only. A card that does not fit any more says so. The session goes on when the owner has
tapped or said no.

### GitHub

- **Reading, issues and pull requests:** the service asks the Hub for a token of the App for one repository, with `contents: read`, `issues: write` and
  `pull_requests: write`. `gh` and `git` in the shell use it. GitHub merges nothing with it, which a test on a real repository has to show
  before step 4 is done.
- **Pushing a branch:** `git push` goes through a helper to the Hub. The Hub refuses tags, the base branch of each project and the branches of open deliveries.
- **Only the projects' repositories,** as for a runner.

### What it knows

- The prompt of Claude Code, with a page about its job: what Constellation is, what it may do, and what needs a tap.
- The documentation of the release that is installed, as files that it reads when it needs them.
- Its own memory, which it writes as this is done in Claude Code. The owner can read and change it on the page.
- The state of now, as the first words of each message: what needs the owner, what moves, and the time.

### The page

It is at `/#chief`, built from the chat components of shadcn/ui: the conversation, the traces of the tool calls, which are folded, cards for taps, and the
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
2. **The service and the chat:** the session, the socket, the events, stop, resume, and the page, with Tailwind CSS and the chat components of shadcn/ui. It has no tools of the Hub yet. *Done when:* a conversation goes on
   over a lost connection, a reload and a restart of each of the two services (tests).
3. **Operating:** the token `chief` and the tools of the Hub that need no tap. *Done when:* a request in the chat starts a delivery, and the Hub refuses this token
   each endpoint that is not for it (test of all endpoints).
4. **GitHub:** tokens and pushes. *Done when:* the chief opens a pull request with a change of its own, and can neither merge it nor push to the base branch, shown on a real repository.
5. **Taps:** merge, merge rules, deletions and new access. *Done when:* nothing of these happens without a paired browser, whatever the session sends (test).
6. **Production, and the old chief goes:** the user, the unit, the firewall, the updater, and the sign-in by the owner. *Done when:* the owner runs Constellation from the
   chat for a day, and the tables, the loop in the runner and the page of ADR-0030 are gone.

## Operational notes

None yet. They come with step 6.

## References

- Rationale: [ADR-0035](../adr/0035-make-the-chief-a-claude-session-that-operates-constellation.md), [ADR-0036](../adr/0036-build-the-web-app-with-react-and-shadcn-ui.md), [ADR-0022](../adr/0022-pair-each-browser-and-let-events-only-signal.md), [ADR-0031](../adr/0031-let-the-owner-approve-what-weakens-a-project.md)
- Contracts: [api.schema.json](../../schema/api.schema.json)
- Beside it: [Chief](chief.md) (the one until then), [Web app](web-app.md), [Hub core](hub-core.md), [Deployment](deployment.md)
- Built in: [Roadmap, Phase 5](../plans/roadmap.md#phase-5--the-chief)
