# 0011 — Add runner protocol v2 for resent lease offers

- **Status:** Accepted
- **Date:** 2026-12-15

## Context

ADR-0009 makes the Hub send a still-leased `lease.offer` again when its runner
reconnects, so a connection that dropped around the offer does not hold the
task until the lease ends. That repeat is safe for a runner that remembers each
lease id on a connection. A runner built for v1 before that change does not.
When it already started the task, a second offer for the same lease makes it
reject the lease it is running, and the Hub requeues or loses the task. A task
whose result waits for acknowledgement can start again. Before version
negotiation existed, that resend ran on v1 connections too. The two programs
are updated at different times, so a Hub cannot rely on every v1 runner being
new. ADR-0008 makes the subprotocol the protocol version and
requires a new subprotocol for a breaking change, served next to the old one.

## Decision

The runner protocol has two versions, `constellation.runner.v1` and
`constellation.runner.v2`. They carry the same messages in
[schema/runner.schema.json](../../schema/runner.schema.json). A runner offers
v2 then v1. A Hub serves both and prefers v2. It sends a stored `lease.offer`
again only on a v2 connection, where the runner ignores an offer for a lease id
it already took on that connection and keeps completed lease ids until the
Hub acknowledges them. A v1 connection to the updated Hub gets no repeated
offer, so an older v1 runner continues its lease after a reconnect and never
sees a second `lease.offer`. New runners fall back to an old v1 Hub, and old
v1 runners keep working with a new Hub during a staggered rollout.

## Consequences

- The offer resend of ADR-0009 applies only after both ends speak v2.
- A v1 runner with the updated Hub does not get an offer resent after a
  dropped connection; its task waits for the runner to reconnect or for the
  lease to expire and requeue, as before.
- New runners can be deployed before Hubs: they negotiate v1 with an old Hub.
- Old v1 runners can be upgraded after Hubs: they negotiate v1 with the
  updated Hub and see no repeated offers.
- Both versions use one message schema, so no message shape changes. A later
  message change that older runners cannot read or ignore still needs v3.

## Alternatives considered

- **Resend on v1 and ignore the runner's reject:** rejected because a v1
  runner that already finished the task can start it again on a repeated
  offer, and its reject text cannot be trusted as a reason.
- **New `hello` field for capabilities:** rejected because v1 `hello` refuses
  unknown fields, so an old Hub would disconnect a new runner.
- **Stop resending offers:** rejected because a dropped connection around the
  offer would hold the task until the lease ends.

## References

- Shapes: [design: Hub core](../design/hub-core.md)
- Contracts: [schema/README.md](../../schema/README.md), [runner.schema.json](../../schema/runner.schema.json)
- Builds on: [ADR-0008](0008-connect-runners-over-a-versioned-websocket-with-fenced-leases.md), [ADR-0009](0009-harden-the-hub-against-runner-loss-and-restarts.md)
