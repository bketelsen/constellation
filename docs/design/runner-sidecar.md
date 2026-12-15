# Runner and sidecar

Living document. Rationale: [ADR-0004](../adr/0004-ship-the-sidecar-as-a-node-single-executable.md),
[ADR-0006](../adr/0006-supervise-each-session-and-keep-credentials-out-of-it.md).
Contracts: [schema/README.md](../../schema/README.md).

## Overview

The runner starts one sidecar process per task. The sidecar runs a pi session
in the task's checkout and asks the runner before each tool call:

```
runner (Go) ── JSON-RPC on stdio ──► sidecar (TypeScript) ──► pi ──► model, tools
  Gate ◄───────── tool.before ──────────┘
  events ◄──── event, tool.after ───────┘
```

The processes are `runner ─► supervisor ─► sidecar ─► commands`. The supervisor
is the runner's executable, started once more for each session. It does not
touch the messages.

## Design

- **[`internal/runner/session`](../../internal/runner/session/session.go)** is
  the runner's side. `Start` starts the process and does the `initialize`
  handshake, `Prompt` runs one turn and `Close` shuts down. It does not talk to
  the Hub and starts no containers: the caller gives it a checkout, a `Gate`
  and an event callback.
- **[`sidecar/`](../../sidecar/src/main.ts)** is the other side. pi reads no
  settings, extensions, skills or context files of the host.
- **Gate.** The sidecar holds each tool call until the runner answers `allow`,
  `deny` or `modify`. It validates modified arguments as pi validates the
  model's. An error, an invalid verdict, invalid arguments, no answer within
  the timeout and a lost connection all block the call, and the model sees the
  reason.
- **Arguments that cannot be sent.** The model can write arguments that the
  wire does not allow, at any depth: a number that the schema package refuses,
  such as `1e300`, or a key that is not valid Unicode. Nesting has a limit of
  500 levels. Such a call fails before the gate: the tool does not run, the
  model sees the reason, `tool.finished` says `error` and the session goes on.
  `tool.started` shows each refused number as text
  ([`args.ts`](../../sidecar/src/args.ts)).
- **Events.** The sidecar sends event bodies. The runner adds `id` (a ULID that
  always sorts after the one before it), `seq` (no gaps) and `stream`
  (`task/<task id>`).
- **Wire input.** Each side validates all that it reads against `schema/`: the
  runner through `pkg/wire`, the sidecar through `ts/schema/lib/wire.ts`. The
  runner ends the session on the first invalid message, for example an event
  that already has an `id` or `seq`. The sidecar answers an invalid request
  with an error.
- **Environment.** The sidecar, and so each command of the agent, gets only the
  variables that [`environment.go`](../../internal/runner/session/environment.go)
  lists, and those that the caller adds in `Config.Env`. A credential must not
  be in `Config.Env`.
- **Model credentials.** `Config.ModelAuth` holds API keys by provider. The
  sidecar reads them from a socket at its start, closes it and keeps them in
  memory ([`auth.ts`](../../sidecar/src/auth.ts)). With no keys, the runner
  does not offer any, and the model kind `pi` uses pi's own sign-in, a file in
  the home directory.
- **Checks before the keys.** A session with keys does not start, and the error
  says what to change, unless all of this holds. The runner checks the first two
  before it starts anything, the sidecar the last one before it reads the keys.
  See [Installing the sidecar](#installing-the-sidecar).
  - `kernel.yama.ptrace_scope` is 1 or more. Otherwise another program of the
    user can copy the key socket of a supervisor that starts.
  - The runner's user cannot change the sidecar's program: the file and each
    directory above it belong to another user, and neither group nor others can
    write them. From source this holds for all files next to the script too.
  - The runner's user cannot read the program, and is not root. Linux then makes
    the process not dumpable from its first instruction, so no command can read
    its memory, environment or open files, or change its `coredump_filter`.
- **Core dumps.** The supervisor sets the core limit, soft and hard, to 1 and
  its `coredump_filter` to 0, and all that it starts inherits both. A limit of 1
  stops a dump to a file and to a program; 0 would not stop the second, but
  stays if the runner starts with it. The filter keeps the memory out of any
  other dump. A command can still lower the limit of a sidecar with keys to 0.
  That brings no memory into a dump, because the filter stays.
- **Node options.** `--disable-sigusr1` keeps Node's debugger closed, which
  SIGUSR1 would open for any program of the user. `--no-global-search-paths`
  keeps Node from loading modules from `~/.node_modules`, which a command can
  write. The executable has both built in. The sidecar stops without them.
- **End of a session.** `Close`, a cancelled context, a lost connection, an
  invalid message, a crash and SIGKILL of the sidecar all end the same way: the
  supervisor kills all that the session has left, and then the waiting calls
  return. Each supervisor sees only its own descendants, so other sessions go
  on. If the runner dies, the supervisor does the same. If processes may be
  left, the error is an `ErrLeftover`, and the task must not be tried again on
  this host before somebody has looked.
- **Scripted model.** `model.kind: "scripted"` replays steps through pi's fake
  provider. The tests use it, with no network and no credentials.

## Operational notes

- The sidecar's log goes to stderr; stdout carries only protocol messages.
- It exits when stdin closes, after `shutdown`, and on SIGTERM. Each way stops
  the commands that its tools run and removes its temporary directory. The
  runner kills a sidecar that does not exit in time.
- SIGUSR1 stays pending in a running sidecar. In its first milliseconds it ends
  the process, and the session ends as after a crash.
- After SIGKILL or a crash, the temporary directory `constellation-pi-*` stays.
- A command of the agent cannot write a core dump of its own programs, and
  cannot raise the limit.
- Sessions run on Linux only. Elsewhere `Start` returns an error.
- `make test-go` runs the session tests with the TypeScript source, so it
  needs `npm ci`. `make test-sidecar` builds the executable and runs the same
  tests against it. `SIDECAR_CMD` selects any other command.

## Installing the sidecar

Sessions with model keys need a runner that is not root, also in a container,
and an executable that its user can run, but neither read nor change:

```
sudo install -o root -g root -m 0711 constellation-sidecar /usr/local/bin/
sudo sysctl kernel.yama.ptrace_scope=1   # if it is 0, as on Debian; keep it in /etc/sysctl.d
```

- `Config.Command` is the absolute path, without links. No directory above the
  file can be writable by group or others.
- `fs.suid_dumpable` must not be 1. The sidecar would refuse the keys.
- The runner's own executable must stay readable for its user. Otherwise the
  supervisor cannot set its core dump filter, and no session starts. Root should
  own it too: a command could otherwise replace it for the next start.
- **From source is for development only.** Sessions without keys run with any
  `node`. For keys, root has to own a copy of the source, `node_modules` and
  `node`, which must also load no library that the user can change, and the
  command is `node --disable-sigusr1 --no-global-search-paths <script>`.
  `make test-keys` installs such a copy and the executable with `sudo`, and runs
  the tests with keys against both.

## What commands can still reach

There is no sandbox: the agent's commands run as the runner's user. So run a
runner only on a dedicated host that you can throw away, or on a host that you
explicitly trust with each task and each model key. The runner has a user of
its own there, with nothing else in its home directory and no `sudo`.

What a command can still reach:

- **Files of the user,** such as pi's sign-in file, the runner's configuration
  and SSH keys.
- **The protocol pipes of another session while its supervisor starts.** For the
  first milliseconds a command can open the supervisor's stdin, stdout, stop and
  report pipes through `/proc`. They carry no model keys, but the command could
  read or send messages of that session, such as verdicts of the gate.
- **The environment of other processes of the user,** for example the shell
  that started the runner. Only the runner and the supervisors hide theirs.

Processes that can still outlive a session:

- **One that another service starts** for the command, such as `systemd-run`,
  `docker`, `cron` or `at`. Nothing reports these.
- **One of another user,** for example through `sudo`: `ErrLeftover`.
- **Any,** after a command has killed the supervisor with SIGKILL:
  `ErrLeftover`.

The cleanup has no time limit: a process that the kernel cannot end, such as
one that waits for a dead disk, holds the session open.

## References

- Rationale: [ADR-0004](../adr/0004-ship-the-sidecar-as-a-node-single-executable.md), [ADR-0006](../adr/0006-supervise-each-session-and-keep-credentials-out-of-it.md)
- Contracts: [schema/README.md](../../schema/README.md), [sidecar.schema.json](../../schema/sidecar.schema.json), [events.schema.json](../../schema/events.schema.json)
