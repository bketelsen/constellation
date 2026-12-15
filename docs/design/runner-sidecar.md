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
  sidecar reads them from a pipe at its start, closes it and keeps them in
  memory ([`auth.ts`](../../sidecar/src/auth.ts)). With no keys, the runner
  does not offer any, and the model kind `pi` uses pi's own sign-in, a file in
  the home directory.
- **Closed memory.** The sidecar takes keys only when the user that runs it
  cannot read its program file. Linux then makes the process not dumpable from
  its first instruction, so a command cannot read its memory, environment or
  open files, attach to it (also with `kernel.yama.ptrace_scope` at 0), or
  change its `coredump_filter`. The sidecar checks this itself, and that the
  filter is 0, before it reads the keys. Otherwise it stops with an error that
  says what to change, and the session does not start. It also stops when the
  runner is root, because a file mode does not bind root.
  See [Installing the sidecar](#installing-the-sidecar).
- **Core dumps.** The supervisor sets the core limit, soft and hard, to 1 and
  its `coredump_filter` to 0, and the sidecar and the agent's commands inherit
  both. A limit of 1 stops a dump to a file and to a program. A limit of 0
  would not stop the second. If the runner starts with a hard limit of 0, the
  limit stays 0. The filter keeps the memory out of any dump that the limit does
  not stop, so that it has little more than the registers of each thread.
  If this fails, the session does not start. A command can still lower the
  limit of a sidecar with keys to 0, because Linux only compares the users
  there. This brings no memory into a dump: the kernel dumps a closed process
  not at all when `fs.suid_dumpable` is 0, and with the filter, which the
  command cannot change, when it is 2.
- **Debugger.** SIGUSR1 makes Node.js open its debugger on a local port, where
  any program of the user can read the memory. The option `--disable-sigusr1`
  stops this from the start of the process. The executable has it built in.
  With the source or the bundle, `Config.Command` must be
  `node --disable-sigusr1 <file>`: without the option the sidecar stops before
  it reads the keys, and the session does not start.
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
- SIGUSR1 has no effect on a running sidecar: it stays pending. In the first
  milliseconds, before Node.js has blocked it, it ends the process. The session
  then ends as after a crash.
- After SIGKILL or a crash, the temporary directory `constellation-pi-*` stays.
- A command of the agent cannot write a core dump of its own programs, and
  cannot raise the limit.
- Sessions run on Linux only. Elsewhere `Start` returns an error.
- `make test-go` runs the session tests with the TypeScript source, so it
  needs `npm ci`. `make test-sidecar` builds the executable and runs the same
  tests against it. `SIDECAR_CMD` selects any other command.

## Installing the sidecar

Sessions with model keys need an executable that the runner's user can run but
not read, and a runner that is not root, also in a container. Root should own
the file and its directory:

```
install -o root -g root -m 0711 constellation-sidecar /usr/local/bin/
```

- If the runner's user owns the file, mode 0111 works too. But then a command
  can run `chmod` on it. A running sidecar stays closed, and the next one
  refuses the keys. A command can even replace the file, and the new program
  then gets the keys of later sessions.
- A user that cannot read the file cannot copy or hash it either. So do that
  first, and set the mode last, as the tests do with their copy. The build
  leaves a readable file in `sidecar/dist/`.
- `fs.suid_dumpable` must not be 1. The sidecar would refuse the keys.
- The runner's own executable must stay readable for its user. Otherwise the
  supervisor cannot set its core dump filter, and no session starts.
- **From source:** `node` needs the same. Make a copy for it, and use that in
  `Config.Command`. Sessions without keys run with any `node`.

```
cp "$(node -p process.execPath)" ~/node-closed && chmod 0111 ~/node-closed
```

## What commands can still reach

There is no sandbox: the agent's commands run as the runner's user. So run a
runner only on a dedicated host that you can throw away, or on a host that you
explicitly trust with each task and each model key. The runner has a user of
its own there, with nothing else in its home directory.

Credentials that a command can still reach:

- **Files of the user,** such as pi's sign-in file, the runner's configuration
  and SSH keys.
- **The model keys in the pipe of another session,** while its supervisor
  starts. For the first milliseconds the supervisor is an ordinary process of
  the user, and the keys are already in its pipe. A command that waits for this
  moment gets them each time. The other session then fails to start, because
  its sidecar finds the pipe empty. Once the supervisor has hidden itself, the
  pipe is out of reach, also at the sidecar.
- **The model keys of later sessions,** if the runner's user can write the
  sidecar's executable or its directory: a command can put another program
  there.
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
