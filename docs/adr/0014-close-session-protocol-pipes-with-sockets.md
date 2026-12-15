# 0014 — Close the session's protocol pipes with socket pairs

- **Status:** Accepted
- **Date:** 2026-12-15

## Context

ADR-0006 gave each session a supervisor between the runner and the sidecar.
The runner sends the session's stdin and stdout, asks the supervisor to stop
and receives its report through pipes. For the supervisor's first
milliseconds it is still an ordinary, dumpable process of the runner's user,
whatever `kernel.yama.ptrace_scope` is. Another command of that user can then
open those pipes through `/proc/<pid>/fd` and read or send the session's
messages, such as gate verdicts. ADR-0006 documented this limit while the
session was not yet wired into `cmd/runner`.

## Decision

The runner talks to the supervisor and the sidecar through unnamed socket
pairs for stdin, stdout, stop and report, as it already does for the model
keys. Linux does not open a socket through `/proc/<pid>/fd`; the attempt
fails with `ENXIO`. The supervisor still hides itself after it starts, which
covers its environment, memory and other files.

## Consequences

- A command of the same user can no longer open another session's protocol
  descriptors through `/proc`, not even in the supervisor's first milliseconds.
- The four descriptors are sockets rather than pipes. Reads and writes behave
  as before; a closed peer ends the stream and writing to it fails instead of
  raising `SIGPIPE`.
- The other limits of a same-user command remain, as the design doc lists:
  files of the user, other processes' environment and detached processes
  after a killed supervisor.

## Alternatives considered

- **Keep the documented limit:** rejected now that `cmd/runner` runs sessions
  and a command could read or forge verdicts of another task.
- **Mark the supervisor non-dumpable before it execs:** rejected because
  `exec` makes a process dumpable again, and the runtime's own start comes
  before any code of the supervisor.
- **Keep pipes and restrict `/proc`:** rejected because it needs a mount or
  permission change on the host, which the runner does not own.

## References

- Shapes: [design: runner and sidecar](../design/runner-sidecar.md)
- Builds on: [ADR-0004](0004-ship-the-sidecar-as-a-node-single-executable.md), [ADR-0006](0006-supervise-each-session-and-keep-credentials-out-of-it.md)
