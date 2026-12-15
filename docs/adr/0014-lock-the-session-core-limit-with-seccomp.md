# 0014 — Lock the session core limit with a seccomp filter

- **Status:** Accepted
- **Date:** 2026-12-15

## Context

ADR-0006 sets the core limit, soft and hard, to 1 and `coredump_filter` to 0
before the supervisor starts the sidecar. With model keys the sidecar's program
is unreadable to its user, so its `/proc` files belong to root and a command
cannot change its filter or attach to it.

Linux still lets a process of the same user lower another process's time or
size limits through `prlimit(2)`. A command of the agent could lower the
sidecar's core limit from 1 to 0. On a host that gives core dumps to a pipe
collector, a limit of 0 does not stop the dump, where a limit of 1 does. The
filter keeps memory out, but the dump still contains registers and headers.

## Decision

Before it starts the sidecar, the supervisor installs a seccomp filter with
`PR_SET_NO_NEW_PRIVS`. The sidecar and every command inherit it. The filter
refuses `prlimit64` with `EPERM` when it would change another process's limits:
the process id is not 0 and the new-limit pointer is not NULL. Calls for the
caller itself and read-only queries of another process's limits pass. The
filter covers the native architecture and the 32-bit compatibility syscall
numbers of its architecture family.

The sidecar's `coredump_filter` needs no filter: while the sidecar is not
dumpable, its `/proc` files belong to root, and the sidecar checks that before
it reads the model keys. If the seccomp filter cannot be installed, the session
does not start.

## Consequences

- A command cannot lower the sidecar's or another process's core limit, and it
  cannot change the sidecar's `coredump_filter` while the sidecar is not
  dumpable. A command can still lower its own core limit and read any limits.
- Every process of the session has `no_new_privs` and the filter. A command of
  the agent cannot gain privileges through a setuid program or file capability.
  Commands already run as the runner's user, which has no `sudo` (ADR-0006).
- A command that calls `prlimit` on another process, even to raise a limit that
  its user could raise, gets `EPERM`.
- The filter is part of the Linux supervisor. A session on a Linux architecture
  without a rule set does not start.

## Alternatives considered

- **Start with a hard limit of 0:** rejected because a limit of 0 still lets a
  dump reach a pipe collector, and ADR-0006 uses 1 so no dump is made.
- **Have the supervisor restore the limit:** rejected because it races with a
  command that lowers the limit and crashes the sidecar straight away.
- **Run the sidecar as another user:** rejected in ADR-0006 because it needs
  root or a setuid helper.
- **Call `prctl(PR_SET_DUMPABLE, 0)` in the sidecar:** rejected in ADR-0006
  because Node has no call for it and the sidecar would be open until it ran.
- **Deny every `prlimit64`:** rejected because a program must still read its own
  limits and may lower its own core limit.

## References

- Shapes: [design: runner and sidecar](../design/runner-sidecar.md)
- Builds on: [ADR-0006](0006-supervise-each-session-and-keep-credentials-out-of-it.md)
