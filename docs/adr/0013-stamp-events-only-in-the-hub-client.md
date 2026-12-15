# 0013 — Stamp events only in the Hub client

- **Status:** Accepted
- **Date:** 2026-12-15

## Context

An event in the Hub's log has an `id`, a `seq` without gaps and a `stream`. The
sidecar sends events without them. Two parts of the runner added them, each with
its own counter: the session and the Hub client. Once the session's events go to
the Hub client, one of the two is wrong or wasted.

Only the Hub client knows the number that a task's stream has reached on the
Hub, because it comes with the lease offer. It also refuses an event without
using a number, when the type is not allowed or the buffer is full.

## Decision

The Hub client is the only part of the runner that gives an event its `id`,
`seq` and `stream`. The session hands on the `events.Body` that the sidecar
sent.

An event that the Hub client does not take ends the session, and the task fails
with the reason. The task's record would otherwise have a hole that nobody sees.

A test fails when other code of the runner uses the type that has these fields,
the fields or the package that makes ids, and when the Hub client gets a second
place that does.

## Consequences

- The session package does not know the Hub, and a caller without a Hub has no
  numbers on its events.
- A task that writes more than the buffer holds while the Hub is away fails,
  though its commands may have worked.
- Ids are ULIDs of their own and no longer always sort after the one before.
  Readers order a stream by `seq`.

## Alternatives considered

- **The session stamps and the Hub client passes on:** rejected because a
  refused event would leave a gap, and the session would need the Hub's number.
- **The Hub stamps:** rejected because the runner sends events again after a
  lost connection, and the Hub knows a repeated one by its `seq`.
- **Go on without an event that was not taken:** rejected because the log would
  look complete and would not be.

## References

- Shapes: [design: runner and sidecar](../design/runner-sidecar.md), [design: Hub core](../design/hub-core.md)
- Builds on: [ADR-0008](0008-connect-runners-over-a-versioned-websocket-with-fenced-leases.md), [ADR-0009](0009-harden-the-hub-against-runner-loss-and-restarts.md)
