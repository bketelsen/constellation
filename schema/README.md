# Contracts

The JSON Schemas (draft 2020-12) in this directory are the single source of
the wire formats between the Hub, runners, the pi sidecar and plugins. Go and
TypeScript types are generated from them; never edit the generated files.
The sidecar contract: [design: runner and sidecar](../docs/design/runner-sidecar.md).

How the Hub uses them: [design: Hub core](../docs/design/hub-core.md). The client
of its API: [design: command-line client](../docs/design/cli.md). What the Hub does
with a plugin: [design: plugin host](../docs/design/plugin-host.md). Why the
runner protocol is a versioned WebSocket with leases:
[ADR-0008](../docs/adr/0008-connect-runners-over-a-versioned-websocket-with-fenced-leases.md).

| Schema | Root type | Contract |
| --- | --- | --- |
| [events.schema.json](events.schema.json) | `Event` | The event log: envelope (`id`, `seq`, `stream`) and one payload per event type |
| [sidecar.schema.json](sidecar.schema.json) | `Message` | Runner <-> sidecar JSON-RPC on stdio, protocol version 1 |
| [project.schema.json](project.schema.json) | `ProjectSpec` | A project spec in the registry |
| [plugin.schema.json](plugin.schema.json) | `Message` | Hub <-> plugin JSON-RPC on stdio, protocol version 1, and the `plugin.yaml` `Manifest` (experimental; [ADR-0017](../docs/adr/0017-run-approved-plugins-as-unsandboxed-child-processes.md)) |
| [runner.schema.json](runner.schema.json) | `Message` | Runner <-> Hub JSON messages on a WebSocket that the runner opens, protocol versions 1 and 2 |
| [snapshot.schema.json](snapshot.schema.json) | `Snapshot` | Hub -> client: open tasks and the event-log cursor at one consistent read, for `GET /v1/snapshot` ([ADR-0010](../docs/adr/0010-serve-a-state-snapshot-beside-the-event-stream.md)) |
| [api.schema.json](api.schema.json) | `ProjectVersion` | Client <-> Hub HTTP API: the bodies `ApplyProject`, `NewTask`, `TaskCreated`, `DeliveryList`, `DeliverySummary`, `Delivery`, `RetryDelivery` and `ReopenDelivery` ([ADR-0037](../docs/adr/0037-let-a-cancelled-or-closed-delivery-go-on-from-its-branch.md)), the merge rules `MergeRules` and `SetMergeRule` ([ADR-0025](../docs/adr/0025-let-the-hub-merge-only-by-a-rule-of-the-owner.md)), a `ProjectProposal` that [waits for the owner](../docs/design/hub-core.md#changes-that-need-an-approval), and a version of a project ([ADR-0016](../docs/adr/0016-pin-a-task-to-its-project-version-at-the-first-lease.md), [Deliveries](../docs/design/deliveries.md)) |

A "design section" that a schema or a comment names is a section of the
[first build plan](https://github.com/bketelsen/constellation/blob/53bcbcc608f024941e8a0be75827b35054b97ec5/docs/plans/design-and-build-plan.md),
which was not adopted. The [roadmap](../docs/plans/roadmap.md) replaces it: types that
nothing sends yet can still change or go.

## Rules the schemas enforce

Rationale: [ADR-0005](../docs/adr/0005-refuse-duplicate-object-members-and-out-of-range-whole-numbers.md).

- Event ids are ULIDs. The runner stamps `id`, `seq` and `stream`; a sidecar
  `event` notification carries only `ts`, `type` and `data`.
- `tool.finished` has status `ok`, `error` or `denied`; a call blocked by the
  gate is `denied`, never `error`.
- Timestamps use an uppercase `T` and `Z`, seconds 00-59 and at most 9
  fractional digits (what Go's `time.Time` keeps exactly).
- Every integer has a range within ±(2^53-1), which JavaScript and Go both
  hold exactly; a test checks this. Integers may be written `1.0` or `2E0`;
  Go decodes them via `pkg/jsonint`.
- Every number whose exact value is a whole number must lie within ±(2^53-1),
  including numbers in free-form JSON values that have no schema, such as tool
  `args`, a hook's `subject` and `patch`, an error's `data` and a UI block.
  Readers refuse, anywhere in a document, a whole number outside that range
  (`9007199254740992`, `1e300`), a number beyond the float64 range (`1e400`)
  and a number whose text has a fraction but whose float64 value is whole
  (`1.00000000000000001`, `1e-400`). Go applies this rule in `pkg/jsonint`,
  TypeScript in `ts/schema/lib/json.ts`; validate only values read this way,
  never the result of plain `JSON.parse`.
- A JSON object may not repeat a key anywhere in a document, including two
  spellings that decode to the same name (for example `a` and `\u0061`).
  Both readers refuse duplicate keys rather than keep the last one: Go in
  `pkg/jsonint`, TypeScript in `parseExact` of `ts/schema/lib/json.ts`.
- A JSON-RPC response has exactly one of `result` and `error`. Its `id` is
  `null` only in an error reply with code `-32700` (parse error) or `-32600`
  (invalid request); a `result` needs a non-null `id`.
- A `tool.before` verdict is `allow`, `deny` (with `reason`) or `modify` (with
  `args`). The sidecar validates modified args like model args and blocks the
  call when they fail; the gate fails closed on a runner error, an invalid
  verdict or no answer within `gateTimeoutMs` (default 30000).
- With a `resultSchema` in `initialize`, each prompt ends with a `result` that is valid for
  it, or fails. The sidecar never returns a text in its place
  ([Runner and sidecar](../docs/design/runner-sidecar.md#a-result-in-a-fixed-form)).
- One prompt at a time: a second `prompt` fails with error `-32001`
  (PromptBusy).
- `initialize` carries `protocolVersion`; an unknown version fails with
  `-32002`.
- A project's `runner` block says what the machine must have, not what it is:
  every label in `labels` (lowercase `name` or `key:value`, such as `gpu` or
  `os:linux`), at least `isolation` trust (`sandbox`, the default, or `host`)
  and the minimum free `resources`. Labels are hints for matching, not trust:
  a label such as `sandbox` or `isolation:sandbox` cannot replace the trust
  stored on the Hub. Without the block, any sandbox runner fits.
- A `NewTask` names its project and carries no spec; a project's `secrets` are
  names, never values. The schema cannot say which `repo` URLs are allowed: the
  Hub and the runner check that with
  [`internal/repourl`](../internal/repourl/repourl.go).
- A project's `sandbox` block adds to what a task has in its
  [sandbox](../docs/design/task-sandbox.md): `hosts` that it can reach, and the script
  `prepare`, which fills the tool cache.
- `GitAccessRequest` and `GitAccess` are no messages of the runner's WebSocket but the bodies
  of `POST /v1/runner/git-access`
  ([ADR-0020](../docs/adr/0020-give-a-runner-github-access-for-one-lease.md)).
- A runner's `hello` says only what the machine is and has: `runnerId`,
  `version`, `slots`, `facts` and `labels`. Trust (isolation and the
  allow-list) is stored on the Hub at registration with the runner's token,
  and a `hello` that carries any other field is refused. A runner's labels,
  including `sandbox` or `isolation:sandbox`, are never proof of trust and
  cannot change what the Hub stored.
- The runner protocol's version is its WebSocket subprotocol,
  `constellation.runner.v1` or `constellation.runner.v2`
  ([ADR-0011](../docs/adr/0011-add-runner-protocol-v2-for-resent-offers.md)).
  A runner offers v2 then v1; the Hub serves both and prefers v2. Both versions
  carry the same messages. Only on v2 may the Hub send a still-leased
  `lease.offer` again after a reconnect, and a v2 runner ignores an offer for a
  lease id it already took on that connection. A v1 connection to the updated
  Hub gets no repeated offer; an older Hub from before the version split may
  still resend on v1.
- Each `lease.offer` has a new `leaseId`, and every later message about the
  task names that id. So a message from a runner that lost the lease is
  recognised and answered with `lease.lost`. A lease is lost from the moment
  its time is up on the Hub's clock.
- A task with a `step` belongs to a delivery and ends with a `result` of the same kind.
  The schema has every field of a result as optional but `kind`: the Hub refuses a result
  that lacks what its kind needs ([Deliveries](../docs/design/deliveries.md)). Only the
  Hub writes `delivery.state`, to `delivery/<id>`.
- A `Model` of the kind `claude` or `codex` has only an `id`, because the program of its vendor
  knows the rest ([Task sandbox](../docs/design/task-sandbox.md#runtimes)). The sidecar refuses
  both kinds. A `task.done` that failed can say with `limitedForMs` that the plan of the model
  has reached its limit.
- A snapshot's `cursor` is the newest event id at that read or `null` while the
  log is empty, and `tasks` holds every task that has not ended, in run order.
- A task's runner owns the stream `task/<id>` and continues it at
  `lastSeq + 1`. The Hub writes the task's states to `task-state/<id>`, so each
  stream has one writer. A runner may write only what it produces: `turn.started`,
  `turn.finished`, `text.delta`, `thinking.delta`, `message.completed`,
  `tool.started`, `tool.output` and `tool.finished`. The Hub refuses every other
  type from a runner, also one that the schema gets later. The schema cannot say
  this, because it has one `event` type for both writers. The list is
  [`RunnerMayWrite`](../internal/runnerproto/events.go). The sidecar may emit
  only the same types, in
  [`SidecarMayEmit`](../internal/runner/session/events.go); the runner refuses
  every other type from the sidecar, also one that the schema gets later.

## Read wire input only through `pkg/wire`

The generated Go types do not check every rule above: plain `json.Unmarshal`
accepts a response with both `result` and `error`, and silently drops an
unknown field such as a runner's `image`. So each contract has one decoder,
and **all wire input and every project spec that is applied must go through
it**, before any other code reads the data:

| Input | Decoder |
| --- | --- |
| Events from a runner or the event log | `wire.Events.Decode` |
| Sidecar JSON-RPC, both directions | `wire.Sidecar.Decode` |
| Project specs as stored | `wire.Project.Decode` |
| Bodies of the client API, with the spec of `project apply` | `wire.API.Decode` |
| Plugin JSON-RPC, both directions, and the manifest (as JSON) | `wire.Plugin.Decode` |
| Runner protocol messages, both directions | `wire.Runner.Decode`, through `internal/runnerproto` |
| The bodies of `POST /v1/runner/git-access` | `wire.Runner.Decode` |

- `Decode` applies the number and duplicate-key rules, validates against the
  schema, then decodes into the generated type. The reader rules come first
  because the validator panics on a number such as `1e9999999`.
- A test fails when a Go file that imports `pkg/schema` decodes by itself.
- TypeScript reads wire input only with `ts/schema/lib/wire.ts`: `parseExact`,
  then Ajv. A test fails when the sidecar parses JSON by itself. The reader
  parses a whole message at once, so validating the message also checks its
  `params` and an event's `data`; only a `result` needs a second validation,
  against its definition in the same contract.

Some fields stay raw JSON in the decoded Go message. Decode each with another
call, on the contract that defines the payload, which for event data is not
the contract of the message that carried it:

| Raw field | Contract | Payload type |
| --- | --- | --- |
| `data` of `events.Event` and `events.Body`, from any contract | `wire.Events` | `events.DataTypes[<type>]` |
| `params` of `sidecar.Message` | `wire.Sidecar` | `sidecar.ParamsTypes[<method>]` |
| `result` of `sidecar.Response` | `wire.Sidecar` | By the request's method: `InitializeResult`, `PromptResult`, `Verdict` (`tool.before`), `EmptyParams` (`shutdown`) |
| `params` of `plugin.Message` | `wire.Plugin` | `plugin.ParamsTypes[<method>]` |
| `result` of `plugin.Response` | `wire.Plugin` | By the request's method: `InitializeResult`, `Registration` (`register`), `HookVerdict` (`hook`), `EmptyParams` (`ping`, `shutdown`), and for `hub.call` by its `api`: `TasksGetResult` (`tasks.get`) |
| `data` of `runner.Message` | `wire.Runner` | `runner.DataTypes[<type>]` |

- So a sidecar `event` notification takes three calls: the message and its
  `params` (an `events.Body`) with `wire.Sidecar`, then the body's `data` with
  `wire.Events`. A plugin `event` notification is the same with `wire.Plugin`
  and an `events.Event`. An `event` message from a runner is the same with
  `wire.Runner` and the `events.Event` inside its `runner.TaskEvent`.
- An `id` stays raw too, but `Decode` has checked it fully. Fields that may
  hold any JSON, such as tool `args`, a hook's `subject` and an error's
  `data`, have no schema and are decoded with the message. A project spec has
  no raw fields.

## Generated code

| Output | Generator |
| --- | --- |
| `pkg/schema/<name>/<name>.gen.go` | go-jsonschema (`go tool go-jsonschema`) |
| `pkg/schema/<name>/unions.gen.go` | [internal/tools/genunions](../internal/tools/genunions/main.go): tag value -> payload type |
| `ts/schema/src/<name>.gen.ts` | [ts/schema/scripts/generate.mjs](../ts/schema/scripts/generate.mjs) (json-schema-to-typescript) |

- After you change a schema, run `make generate` and commit the schema and
  the generated files together.
- A differential test runs every fixture, and every valid fixture with each
  number replaced by edge-case literals, through Go and TypeScript and fails
  when the verdicts differ.
- `make check-generated` (part of `make verify`) generates into a scratch
  directory and fails on stale, missing or extra files and on uncommitted
  files in the generated directories. It never changes the working tree.
- Fixtures in [testdata/](testdata/) hold valid and invalid cases per schema.
  The Go test ([schema_test.go](schema_test.go)) validates them, round-trips
  each valid case through the generated Go types and runs every case through
  `pkg/wire`; the TypeScript test (`ts/schema/test/`) validates them with Ajv.
  Add a case for each rule you add.
- Keep `default` only where the Go zero value is invalid or equals the
  default: go-jsonschema fills defaults on decode, so a default on a field
  whose zero value is meaningful (for example `required: false`) would be lost.
