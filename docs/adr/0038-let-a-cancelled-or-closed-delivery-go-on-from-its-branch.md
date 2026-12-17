# 0038 — Let a cancelled or closed delivery go on from its branch

- **Status:** Accepted
- **Date:** 2026-12-17

## Context

- [ADR-0018](0018-deliver-changes-through-a-state-machine-in-the-hub.md) makes `merged`, `closed` and `cancelled` the
  end of a delivery. Only a start of the issue from nothing leads on, with a new delivery, a new branch and no plan.
- Cancelling and closing a pull request are acts of the owner that the owner may regret. A delivery was cancelled after 3
  full rounds, with a change that was nearly done. Its branch, its pull request, its plan and its findings were all still
  there, and none of them could be used.
- A merge is different. It changes the base branch, and it cannot be taken back, only followed by another change
  ([ADR-0025](0025-let-the-hub-merge-only-by-a-rule-of-the-owner.md)).
- The engine ends an open delivery whose pull request is closed, and the table of deliveries allows one open delivery for
  an issue.

## Decision

**An end other than a merge can be taken back.** A delivery in the state `cancelled` or `closed` can be reopened. One that
is `merged` cannot, and ADR-0018 stays as it is for it.

- **A note is required.** It goes to the coder as a finding "From the owner", together with the findings that were open at
  the end. The delivery gets a full set of rounds. The owner has to say what is to be done differently, because the same
  work again would end in the same place.
- **The same branch, the same pull request, the same approved text.** The delivery goes to the end of the order of the work.
  With a commit on the branch, the next step is `coding`, from the newest commit of the branch, which can be one that nobody
  reported. The rules for such a commit apply: no result of an older commit counts, and every vendor that may have written
  it stays from reviewing it. Without a commit, it goes on as a retry of a delivery without code does.
- **GitHub first, then the store.** When the pull request was closed, the Hub opens the same one again at GitHub, and only
  then stores the delivery as open. The engine would end an open delivery whose pull request is closed. If the Hub stops
  between the two, the same request again finds the pull request open and stores the delivery. No second pull request
  is ever opened.
- **One lock for each issue.** The engine keeps a lock for each issue (the repository without regard to case, and the
  number). A reopen takes it, after the lock of the delivery, before it looks at the deliveries of the issue, and keeps
  it until the store has the delivery. An admission for the issue takes it around its own store. So an issue that is
  started anew while the pull request is opened again waits, and then gets the reopened delivery and creates none. Another
  issue does not wait. The order is always the delivery first, then the issue.
  If the Hub stops between GitHub and the store, and the issue is started anew before the reopen is asked again, the old
  pull request stays open without the label, as a cancel leaves it. This is accepted, and the Hub has no call that closes
  pull requests.
- **It is refused, and nothing changes,** when the delivery is open or merged, or its pull request was merged in the
  meantime; when the issue has another open delivery or is closed; when the project is gone or has another repository or
  base branch than at the approval; when the delivery had a commit and its branch is gone; when GitHub does not open the
  pull request again, or does not answer; and when the note is empty. A conflict with the base branch is no reason: the
  coder gets it as before.
- **Only an explicit request does it.** A paired browser, a client token and the chief may ask. The Hub never reopens by
  itself.
- **A note that may not be the owner's does not merge.** After a reopen by the chief or with a client token, no merge rule
  merges the delivery, as after a retry with a note from there.
- The label `ready-for-human` stays off until the delivery is `ready` again.

## Consequences

- Cancelling is no longer a loss of work. The owner can cancel to stop the cost, and take it up again.
- A closed pull request that somebody closes by hand can be opened again from the Hub, without a new delivery.
- The store needs a change that is made on an ended delivery. It checks again, in its own transaction, that the delivery
  has ended and that the issue has no other open delivery.
- A delivery that has ended is not final any more, so a reader of the log must not take `cancelled` or `closed` for the
  last event of a delivery. A reopen writes a `delivery.state` event.
- The Hub opens a pull request again at GitHub, so the App needs the right to change pull requests, which it has for
  describing them.
- The old chief of [ADR-0030](0030-let-the-chief-read-and-prepare-and-the-owner-tap.md) gets no tool for this.

## Alternatives considered

- **Start the issue again.** This is what there was. It loses the branch, the plan and the findings, and the pull request.
- **Take over a closed pull request by a new delivery.** It would also take pull requests that no delivery has made.
- **Reopen without a note.** The same work again ends in the same place, and the finding "From the owner" is what makes the
  next round differ.
- **Reopen a merged delivery.** A merge changed the base branch. A follow-up change is a new delivery.

## References

- Shapes: [design/deliveries.md](../design/deliveries.md), [design/cli.md](../design/cli.md),
  [design/web-app.md](../design/web-app.md), [design/chief-session.md](../design/chief-session.md),
  [design/hub-core.md](../design/hub-core.md), [schema/README.md](../../schema/README.md)
- Builds on: [ADR-0018](0018-deliver-changes-through-a-state-machine-in-the-hub.md),
  [ADR-0025](0025-let-the-hub-merge-only-by-a-rule-of-the-owner.md),
  [ADR-0035](0035-make-the-chief-a-claude-session-that-operates-constellation.md)
