# Runner and sidecar

Living document. Contracts: [schema/README.md](../../schema/README.md).

## Overview

The runner will start one sidecar process per task. The sidecar will run the
agent session and ask the runner before each tool call:

```
runner (Go) ── JSON-RPC on stdio ──► sidecar (TypeScript) ──► model, tools
```

**Status:** only the contract and its generated types exist. No code starts a
sidecar or runs a session yet.

## Design

### Current code

- **[`sidecar.schema.json`](../../schema/sidecar.schema.json)** is the contract,
  protocol version 1. The Go and TypeScript types are generated from it, and
  `pkg/wire` is the Go reader for its messages.
- **[`sidecar/`](../../sidecar/src/main.ts)** and
  **[`cmd/runner`](../../cmd/runner/main.go)** are skeletons. The sidecar only
  exports the protocol version; the runner prints an error and exits.

### Planned runtime

None of this is implemented. The contract already sets these rules:

- The runner sends `initialize`, `prompt` and `shutdown`, one prompt at a time.
- The sidecar sends `tool.before` before each tool call and waits for `allow`,
  `deny` or `modify`. An error, an invalid verdict or no answer in time blocks
  the call.
- The sidecar reports events, and the runner stamps `id`, `seq` and `stream`.

## Operational notes

Nothing to operate yet. Planned:

- The sidecar's log goes to stderr; stdout carries only protocol messages.

## References

- Rationale: no ADR yet. The ADRs come with the runtime.
- Contracts: [schema/README.md](../../schema/README.md), [sidecar.schema.json](../../schema/sidecar.schema.json), [events.schema.json](../../schema/events.schema.json)
