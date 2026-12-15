# Hub core

Living document. Rationale: [ADR-0007](../adr/0007-keep-hub-state-in-sqlite-through-a-pure-go-driver.md).
Contracts: [schema/README.md](../../schema/README.md).

## Overview

The Hub keeps tasks, the leases that runners hold on them, and an event log of
what happened, in one SQLite file. The scheduler, the runner connections and
the event stream are not there yet; they will use these packages.

## Design

- **[`internal/hub/store`](../../internal/hub/store/store.go)** is the database.
  A change of a task and its event are one transaction. Streams: the runner
  writes `task/<id>`, the Hub writes the task's states to `task-state/<id>`.
  `seq` has no gaps within a stream. The store refuses a `task.state` event
  from a runner, also on the runner's own stream.
- **[`internal/hub/auth`](../../internal/hub/auth/auth.go)** issues and checks
  tokens.
- **[`internal/runnerproto`](../../internal/runnerproto/runnerproto.go)** frames
  the messages between the Hub and a runner for both sides.

### Task states

```
queued ──► leased ──► running ──► done | failed | cancelled
  ▲          │           │
  └──────────┴───────────┘  rejected, or the lease ended
```

- `leased` is offered, `running` is accepted. `gated` is reserved for gates.
- An attempt counts when it is offered; a rejected offer does not count.
- Cancelling a queued task ends it at once. A task on a runner keeps its slots
  until the runner reports the end or the lease ends.
- A lease is over at `now >= lease_until` on the Hub's clock. From then on every
  message under it gets the answer for a lost lease and changes nothing.
  `Expire` uses the same condition and alone takes the task back, so a task is
  requeued or ended once. A finished task has no `lease_until`: its runner may
  repeat what it sent until it reads the answer.

### Tokens

`Authorization: Bearer`. A token is for clients or for one runner. The Hub
stores a SHA-256 hash and compares it in constant time. What the Hub believes
about a runner (isolation, allow-list, most slots) is stored with its token.

## Operational notes

- The database has `-wal` and `-shm` files beside it. Copy it with SQLite's
  backup, or stop the Hub first.

## References

- Rationale: [ADR-0007](../adr/0007-keep-hub-state-in-sqlite-through-a-pure-go-driver.md)
- Contracts: [schema/README.md](../../schema/README.md), [runner.schema.json](../../schema/runner.schema.json), [events.schema.json](../../schema/events.schema.json)
