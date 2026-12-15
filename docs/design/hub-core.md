# Hub core

Living document. Rationale: [ADR-0007](../adr/0007-keep-hub-state-in-sqlite-through-a-pure-go-driver.md),
[ADR-0008](../adr/0008-connect-runners-over-a-versioned-websocket-with-fenced-leases.md),
[ADR-0009](../adr/0009-harden-the-hub-against-runner-loss-and-restarts.md),
[ADR-0010](../adr/0010-serve-a-state-snapshot-beside-the-event-stream.md),
[ADR-0011](../adr/0011-add-runner-protocol-v2-for-resent-offers.md).
Contracts: [schema/README.md](../../schema/README.md).

## Overview

The Hub queues tasks, gives each to a runner when every slot limit allows it,
and keeps what the runner reports in an event log that clients can follow.

```
client ◄── SSE /v1/events ──── Hub ◄──── WebSocket /v1/runner ──── runner
                                │          leases, events          hubclient ──► Executor
                                ▼
                              SQLite (event log, tasks, leases, tokens)
```

## Design

- **[`internal/hub/store`](../../internal/hub/store/store.go)** is the database.
  A change of a task and its event are one transaction. Streams: the runner
  writes `task/<id>`, the Hub writes the task's states to `task-state/<id>`.
  `seq` has no gaps within a stream. From a runner, the store takes only the
  types in [`RunnerMayWrite`](../../internal/runnerproto/events.go):
  `turn.started`, `turn.finished`, `text.delta`, `thinking.delta`,
  `message.completed`, `tool.started`, `tool.output` and `tool.finished`. It
  refuses all others, so `task.state`, `plugin.state`, `project.changed` and
  `approval.resolved` can only come from the Hub. A type that the schema gets
  later is refused until the change that makes a runner produce it adds it.
  Concurrent `AppendTaskEvent` calls share one transaction and disk sync, each
  in its own savepoint; `AppendTaskEvents` stores an explicit batch atomically.
  Decoded task specs are cached by task id and exact stored JSON, so an
  unchanged row is not decoded again on every scheduler pass; a changed or
  corrupt row misses the cache and is checked again.
- **[`internal/hub`](../../internal/hub/hub.go)** has the scheduler, the runner
  connections and the event stream. `CreateTask` and `CancelTask` are its Go
  interface; there is no HTTP API for them yet.
- **[`internal/runner/hubclient`](../../internal/runner/hubclient/hubclient.go)**
  is the runner's side. It hands each leased task to an `Executor`.
- **[`internal/runnerproto`](../../internal/runnerproto/runnerproto.go)** frames
  the messages for both sides.

### Task states

```
queued ──► leased ──► running ──► done | failed | cancelled
  ▲          │           │
  └──────────┴───────────┘  rejected, or the lease ended
```

- `leased` is offered, `running` is accepted. `gated` is reserved for gates.
- An attempt counts when it is offered; a rejected offer does not count. A task
  fails when its 3rd attempt loses its lease.
- Cancelling a queued task ends it at once. A task on a runner keeps its slots
  until the runner reports the end or the lease ends.
- A lease is over at `now >= lease_until` on the Hub's clock. From then on every
  message under it gets the answer for a lost lease and changes nothing.
  `Expire` uses the same condition and alone takes the task back, so a task is
  requeued or ended once. A finished task has no `lease_until`: its runner may
  repeat what it sent until it reads the answer.

### Scheduler

Runner trust is stored on the Hub at registration, from the `-isolation`,
`-owners`, `-projects` and `-slots` of `hubd token runner`. A runner's labels
are hints for matching only: a label such as `sandbox` or `isolation:sandbox`
is never proof of trust and cannot change what the Hub stored.

A task starts only when each of these has room, checked in this order: global,
owner, project, the provider's starts per minute, and a runner. A runner fits
when it is connected, `Config.Match` accepts it and it has a free slot. The
runner with the most free slots gets the task.

- The queue order is priority (lower first), then age. A task that cannot start
  does not hold up the ones behind it.
- A queued task's `reason` says what it waits for, such as `project slot full`.
- `project.limits.slots` of the pinned spec sets a project's limit, else the
  Hub's default. 0 means no limit.
- A queued task whose stored spec or artifacts cannot be read is marked
  `failed` with the reason `unreadable task: ...`; the pass goes on with the
  next queued task instead of stalling.
- `hubd` has no matching yet: its `Match` refuses every runner, so no task
  starts.

### Leases

The lease time is 3 heartbeats, 15 seconds by default. A heartbeat extends the
leases it lists. When a lease ends, the task goes back to the queue, and a
message from its old runner is answered with `lease.lost`. The answer is the
same from the end of the lease until the scheduler takes the task back.

A start of the Hub gives every lease one new lease time, so runners can come
back. `hub.New` does this, so it is done before the Hub answers anyone.

A runner offers the subprotocols `constellation.runner.v2` then
`constellation.runner.v1`; the Hub serves both and prefers v2
([ADR-0011](../adr/0011-add-runner-protocol-v2-for-resent-offers.md)). On a v2
connection, when a runner connects, the Hub sends again every offer stored for
it that is still `leased`, not marked cancelled, and whose lease has not
ended. A v1 connection to the updated Hub gets no offer sent again, so an
older v1 runner continues its task across a reconnect without a duplicate
offer it would reject or restart. A task cancelled while its runner was away
ends when its lease runs out instead of being offered again. The Hub orders
each cancellation with the store change
and the queued message against offer leasing and resend, so a cancel cannot
pass a resend between its snapshot and its send; the runner also remembers
cancelled lease ids and rejects a stale offer if a cancel arrived first. A
runner takes each lease id at most once per connection, including after the
task finished and was acknowledged, so a delayed duplicate offer cannot run
the task again. The runner's client keeps unacknowledged
events per lease up to `Config.MaxBufferedBytes` (16 MiB by default); an event
past the cap fails with `ErrBufferFull` without taking a sequence number. It
tracks the lease time from the last heartbeat it sent on the wall clock, which
counts suspend time. A timer that counts suspend time itself (`CLOCK_BOOTTIME`
on Linux) wakes its wait after a machine sleep, and a goroutine of its own
checks lease expiry independently of the connection and of a reconnect dial in
progress. After a connection drops or a machine sleeps past the deadline, it
cancels the task with `ErrLeaseLost` and drops the lease locally. Reconnect
waits are jittered between half and all of the current backoff (1 s to 30 s).

### Event stream

`GET /v1/events`, with `?stream=` (repeatable) for only some streams. The SSE
`id` is the event's id. With `Last-Event-ID` the stream goes on after that
event. Without it, it starts at the first event. For an id that the log does
not have, the Hub sends an SSE event `reset` and starts at the first event. An
idle stream waits on the log's changed signal across keepalives instead of
re-reading the log for every keepalive.

### Snapshot

`GET /v1/snapshot` returns the open tasks and the newest event id at one
consistent read, in the shape of
[`snapshot.schema.json`](../../schema/snapshot.schema.json)
([ADR-0010](../adr/0010-serve-a-state-snapshot-beside-the-event-stream.md)).
The tasks are first those holding a slot, then the queue in run order; finished
tasks are left out. A client continues with `Last-Event-ID` set to the snapshot
`cursor` (nil while the log is empty). If that id is not in the log, the stream
sends `reset` as for any unknown id.

### Tokens

`Authorization: Bearer`, never in the URL. A token is for clients or for one
runner, and each endpoint takes one kind: 401 for a missing, wrong or revoked
token, 403 for the wrong kind. The Hub stores a SHA-256 hash and compares it in
constant time. A runner connection checks for a revoked token at each message.
An event stream checks before each event, so after a revocation at most the
event that is being written still goes out, and the stream ends.

The hub client sends the runner's token only to the configured URL. A Hub URL
must use `https` or `wss`, or `http`/`ws` only when its host is loopback: a
plaintext URL for any other host is refused before connecting
([`internal/huburl`](../../internal/huburl/huburl.go)), and a plaintext loopback
connection bypasses any HTTP proxy while keeping the default transport's dial
timeout and idle connection limits. It follows no redirect,
also with the caller's own `HTTPClient`: it logs the redirect and tries the
same URL again later.

## Operational notes

- `hubd token client NAME` and `hubd token runner -isolation sandbox NAME` print
  a token once. The runner command prints the runner id and token on standard
  output; its usage and flag help say that trust is stored on the Hub at
  registration and that runner labels are not trust. `hubd token revoke
  client|runner NAME` ends the token.
- `hubd serve` listens on `127.0.0.1:8484`. It has no TLS: put a proxy with TLS
  in front of any other address. `-limits FILE` reads the slot limits.
- The database is `hub.db` with `-wal` and `-shm` beside it. `hubd serve`
  holds an exclusive lock on `hub.db.lock` and refuses to start while another
  `hubd serve` has it; the path is made absolute and symlinks are resolved
  before deriving the lock file, so a symlink and its target share one lock.
  Token commands do not take the lock and still work while it runs. Copy the
  database with SQLite's backup, or stop the Hub first.
- A runner whose messages break the contract, or that sends an event type
  it may not write, is disconnected. The Hub's log has the reason, and the hub
  client stops instead of trying again. The hub client refuses such a type from
  its `Executor` with the same `RunnerMayWrite`, so the task goes on.

## References

- Rationale: [ADR-0007](../adr/0007-keep-hub-state-in-sqlite-through-a-pure-go-driver.md), [ADR-0008](../adr/0008-connect-runners-over-a-versioned-websocket-with-fenced-leases.md), [ADR-0009](../adr/0009-harden-the-hub-against-runner-loss-and-restarts.md), [ADR-0010](../adr/0010-serve-a-state-snapshot-beside-the-event-stream.md), [ADR-0011](../adr/0011-add-runner-protocol-v2-for-resent-offers.md)
- Contracts: [schema/README.md](../../schema/README.md), [runner.schema.json](../../schema/runner.schema.json), [events.schema.json](../../schema/events.schema.json)
