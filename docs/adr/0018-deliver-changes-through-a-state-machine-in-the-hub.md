# 0018 — Deliver changes through a state machine in the Hub

- **Status:** Accepted
- **Date:** 2026-12-15

## Context

- The Hub runs tasks. A task is one prompt in a fresh clone, which is removed at the
  end. Nothing in the Hub knows an issue, a pull request, a check or a review.
- The owner's goal is a pull request that is ready for a decision, from an issue that
  the owner approved, with no one watching in between.
- An agent session is a poor holder of state: it can end, reach a plan's limit or lose
  its context. The owner names stalled and lost work as a reason why earlier tools
  were dropped.
- The repositories give each path a risk level, `L1` (strictest) to `L4`
  ([core ADR-0078](https://github.com/frostyard/core/blob/main/docs/adr/0078-sort-pull-requests-by-levels-l1-to-l4.md)).
  `ready-for-human` is bound to the head commit
  ([core ADR-0077](https://github.com/frostyard/core/blob/main/docs/adr/0077-bind-ready-for-human-to-the-head-commit.md)).
- Most of the repositories are public: anyone can write an issue or a comment there.
- The Hub has no public address.

## Decision

**A delivery** is a durable record in the Hub: the repository, the issue, the text that
was approved and who approved it, the head commit, the risk level, the rounds used and
the evidence. A state machine in Go moves it. Agents do bounded steps and return
structured results; no agent decides the next state.

```
admitted ─► planning ─► coding ─► checking ─► verifying ─► ready ─► merged or closed
            (L1, L2)      ▲                       │
                          └────── findings ───────┘
        any state ─► needs owner        any state ─► cancelled
```

- **Admission.** Only the owner starts coding work: with a label on an issue, which
  counts only when GitHub names the owner as the one who set it, or through the Hub.
  The issue's text is stored at that moment. Later edits and comments by others do not
  reach the agent. What an agent proposes waits for the owner.
- **Checking** is code: size, commit and title format, the project's own gate, and the
  risk level from the changed paths.
- **Verifying.** A draft pull request opens after checking. CI and the review run at the
  same time, for the same head commit. The reviewer's model is of another vendor than
  the coder's. A new head commit makes the old results void.
- **Risk.** `L3` and `L4` get the checks and one review. `L1` and `L2` also get a
  steward's plan before coding and a steward's check after the review. The level of the
  real diff decides: a change that turns out to be `L1` or `L2` gets the steward's check
  even when no plan was made.
- **Ready.** The Hub adds `ready-for-human` only when CI is green and every review that
  the level needs has passed, all at the current head.
- **Always a next step.** An open delivery waits for exactly one of: a queued or running
  task, an outside event with a deadline, or the owner. A missed deadline and a used-up
  limit of rounds lead to *needs owner*, with the reason.
- **Restarts.** A transition is stored before its side effect. Each side effect has a key
  that lets the Hub find it again, so a restart does not open a second pull request.
- **GitHub.** The Hub acts as a GitHub App of its own, with short-lived tokens for one
  repository. It reads GitHub's state at intervals. That is the source of truth;
  webhooks only make it faster, when the Hub can be reached.
- **No agent holds a GitHub write token.** An agent commits in its checkout. The runner
  copies the commits to a clean clone outside the agent's reach and pushes them from
  there, with a token that the Hub gives it for this push.
- **Merging.** The Hub merges nothing by default. The owner can turn it on for a
  repository, a plan or a risk level.

## Consequences

- Progress does not depend on an agent that remembers it. The states, deadlines and
  restarts can be tested with a fake GitHub and the scripted model.
- The event log, the scheduler, the leases and the project registry stay as they are. A
  delivery creates tasks; `hub task new` keeps working.
- The Hub holds the key of the GitHub App, its first secret with wide reach.
- The App needs write access to code, pull requests, issues and workflow files. A token
  is limited to one repository, not to one branch: branch protection has to keep the
  default branch safe.
- Reading at intervals adds a delay after each GitHub event.
- A draft pull request is public before its review is done.
- A change of the process is a change of code.

## Alternatives considered

- **A chief agent that runs the process from instructions:** flexible, but its state is
  in its context, and each rule needs a reminder and a check.
- **GitHub Actions as the engine:** no server, but plan sign-ins would live in CI secrets
  of public repositories, and waiting across repositories has no home there.
- **Review before the pull request opens:** nothing unreviewed is public, but CI starts
  later and a CI fix needs the review again.

## References

- Shapes: [vision](../design/vision.md), [Deliveries](../design/deliveries.md),
  [Hub core](../design/hub-core.md), [Runner and sidecar](../design/runner-sidecar.md), [Web app](../design/web-app.md),
  [Chief](../design/chief.md), [Stewards](../design/stewards.md), [roadmap](../plans/roadmap.md)
- Builds on: [ADR-0007](0007-keep-hub-state-in-sqlite-through-a-pure-go-driver.md),
  [ADR-0008](0008-connect-runners-over-a-versioned-websocket-with-fenced-leases.md),
  [ADR-0016](0016-pin-a-task-to-its-project-version-at-the-first-lease.md)
