<!-- readme-kind: service -->
# Constellation

Constellation is a Hub server, runners and a command-line client for running agent tasks. The Hub keeps the event log, the tasks and the schedule; a runner leases a task from the Hub and runs the agent loop next to the code through a sidecar process.

**Status:** pre-release. A labelled issue goes through agents, checks and review to a pull request, which a web page and the `hub` command show. Not tried on real GitHub yet. Hooks and secrets do not work yet.

**Documentation:** [docs/README.md](docs/README.md)

## What it does

| Part | Path | What it is |
| --- | --- | --- |
| Hub | `cmd/hubd`, `internal/hub` | The server: event log, tasks table, scheduler, runner WebSocket and SSE stream |
| CLI | `cmd/hub`, `internal/client` | The command-line client for the Hub, for example `hub task new` and `hub tail` |
| Runner | `cmd/runner`, `internal/runner` | Leases tasks from the Hub and handles heartbeats, workspace setup and the sidecar process |
| Sidecar | `sidecar/` | A TypeScript process per task that speaks the sidecar protocol as newline-delimited JSON-RPC on stdio |
| Plugin host | `internal/pluginhost`, `pkg/pluginsdk` | Starts the approved plugins and speaks the plugin protocol over stdio; the SDK for plugins in Go is still empty |
| Project registry | `internal/hub`, `internal/hub/store` | Versioned project specs: where a project's tasks run and what must pass before they count as done |
| Contracts | `schema/`, `pkg/schema`, `ts/schema` | JSON Schemas (draft 2020-12) for events, the sidecar protocol, project specs, the plugin protocol and manifest, the runner protocol and the client API, with Go and TypeScript types generated from them |

The `schema/README.md` file lists each contract and the rules the schemas enforce.

## Deploy

There is no release yet, and how one is made is [proposed](docs/adr/0027-release-by-the-owners-tag-and-update-from-attested-archives.md), not decided. The scripts in `deploy/` put the Hub on a machine and each runner in a VM; [Deployment](docs/design/deployment.md) has the steps. For development, `hubd serve` runs the Hub and `runner` connects a machine to it, and `hub` starts a task; see [Hub core](docs/design/hub-core.md), [Runner and sidecar](docs/design/runner-sidecar.md) and [Command-line client](docs/design/cli.md).

## Develop

Node.js and Go come from `mise.toml` and `mise.lock`.

```sh
mise install
if [ -f package.json ]; then mise exec -- npm ci --ignore-scripts; fi
mise exec -- make ci
```

`make verify` runs the template checks, regenerates the Go and TypeScript types and fails on any difference, then runs `go vet`, `go test`, `tsc` and the Node tests. After you change a schema, run `make generate` and commit the schema and the generated files together.

## Where to go next

- [AGENTS.md](AGENTS.md): the rules for agents and contributors.
- [docs/README.md](docs/README.md): the index of decisions, designs, specs and plans.
- [SECURITY.md](SECURITY.md): report a vulnerability privately.
- [LICENSE](LICENSE): MIT.
