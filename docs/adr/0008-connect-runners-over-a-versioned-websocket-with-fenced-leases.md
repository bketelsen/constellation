# 0008 — Connect runners over a versioned WebSocket with fenced leases

- **Status:** Accepted
- **Date:** 2026-12-15

## Context

Runners work on machines that the Hub cannot reach, such as a laptop behind
NAT, so the runner opens the connection. Both sides send at any time. A
connection can drop while the task goes on, and a runner can disappear and come
back after the Hub gave its task to another one. Two attempts of a task must
then not mix their events or results. The two programs are updated at different
times.

## Decision

The runner opens one WebSocket to the Hub with its own token and the
subprotocol `constellation.runner.v1`. The subprotocol is the protocol version:
a Hub that does not speak it refuses the connection before any message. Each
text frame is one message of `schema/runner.schema.json`, and both sides
validate what they read. The library is `github.com/coder/websocket`. The
runner follows no redirect of the handshake: a redirect could take its token to
another server or out of TLS.

Each `lease.offer` carries a new lease id, and every later message about the
task names the lease, not the task. The Hub answers a message for a lease that
the runner does not hold with `lease.lost` and stores nothing from it. The Hub
acknowledges events and results after it has stored them. The runner keeps them
until then and sends them again on a new connection.

A runner may write only the event types that it produces: `turn.started`,
`turn.finished`, `text.delta`, `thinking.delta`, `message.completed`,
`tool.started`, `tool.output` and `tool.finished`. The Hub refuses every other
type and disconnects the runner, so a type that the schema gets later is refused
until a change lets runners write it on purpose. Both ends use one list,
`RunnerMayWrite` in `internal/runnerproto`.

Only the Hub's clock decides that a lease has ended, at the same moment for the
scheduler and for every message. The Hub extends all leases before it answers
the first message after a start. Trust in a runner comes
only from what the Hub stored with its token, never from the runner.

## Consequences

- A lost connection costs nothing when the runner is back within the lease
  time, which is 3 heartbeats.
- A task can run more than once: a runner that is cut off goes on until it
  learns that the lease is lost. Effects outside the Hub, such as a push to
  git, are not fenced.
- Every message that a runner sends is written to be safe to repeat.
- A Hub that moves needs its new URL in each runner's configuration.
- A breaking change of the protocol needs a new subprotocol, which a Hub can
  serve next to the old one.

## Alternatives considered

- **A version field in `hello`:** rejected because the other side must parse a
  message of an unknown version to find it.
- **Task ids with an attempt number:** it works, but each check needs both
  values. One id that is never reused is harder to get wrong.
- **gRPC streams:** rejected because the contracts are JSON Schemas with Go and
  TypeScript types, and gRPC would add a second schema language.
- **gorilla/websocket:** works too, but has no `context.Context` support, and
  concurrent writes are the caller's job.
- **golang.org/x/net/websocket:** rejected because its own documentation points
  to other libraries for what it lacks.

## References

- Shapes: [design: Hub core](../design/hub-core.md), [schema/README.md](../../schema/README.md)
- Builds on: [ADR-0007](0007-keep-hub-state-in-sqlite-through-a-pure-go-driver.md)
