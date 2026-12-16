# 0010 — Serve a state snapshot beside the event stream

- **Status:** Accepted
- **Date:** 2026-12-15

## Context

A client that opens `GET /v1/events` without `Last-Event-ID` replays the whole
event log to learn the Hub's current tasks. The log can be long, and replaying
storage events only to rebuild the open queue and running tasks repeats work on
every new client.

## Decision

The Hub serves `GET /v1/snapshot` for a client token. One read transaction
returns the tasks that have not ended and the id of the newest event at that
same read. The wire shape is `schema/snapshot.schema.json`; `cursor` is a ULID,
or `null` while the log is empty, and `tasks` are first the tasks that hold a
slot and then the queue in the order it runs. A client continues with
`Last-Event-ID` set to `cursor`, so it sees exactly the events after the
snapshot. The endpoint uses the same guard and token checks as the event stream
and sets `Cache-Control: no-store`.

The snapshot does not include task specs, finished tasks or runner details. If
the cursor is not in the log, the event stream treats it as unknown and sends
`reset` and starts at the first event, as for any other unknown id.

## Consequences

- A new client draws the current queue and running tasks from one response
  instead of replaying the log.
- The snapshot and the event cursor come from one read, so no event falls
  between them.
- The snapshot grows with the number of open tasks and has no pagination yet.
- Task history and task specs still come from the event log or the task APIs.

## Alternatives considered

- **Add a `snapshot` event to the log:** rejected because every snapshot would
  grow the log and stale snapshots would replay as if current.
- **Return only tasks without a cursor:** rejected because events that landed
  between the snapshot read and the stream subscription would be missed.
- **Read the state and cursor in two queries:** rejected because a committed
  event between them could be skipped or repeated.

## References

- Shapes: [design: Hub core](../design/hub-core.md), [design: Web app](../design/web-app.md)
- Contracts: [schema/README.md](../../schema/README.md)
- Builds on: [ADR-0007](0007-keep-hub-state-in-sqlite-through-a-pure-go-driver.md)
