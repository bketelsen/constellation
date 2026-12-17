# Plan: Roadmap

The order in which Constellation is built, to reach the
[product vision](../design/vision.md). This is the only plan. A phase ends with
something that the owner can run and judge.

**What is built:** Phase 1, as its design docs describe. Phase 2 was trials and left no
code. Phase 3 is done, and Phase 4 is being built. Of Phase 5 the new chief is in use. Everything else in a later phase is planned. A choice there that has no ADR is tentative,
and the phase that builds it writes the ADR first.

## Phase 1 — Hub, one runner, one agent

Built. A task that `hub task new` starts runs on a runner, and `hub tail` follows it.

- The contracts between all programs, with generated Go and TypeScript types:
  [schema/README.md](../../schema/README.md).
- The Hub with its event log, project registry, task queue and scheduler:
  [Hub core](../design/hub-core.md).
- The runner, and the sidecar that runs pi for it:
  [Runner and sidecar](../design/runner-sidecar.md).
- The `hub` command: [Command-line client](../design/cli.md).
- The plugin host, which starts approved plugins and sends them events:
  [Plugin host](../design/plugin-host.md). It stays as it is. Its hook, SDK and example
  plugin are no longer part of this phase; see [Later](#later--ideas).
- **Done when:** a task started with `hub task new` runs on a registered runner, and
  `hub tail` prints its events until it ends. Reached on 2026-12-15 with the scripted
  model. The first run with a real model is in Phase 2.

## Phase 2 — Trials

Done on 2026-12-15, with throwaway programs on the first runner, a VM with the owner's
sign-ins. The results decided
[ADR-0019](../adr/0019-run-vendor-agent-programs-beside-pi-in-a-sandbox.md).

| # | Question | Answer |
| --- | --- | --- |
| 1 | Do Claude Code, Codex and pi each finish a small real change, headless, in a bubblewrap sandbox? | Yes. Each worked on an issue of this repository, for 11 to 15 minutes. The review passed two of the changes at once and sent the third, by Codex, back for a second round |
| 2 | Can a command of the agent be kept from reading the program's sign-in, and from reaching hosts that the task does not need? | Yes for Claude Code and Codex, with the vendor's own sandbox inside ours and an allow list of hosts. Data can still leave through an allowed host. Not tried with pi, whose keys the sidecar holds |
| 3 | Can two tasks use one sign-in at the same time, also when it is refreshed? | Yes, with four at once on one machine, in three rounds for each vendor |
| 4 | Can the adapter tell a plan limit, with its reset time, from other errors? | Yes, with a simulated limit. Both also report the share of the plan that is used before a limit is reached. Codex gives the reset time as a number only in its session file |
| 5 | Does each program return a result in a given JSON shape, reliably? | Claude Code and Codex 5 of 5 each, with their schema option. pi has no such option: 4 of 5, and the fifth when asked once more. Since 2026-12-16 it has [a tool for it](../design/runner-sidecar.md#a-result-in-a-fixed-form) |

What else the trials showed, for Phase 3:

- **The review by another vendor is worth its time.** Claude Code found that a fix by Codex
  let a test pass when the code it guards is broken, and measured how often.
- **The reviewer's model matters.** In five runs each on one diff with a known flaw, Codex
  named it as blocking every time and Claude Sonnet 5.5 never did. One diff is not a
  ranking. The runs of pi do not count: it found the answer in a correction record of this
  repository, so a trial of reviewers must hide such records.
- **Several tasks at once slow each other down.** Four CPUs were overloaded by three tasks
  that ran this repository's gate and stress tests, and tests that depend on timing failed. The scheduler's
  limits have to count the load of a gate.

## Phase 3 — One issue to a ready pull request

Done on 2026-12-16. Implements [ADR-0018](../adr/0018-deliver-changes-through-a-state-machine-in-the-hub.md).
The design is in [Deliveries](../design/deliveries.md). The steps can overlap.

1. **The engine** (built). The delivery record, its states, deadlines and restarts, tested
   with a fake GitHub and scripted agents.
2. **GitHub** (built). The App's sign-in, the label, reading state at intervals, draft pull
   requests, CI results and `ready-for-human`.
3. **The runner** (built, see [Task sandbox](../design/task-sandbox.md)). The sandbox, the proxy with its allow list, the tool cache from
   `mise`, time limits, clones with a token from the Hub, and the push from a clean clone.
4. **The runtimes** (built, see [Task sandbox](../design/task-sandbox.md#runtimes)). Adapters for Claude Code and Codex, and API keys for pi.
5. **Checks and review** (built, see [Deliveries](../design/deliveries.md#checks-of-a-change)). The risk level, the deterministic checks, the structured
   review, the limit of rounds, and the steward's plan and check for `L1` and `L2`. Until
   Phase 6 a steward is a role that starts fresh each time, with no notebook.
6. **A status page and commands** (built, see [Web app](../design/web-app.md), which has replaced the page,
   and [Command-line client](../design/cli.md#deliveries)). One read-only page with every delivery, its next step
   and its reason, and `hub delivery list | show | retry | cancel`.

- **Done when:**
  - The owner labels three real issues in a pilot repository, one after the other. Each
    ends in a `ready-for-human` pull request or in a *needs owner* that is right, and
    nobody repairs anything in between. At least two end in pull requests.
  - Killing the Hub or the runner in each state leads to the same end, with one pull
    request (test).
  - An open delivery with no next step cannot be stored (test).
  - A label by anyone but the owner starts nothing (test).
  - The coder and the reviewer never have the same vendor (test).
  - Neither the GitHub token nor the runner's token can be read in a sandbox (test).

**The trial.** The pilot repository was this one, with Claude Sonnet for the plan, the code and
the steward's check, and Codex for the review. The owner allowed the issues and the order; an
agent that worked for the owner set the labels, read each change and merged it.

- **The first six did not count,** because Constellation itself was repaired between them:
  #83, #57, #84, #88, #95 and #60. Some ended in *needs owner* because a review never ran out
  of small things, or because a reviewer raised in the last round what was there since the
  first one.
- **The three that count** are #103, #59 and #104. Each ended in a `ready-for-human` pull request
  with nothing repaired in between: the first two in one round, the third in two. In the third
  the reviewer found that a task could still start just after a drain began.
- **What it does not show.** All of it is one repository in Go and TypeScript, with one runner
  and one delivery at a time.

## Phase 4 — What needs me

The web app, for a phone and a desktop browser. It replaces the status page. The design, with
the steps, is in [Web app](../design/web-app.md), and follows
[ADR-0021](../adr/0021-serve-the-hub-on-a-tailnet-address-of-its-own.md) and
[ADR-0022](../adr/0022-pair-each-browser-and-let-events-only-signal.md), and for the notifications
[ADR-0024](../adr/0024-notify-the-owner-through-the-browsers-push-service.md).

- **Needs me, moving, stuck, recent:** across all repositories. It also shows open pull
  requests that Constellation did not make, so that one page is enough.
- **A delivery's page:** its steps, evidence, findings, time, rounds and tokens, with the
  live transcript one click away.
- **Actions:** approve, retry, cancel, answer, change the order. Merging stays on GitHub
  unless the owner turns on automatic merges.
- Sign-in, installation on a phone, and notifications for what needs the owner.
- The [merge rules](../design/deliveries.md#merging-by-a-rule) for a repository and a risk level. They
  start switched off ([ADR-0025](../adr/0025-let-the-hub-merge-only-by-a-rule-of-the-owner.md)). There is none for
  a single [shift](#phase-6--stewards-and-shifts).
- The Hub as a service on a machine that stays on, with each runner in a VM
  ([Deployment](../design/deployment.md)).
- Releases, and an [updater](../design/updater.md) that installs them when no task runs
  ([ADR-0027](../adr/0027-release-by-the-owners-tag-and-update-from-attested-archives.md)). Both are in use since 2026-12-16:
  a Hub and two runners have [updated themselves](../design/updater.md#the-first-updates) to `v0.1.1`.
  The Hub follows its runners ([ADR-0033](../adr/0033-update-the-hub-when-its-runners-have-the-release.md)).
- **Done when:** for one week the owner starts from this page and not from GitHub or
  another tool, and an end-to-end test shows that a lost connection leaves no wrong or
  missing state on it.

## Phase 5 — The chief

A chat with one chief of staff, in the web app. The design, with the steps, is in
[Chief](../design/chief.md), and follows
[ADR-0030](../adr/0030-let-the-chief-read-and-prepare-and-the-owner-tap.md).

**State on 2026-12-16:** step 1, "ask and answer", step 2, the cards of the records that an answer
names, step 3, the tools with which it reads more, step 4, the cards that it prepares and the order of the work, step 5, a new issue from the chat, and step 6, refining an issue, are built. The chief is off by default, and refining an issue needs no chief.
[The first real run](../design/chief.md#the-first-real-run) had ten questions with Sonnet, of about 3,800
tokens each, and a median of 1.1 s to the first words. The facts of the deliveries were right, and three
things in the words were wrong: names of fields, the last delivery where nobody had asked for it, and the
claim that GitHub has an issue that does not exist. The rules were changed for them, and then all
ten answers about made-up deliveries were right. After step 2
"what needs me?" has the cards of the page, in its order. After step 3 "why did this one stop?" is answered with the finding, in a trial with made-up
records after 3 to 4 s. After step 4, in a trial of 14 questions about made-up records, it prepared or ordered only where the owner asked for a change or for what to start next, and nothing that a text in the records told it. After step 5 a request in chat becomes a draft that the owner reads and taps, which was tried with 13 more questions; no real delivery has begun that way yet. Refining an issue was tried with the real model on one thin issue of this repository, of one
sentence: after 13 s it had two questions that only the owner can answer, each with the answer that it would pick, and after an
answer made up for the trial it had a whole draft 34 s later. Nothing was changed at GitHub, and no real delivery has begun that way yet.

**Next:** on 2026-12-16 the owner asked for another chief than this one: a mostly unrestricted Claude session in the web app that operates Constellation
([ADR-0035](../adr/0035-make-the-chief-a-claude-session-that-operates-constellation.md)), with the chat interface of shadcn/ui ([ADR-0036](../adr/0036-build-the-web-app-with-react-and-shadcn-ui.md)). The design with
its six steps is in [Chief session](../design/chief-session.md). It replaces the chief above. It is built but for the last step: the web app uses React, and there is a chat with a session that has all tools of Claude Code and those of the Hub, opens pull requests of its own, and asks the owner for a tap before a merge or a merge rule. It can be [installed](../design/deployment.md#the-chief-session), and the owner uses it since 2026-12-17.

- The chief reads deliveries and projects through tools of the Hub, and cites the record it
  answers from. Proposals come with Phase 6.
- It can change the order of the work. It prepares a start, a stop, a retry or a new issue
  that the owner asked for, and the owner's tap does it. It cannot approve a proposal,
  change a merge rule or skip a check.
- [Refining an issue](../design/chief.md#refining-an-issue): the owner lets an agent refine a thin issue. An
  agent that reads the code asks what is missing, and the owner's tap puts the better text into the
  issue.
- Notes that last: what the owner prefers, for everything or for one project, and from
  Phase 6 on for one group of repositories. The owner can read and edit them.
- **Done when:** a chief with an empty conversation answers "what needs me?" the same as
  the page does, and a request in chat becomes a delivery that the owner did not touch
  between the tap and `ready`.

## Phase 6 — Stewards and shifts

The design, with the steps, is in [Stewards](../design/stewards.md), and follows
[ADR-0037](../adr/0037-let-stewards-look-in-a-sandbox-and-only-return-ideas.md), which waits for the owner.

- **Stewards:** one for each group of repositories, with a notebook. It looks for work at set times, in a
  sandbox where it only reads, and returns ideas with evidence, benefit and size. Nobody talks with it: the chief
  knows its ideas. The notebook is also there for the plans and checks of `L1` and `L2` changes in its group.
- **Ideas:** one ranked list. The owner picks, on the page or in the chat; the rest stays, is parked
  or ends after a time.
- **Shifts:** what was picked together runs in order, within the limits of slots and open pull
  requests for each repository, and ends with a report. The merge rules of Phase 4 stay as they are, without one
  for a single shift.
- **Done when:** a night shift with at least three approved items ends with a report in
  which each item is ready, blocked with a reason, or not started because of a limit, and
  the owner has managed the organization for two weeks with no other agent tool running.

## How it is built

The owner decided on 2026-12-15:

- The building agent merges its own pull requests in this repository when CI is green.
- A change at `L1` or `L2` first gets a review by a model of another vendor.
- The owner judges a runnable demo at the end of each phase, not each pull request.

Hardening beyond a phase's "Done when" becomes an issue, unless it fixes a way to lose
work or leak a secret.

## Later / ideas

- The plugin host's `task.queued` hook, its Go SDK and an example plugin.
- Focused extra reviews for high-risk changes, if the single review misses too much.
- Standing approval for routine work, such as patch updates.
- A merge rule for the changes of one shift.
- Incus instances as runners, created for one task.
- macOS runners.

## Open questions

- **How are webhooks received?** Reading at intervals is enough to start. Decided in
  Phase 4, if the delay bothers the owner.

Decided by the owner on 2026-12-15:

- **The pilot** is this repository.
- **Roles and models:** Claude Code codes, plans and checks, and Codex reviews. The Hub's
  [settings](../design/deliveries.md#settings) can have a default model for coding and one for
  review for each provider. Each model that runs is named there, and no vendor default is ever
  used.
- **The web app has an address of its own,** see
  [ADR-0021](../adr/0021-serve-the-hub-on-a-tailnet-address-of-its-own.md).

## References

- Vision: [Product vision](../design/vision.md)
- Implements: [Hub core](../design/hub-core.md), [Runner and sidecar](../design/runner-sidecar.md), [Command-line client](../design/cli.md), [Plugin host](../design/plugin-host.md), [Deliveries](../design/deliveries.md), [Task sandbox](../design/task-sandbox.md), [Web app](../design/web-app.md), [Chief](../design/chief.md), [Stewards](../design/stewards.md)
- Decisions: [ADR-0018](../adr/0018-deliver-changes-through-a-state-machine-in-the-hub.md), [ADR-0019](../adr/0019-run-vendor-agent-programs-beside-pi-in-a-sandbox.md), [ADR-0021](../adr/0021-serve-the-hub-on-a-tailnet-address-of-its-own.md), [ADR-0022](../adr/0022-pair-each-browser-and-let-events-only-signal.md), [ADR-0024](../adr/0024-notify-the-owner-through-the-browsers-push-service.md), [ADR-0025](../adr/0025-let-the-hub-merge-only-by-a-rule-of-the-owner.md), [ADR-0030](../adr/0030-let-the-chief-read-and-prepare-and-the-owner-tap.md), [ADR-0037](../adr/0037-let-stewards-look-in-a-sandbox-and-only-return-ideas.md) (proposed)
