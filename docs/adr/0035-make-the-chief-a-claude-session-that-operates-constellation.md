# 0035 — Make the chief a Claude session that operates Constellation

- **Status:** Accepted
- **Date:** 2026-12-16
- **Supersedes:** [0030](0030-let-the-chief-read-and-prepare-and-the-owner-tap.md)

## Context

- The owner used the chief of [ADR-0030](0030-let-the-chief-read-and-prepare-and-the-owner-tap.md) and wants another one. In their
  words: "a mostly unrestricted claude chat - in the web interface - that has all the tools, knowledge, connections to feed,
  operate, and supervise constellation", and "not much different than we are here", which is a session of Claude Code
  on a development machine. The delivery engine stays as it is.
- The chief of ADR-0030 has no shell, no files and no web, starts fresh at each question, and answers one at a time. It cannot look
  into a failed check, fix a setting or do a piece of work itself.
- The owner decided on 2026-12-16: the chief does everything without asking but what cannot be undone. A merge, a release, a deletion, a
  merge rule and new access need a tap. It runs on the machine of the Hub. Its model is Claude Opus, and the owner can change it in
  the chat.
- The chief still reads texts that strangers wrote. No instruction reliably keeps a model from following one, and a shell can do all that
  its sign-ins allow. So what needs a tap has to be out of reach of the shell, and not only forbidden to it.
- The machine of the Hub has the Hub's database and the private key of the GitHub App. Only the Hub's system user can read them.
- A GitHub token that can push a branch can also merge a pull request. GitHub has no permission for only one of them.
- A trial on 2026-12-16 with the Claude Agent SDK 0.3.351 and the sign-in of a plan: the session was ready after 0.3 s. It used a tool
  of ours and the shell, waited for an approval before a tool that we had marked, went on after it, and took a second message in the same
  conversation. Anthropic's documentation allows to run the SDK under one's own plan, whose limits then count, and forbids to offer that sign-in to others.

## Decision

- **The chief is a session of the Claude Agent SDK** with the tools of Claude Code: shell, files, web, subagents and its own
  memory. It can be interrupted, gets messages while it works, and goes on after a restart.
- **It is a service of its own,** `constellation-chief`, written in TypeScript, beside the Hub and with a system user of its own. That user cannot
  read the Hub's database, its settings or the App's key. A firewall rule for this user lets it reach the internet and the Hub, and no
  other private address that the owner has not named.
- **The browser talks only to the Hub.** The Hub checks the session of the paired browser and passes the chat on, over a local socket that
  only the two services can open.
- **It operates Constellation through tools of the Hub.** The service has a token of a new kind, `chief`. With it the Hub lets it read everything that a
  paired browser sees, and start, stop, retry and order work, open and change issues, change projects and read logs. These are the
  functions that the pages use, with the same checks.
- **The Hub holds back what cannot be undone.** A request of the chief for a merge, a merge rule, a deletion, or a change of a project that gives
  new access is only stored. It is a card in the chat and on the home page, and it happens when a paired browser taps it. The Hub enforces that, whatever the session does with its token.
- **Its GitHub access is that of the App without a push.** The shell gets short tokens that read code and write issues and pull requests, which
  cannot merge. It pushes a branch through the Hub, which refuses the base branch of a project and every tag. A release stays with the owner's own sign-in, as ADR-0027 says.
- **What the owner asks for in the chat is the owner's word.** A start that the chief makes is recorded as made by the chief, with the message that it
  belongs to. The rules for merging by itself do not count such a delivery as approved in a browser.
- **The conversation is the session.** The chief's service keeps it, and the Hub does not. The owner can begin a new one and go back to an old one.
- **The chief of ADR-0030 goes away** when this one does all that it did: its tables, its loop in the runner, and its page.

## Consequences

- The license of the Agent SDK and of Claude Code reserves all rights, and our releases are public. So no release has them in it: the service gets
  the SDK from npm, in the version that our lock file names, on the machine of the owner.
- A text of a stranger can make the chief start, stop or change work, write a wrong issue or comment, and spend the plan. All of that can be
  put right, and is visible in the records with the chief's name. It cannot merge, release, delete, or give itself more access.
- The sign-in for Claude on that machine can be read by the chief's own shell, as on any machine where somebody uses Claude Code. A bad command could send it
  away. The owner can end it at any time. The same holds for the token of the chief, with which nobody can do more than the chief.
- The chief uses up the same plan as the coding agents, and Opus does it faster than Sonnet. The page shows how much of the limit is left.
- Only one vendor's model can be the chief, because the SDK runs only Claude.
- Somebody else who installs Constellation signs the chief in with an account or a key of their own.
- The Hub's machine needs about 400 MB more for the SDK and its program, and 1 GB of memory while the chief works.
- [ADR-0018](0018-deliver-changes-through-a-state-machine-in-the-hub.md) says that only the owner starts coding work. The chief now starts it for
  them. Nothing is merged without a tap of the owner or a rule of theirs.

## Alternatives considered

- **More tools for the chief of ADR-0030:** safe, but each new wish needs a new tool, and the owner has said that this is not it.
- **The `claude` program, as the runners start it:** one way for both. But the SDK has what a chat needs, such as approvals, messages during
  the work and tools in the same process, and the program would need that built around it.
- **A virtual machine of its own:** a mistake stays there. The owner prefers it beside the Hub, and a system user of its own keeps it from the Hub's data.
- **The owner's account on a workstation:** it can do the most. But a mistake reaches all that the owner has, and the chief sleeps with the machine.
- **Approvals only in the SDK:** it can ask before a tool runs. But a shell in the same session can go around the tool, so the Hub has to refuse it.
- **No taps:** a misleading text could then end in a merge or a deletion.

## References

- Shapes: [Chief session](../design/chief-session.md), [Chief](../design/chief.md), [Web app](../design/web-app.md), [Hub core](../design/hub-core.md), [Deployment](../design/deployment.md), [Stewards](../design/stewards.md), [Roadmap](../plans/roadmap.md#phase-5--the-chief)
- Builds on: [ADR-0018](0018-deliver-changes-through-a-state-machine-in-the-hub.md), [ADR-0020](0020-give-a-runner-github-access-for-one-lease.md), [ADR-0022](0022-pair-each-browser-and-let-events-only-signal.md), [ADR-0025](0025-let-the-hub-merge-only-by-a-rule-of-the-owner.md), [ADR-0027](0027-release-by-the-owners-tag-and-update-from-attested-archives.md), [ADR-0031](0031-let-the-owner-approve-what-weakens-a-project.md)
- Beside it: [ADR-0036](0036-build-the-web-app-with-react-and-shadcn-ui.md) (the page)
