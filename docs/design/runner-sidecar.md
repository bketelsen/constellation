# Runner and sidecar

Living document. Rationale: [ADR-0004](../adr/0004-ship-the-sidecar-as-a-node-single-executable.md),
[ADR-0006](../adr/0006-supervise-each-session-and-keep-credentials-out-of-it.md),
[ADR-0012](../adr/0012-end-a-task-one-heartbeat-before-its-lease.md),
[ADR-0013](../adr/0013-stamp-events-only-in-the-hub-client.md),
[ADR-0014](../adr/0014-lock-the-session-core-limit-with-seccomp.md),
[ADR-0015](../adr/0015-close-session-protocol-pipes-with-sockets.md).
Contracts: [schema/README.md](../../schema/README.md).

## Overview

The runner program leases tasks from the [Hub](hub-core.md). With `-sandbox` it runs them
as [Task sandbox](task-sandbox.md) says. This document is about the session, which is the
same, and about a task without a sandbox.

For each task the runner
makes a fresh checkout of the project's branch, runs the prompt in a session
there, sends the events to the Hub and removes the checkout. A session is one
sidecar process. The sidecar runs pi and asks the runner before each tool call:

```
runner (Go) ── JSON-RPC on stdio ──► sidecar (TypeScript) ──► pi ──► model, tools
  Gate ◄───────── tool.before ──────────┘
  events ◄──── event, tool.after ───────┘
```

The processes are `runner ─► supervisor ─► sidecar ─► commands`. The supervisor
is the runner's executable, started once more for each session. It does not
touch the messages. The runner's stdin, stdout, stop and report descriptors for
a session are socket pairs, which `/proc` does not open (ADR-0015).

## Design

- **[`cmd/runner`](../../cmd/runner/main.go)** reads the flags and the token,
  tells the Hub what the machine has, and connects the two parts below.
- **[`internal/runner/executor`](../../internal/runner/executor/executor.go)**
  runs one task: checkout, session, result, cleanup. The Hub client
  ([Hub core](hub-core.md)) calls it.
- **[`internal/runner/session`](../../internal/runner/session/session.go)** is
  the runner's side. `Start` starts the process and does the `initialize`
  handshake within `Config.StartTimeout` (30 seconds by default), including the
  write to the sidecar; a sidecar that does not take the request and answer in
  time is stopped and the error says so, with `ErrLeftover` when cleanup cannot
  prove that all its processes are gone. `Prompt` runs one turn and `Close`
  shuts down. It does not talk to the Hub and starts no
  containers: the executor gives it a checkout, a `Gate` and an event callback.
  `Run` runs one other program, `git clone`, with the same supervisor.
- **[`sidecar/`](../../sidecar/src/main.ts)** is the other side. pi reads no
  settings, extensions, skills or context files of the host, and takes no part of its system
  prompt from the checkout.
- **Gate.** The sidecar holds each tool call until the runner answers `allow`,
  `deny` or `modify`. It validates modified arguments as pi validates the
  model's. An error, an invalid verdict, invalid arguments, no answer within
  the timeout and a lost connection all block the call, and the model sees the
  reason. The runner program's gate allows each call as long as the runner surely
  holds the task's lease. It checks nothing else: a project's hooks and its
  gates with `when: tool.after` do not exist yet, and the Hub gives no project that
  has some to a runner. Its other gates are
  [commands after a coding step](task-sandbox.md#the-projects-gates).
- **A result in a fixed form** is the arguments of one tool call, see
  [below](#a-result-in-a-fixed-form).
- **Arguments that cannot be sent.** The model can write arguments that the
  wire does not allow, at any depth: a number that the schema package refuses,
  such as `1e300`, or a key that is not valid Unicode. Nesting has a limit of
  500 levels. Such a call fails before the gate: the tool does not run, the
  model sees the reason, `tool.finished` says `error` and the session goes on.
  `tool.started` shows each refused number as text
  ([`args.ts`](../../sidecar/src/args.ts)).
- **Events.** The sidecar sends event bodies, and the session hands them on.
  The sidecar may emit only the types in
  [`SidecarMayEmit`](../../internal/runner/session/events.go): `turn.started`,
  `turn.finished`, `text.delta`, `thinking.delta`, `message.completed`,
  `tool.started`, `tool.output` and `tool.finished`. The session ends on any
  other type, also one that the schema gets later. Only the Hub client adds
  `id`, `seq` and `stream` (ADR-0013). Usage counts and durations from pi are
  clamped to non-negative safe integers up to `2^53-1`, and a turn's sums
  saturate there, so an absurd provider value such as `1e300` does not end the
  session. Costs are clamped to the same finite upper bound that the wire reader
  accepts. When the session does not take an event, because its buffer is full,
  the type is not allowed or the lease is lost, the session ends.
- **Wire input.** Each side validates all that it reads against `schema/`: the
  runner through `pkg/wire`, the sidecar through `ts/schema/lib/wire.ts`. The
  runner ends the session on the first invalid message, for example an event
  that already has an `id` or `seq`. The sidecar answers an invalid request
  with an error.
- **Environment.** The sidecar, and so each command of the agent, gets only the
  variables that [`environment.go`](../../internal/runner/session/environment.go)
  lists, and those that the caller adds in `Config.Env`. A credential must not
  be in `Config.Env`. In a session with model keys, `Config.Env` can only change
  the listed variables: with any other name, such as `NODE_OPTIONS`,
  `LD_PRELOAD` or `HTTPS_PROXY`, the session does not start.
- **Model credentials.** `Config.ModelAuth` holds API keys by provider. The
  sidecar reads them from a socket at its start, closes it and keeps them in
  memory ([`auth.ts`](../../sidecar/src/auth.ts)). With no keys, the runner
  does not offer any, and the model kind `pi` uses pi's own sign-in, a file in
  the home directory.
- **Checks before the keys.** A session with keys does not start, and the error
  says what to change, unless no other program of the user can take them.
  Conditions: ADR-0006 and [Installing the sidecar](#installing-the-sidecar).
- **Core dumps and Node options.** The supervisor sets the core limit and the
  `coredump_filter` for all that it starts, installs a seccomp filter that
  refuses `prlimit` changes to another process's limits, and the sidecar stops
  without its two Node options (ADR-0006, ADR-0014). A command can lower its own
  core limit but not the sidecar's, and it cannot change the sidecar's
  `coredump_filter` while the sidecar is not dumpable, because those `/proc`
  files belong to root. That keeps memory, and the model keys, out of a dump.
- **End of a session.** `Close`, a cancelled context, a lost connection, an
  invalid message, an event that was not taken, a crash and SIGKILL of the sidecar
  all end the same way: the supervisor kills all that the session has left, and
  then the waiting calls return. `Close` gives the sidecar 5 seconds to exit by
  itself. A cancelled context gives no time: the processes get SIGKILL (ADR-0012). Each supervisor sees only its own descendants, so other sessions go
  on. If the runner dies, the supervisor does the same. If the supervisor dies
  without its report, the runner kills the process group that it led before
  reaping the supervisor, so its pid cannot belong to another group, and stops
  reading its stdout rather than let a surviving descendant hold it open. If
  processes may still be left, the error is `ErrLeftover`, and the task must not
  be tried again on this host before somebody has looked.
- **Scripted model.** `model.kind: "scripted"` replays steps through pi's fake
  provider. The tests use it, with no network and no credentials.

### A result in a fixed form

pi has no option for the form of an answer. With `Config.ResultSchema`, a JSON Schema, the
sidecar makes one ([`result.ts`](../../sidecar/src/result.ts)), and only then:

- **A tool,** `submit_result`, has the schema as its parameters. The sidecar checks the arguments
  as the model wrote them, and a wrong shape goes back to the model as an error. Unlike for pi's
  other tools, nothing is converted first: `"5"` is no number, and `false` is no text. A valid call ends the session, unless the model called another tool
  in the same message. Then the model goes on, and its last call counts: when that one is refused,
  there is no result.
- **The gate** gets the call like every other one. For a step of a delivery, the runner refuses a
  result that has the right shape but lacks what its kind needs, such as a review that asks for
  changes and names none. The model sees the reason.
- **A hook** asks the model again when it ends its turn without a valid call. A result in text
  never counts: `Prompt` returns the arguments of the call, or fails.
- **A limit:** after 5 reminders in a prompt, the prompt fails and says what was wrong last. A
  message whose last call of the tool is refused uses one, and so does a turn that ends without the
  call. Other tool calls use none, also beside a valid call: only the time limit of the task ends a
  model that goes on with them. A model that fails, for example because
  its provider does not answer, is not asked again.

The steps of a delivery use it with the same schema that Claude Code and Codex get
([Task sandbox](task-sandbox.md#a-task)).

**To try a real model,** run this with bubblewrap on the machine. It builds the sidecar, asks the
model for 20 reviews of a small change, each in a sandbox, and says how many of them gave a valid
result and how many calls were refused. It fails unless all did. It costs money, and no other
target runs it. `KEYS` is pi's `auth.json` with an entry of the type `api_key` for the provider:

```
make test-pi-result MODEL=<provider>/<model> KEYS=<file>
```

### A task

1. **Directory.** The task gets a directory `constellation-task-*` in the
   runner's work directory, with `repo` for the checkout and `tmp` as the
   `TMPDIR` of git, the sidecar and the commands.
2. **Clone.** `git clone --branch` of the project's `repo` and `branch`. The URL
   must be like `https://host/path`, `ssh://user@host/path`, `user@host:path` or
   `file:///path`. A password, a user name in an `https` URL, a query and any
   other transport are refused, because git would write them to the checkout or
   run a command for them ([`clone.go`](../../internal/runner/executor/clone.go)).
   git uses the sign-in of the runner's user, such as a credential helper or an
   SSH key without a passphrase, and asks for no password. `SSH_AUTH_SOCK` is not
   passed on. The host keys must be known: in a runner that was started in a
   terminal, ssh asks there about an unknown one, and the task waits.
3. **Session.** One prompt. The agent's last answer is the result's summary.
4. **Cleanup.** The directory is removed, however the task ended. What the agent
   did not push is gone.

| What happens | The task |
| --- | --- |
| The clone fails, the sidecar crashes or an event is not taken | `failed` with the reason; the Hub does not try it again |
| Processes may be left (`ErrLeftover`) | `failed` with that text; look at the host |
| The Hub cancels it | its processes are killed, then `cancelled` |
| The lease is lost | its processes are killed and nothing more is reported; the Hub requeues it |
| The runner gets SIGTERM or SIGINT | the same, and the runner exits with 0; the Hub requeues it when the lease ends |
| The runner is killed | the supervisor kills the session; the next runner in this work directory removes the task's directory |

A task has one time limit for all of this, `-task-time`, 2 hours by default. After it, the
task is `failed`.

### After a lost lease

A task whose lease is lost can run on another runner soon. So this runner kills
the task's processes one heartbeat before the Hub can give the task away
(ADR-0012). Three tests prove this, none of them by how long something takes:

- **The margin:** on a fake clock, the runner ends a task exactly one heartbeat
  before the earliest moment at which the Hub can end its lease
  ([`fence_test.go`](../../internal/runner/hubclient/fence_test.go)).
- **The kill:** neither the sidecar nor a command gets a SIGTERM first
  ([`supervisor_linux_test.go`](../../internal/runner/session/supervisor_linux_test.go)).
- **The result:** real programs run `git push` in two endless loops, and the
  connection is cut. The Hub's clock stands still until the processes are gone.
  Then the lease ends, another runner gets the task, and nothing new has arrived
  ([`process_linux_test.go`](../../cmd/runner/process_linux_test.go)).

This does not cover:

- **The moment after a machine sleep.** When the lease ended during the sleep, a
  command that was already running goes on until the runner's timer has run and
  the kill has arrived. The gate blocks new tool calls in this moment.
- **A push that the remote has already received.** The server can still finish
  it after its client was killed. The margin covers this only when the server
  needs less than the rest of the margin.
- **A process that the session cannot end,** see
  [What commands can still reach](#what-commands-can-still-reach).
- **A runner process that hangs or was stopped with SIGSTOP** while its session
  goes on. A command of the agent can do that to it.
- **A clock that jumps.** When the wall clock of the runner is set back, or that
  of the Hub is set forward, by more than the margin, the runner is late.
- **A host that needs longer than one heartbeat to kill the processes,** for
  example because of a dead disk or too much load.

## Operational notes

- Start the runner with the token from `hubd token runner`:

  ```
  CONSTELLATION_RUNNER_TOKEN=... runner -hub https://hub.example -work /var/lib/runner constellation-sidecar
  ```

  `-slots` is how many tasks it takes at once, 1 by default. `-labels A,B` adds
  labels to `os:`, `arch:` and `tool:`, which the runner finds itself.
- **The token.** The runner hides its environment before it does anything else,
  and no session gets the variable. But the token must not be in a file that the
  runner's user can read, on a command line, or in the environment of another
  process of that user, such as a shell. With systemd, use an `EnvironmentFile`
  that only root can read. For the first milliseconds of the runner, until it has
  hidden itself, a program of its user that waits for this can read the token. So
  a process that outlived a task must be gone before the runner starts again.
- One runner uses a work directory at a time; a second one does not start. At its
  start, the runner removes each `constellation-task-*` there.
- The runner program passes model keys only with `-sandbox`
  ([Task sandbox](task-sandbox.md#runtimes)). Without it, only the scripted model and pi's own
  sign-in work through the Hub.
- The sidecar's log goes to stderr; stdout carries only protocol messages.
- It exits when stdin closes, after `shutdown`, and on SIGTERM. Each way stops
  the commands that its tools run and removes its temporary directory. The
  runner uses the first two, and kills a sidecar that does not exit within 5 s. What it
  answered before that still counts.
- SIGUSR1 stays pending in a running sidecar. In its first milliseconds it ends
  the process, and the session ends as after a crash.
- The sidecar names its temporary directory `constellation-pi-<pid>-*` in
  `TMPDIR` and removes it on an orderly exit. After SIGKILL or a crash, the next
  sidecar start in the same `TMPDIR` removes directories whose sidecar process
  is gone; the runner program also removes them with the task.
- `make test-go` runs the session tests with the TypeScript source, so it
  needs `npm ci`. `make test-sidecar` builds the executable and runs the same
  tests against it. `SIDECAR_CMD` selects any other command.

## Installing the sidecar

**Platforms.** The executable is built and tested for Linux with glibc, on x64 and arm64.
macOS, Windows and Linux with musl, such as Alpine, are not supported (ADR-0004): `make sidecar`
stops on macOS and Windows, and nothing tests it on musl. The runner program needs Linux too, for
the supervisor and the sandbox.

**Files beside it.** The executable needs none. pi's image library, a WebAssembly file, is in
the bundle, so that nothing is read from the checkout. The WebAssembly file of pi's code mode is
not in it, and code mode stays off.

Sessions with model keys need a runner that is not root, also in a container,
and an executable that its user can run, but neither read nor change:

```
sudo install -o root -g root -m 0711 constellation-sidecar /usr/local/bin/
sudo sysctl kernel.yama.ptrace_scope=1   # if it is 0, as on Debian; keep it in /etc/sysctl.d
```

- `Config.Command` is the absolute path, without links. No directory above the
  file can be writable by group or others. In a sandbox of its own (`Config.Boxed`) the
  session checks neither this nor `ptrace_scope`: a command there cannot change the file, and
  the sidecar itself still refuses the keys when its memory is open.
- `fs.suid_dumpable` must not be 1. The sidecar would refuse the keys.
- The runner's own executable must stay readable for its user. Otherwise the
  supervisor cannot set its core dump filter, and no session starts. Root should
  own it too: a command could otherwise replace it for the next start.
- **From source is for development only.** Sessions without keys run with any
  `node`. For keys, root has to own a copy of the source, `node_modules` and
  `node`, which must also load no library that the user can change, and the
  command is `node --disable-sigusr1 --no-global-search-paths <script>`.
  `make test-keys` installs both with `sudo` and runs the tests with keys.

## What commands can still reach

This is about a runner without `-sandbox`: the agent's commands run as the runner's user. So run a
runner only on a dedicated host that you can throw away, or on a host that you
explicitly trust with each task and each model key. The runner has a user of
its own there, with nothing else in its home directory and no `sudo`.

What a command can still reach:

- **Files of the user,** such as pi's sign-in file, git's sign-in, SSH keys and
  the checkouts of other tasks.
- **The session's own messages.** A command of a session is started by its
  sidecar and can see what its own session does; it cannot open another
  session's protocol socket pairs through `/proc` (ADR-0015).
- **The environment of other processes of the user,** for example the shell
  that started the runner. Only the runner and the supervisors hide theirs.

Processes that can still outlive a session:

- **One that another service starts** for the command, such as `systemd-run`,
  `docker`, `cron` or `at`. Nothing reports these.
- **One of another user,** for example through `sudo`: `ErrLeftover`.
- **Any detached process,** after a command has killed the supervisor with
  SIGKILL: `ErrLeftover`. The runner kills the supervisor's process group, but a
  process that left it, such as one that called `setsid`, remains.

The cleanup has no time limit: a process that the kernel cannot end, such as
one that waits for a dead disk, holds the session open.

## References

- Rationale: [ADR-0004](../adr/0004-ship-the-sidecar-as-a-node-single-executable.md), [ADR-0006](../adr/0006-supervise-each-session-and-keep-credentials-out-of-it.md), [ADR-0012](../adr/0012-end-a-task-one-heartbeat-before-its-lease.md), [ADR-0013](../adr/0013-stamp-events-only-in-the-hub-client.md), [ADR-0014](../adr/0014-lock-the-session-core-limit-with-seccomp.md), [ADR-0015](../adr/0015-close-session-protocol-pipes-with-sockets.md)
- Contracts: [schema/README.md](../../schema/README.md), [sidecar.schema.json](../../schema/sidecar.schema.json), [events.schema.json](../../schema/events.schema.json)
- Built in: [roadmap — Phase 1](../plans/roadmap.md#phase-1--hub-one-runner-one-agent)
- Beside it: [Task sandbox](task-sandbox.md)
- Other runtimes: [ADR-0019](../adr/0019-run-vendor-agent-programs-beside-pi-in-a-sandbox.md), in [Task sandbox](task-sandbox.md#runtimes)
