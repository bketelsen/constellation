# Task sandbox

Living document. Rationale: [ADR-0019](../adr/0019-run-vendor-agent-programs-beside-pi-in-a-sandbox.md),
[ADR-0020](../adr/0020-give-a-runner-github-access-for-one-lease.md).
Contracts: [runner.schema.json](../../schema/runner.schema.json) (`Step`, `StepResult`,
`GitAccessRequest` and `GitAccess`), [project.schema.json](../../schema/project.schema.json)
(`Sandbox`), [schema/README.md](../../schema/README.md).

## Overview

A runner that was started with `-sandbox` runs each task in a sandbox of its own, and only
such a runner gets the steps of [deliveries](deliveries.md). The runner does what needs a
secret outside: it fetches the repository, and it pushes the commits.

```
            outside, no agent              │  in a sandbox
Hub ── token to read ──► source.git ───────┼─ read-only ─► checkout, agent, commits
                             ▲             │                     │
GitHub ◄── token to push ────┴── checks ◄──┼──── a bundle ◄──────┘
                                           │  network: the proxy, or nothing
```

## Design

- **[`internal/runner/sandbox`](../../internal/runner/sandbox/sandbox.go)** builds the
  command line for bubblewrap, and has the proxy.
- **[`internal/runner/executor`](../../internal/runner/executor/sandboxed.go)** does the
  steps below. A session in it works as described in [Runner and sidecar](runner-sidecar.md):
  the supervisor runs `bwrap`, which runs the sidecar.
- **[`GitAccess`](../../internal/runner/hubclient/gitaccess.go)** asks the Hub for a token.

### What a program sees

| Path | What | It can write |
| --- | --- | --- |
| `/work` | the checkout | yes |
| `/home/agent`, `/tmp` | empty directories of the task | yes |
| `/cache` | the project's tools and dependencies | yes, into a layer that ends with the task |
| `/usr`, a few files of `/etc` | the system | no |
| the sidecar, and what `-programs` names | at the same path as outside | no |

There is nothing else: no other file of the machine, no process but its own, no variable of
the runner, and no name of the machine. The root directory is read-only.

### The network

The sandbox has only a loopback interface of its own. The variables `HTTPS_PROXY` and the
like name a port there, which a small program connects to a socket of the runner. The runner:

- opens only tunnels to port 443 of the hosts in `-hosts` and in the project's
  `sandbox.hosts`. `*.example.com` stands for all names below `example.com`;
- looks the name up itself, and refuses a host with an address that is not public;
- does not look into a connection;
- allows 200 connections at once for each task;
- logs each host that it refused, up to 20 for each task. A task that fails names them too.

### A task

1. **Fetch.** The runner makes a bare repository, `source.git`. For a step it asks the Hub
   for access to read, and fetches the base branch and the commit to start from. When the
   branch of a coding step is not where the step says, the task ends here: an earlier
   attempt may have pushed, and the Hub has to look first. For another task the runner uses
   the sign-in of its own user.
2. **Tools.** See below.
3. **Checkout,** in a sandbox without network. It is on the branch of the step, with the
   base branch as `origin/<base>`. The commits are by the App's account.
4. **Session,** with the network of the project. The prompt of a step ends with the JSON
   object that the last message must be.
5. **Commits.** When all processes of the agent are gone, a sandbox without network writes
   the new commits to a bundle, also when the model failed or the task took too long. Outside, git reads it into `source.git`: at most 200 MiB,
   each object checked, and the newest commit must descend from the one that the task
   started from.
6. **Push.** The runner asks the Hub for access to push and checks that it still holds the
   lease. The branch must be where the task found it. When a push fails, the runner looks at
   the branch to learn whether it arrived. It gives up after three refusals. While GitHub does not
   answer, it goes on for about half an hour, because the commit is nowhere else.

A plan or a review has no steps 5 and 6. What its agent commits ends with the sandbox.

### What a coding step reports

| What happens | The result |
| --- | --- |
| The commit is on the branch | `done`, with the commit, the title and the text |
| The commit is on the branch, but the model failed, the time was over, or the last message cannot be used | `failed`, with the commit |
| The runner did not see how its push ended | `failed`, with the commit |
| It was cancelled while it pushed | `cancelled`, with the commit |
| The branch has moved, or the history was rewritten | `failed`, and nothing is pushed |
| No new commit, in a first round | `failed`, with what is not committed |
| No new commit, in a later round | `done`, with the old commit: the Hub asks the owner |
| The agent asks the owner something | `done` with `blocked`, and nothing is pushed |

A commit beside `failed` or `cancelled` is only a hint. The Hub goes on from it when GitHub
shows it on the branch.

### Tools and dependencies

A tool cache is a directory `constellation-tools-<project>-<sum>` in the work directory. The
sum is over the files of the base branch that name tools: `mise.toml`, `mise.lock`,
`.tool-versions`, `go.mod`, `go.sum`, `package.json` and `package-lock.json`, in each
directory, and over the project's `sandbox.prepare`. When there is none for a sum, the runner
makes it, one at a time, in a sandbox that can reach every public host and has no agent and
no sign-in:

1. `mise install`
2. `go mod download` for each `go.mod`, and `npm ci --ignore-scripts` for each
   `package-lock.json`, but not below `testdata`, `vendor` and `node_modules`
3. the script `sandbox.prepare`, for example `go build ./...` to fill Go's build cache

A cache never changes after that. It gets its name only when all of it worked, and it goes
when the project has a newer one and its last task is over.

## Operational notes

- **The machine** needs bubblewrap 0.11 or newer, git (tested with 2.47), and `mise` in `/usr` for
  projects that use it. The kernel must allow user namespaces without root, also
  inside a sandbox, where Claude Code and Codex make one of their own. On Ubuntu, that takes
  `sysctl kernel.apparmor_restrict_unprivileged_userns=0`, and the profile
  `/etc/apparmor.d/bwrap-userns-restrict` must not be loaded.
  The runner tries a sandbox at its start
  and does not start when that fails.
- **Start it** with the hosts that each task may reach:

  ```
  runner -hub https://hub.example -work /var/lib/runner -sandbox -hosts proxy.golang.org,sum.golang.org,registry.npmjs.org constellation-sidecar
  ```

  The label `sandbox` is then set. Register the runner with `-isolation sandbox` too.
- **Firewall.** The proxy refuses private addresses. Commands in a sandbox have no other way
  out, but the runner itself has, so the machine should block private networks for its user.
- **A Go module that is not in the cache** cannot be downloaded: `proxy.golang.org` redirects
  to `storage.googleapis.com`, where anyone can own storage. A task that adds a dependency
  fails there, unless the owner adds the host to the project.
- **Time.** `-task-time` is the most that a task may take, from its fetch to the agent's
  answer, 2 hours by default. Reading the commits and pushing them has limits of its own.
- **Update the runners first.** One from before this design stops when it gets a project with
  a `sandbox` block. The Hub gives such a project only to a runner with the label `sandbox`.
- **A failed preparation** fails the task, with the end of what it printed. The next task tries
  it again.
- **The work directory** should be on a disk with room for the checkouts, not on a `tmpfs`.
- Tests that need a sandbox are skipped on a machine that cannot run one. With
  `SANDBOX_TESTS=required`, as in CI, they fail there.

### Limits

- The sandbox does not limit memory, CPU time or disk space.
- An agent can send what it sees to an allowed host.
- The work of a task is lost, with what it has committed, when the runner dies or loses its
  lease before the push, or when GitHub does not answer for about half an hour. The next
  attempt starts again. A runner loses its lease when the Hub is away for longer than one or
  two heartbeats ([ADR-0012](../adr/0012-end-a-task-one-heartbeat-before-its-lease.md)). So
  set `hubd serve -heartbeat` to more than a restart of the Hub takes, such as `1m`.
- A token that the runner has used stays valid for up to an hour.
- With `-sandbox`, only the scripted model runs so far: the sign-in of pi is not in the
  sandbox, and Claude Code and Codex have no adapter yet.

## References

- Rationale: [ADR-0019](../adr/0019-run-vendor-agent-programs-beside-pi-in-a-sandbox.md),
  [ADR-0020](../adr/0020-give-a-runner-github-access-for-one-lease.md)
- Contracts: [runner.schema.json](../../schema/runner.schema.json),
  [project.schema.json](../../schema/project.schema.json), [schema/README.md](../../schema/README.md)
- Beside it: [Runner and sidecar](runner-sidecar.md), [Deliveries](deliveries.md), [Hub core](hub-core.md)
- Built in: [roadmap — Phase 3](../plans/roadmap.md#phase-3--one-issue-to-a-ready-pull-request)
