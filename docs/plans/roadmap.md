# Plan: Roadmap

The order in which Constellation is built. Only the current phase is planned
here; the next one is added before its work starts. The intent for all phases is
in the [design and build plan](design-and-build-plan.md).

## Phase 1 — Hub, one runner, one agent

There is no graphical client in this phase.

- The contracts between all programs, with generated Go and TypeScript types:
  [schema/README.md](../../schema/README.md).
- The Hub with its event log, project registry, task queue and scheduler:
  [Hub core](../design/hub-core.md).
- The runner, and the sidecar that runs the agent for it:
  [Runner and sidecar](../design/runner-sidecar.md).
- The `hub` command, which saves projects, starts tasks and follows them:
  [Command-line client](../design/cli.md).
- The plugin host, which speaks
  [plugin.schema.json](../../schema/plugin.schema.json):
  [Plugin host](../design/plugin-host.md). It starts approved plugins and sends
  them events. Still to come: the `task.queued` hook, the Go SDK and an example
  plugin.
- **Done when:** a task that `hub task new` starts runs on a registered runner
  with a real model, `hub tail` prints its events until it ends, and a plugin can
  refuse a task before it runs.

## References

- Implements: [Hub core](../design/hub-core.md), [Runner and sidecar](../design/runner-sidecar.md), [Command-line client](../design/cli.md), [Plugin host](../design/plugin-host.md)
