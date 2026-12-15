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
A runner has several sessions at a time.

## Decision

**Environment.** A session gets an allow list of the runner's variables, and
what the caller adds by name. It never inherits the runner's environment. With
model keys, the caller can only change variables of that list. With any other
one the session does not start, because some load code into the sidecar before it
reads the keys (`NODE_OPTIONS`, `LD_PRELOAD`) or send its requests elsewhere.

**Model keys.** The runner passes them to the sidecar through a socket on an
extra file descriptor. The sidecar reads them to the end, closes the socket
before it starts anything and keeps them in memory. They are in no environment,
argument or file. The runner marks itself as not dumpable, so that commands
cannot read its environment or memory.

**Checks before the handover.** The runner hands keys over only when no other
program of its user can take them, and otherwise starts nothing:

- `kernel.yama.ptrace_scope` is 1 or more. With 0, or without Yama, a program
  can trace a new supervisor and copy its socket.
- The sidecar's executable and each directory above it belong to another user
  and are not writable by group or others. An owner can change any mode, so a
  read-only file of the runner's user is not enough. The sidecar from source is
  for development, and gets keys only when this holds for all its files.

**Closed memory.** Linux makes a process dumpable again when it starts a
program, unless its user may not read that program. So the sidecar's executable
has a mode that the runner's user can execute but not read. A command then
cannot read the sidecar's memory, environment or files, attach to it or change
its `coredump_filter`. The sidecar checks this before it reads the keys: its
files in `/proc` belong to root, not to its own user, and its filter is 0. If
not, it refuses the keys, and the session does not start.

**Core dumps.** The supervisor sets two things that the sidecar and all commands
of the agent inherit. The core limit, soft and hard, is 1, which stops dumps to
a file and to a program. An inherited hard limit of 0 stays, and stops only
dumps to a file. The `coredump_filter` is 0, which keeps the memory, and so the
model keys, out of each dump that the limit does not stop.

**Node options.** On SIGUSR1, Node.js opens a debugger on a local port, through
which each command could read the model keys. Node also loads modules from
`~/.node_modules`, which each command can write. The sidecar always runs with
`--disable-sigusr1` and `--no-global-search-paths`, which are in force before any
of its code runs. They are part of the executable. Started in another way
without them, the sidecar refuses to run.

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
  until the runner's caller passes it on. In a session with model keys that
  needs a change of the list.
- A retry never meets processes of the try before it, with the exceptions that
  the design doc lists.
- The runner writes no core dumps, and only root can attach a debugger to it.
- A crash in a session leaves no core dump with memory in it, also not of the
  programs that the agent builds and runs. With an inherited hard limit of 0 and
  a collector behind a pipe, or with one behind a socket, a small dump remains.
- Root has to install the executable on each host, and its user cannot copy or
  hash it there. A host with `ptrace_scope` 0 needs that setting changed.
- A runner with model keys cannot run as root, also not in a container.
- The filter does not cover the registers of each thread, which could hold a
  part of a key, or a collector that reads the process itself as root.
- This is not a sandbox: commands still run as the runner's user and can read
  that user's files and, for milliseconds, the protocol pipes of a new session.
  So a runner belongs on a disposable or an explicitly trusted host.

## Alternatives considered

- **The model key in the sidecar's environment, deleted at start:** rejected
  because `/proc/<pid>/environ` keeps the first value.
- **A core limit of 0:** rejected because Linux ignores it when the host gives
  core dumps to a program, as systemd-coredump and apport do.
- **A pipe for the model keys:** rejected because a command can open a pipe of
  the supervisor through `/proc/<pid>/fd` before the supervisor has hidden
  itself. Linux opens no socket there.
- **`prctl(PR_SET_DUMPABLE, 0)` in the sidecar:** rejected because Node has no
  call for it, and the sidecar would be open until the call.
- **Another user for the sidecar or the commands:** rejected because the runner
  would need root or a setuid helper to start it.
- **`NODE_OPTIONS` for the Node options:** rejected because each Node program
  that the agent runs would get it too.
- **The runner itself as the subreaper:** rejected because it could not tell
  which session an orphan belongs to.
- **cgroups or PID namespaces:** rejected because they need a delegated cgroup,
  root or user namespaces, which not every host gives.

## References

- Shapes: [design: runner and sidecar](../design/runner-sidecar.md)
- Builds on: [ADR-0001](0001-record-architecture-decisions.md), [ADR-0004](0004-ship-the-sidecar-as-a-node-single-executable.md)
