# 0007 — Keep the Hub's state in SQLite through a pure Go driver

- **Status:** Superseded by [0010](0010-batch-and-prune-the-hub-event-log.md)
- **Date:** 2026-12-15

## Context

The Hub is one process that needs an append-only event log, the tasks with
their leases and the token hashes. A task change and the event that reports it
must be stored together or not at all, and a restart must find both. The Hub
should install as one static binary without a database server beside it. SQLite
is a C library, and Go programs reach it in three ways: cgo, a WebAssembly
build, or a translation of the C code to Go.

## Decision

The Hub keeps all its state in one SQLite file in WAL mode, through
`modernc.org/sqlite`, the translation to Go, behind `database/sql`. Only
`internal/hub/store` uses it.

All writes share one connection and wait in Go, so SQLite never reports a busy
database to a writer of the same process. Readers have their own connections
and WAL lets them work during a write. `synchronous=FULL` puts an event on disk
before the Hub acknowledges it. `PRAGMA user_version` numbers the schema.
Triggers refuse an update or delete in the event log.

The store itself checks what a runner may change, in the transaction of the
change, so no caller can forget it. It takes only the event types that a runner
produces and refuses all others, because the rest of the log is the Hub's own
record. It compares the end of the lease with the Hub's clock: a lease is over
at `now >= lease_until`, the same condition that the sweep for ended leases
uses. From that moment the runner has lost the lease, whether or not the sweep
has run. Only the sweep puts the task back in the queue or ends it, so that
happens once.

## Consequences

- `CGO_ENABLED=0` builds work and cross-compile, and backup is one file.
- One Hub process owns the file. A second Hub on another machine would need
  another store.
- Each commit waits for the disk, which bounds the events per second. Batching
  is possible later without a schema change.
- The translated code is slower than the C library and adds
  `modernc.org/libc` and a few small modules to the build.
- A SQLite fix reaches the Hub only after the driver translates it.

## Alternatives considered

- **mattn/go-sqlite3:** the most used driver, rejected because it needs cgo, so
  a C compiler for each platform and no plain static build.
- **ncruces/go-sqlite3:** SQLite as WebAssembly. It also avoids cgo, but is
  still at version 0.x and its interface can change.
- **PostgreSQL:** rejected because it is a server to run and back up for a Hub
  with one writer.

## References

- Shapes: [design: Hub core](../design/hub-core.md)
- Builds on: [ADR-0001](0001-record-architecture-decisions.md)
