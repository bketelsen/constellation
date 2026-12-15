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
- This is not a sandbox: commands still run as the runner's user and can read
  that user's files.

## Alternatives considered

- **A deny list of variable names:** rejected because it misses each name that
  nobody thought of.
- **The model key in the sidecar's environment, deleted at start:** rejected
  because `/proc/<pid>/environ` keeps the first value.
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
