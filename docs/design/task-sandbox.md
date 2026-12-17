# Task sandbox

Living document. Rationale: [ADR-0019](../adr/0019-run-vendor-agent-programs-beside-pi-in-a-sandbox.md),
[ADR-0020](../adr/0020-give-a-runner-github-access-for-one-lease.md),
[ADR-0029](../adr/0029-run-git-where-the-sign-in-is-not.md).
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
- **[`internal/runner/vendors`](../../internal/runner/vendors/vendors.go)** runs Claude Code
  and Codex in a sandbox, see [Runtimes](#runtimes).
- **[`GitAccess`](../../internal/runner/hubclient/gitaccess.go)** asks the Hub for a token.

### What a program sees

| Path | What | It can write |
| --- | --- | --- |
| `/work` | the checkout | yes |
| `/home/agent`, `/tmp` | empty directories of the task | yes |
| `/cache` | the project's tools and dependencies | yes, into a layer that ends with the task |
| `/usr`, a few files of `/etc` | the system | no |
| the sidecar, the agent programs, and what `-programs` names | at the same path as outside | no |
| `/run/constellation/signin` | the sign-in of Claude Code or Codex, for a task of that program | the program, yes; the agent's commands, and what git starts, can neither read nor write it |
| `/run/constellation/home` | the home of Claude Code and Codex themselves, which stays empty | no |
| `/run/constellation/config` | the runner's settings for that program, and the form of the answer | no |

There is nothing else: no other file of the machine, no process but its own, no variable of
the runner, and no name of the machine. The root directory is read-only.

### Git beside a sign-in

Claude Code and Codex run git themselves, outside the sandbox that they have for the commands of
the agent. Git runs commands that its settings name, and the agent can write settings. So in a
sandbox with a sign-in, the runner's own program is at `/usr/bin/git` and, as `git`, first in
`PATH` ([`git.go`](../../internal/runner/sandbox/git.go),
[ADR-0029](../adr/0029-run-git-where-the-sign-in-is-not.md)):

- When the folder of the sign-in has something in it, it starts the real git in one more
  bubblewrap sandbox: everything is at its place and as writable as before, but that folder is
  empty, and no process of the agent program is in sight. There is no network in it but the
  socket of the proxy. Git gets no file that the agent program has open, and a signal that asks
  it to end. What it leaves behind ends with it.
- When the folder is empty or closed, as for the commands of the agent, it becomes the real git.

So **what git runs for the agent program can still come from the checkout, but it
cannot read the sign-in**, whatever the setting is called and in whichever repository it is. An
agent can commit, branch, rebase, merge and stash, and a project can set up hooks and settings of
its own, as without all this.

A trial on 2026-12-16 with Claude Code 2.1.346, Codex 0.171.0, a made-up sign-in and a made-up
model showed both sides. Both programs turn off some settings of git, such as `core.fsmonitor`.
Before this was built, a `filter` in the home's `.gitconfig` still ran in the git of each of them
and read the sign-in, and for Codex so did one in `.git/config`. Now the same filter runs and
finds no sign-in. In the trial the settings were there before the program started. Neither
program ran git again after the agent's commands in those short sessions.

### The network

The sandbox has only a loopback interface of its own. The variables `HTTPS_PROXY` and the
like name a port there, which a small program connects to a socket of the runner. The runner:

- opens only tunnels to port 443 of the hosts in `-hosts`, in the project's
  `sandbox.hosts`, and of those that the [runtime](#runtimes) needs. `*.example.com` stands for all names below `example.com`;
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
4. **Session,** with the network of the project. Every runtime gets the form of a step's answer
   as the same JSON Schema: Claude Code and Codex with their own option, and pi as
   [a tool that it must call](runner-sidecar.md#a-result-in-a-fixed-form).
5. **Commits.** When all processes of the agent are gone, a sandbox without network writes
   the new commits to a bundle, also when the model failed or the task took too long. Outside, git reads it into `source.git`: at most 200 MiB,
   each object checked, and the newest commit must descend from the one that the task
   started from.
6. **Push.** The runner asks the Hub for access to push and checks that it still holds the
   lease. The branch must be where the task found it. When a push fails, the runner looks at
   the branch to learn whether it arrived. It gives up after three refusals. While GitHub does not
   answer, it goes on for about half an hour, because the commit is nowhere else.

7. **Gates.** See below.

A plan, a review, a step that [refines an issue](chief.md#refining-an-issue) or a [look of a steward](stewards.md#a-look) has no steps 5 to 7. What its agent commits ends with the sandbox.
The last two have no delivery. The answer of the one is either questions for the owner or a title and a text, and that of the other is ideas, lines for a notebook, and the commit that it has read. A runner that knows
these kinds says so with the labels `step:refine` and `step:look`, and an older one gets none.

### The project's gates

When the commit of a coding step is on the branch, the runner runs each command in the
project's `gates`, one after the other, with
[`gates.go`](../../internal/runner/executor/gates.go):

- Each one gets a sandbox of its own, with a new checkout of that commit. So a file that the
  coder did not commit does not help, and no gate sees what another one left.
- It has the project's tools and its network, and no sign-in of an agent program.
- It passes with the exit status 0. It fails with another one, and after its `timeout`, 30 min
  by default. The result then has the last 8000 bytes that it printed, and the hosts that the
  proxy refused.
- When the sandbox or the checkout itself does not work, the step is `failed`, with the commit:
  that says nothing about the change. Only after a required gate has failed, the commit counts as
  one that does not pass, and the gate that could not run says so.
- The tests of a project run in a sandbox here too, so one that needs what the sandbox lacks, such
  as a container, root, or a host that is not allowed, can never pass. Such a test must skip
  itself, or the gate needs another command.

The Hub decides [what a failed gate means](deliveries.md#checks-of-a-change). A task that is no
step of a delivery has no commit that anybody keeps, so no gate runs for it. The catalog
(`use`), `when: tool.after` and `maxAttempts` are not built: the Hub gives a project that has
one of them to no runner.

### What a coding step reports

| What happens | The result |
| --- | --- |
| The commit is on the branch | `done`, with the commit, the title and the text |
| The commit is on the branch, but the model failed, the time was over, the answer cannot be used, or a new file that git hides is not in it | `failed`, with the commit |
| The runner did not see how its push ended | `failed`, with the commit |
| It was cancelled while it pushed | `cancelled`, with the commit |
| The branch has moved, or the history was rewritten | `failed`, and nothing is pushed |
| No new commit, in a first round, or with a new file that git hides | `failed`, with what is not committed |
| No new commit and no such file, in a later round | `done`, with the old commit: the Hub asks the owner, or checks the commit when it has not done so yet, or when only the text has changed |
| A gate did not run to its end, because the sandbox or the runner failed | `failed`, with the commit |
| The agent asks the owner something | `done` with `blocked`, and nothing is pushed |

A commit beside `failed` or `cancelled` is only a hint. The Hub goes on from it when GitHub
shows it on the branch.

### Runtimes

The kind of the task's model says what runs in the session:

| Kind | What runs | Label of the runner | Its hosts |
| --- | --- | --- | --- |
| `claude` | Claude Code, with its sign-in | `runtime:claude` | `api.anthropic.com`, `platform.claude.com` |
| `codex` | Codex, with its sign-in | `runtime:codex` | `chatgpt.com`, `auth.openai.com` |
| `pi` | the [sidecar](runner-sidecar.md), with one API key | `provider:<name>` for each key | that of the provider, for those in `keyHosts` of [`sandboxed.go`](../../internal/runner/executor/sandboxed.go); others go into `-hosts` |
| `scripted` | the sidecar | | none |

The Hub gives a task only to a runner with its label. For Claude Code and Codex,
[`internal/runner/vendors`](../../internal/runner/vendors/vendors.go) starts the unmodified
program with the prompt on its standard input, and turns the JSON lines that it prints into
[events](../../schema/events.schema.json). The recordings in its `testdata` are from the real
programs.

- **The program's own sandbox is on.** It keeps the sign-in from the commands of the agent. What
  the program's own git starts is outside of it, see [above](#git-beside-a-sign-in).
  The adapter stops Claude Code when it says that its sandbox is off, and takes no answer
  before it has said that it is on. For
  Codex, the runner tries the same settings at its start, without a model: a command in them
  must not be able to read the sign-in. For both programs it tries the same with a command that
  git starts.
- **The program and its commands have different homes and tools.** What the program starts by
  itself, such as a shell, is outside of its own sandbox. So its `HOME` is an empty, read-only
  directory, and its `PATH` has the programs of the system only: no folder in them is one that
  the agent can write to. The commands of the agent get `/home/agent` and the project's tools,
  through `CLAUDE_ENV_FILE` with Claude Code and `shell_environment_policy` with Codex. If a
  program ignored that, its commands would lack their tools, and the sign-in would stay closed.
  `~` means `/home/agent` only in a command: the file tools of Claude Code take it for the empty
  home, so a text from the runner tells the agent to write the path.
  A trial on 2026-12-16 with Claude Code 2.1.346, Codex 0.171.0, a made-up sign-in and a made-up
  model showed that neither program runs a startup file of a shell or a tool that the agent wrote,
  and that the commands work as before.
- **The sign-in is shared** by all tasks of a program, also while they run at once, because a
  program changes it at each refresh. A command cannot read the folder, so no task can read
  what another one left there.
- **Nothing of the owner's account:** Claude Code has a list of tools that work in the
  checkout, and no other, such as one that sends a message or starts a job in the cloud. It
  has no hooks and no MCP servers. Codex ignores the settings and rules of the user and has no
  apps, plugins and web search.
- **No settings from the checkout.** A project's settings for Claude Code can name a command
  that the program runs outside its sandbox, such as `apiKeyHelper`, and an agent could write
  them for the next round. So it reads only those of the runner. The instructions of a project
  come with its settings, so a text from the runner asks the agent to read `CLAUDE.md` or
  `AGENTS.md` first. Codex reads `AGENTS.md` itself, and no `.codex/config.toml`, because the
  checkout is not a trusted project for it.
- **Commands reach** the hosts of the project only, with Claude Code. With Codex they also
  reach the hosts of the program, but without its sign-in.
- **Files in the checkout.** Claude Code's sandbox puts empty files such as `.mcp.json` there
  while a command runs. The runner adds their names to the checkout's `.git/info/exclude`, so
  that no commit has them. A directory with such a name, such as `.vscode`, is not excluded.
  The text from the runner tells the agent to add such a file with `git add --force`. When a
  new one is not in the last commit, the step fails after its push, and names the file. An
  empty file does not count, and neither does one that the project ignores itself.
- **The key for pi** goes to the sidecar as in
  [Runner and sidecar](runner-sidecar.md#installing-the-sidecar), and only the one for the
  provider of the task.
- **A limit of a plan** ends the task as `failed`, with the time until the limit is over, or
  30 min when the program does not say it. What was committed is pushed. The Hub then gives
  no task to that provider until the time is over
  ([Deliveries](deliveries.md#when-a-plan-is-used-up)).

**A question for [the chief](chief.md#the-program)** runs in such a sandbox too, with `-chief`. Claude Code then
has none of its own tools, an empty `/work`, and only its two hosts. It can get tools that read the Hub: the
sandbox then has a second socket of the runner, and the small program of [the network](#the-network) connects the agent program with it. The adapter stops an agent program
that does not say that it has exactly these tools.

### Tools and dependencies

A tool cache is a directory `constellation-tools-<project>-<sum>` in the work directory. The
sum is over the files of the base branch that name tools: `mise.toml`, `.mise.toml`, `mise.lock`,
`.tool-versions`, `go.mod`, `go.sum`, `go.work`, `go.work.sum`, `package.json` and `package-lock.json`, in each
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

- **A VM with all of this** comes from the scripts in [Deployment](deployment.md).
- **The machine** needs bubblewrap 0.11 or newer, git at `/usr/bin/git` (tested with 2.47), and `mise` in `/usr` for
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
- **The agent programs** are no part of the runner. Install fixed versions (tested with
  Claude Code 2.1.346 and Codex 0.171.0) in a directory that the runner's user cannot change,
  and name that directory with `-programs`. Codex needs a Node of its own there. Claude Code
  needs `bwrap` and `socat` in `/usr`, and must be 2.1.257 or later: the runner does not start
  with an older one, which cannot keep its sub-agents to the model of the task. Then sign in, as the runner's user, into a directory of
  its own for each program, made for this runner only, and start the runner with them:

  ```
  CLAUDE_CONFIG_DIR=/var/lib/signin/claude claude
  CODEX_HOME=/var/lib/signin/codex codex login
  runner … -sandbox -programs /opt/agents -signin /var/lib/signin -claude /opt/agents/bin/claude -codex /opt/agents/bin/codex constellation-sidecar
  ```

  The runner does not start when a sign-in is missing, when other users can read it, or when a
  program does not start in a sandbox. Their versions are in the facts that the Hub gets.
- **API keys for pi** are in `pi/auth.json` in the directory of `-signin`, which pi writes
  itself with `PI_CODING_AGENT_DIR` set to it. Only entries of the type `api_key` count. The
  runner reads the file once, at its start.
- **Firewall.** The proxy refuses private addresses. Commands in a sandbox have no other way
  out, but the runner itself has, so the machine should block private networks for its user.
- **A Go module that is not in the cache** cannot be downloaded: `proxy.golang.org` redirects
  to `storage.googleapis.com`, where anyone can own storage. A task that adds a dependency
  fails there, unless the owner adds the host to the project.
- **Time.** `-task-time` is the most that a task may take, from its fetch to the agent's
  answer, 2 hours by default. Reading the commits, pushing them and each gate have limits of
  their own.
- **A long command of Claude Code** has 10 minutes in the foreground when the agent names no time. The
  program's own default is 2 minutes. After its time most commands go on in the background, and one that begins with
  `sleep` is stopped. An agent that waits for a command in the background with a loop can leave the
  loop behind, and the program then ends only some minutes after the answer.
- **Update the runners first.** One from before this design stops when it gets a project with
  a `sandbox` block. The Hub gives such a project only to a runner with the label `sandbox`.
- **A failed preparation** fails the task, with the end of what it printed. The next task tries
  it again.
- **The work directory** should be on a disk with room for the checkouts, not on a `tmpfs`.
- Tests that need a sandbox are skipped on a machine that cannot run one, and in a sandbox. With
  `SANDBOX_TESTS=required`, as in CI, they fail there.
- The proxy tests in `internal/runner/sandbox/proxy_test.go` and the tests in `internal/runner/mcp` need a Unix socket. They are
  skipped, with the reason, where the system refuses to make one with `EPERM` or `EACCES`, as
  the sandbox of a Claude Code command does. Any other error fails them, and with
  `SANDBOX_TESTS=required` so does this one.

### Limits

- The sandbox does not limit memory, CPU time or disk space.
- An agent can send what it sees to an allowed host.
- The work of a task is lost, with what it has committed, when the runner dies or loses its
  lease before the push, or when GitHub does not answer for about half an hour. The next
  attempt starts again. A runner loses its lease when the Hub is away for longer than one or
  two heartbeats ([ADR-0012](../adr/0012-end-a-task-one-heartbeat-before-its-lease.md)). So
  set `hubd serve -heartbeat` to more than a restart of the Hub takes, such as `1m`.
- A token that the runner has used stays valid for up to an hour.
- The runner learns of a limit only from Claude Code and Codex. When a key of pi has reached
  one, the task fails like any other.
- A model server in a private network cannot be reached, because the proxy refuses its
  address.
- In the sandbox of Claude Code, a command cannot open a Unix socket. The proxy tests, those of the chief's tools and the test of
  the status for systemd skip there (see the tests above), so they do not fail a local gate; CI runs them.
  Any other test that needs a Unix socket fails there, and the agent has to leave it to CI.
  The same goes for tests that need files of another user, with every runtime.
- A home and a `PATH` without files of the agent do not help against a program that takes commands
  from another place that the agent can write, such as the checkout or `/tmp`. What an agent
  program starts there by itself has to be looked at again with each new version.
- Codex prepares its own sandbox with the environment of the commands, and a check in Codex keeps
  it from using a program of the agent for that. So the trial with a tool that the agent wrote has
  to be repeated with each new version of Codex.
- The program itself can read its sign-in, so a flaw in its own file tools would show it. That
  its commands cannot read it rests on a sandbox that Anthropic does not call a security
  boundary (ADR-0019).

## References

- Rationale: [ADR-0019](../adr/0019-run-vendor-agent-programs-beside-pi-in-a-sandbox.md),
  [ADR-0020](../adr/0020-give-a-runner-github-access-for-one-lease.md),
  [ADR-0023](../adr/0023-run-each-runner-in-a-vm-that-reaches-only-the-hub.md),
  [ADR-0029](../adr/0029-run-git-where-the-sign-in-is-not.md),
  [ADR-0034](../adr/0034-refine-an-issue-in-steps-that-read-the-code.md),
  [ADR-0037](../adr/0037-let-stewards-look-in-a-sandbox-and-only-return-ideas.md)
- Contracts: [runner.schema.json](../../schema/runner.schema.json),
  [project.schema.json](../../schema/project.schema.json), [schema/README.md](../../schema/README.md)
- Beside it: [Stewards](stewards.md), [Runner and sidecar](runner-sidecar.md), [Deliveries](deliveries.md), [Hub core](hub-core.md), [Chief](chief.md), [Deployment](deployment.md)
- Built in: [roadmap — Phase 3](../plans/roadmap.md#phase-3--one-issue-to-a-ready-pull-request)
