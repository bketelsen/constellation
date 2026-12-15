# 0006 — Supervise each session and keep credentials out of it

- **Status:** Accepted
- **Date:** 2026-12-15

## Context

A runner holds its own credentials and hands model keys to sidecars. The
commands that the agent runs are children of the sidecar and run as the
runner's user. pi gives each command the sidecar's whole environment. On Linux
a process can also read the environment, and partly the memory, of other
processes of its user through `/proc`.

pi starts each command in a session of its own, and a command can start
processes that leave that one too. When their parent ends, they become children
of the init process. Nothing then ties them to the task, and they go on after a
crash or SIGKILL of the sidecar, while the Hub gives the task to another try.

A runner has several sessions at a time. It starts no containers or VMs.

## Decision

**Environment.** A session gets an allow list of the runner's variables, and
what the caller adds by name. It never inherits the runner's environment.

**Model keys.** The runner passes them to the sidecar through a pipe on an
extra file descriptor. The sidecar reads them to the end, closes the pipe
before it starts anything and keeps them in memory. They are in no environment,
argument or file. The runner marks itself as not dumpable, so that commands
cannot read its environment or memory.

**Core dumps.** Linux makes a process dumpable again when it starts a program,
so that mark does not protect the sidecar. The supervisor sets two things that
survive this, and the sidecar and all commands of the agent inherit both:

- The core limit, soft and hard, is 1, which stops dumps to a file and to a
  program. If the runner starts with a hard limit of 0, the limit stays 0, which
  stops only dumps to a file. No limit stops a dump to a socket.
- The `coredump_filter` is 0. It keeps the memory, and so the model keys, out of
  each dump that the limit does not stop.

**Debugger.** On SIGUSR1, Node.js opens a debugger on a local port, and with it
each command could read the model keys. The sidecar always runs with Node's
option `--disable-sigusr1`, which is in force before any of its code runs. It is
part of the executable. Started in another way without the option, the sidecar
refuses to run and does not read the keys.

**Processes.** Each session has a supervisor between the runner and the
sidecar: the runner's own executable, started again. It is a Linux child
subreaper, so each process of the session whose parent ends becomes its child.
When the sidecar has ended, for any reason, the supervisor kills its children
until the kernel says that it has none. Only then does it report the end to the
runner, and only then does the session end. If the runner cannot know that all
processes are gone, the session ends with a special error.

A session needs Linux. On another system it does not start.

## Consequences

- A command that needs another variable, such as a proxy, does not find it
  until the runner's caller passes it on.
- A retry never meets processes of the try before it, with the exceptions that
  the design doc lists.
- Each session has one more small process.
- The runner writes no core dumps, and only root can attach a debugger to it.
- A crash in a session leaves no core dump with memory in it, also not of the
  programs that the agent builds and runs. With an inherited hard limit of 0 and
  a collector behind a pipe, or with one behind a socket, a small dump remains.
- The filter does not cover the registers of each thread, which such a dump has.
  A crash while a key is copied or encrypted could leave a part of it there.
- The filter does not bind a collector that runs as root and reads the crashed
  process through `/proc` itself.
- Nobody can attach Node's debugger to a running sidecar with SIGUSR1. The
  signal has no effect on it.
- This is not a sandbox: commands still run as the runner's user and can read
  that user's files. They can also attack the sidecar, as the design doc says.
  So a runner belongs on a dedicated disposable host or on an explicitly
  trusted one.

## Alternatives considered

- **A deny list of variable names:** rejected because it misses each name that
  nobody thought of.
- **The model key in the sidecar's environment, deleted at start:** rejected
  because `/proc/<pid>/environ` keeps the first value.
- **A core limit of 0:** rejected because Linux ignores it when the host gives
  core dumps to a program, as systemd-coredump and apport do.
- **`NODE_OPTIONS` for the debugger option:** rejected because each Node program
  that the agent runs would get it too.
- **A signal handler or an ignored signal for SIGUSR1:** rejected because Node
  resets ignored signals when it starts, and a handler comes only with the
  sidecar's own code.
- **Killing process groups:** rejected because each command has its own, and a
  process can leave it.
- **The runner itself as the subreaper:** rejected because it could not tell
  which session an orphan belongs to.
- **cgroups:** rejected because the runner would need a delegated cgroup, which
  not every host gives.
- **PID namespaces:** rejected because they need root or user namespaces, which
  several distributions restrict.

## References

- Shapes: [design: runner and sidecar](../design/runner-sidecar.md)
- Builds on: [ADR-0001](0001-record-architecture-decisions.md), [ADR-0004](0004-ship-the-sidecar-as-a-node-single-executable.md)
