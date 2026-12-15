# 0004 — Ship the pi sidecar as a Node single executable

- **Status:** Accepted
- **Date:** 2026-12-15

## Context

The runner is a Go binary that hosts coding agents. The agent library, pi, is a
TypeScript package with no Go counterpart, so the runner needs a second
process, the sidecar. Runner hosts must not need Node.js or an npm install, and
every runner must run the same, pinned pi and Node versions. A trial showed
that pi runs in a Node single executable on a host without Node.

## Decision

CI builds the sidecar as one Node single executable application (SEA) per
platform. esbuild bundles `sidecar/src/main.ts` with pi into one CommonJS file,
and postject puts it into a copy of the Node binary that runs the build. That
Node must be the one that `mise.toml` pins; the build refuses another.

The platforms are linux-x64 and linux-arm64 with glibc. CI builds each on a
machine of that platform and runs the session tests against the result.

The bundle `sidecar.cjs` also runs on plain Node 24 with `--disable-sigusr1`, for
development and for a platform without an executable.

## Consequences

- A runner host needs one file of about 145 MB, and git and a shell for the
  agent's tools.
- A pi or Node update is a pin change here, not a change on each host.
- Alpine (musl), macOS and Windows have no executable yet. macOS also needs a
  new signature after the injection.
- In the executable, `process.execPath` is the sidecar, not Node, and pi's lazy
  WebAssembly files (images, code mode) are missing. Features that need either
  stay off until the build covers them.
- postject has only alpha releases.

## Alternatives considered

- **Node and node_modules on each host:** rejected because hosts would drift
  from the pins and every host would need an install step.
- **A container image only:** rejected because a runner must also work on a
  host without a container engine.
- **Bun or Deno compile:** rejected because pi supports and tests Node.

## References

- Shapes: [design: runner and sidecar](../design/runner-sidecar.md)
- Builds on: [ADR-0001](0001-record-architecture-decisions.md)
