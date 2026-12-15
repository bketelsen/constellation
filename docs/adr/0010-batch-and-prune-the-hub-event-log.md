# 0010 — Batch and prune the Hub's event log

- **Status:** Accepted
- **Date:** 2026-12-15

## Context

[ADR-0007](0007-keep-hub-state-in-sqlite-through-a-pure-go-driver.md) keeps the
event log append-only, with triggers that refuse every update and delete. It
also notes that each commit waits for the disk, which bounds events per second,
and that batching is possible later without a schema change. After the Hub core
landed, a review found two gaps: concurrent runners still wait for one disk
sync per event, and the event log grows without a bound.

## Decision

Concurrent `AppendTaskEvent` calls share one write transaction and one disk
sync. Each request runs in its own savepoint, so an event that the store refuses
rolls back only that event and its caller gets the error. The caller still
receives its result only after the commit, so an acknowledged event is on disk.
`AppendTaskEvents` stores a known batch atomically in one transaction.

A second migration adds `received_at` to events and a retention gate to the
delete trigger. `PruneEvents` deletes a bounded prefix of the log, either
events received before a time or events older than the newest count, and never
deletes events of a task that has not ended, because its runner still continues
that task's stream. Ordinary SQL still cannot update or delete an event: the
trigger refuses a delete above the cutoff that the prune transaction sets for
its own lifetime.

The Hub keeps events for 7 days and at most 1,000,000 events by default. A
negative `Config.EventRetention` or `Config.MaxEvents` turns that limit off,
and `hubd serve` exposes both values as flags. The scheduler applies the policy
at startup and then at most hourly, or at the retention age when that is
shorter.

## Consequences

- Concurrent event writes cost fewer disk syncs; one bad event does not take
  down the events batched with it.
- The log stays bounded while the Hub runs. A stream cursor whose event was
  pruned is unknown to the log, so the SSE stream sends `reset` and starts at
  the first remaining event, as for any unknown id.
- Events of a task that never ends can keep more than the count limit, and an
  active task's old events are kept until it ends.
- A task that ended more than the retention age ago has no event history; its
  task row remains.
- This replaces ADR-0007's rule that no delete can touch the log; the rest of
  ADR-0007's store decision still applies.

## Alternatives considered

- **Delete old rows from every stream, including active tasks:** rejected
  because the next runner offer would lose the task's last sequence number, so
  the runner's next event would look like a gap.
- **Drop the delete trigger entirely:** rejected because ordinary SQL could
  then delete events by mistake; the cutoff gate keeps that refusal.
- **Hold events in memory until the Hub stops:** rejected because a restart
  must keep what runners were told was stored.

## References

- Shapes: [design: Hub core](../design/hub-core.md)
- Builds on: [ADR-0007](0007-keep-hub-state-in-sqlite-through-a-pure-go-driver.md)
