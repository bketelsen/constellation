# Plugin host

Living document. Rationale: [ADR-0017](../adr/0017-run-approved-plugins-as-unsandboxed-child-processes.md).
Contracts: [plugin.schema.json](../../schema/plugin.schema.json) and
[schema/README.md](../../schema/README.md).

## Overview

The Hub starts the plugins that the user approved, as processes of their own, and
speaks JSON-RPC 2.0 with each over stdio, one message per line. A plugin can follow
the event log and ask the Hub for what its manifest declares.

```
event log ──► registry ──► subscriber built into the Hub
 (SQLite)         │
                  └─────► adapter ◄── JSON-RPC over stdio ──► plugin process
                             │
                   approval + plugin.yaml
```

**A plugin is not sandboxed.** It runs as the Hub's user, and can do on the machine
what that user can do: read the Hub's database, use the network, start programs.
The permissions limit what it gets over the protocol. Approve only a plugin that
you trust.

## Design

- **[`internal/extension`](../../internal/extension/registry.go)** is the registry.
  It has one Go interface for each extension point, and does not know whether an
  extension is a plugin. The only point so far is `Subscriber`.
- **[`internal/pluginhost`](../../internal/pluginhost/host.go)** reads the manifests,
  starts the plugins, and is the adapter between them and the registry.
- **[`hubd plugin`](../../cmd/hubd/plugin.go)** stores the approvals, in the table
  `plugins` of the Hub's database.

### Manifest and approval

A plugin is a directory with a `plugin.yaml`:

```yaml
id: task-log
version: 0.1.0
protocolVersion: 1
command: ./task-log --verbose # below this directory; spaces separate, no shell
provides: [subscriber]
subscribes: [task.state]
permissions:
  hub: [tasks.read]
```

It is a `Manifest` of the contract, read through `pkg/wire`, so an unknown or a
repeated key is refused. This Hub has only a part of what the contract can express.
It refuses the rest by name, at the approval and again at each start:

| In the manifest | Now |
| --- | --- |
| `provides: [subscriber]` with `subscribes` | works |
| `permissions.hub: [tasks.read]` | works |
| `hook` in `provides`, with any `hooks` | refused: no hook is built yet |
| another extension point | refused |
| another name in `permissions.hub` | refused: the Hub has no API for it |
| `permissions.secrets` | refused: the Hub has no safe source for the values yet |

To approve a plugin:

1. `hubd plugin approve DIR` shows what the manifest asks for and its digest. It
   stores nothing.
2. `hubd plugin approve -manifest DIGEST DIR` stores the approval, if the manifest
   is still the one with this digest.
3. The next start of `hubd serve` starts the plugin.

The approval has the manifest's bytes and the absolute directory. Before each start
of the plugin the Hub compares the file with them. A changed or missing file
disables the plugin with that reason. The content of the program is not compared.

### Life of a plugin

```
        ┌────────── pause ◄─────────┐
        ▼                           │
     starting ──► ready ──► crashed ┴─► disabled
        │                                  ▲
        └── not as approved ───────────────┘
```

Each state is an event `plugin.state` in the stream `plugin/<id>`, with a reason
for `crashed` and `disabled`. The stop of the Hub itself writes none.

1. **Start.** The program runs in the plugin's directory, in a process group of its
   own. Of the Hub's environment it gets only `PATH`, `HOME`, `USER`, `LOGNAME`,
   `SHELL`, `LANG`, `LC_ALL`, `LC_CTYPE`, `TZ` and `TMPDIR`.
2. **`initialize`.** The Hub sends the granted permissions. The answer must have
   the id and the version of the manifest.
3. **`register`.** The plugin names the events that it wants now. One that the
   manifest does not declare disables the plugin, and so does any hook.
4. **Ready.** The Hub sends `event` for each event, and a `ping` from time to time.
5. **`shutdown`.** When the Hub stops, the plugin gets time to answer and exit. The
   Hub waits for the exit of its process: a plugin may close its output first and
   finish its work after.

After each end, whatever the cause, the Hub kills the whole process group. A
process that left the group goes on.

| Number | Value |
| --- | --- |
| Time to answer `initialize`, and `register` | 10 s each |
| Time between two pings, and to answer one | 30 s, 10 s |
| Time to answer `shutdown` and to exit | 3 s together |
| Pause after a crash | 1 s, 2 s, 4 s, 8 s |
| Crashes in a row until the plugin is disabled | 5 |
| Time as `ready` after which earlier crashes do not count | 10 min |
| Longest line from a plugin | 4 MiB + 64 KiB |
| Longest text of a plugin in a reason or a log line | 1000 bytes |
| Log lines of its stderr, and of its failed calls | 100 per minute each |

No answer in time, an exit, and a line that breaks the protocol are all a crash.
What would fail in the same way again disables the plugin at once: a manifest that
is not the approved one, or an answer that goes beyond the manifest.

**A disabled plugin starts again with the next start of `hubd serve`**, also after
a new approval. `hubd plugin remove ID` also counts from the plugin's next start.

### Events

A plugin gets the events from the Hub's start on, in log order. The registry holds
at most 16 events for a subscriber and hands over the next one when the plugin took
the last. The others stay in the database, so a slow plugin is behind and nothing
else waits for it. A plugin that started again goes on after the last event that
was written to it. An event that was on its way at the crash does not come again.

### Calls to the Hub

| `api` | Needs | `params` → `result` |
| --- | --- | --- |
| `tasks.get` | `tasks.read` | `TasksGetParams` → `TasksGetResult`: state, reason, project and owner, not the prompt |

A call without the permission, or to an unknown `api`, gets error -32003, and the
plugin goes on. The Hub answers one call after the other and reads no further
before the answer is written, so a plugin cannot pile up calls.

No call and no event gives a plugin a credential. The sign-ins of providers get a
channel of their own later, between the Hub and the runner that holds a task.

### Text from plugins

Reasons, names and stderr are cut to a limit, and their control characters become visible
escapes ([`internal/cleantext`](../../internal/cleantext/cleantext.go)) before they reach
an event, the Hub's log or a terminal.

### Still to come

- The `task.queued` hook, with which a plugin can refuse a task before it runs. The
  contract has the messages for it; the Hub does not send them, and does not start
  a plugin that asks for a hook.
- The Go SDK. [`pkg/pluginsdk`](../../pkg/pluginsdk/doc.go) is an empty package.
- An example plugin.

## Operational notes

- The log of `hubd serve` says why a plugin does not run, and has its stderr, as
  lines with `plugin=<id>`. `GET /v1/events?stream=plugin/<id>` has the same
  reasons.
- The stop of the Hub can take 8 s longer with a plugin that hangs: 3 s for its
  `shutdown`, and 5 s in which the killed process must be gone.
- A Hub that is killed, or that crashes, cannot stop its plugins. Each plugin's
  stdin ends then, and a plugin should exit when that happens. One that does not
  goes on beside the one that the next `hubd serve` starts.
- On a system without process groups the plugin host does not start plugins.

## References

- Rationale: [ADR-0017](../adr/0017-run-approved-plugins-as-unsandboxed-child-processes.md)
- Contracts: [plugin.schema.json](../../schema/plugin.schema.json), [events.schema.json](../../schema/events.schema.json), [schema/README.md](../../schema/README.md)
- Around it: [Hub core](hub-core.md)
- Built in: [roadmap — Phase 1](../plans/roadmap.md#phase-1--hub-one-runner-one-agent)
- Intent: [design and build plan — Phase 1](../plans/design-and-build-plan.md#phase-1-hub-one-runner-one-agent-no-ui); later phases that change it: [Phase 3](../plans/design-and-build-plan.md#phase-3-hooks-and-gates), [Phase 4](../plans/design-and-build-plan.md#phase-4-org-messaging-memory), [Phase 5](../plans/design-and-build-plan.md#phase-5-routines-and-workflows), [Phase 7](../plans/design-and-build-plan.md#phase-7-plugin-api-v1-stable)
