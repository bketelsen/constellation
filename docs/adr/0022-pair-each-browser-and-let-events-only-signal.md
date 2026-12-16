# 0022 — Pair each browser with the Hub, and let events only signal

- **Status:** Accepted
- **Date:** 2026-12-16

## Context

- The web app has actions: start, retry and cancel a delivery. The status page before it has
  none, because a browser sends its password also with a request that another site has started.
- The tailnet says which user and device a connection comes from. Programs that the owner did
  not write, and agents outside Constellation, run on the owner's devices too. To the Hub they
  look like the owner.
- A client token is as strong as access to the runners
  ([Hub core](../design/hub-core.md)), and typing one on a phone is awkward.
- [Phase 4](../plans/roadmap.md#phase-4--what-needs-me) is done only when a lost connection
  leaves no wrong or missing state on the page. A page that changes its state from events is
  wrong after each event that it misses or reads twice.

## Decision

- **Two things let a browser in:** a tailnet user that the owner has listed, and a session that
  was paired. The Hub asks its own node for the user of the connection, and refuses a connection
  that the node cannot name. On loopback only the session counts.
- **Pairing takes a link.** A command on the Hub's machine prints a link with a code that works
  once and for 10 minutes. The page trades the code for a session. The code is in the part of
  the address that browsers do not send to servers.
- **The session is a cookie** that scripts cannot read, only for this address, only over HTTPS,
  and never sent from another site. The Hub keeps only its hash, with a name, and can revoke it
  like a token.
- **A browser's session can read, and can start, retry, cancel and order deliveries.** It
  cannot change projects, start a task of its own, register a runner or make a token.
- **A start in the web app is an approval by the owner,** beside the label on GitHub that
  [ADR-0018](0018-deliver-changes-through-a-state-machine-in-the-hub.md) names. It is for the
  exact text of the issue that the page has shown, and is stored with the name of the browser.
- **Each change is a `POST` with JSON from the page's own address.** The Hub checks the origin
  and refuses all others.
- **Events only signal.** The page shows what the Hub answered to a `GET`, and nothing else. An
  event tells the page to ask again. After each reconnect it asks for everything on the screen.
- **A page that is not connected says so,** with the time of what it shows, and its actions are
  off until it has asked again.

## Consequences

- Somebody who holds an unlocked, paired device can start and stop work, but cannot change
  what a project allows, and merges nothing.
- A program on one of the owner's devices cannot use the Hub without the browser's cookie.
- A new device needs one command at the Hub's machine first.
- The page asks the Hub more often than one that applies events. The answers are small, and
  several signals in a short time become one request.
- The status page with its password goes away when the web app replaces it.

## Alternatives considered

- **The tailnet's identity alone,** as lodge does: nothing to pair. But each program on the
  owner's devices could then start work as the owner.
- **Client tokens in the browser:** one kind of token less, but too strong for a phone.
- **Passkeys:** stronger against a stolen cookie. They need more code and a way back when a
  device is lost. They can come later in front of the same session.
- **State from events, with cursors:** fewer requests, but each missed event is a wrong page.

## References

- Shapes: [Web app](../design/web-app.md), [Hub core](../design/hub-core.md), [Deliveries](../design/deliveries.md), [Roadmap](../plans/roadmap.md)
- Builds on: [ADR-0010](0010-serve-a-state-snapshot-beside-the-event-stream.md), [ADR-0018](0018-deliver-changes-through-a-state-machine-in-the-hub.md), [ADR-0021](0021-serve-the-hub-on-a-tailnet-address-of-its-own.md)
