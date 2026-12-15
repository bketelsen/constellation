# 0009 — Harden the Hub against runner loss and restarts

- **Status:** Accepted
- **Date:** 2026-12-15

## Context

A runner can lose its connection or sleep while a task runs, and a Hub can be
started twice on one database by mistake. A connection can also drop after the
Hub has stored a lease offer but before the runner reads it. The stored task
row is untrusted input to the scheduler: it can be corrupt after a bad upgrade
or manual edit. Each of these must not lose a task, leak unbounded memory, or
stall the queue.

## Decision

The runner's Hub client keeps unacknowledged events per lease up to a cap
(16 MiB by default, `Config.MaxBufferedBytes`). An event past the cap fails
with `ErrBufferFull` and is not recorded. The client also tracks when the
Hub's lease time has passed without contact: three heartbeats after the last
heartbeat it sent. Lease deadlines use wall-clock time without a monotonic
reading, because a monotonic clock stops during suspend while the Hub's lease
time keeps counting. The client then cancels the task with `ErrLeaseLost` and
drops the lease, also when the machine wakes after a sleep longer than the
lease. The wait before a reconnect attempt is drawn at random between half and
all of the current backoff (1 to 30 seconds), so runners do not reconnect
together.

When a runner connects, the Hub sends again every `lease.offer` that is still
stored for that runner in the `leased` state, not marked cancelled, and whose
lease has not ended. A task cancelled while its runner was away ends when its
lease runs out instead of being offered again. On the Hub, a cancellation and
an offer resend are ordered around the store change and the queued message, so
a cancellation cannot pass a resend between its snapshot and its send. The
runner also remembers cancelled lease ids and rejects a stale offer whose
cancel arrived first. A runner takes each lease id at most once per
connection, including after the task finished and was acknowledged, so a
delayed duplicate offer cannot run the task again.

`hub.New` takes an exclusive OS file lock on `<database>.lock` for the
lifetime of the store, and a second Hub on the same database fails to start.
The database path is made absolute and symlinks are resolved before deriving
the lock path, so two paths to one database share the lock. Token commands do
not take the lock, so they still work while the Hub runs.

A queued task whose stored spec or artifacts cannot be read is marked `failed`
with a reason that starts `unreadable task:` and the scheduler goes on to the
next queued task. A task that cannot run must not hold up the tasks behind it.

## Consequences

- A task that emits more than the buffer cap while the Hub is unreachable gets
  an error from `emit`; its Executor decides whether to fail, retry or stop.
- A runner stops a task up to one heartbeat early if the Hub processed the last
  heartbeat slightly after it was sent. The Hub then requeues the task when the
  lease ends.
- Resending offers may duplicate a frame, but lease ids make the repeat
  harmless.
- The lock file stays beside the database. On Unix the kernel releases the
  flock when the process exits; on other systems a crash can leave the lock
  file behind and it must be removed after checking no Hub runs.
- An unreadable task stays in the database as a failed row so an operator can
  inspect it; its spec cannot be read through the store's task API.

## Alternatives considered

- **Drop old events when the buffer is full:** rejected because dropping an
  event leaves a gap in the task's sequence numbers and breaks the event log.
- **Let the Hub expire the lease only:** rejected because an offline runner
  would keep tasks, slots and memory until it reconnects.
- **Use SQLite `locking_mode=EXCLUSIVE` for the single-Hub lock:** rejected
  because token commands must still open and write the database while the Hub
  serves.
- **Retry an unreadable task forever:** rejected because one bad row would
  stall the queue and keep failing every scheduler pass.

## References

- Shapes: [design: Hub core](../design/hub-core.md)
- Builds on: [ADR-0007](0007-keep-hub-state-in-sqlite-through-a-pure-go-driver.md), [ADR-0008](0008-connect-runners-over-a-versioned-websocket-with-fenced-leases.md)
