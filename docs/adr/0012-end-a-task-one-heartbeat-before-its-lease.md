# 0012 — End a task one heartbeat before its lease

- **Status:** Accepted
- **Date:** 2026-12-15

## Context

ADR-0008 fences what a runner reports to the Hub, but not what a task does
elsewhere, such as a push to git. The remote does not know leases. So a push of
the old attempt can arrive after the Hub has given the task to another runner.

The Hub keeps a lease for three heartbeats after the last one that it received.
Until now the runner ended its task three heartbeats after it sent that one,
which is the same moment, and then gave the sidecar 5 seconds to stop. During
this time the commands went on. After a machine sleep, commands go on until the
runner's timer has run and the processes are killed.

## Decision

**The margin is on the runner's side.** The runner ends a task two heartbeats
after it sent the newest message that the Hub answered. The Hub keeps the lease
for three, from when that message arrived, so at least one heartbeat is left to
end the processes: 5 seconds by default. For an offer that has less than a full
lease left, the runner takes one heartbeat from that rest. It rejects an offer
that leaves no time.

**The processes are killed at once.** When a task's context ends, because of a
lost lease, a cancellation or the stop of the runner, the session's supervisor
kills the sidecar and then all that is left, without a SIGTERM and a grace time.
The same happens when the runner dies. `git clone` runs under such a supervisor
too.

**The gate asks for the lease.** Before each tool call the gate reads the clock
and blocks the call when the runner no longer surely holds the lease. After a
machine sleep this is true before the timer has run.

The Hub, the protocol and the lease time do not change.

## Consequences

- A command of the old attempt that the runner can reach is gone before the Hub
  requeues the task, when the runner is cut off, killed or stopped.
- A task survives a lost connection for one to two heartbeats, where it was two
  to three. A Hub with slow or unstable connections needs a longer heartbeat.
- A command gets no signal to clean up when its task is cancelled, and it can
  leave a half-done change in a place outside the checkout.
- This is a time limit and not a fence at the remote. It does not cover a
  machine right after a sleep, a runner process that hangs, a wall clock that
  jumps, a process that another service started, or data that the remote has
  already received. The design docs list these limits.

## Alternatives considered

- **A longer lease on the Hub, with the runner's deadline unchanged:** it gives
  the same margin, but each task of a runner that died waits longer for its next
  attempt.
- **A wait on the Hub until the old runner confirms the end:** rejected because
  a runner that died never confirms.
- **A lease token that the git remote checks:** it would be a real fence, but
  needs a hook or a proxy at each remote. It can come later for remotes that the
  project controls.
- **A gate on `git push` alone:** rejected because a script, a Makefile or
  another program can push too, and other effects have the same problem.
- **A shorter grace time after SIGTERM:** rejected because a command can ignore
  SIGTERM, so the margin would only be smaller.

## References

- Shapes: [design: Hub core](../design/hub-core.md), [design: runner and sidecar](../design/runner-sidecar.md), [design: Task sandbox](../design/task-sandbox.md)
- Builds on: [ADR-0006](0006-supervise-each-session-and-keep-credentials-out-of-it.md), [ADR-0008](0008-connect-runners-over-a-versioned-websocket-with-fenced-leases.md), [ADR-0009](0009-harden-the-hub-against-runner-loss-and-restarts.md)
