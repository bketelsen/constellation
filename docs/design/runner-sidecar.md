# Runner and sidecar

Living document. Rationale: [ADR-0004](../adr/0004-ship-the-sidecar-as-a-node-single-executable.md).
Contracts: [schema/README.md](../../schema/README.md).

## Overview

The runner starts one sidecar process per task. The sidecar runs a pi session
in the task's checkout and asks the runner before each tool call:

```
runner (Go) ── JSON-RPC on stdio ──► sidecar (TypeScript) ──► pi ──► model, tools
  Gate ◄───────── tool.before ──────────┘
  events ◄──── event, tool.after ───────┘
```

## Design

- **[`internal/runner/session`](../../internal/runner/session/session.go)** is
  the runner's side. `Start` starts the process and does the `initialize`
  handshake, `Prompt` runs one turn and `Close` shuts down. It does not talk to
  the Hub and starts no containers: the caller gives it a checkout, a `Gate`
  and an event callback.
- **[`sidecar/`](../../sidecar/src/main.ts)** is the other side. pi reads no
  settings, extensions, skills or context files of the host.
- **Gate.** The sidecar holds each tool call until the runner answers `allow`,
  `deny` or `modify`. It validates modified arguments as pi validates the
  model's. An error, an invalid verdict, invalid arguments, no answer within
  the timeout and a lost connection all block the call, and the model sees the
  reason.
- **Events.** The sidecar sends event bodies. The runner adds `id` (a ULID that
  always sorts after the one before it), `seq` (no gaps) and `stream`
  (`task/<task id>`).
- **Wire input.** Each side validates all that it reads against `schema/`: the
  runner through `pkg/wire`, the sidecar through `ts/schema/lib/wire.ts`. The
  runner ends the session on the first invalid message, for example an event
  that already has an `id` or `seq`. The sidecar answers an invalid request
  with an error.
- **Scripted model.** `model.kind: "scripted"` replays steps through pi's fake
  provider. The tests use it, with no network and no credentials.

## Operational notes

- The sidecar's log goes to stderr; stdout carries only protocol messages.
- It exits when stdin closes, after `shutdown`, and on SIGTERM. Each way stops
  the commands that its tools run and removes its temporary directory. The
  runner kills a sidecar that does not exit in time.
- After SIGKILL or a crash, a command that a tool started can go on, and the
  temporary directory `constellation-pi-*` stays.
- `make test-go` runs the session tests with the TypeScript source, so it
  needs `npm ci`. `make test-sidecar` builds the executable and runs the same
  tests against it. `SIDECAR_CMD` selects any other command.

## References

- Rationale: [ADR-0004](../adr/0004-ship-the-sidecar-as-a-node-single-executable.md)
- Contracts: [schema/README.md](../../schema/README.md), [sidecar.schema.json](../../schema/sidecar.schema.json), [events.schema.json](../../schema/events.schema.json)
