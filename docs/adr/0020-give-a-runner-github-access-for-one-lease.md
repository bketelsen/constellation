# 0020 — Give a runner GitHub access for one lease, over HTTP

- **Status:** Accepted
- **Date:** 2026-12-15

## Context

- [ADR-0018](0018-deliver-changes-through-a-state-machine-in-the-hub.md) lets the runner push
  an agent's commits with a token that the Hub gives it for this push. It does not say how
  the token travels, or what the runner may do with a branch that has moved.
- A runner talks to the Hub over a WebSocket with a versioned protocol
  ([ADR-0008](0008-connect-runners-over-a-versioned-websocket-with-fenced-leases.md)). It has
  messages with no answer of their own, and one request, `tool.call`, which is for agents.
- What a task needs is in its `TaskSpec`, which the Hub keeps in its database.
- GitHub's token for an App's installation can be limited to a repository and to
  permissions, not to a branch. It ends after an hour. A coding task can take longer.
- A lease can be lost and its task given to another runner while the first one works.

## Decision

- **An HTTP request beside the WebSocket:** `POST /v1/runner/git-access`, with the runner's
  token. It names the lease and says whether the runner wants to push.
- **The Hub answers only for a step of a delivery** whose lease this runner holds at that
  moment and that nobody has cancelled. Access to push is only for a `code` step.
- **Each answer has a new token** for the one repository of the task: to read its contents,
  or to write its contents and workflow files. The Hub stores it nowhere. The answer also
  has the address to use, and the name and address of the App's account, for the commits.
- **The runner asks right before it uses the token,** so a coding task asks twice. It keeps
  the token in the memory of its own processes: not in a file, not on a command line, not
  in a URL and not in a sandbox.
- **The runner pushes one commit to the branch of the step, and only forwards.** The new
  commit must have the commit that the task started from as an ancestor, and the branch must
  still be at that commit, or not be there when the task started without one. Otherwise
  nothing is pushed.

## Consequences

- A runner that lost its lease gets no new access. A token that it already has still works
  for up to an hour: the end of its processes before the lease ends stays the protection
  ([ADR-0012](0012-end-a-task-one-heartbeat-before-its-lease.md)).
- The token reaches every branch of the repository. The limit to one branch is the runner's
  code, so a runner is trusted with the repositories that its registration allows.
- The protocol of the WebSocket does not change, and no token gets into the database or the
  event log.
- The Hub has to answer while a runner starts and ends a task. The runner asks again for a
  while when it does not.

## Alternatives considered

- **The token in the lease offer:** it would be in the task's stored spec, or be added on the
  way. It would also be too old for the push of a long task.
- **New messages on the WebSocket:** they need a third version of the protocol, and a way to
  match an answer with its question, which HTTP has.
- **The runner sends the commits to the Hub, which pushes:** no token leaves the Hub, but
  the Hub then reads what an agent made, with git, beside the App's key.
- **An own sign-in at GitHub for each runner:** it lasts for months and has to be set up and
  renewed by hand.

## References

- Shapes: [Task sandbox](../design/task-sandbox.md), [Hub core](../design/hub-core.md),
  [Deliveries](../design/deliveries.md), [schema/README.md](../../schema/README.md)
- Builds on: [ADR-0008](0008-connect-runners-over-a-versioned-websocket-with-fenced-leases.md),
  [ADR-0012](0012-end-a-task-one-heartbeat-before-its-lease.md),
  [ADR-0018](0018-deliver-changes-through-a-state-machine-in-the-hub.md),
  [ADR-0019](0019-run-vendor-agent-programs-beside-pi-in-a-sandbox.md)
