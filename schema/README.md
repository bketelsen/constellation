# Contracts

The JSON Schemas (draft 2020-12) in this directory are the single source of
the wire formats between the Hub, runners, the pi sidecar and plugins. Go and
TypeScript types are generated from them; never edit the generated files.

| Schema | Root type | Contract |
| --- | --- | --- |
| [events.schema.json](events.schema.json) | `Event` | The event log: envelope (`id`, `seq`, `stream`) and one payload per event type |
| [sidecar.schema.json](sidecar.schema.json) | `Message` | Runner <-> sidecar JSON-RPC on stdio, protocol version 1 |
| [project.schema.json](project.schema.json) | `ProjectSpec` | A project spec in the registry |

## Rules the schemas enforce

- Event ids are ULIDs. The runner stamps `id`, `seq` and `stream`; a sidecar
  `event` notification carries only `ts`, `type` and `data`.
- `tool.finished` has status `ok`, `error` or `denied`; a call blocked by the
  gate is `denied`, never `error`.
- Timestamps use an uppercase `T` and `Z`, seconds 00-59 and at most 9
  fractional digits (what Go's `time.Time` keeps exactly).
- Every integer has a range within ±(2^53-1), which JavaScript and Go both
  hold exactly; a test checks this. Integers may be written `1.0` or `2E0`;
  Go decodes them via `pkg/jsonint`.
- A `tool.before` verdict is `allow`, `deny` (with `reason`) or `modify` (with
  `args`). The sidecar validates modified args like model args and blocks the
  call when they fail; the gate fails closed on a runner error, an invalid
  verdict or no answer within `gateTimeoutMs` (default 30000).
- One prompt at a time: a second `prompt` fails with error `-32001`
  (PromptBusy).
- `initialize` carries `protocolVersion`; an unknown version fails with
  `-32002`.
- A project's `runner` block says what the machine must have, not what it is:
  every label in `labels` (lowercase `name` or `key:value`, such as `gpu` or
  `os:linux`), at least `isolation` trust (`sandbox`, the default, or `host`)
  and the minimum free `resources`. Without the block, any sandbox runner fits.

## Generated code

| Output | Generator |
| --- | --- |
| `pkg/schema/<name>/<name>.gen.go` | go-jsonschema (`go tool go-jsonschema`) |
| `pkg/schema/<name>/unions.gen.go` | [internal/tools/genunions](../internal/tools/genunions/main.go): tag value -> payload type |
| `ts/schema/src/<name>.gen.ts` | [ts/schema/scripts/generate.mjs](../ts/schema/scripts/generate.mjs) (json-schema-to-typescript) |

- After you change a schema, run `make generate` and commit the schema and
  the generated files together.
- `make check-generated` (part of `make verify`) generates into a scratch
  directory and fails on stale, missing or extra files and on uncommitted
  files in the generated directories. It never changes the working tree.
- Fixtures in [testdata/](testdata/) hold valid and invalid cases per schema.
  The Go test ([schema_test.go](schema_test.go)) validates them and round-trips
  each valid case through the generated Go types; the TypeScript test
  (`ts/schema/test/`) validates them with Ajv. Add a case for each rule you add.
- Keep `default` only where the Go zero value is invalid or equals the
  default: go-jsonschema fills defaults on decode, so a default on a field
  whose zero value is meaningful (for example `required: false`) would be lost.
