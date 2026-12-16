# 0021 — Serve the Hub on a tailnet address of its own

- **Status:** Accepted
- **Date:** 2026-12-16

## Context

- The Hub listens on loopback without TLS. Phase 4 of the
  [roadmap](../plans/roadmap.md#phase-4--what-needs-me) needs it on the owner's phone, and
  runners on other machines need it too. A runner refuses plain HTTP to another machine.
- Core's
  [ADR-0085](https://github.com/frostyard/core/blob/main/docs/adr/0085-build-new-first-party-apps-on-hearth-with-lodge-as-their-hub.md)
  builds new first-party apps on hearth, with lodge as their hub. lodge is then the only
  process on the network.
- Constellation has contracts of its own: JSON Schema, a WebSocket for runners, and an event
  stream with cursors ([ADR-0008](0008-connect-runners-over-a-versioned-websocket-with-fenced-leases.md),
  [ADR-0010](0010-serve-a-state-snapshot-beside-the-event-stream.md)). It also works on the
  repositories of lodge and hearth, so it has to run while one of them is broken.
- The owner decided on 2026-12-15 that the web app gets an address of its own.
- lodge joins the tailnet itself with the Go library `tsnet`
  ([lodge ADR-0004](https://github.com/frostyard/lodge/blob/main/docs/adr/0004-lodge-stays-on-the-tailnet-and-joins-it-itself.md)).
  Both programs are pure Go.

## Decision

- **Constellation is an exception to core's ADR-0085.** It is not built on hearth and does
  not run behind lodge.
- **The Hub joins the tailnet itself,** as one node with `tsnet`, named `constellation` unless
  the owner names it otherwise. The web app, the CLI and the runners use that one address. One
  package imports `tailscale.com`, and no other.
- **The tailnet only.** The Hub never calls Funnel. With the tailnet setting it listens on the
  node's port 443 and on loopback, and refuses to start when `-listen` names another address.
- **TLS comes from the node,** with the certificate that Tailscale gets for its name. The Hub
  serves HTTP/1.1 there.
- **The node has a tag** and belongs to no user, so its key does not expire. The owner makes a
  tagged key for the first start. The node's state is in the Hub's directory, for its user only.
- **No logs go to Tailscale.** Log upload is off before the node starts, and a test shows it.
- **The address is optional.** Without the setting, the Hub works as before: `-listen` takes
  any address, without TLS.

## Consequences

- The web app, the CLI and a runner need no proxy, no certificate of their own and no open port.
- The Hub's machine needs no change of its own Tailscale setup, and the address stays when the
  Hub moves to another machine with its directory.
- `tailscale.com` brings many Go modules into the Hub. They need updates, and the program
  grows.
- The name of the node is in the public logs of certificates, so it must not say anything
  private.
- A restart of the Hub takes the address away for some seconds. Clients already reconnect.
- The Hub does not appear in lodge, and other Frostyard apps cannot use it through lodge.
- The tailnet needs MagicDNS and HTTPS certificates turned on, and a tag for the node.
- The tailnet's policy has to let the owner's devices and the runners reach the tag, and
  nobody else.

## Alternatives considered

- **Behind lodge, on hearth:** follows ADR-0085, but a second contract would have to be kept
  beside JSON Schema, and a broken lodge would hide the tool that repairs it.
- **`tailscale serve` on the Hub's machine:** less code. But the address is the machine's, and
  who the caller is comes in a header that each program on that machine can forge on loopback.
- **A port on the machine's tailnet address:** the same address problem, and the Hub would
  have to handle certificates.

## References

- Shapes: [Web app](../design/web-app.md), [Hub core](../design/hub-core.md), [Deployment](../design/deployment.md), [Roadmap](../plans/roadmap.md)
- Builds on: [ADR-0008](0008-connect-runners-over-a-versioned-websocket-with-fenced-leases.md), [ADR-0010](0010-serve-a-state-snapshot-beside-the-event-stream.md)
