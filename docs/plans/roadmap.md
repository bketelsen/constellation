# Plan: Roadmap

The order in which Constellation is built, to reach the
[product vision](../design/vision.md). This is the only plan. A phase ends with
something that the owner can run and judge.

**What is built:** Phase 1, as its design docs describe. Everything in a later phase is
planned. A choice there that has no ADR is tentative, and the phase that builds it writes
the ADR first.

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

Small, throwaway programs that answer what
[ADR-0019](../adr/0019-run-vendor-agent-programs-beside-pi-in-a-sandbox.md) depends on.
They run on the machine that becomes the first runner, with the owner's sign-ins.

| # | Question | If the answer is no |
| --- | --- | --- |
| 1 | Do Claude Code, Codex and pi each finish a small real change, headless, in a bubblewrap sandbox? | Use that program's own sandbox, or a runner machine for each runtime |
| 2 | Can a command of the agent be kept from reading the program's sign-in, and from reaching hosts that the task does not need? | Keep the limits of admission, and decide on a proxy before anything else is let in |
| 3 | Can two tasks use one sign-in at the same time, also when it is refreshed? | One task at a time for that plan, or a second sign-in |
| 4 | Can the adapter tell a plan limit, with its reset time, from other errors? | Wait for a fixed time, then use the next model |
| 5 | Does each program return a result in a given JSON shape, reliably? | Check the result in code and ask once more |

- **Done when:** each question has a recorded answer, ADR-0019 is accepted or replaced,
  and one real change has been made by each of the three runtimes.

## Phase 3 — One issue to a ready pull request

Implements [ADR-0018](../adr/0018-deliver-changes-through-a-state-machine-in-the-hub.md).
It starts with a design doc for deliveries. The steps can overlap.

1. **The engine.** The delivery record, its states, deadlines and restarts, tested with a
   fake GitHub and the scripted model.
2. **GitHub.** The App's sign-in, the label, reading state at intervals, draft pull
   requests, CI results and `ready-for-human`.
3. **The runner.** The sandbox, time limits, clones with a token from the Hub, and the
   push from a clean clone.
4. **The runtimes.** Adapters for Claude Code and Codex, and API keys for pi.
5. **Checks and review.** The risk level, the deterministic checks, the structured
   review, the limit of rounds, and the steward's plan and check for `L1` and `L2`. Until
   Phase 6 a steward is a role that starts fresh each time, with no notebook.
6. **A status page and commands.** One read-only page with every delivery, its next step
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

## Phase 4 — What needs me

The web app, for a phone and a desktop browser. It starts with a design doc for the UI and
replaces the status page.

- **Needs me, moving, stuck, recent:** across all repositories. It also shows open pull
  requests that Constellation did not make, so that one page is enough.
- **A delivery's page:** its steps, evidence, findings, time, rounds and tokens, with the
  live transcript one click away.
- **Actions:** approve, retry, cancel, answer, change the order. Merging stays on GitHub
  unless the owner turns on automatic merges.
- Sign-in, installation on a phone, and notifications for what needs the owner.
- The merge rules for a repository, a plan and a risk level. They start switched off.
- **Done when:** for one week the owner starts from this page and not from GitHub or
  another tool, and an end-to-end test shows that a lost connection leaves no wrong or
  missing state on it.

## Phase 5 — The chief

A chat with one chief of staff, in the web app.

- The chief reads deliveries, projects and proposals through tools of the Hub, and cites
  the record it answers from.
- It can start work that the owner asked for, change the order, and stop work. It cannot
  approve a proposal, change a merge rule or skip a check.
- Notes that last: what the owner prefers, for everything or for one group of
  repositories. The owner can read and edit them.
- **Done when:** a chief with an empty conversation answers "what needs me?" the same as
  the page does, and a request in chat becomes a delivery that the owner did not touch
  until it was ready.

## Phase 6 — Stewards and shifts

- **Stewards:** one for each group of repositories, with a notebook. A steward looks for
  work at set times, reads only, and proposes with evidence, benefit and size. It also
  takes over the plans and checks of `L1` and `L2` changes in its group.
- **Proposals:** one ranked list. The owner approves a slice; the rest stays, is parked
  or expires.
- **Shifts:** an approved slice runs in order, within the limits of slots and open pull
  requests for each repository, and ends with a report.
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
- Incus instances as runners, created for one task.
- macOS runners.

## Open questions

- **Which repository is the pilot?** The owner decides before Phase 3 ends. A small,
  active Go repository with fast CI fits best.
- **Which model has which role?** The owner decides after Phase 2. The trials show what
  works; the choice also depends on the limits of each plan.
- **Own address or behind lodge?** Core's
  [ADR-0085](https://github.com/frostyard/core/blob/main/docs/adr/0085-build-new-first-party-apps-on-hearth-with-lodge-as-their-hub.md)
  builds new first-party apps on hearth, with lodge as their hub. Constellation is a tool
  of the owner with contracts of its own. The recommendation is a tailnet address of its
  own, recorded as an exception. Decided before Phase 4.
- **How are webhooks received?** Reading at intervals is enough to start. Decided in
  Phase 4, if the delay bothers the owner.

## References

- Vision: [Product vision](../design/vision.md)
- Implements: [Hub core](../design/hub-core.md), [Runner and sidecar](../design/runner-sidecar.md), [Command-line client](../design/cli.md), [Plugin host](../design/plugin-host.md)
- Decisions: [ADR-0018](../adr/0018-deliver-changes-through-a-state-machine-in-the-hub.md), [ADR-0019](../adr/0019-run-vendor-agent-programs-beside-pi-in-a-sandbox.md)
