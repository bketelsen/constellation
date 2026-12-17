# 0022 — Pair each browser with the Hub, and let events only signal

- **Status:** Accepted
- **Date:** 2026-12-16

## Context

- The web app has actions: start, retry and cancel a delivery. The status page before it has
  none, because a browser sends its password also with a request that another site has
  started.
- The tailnet says which user and device a connection comes from. Programs that the owner did
  not write, and agents outside Constellation, run on the owner's devices too. To the Hub they
  look like the owner.
- A client token is as strong as access to the runners ([Hub core](../design/hub-core.md)),
  and typing one on a phone is awkward.
- [Phase 4](../plans/roadmap.md#phase-4--what-needs-me) is done only when a lost connection
  leaves no wrong or missing state on the page. A page that changes its state from events is
  wrong after each event that it misses or reads twice.

## Decision

- **There is one owner.** The Hub's settings name the owner's login on GitHub and the owner's
  tailnet users. All of these are the same person to the Hub.
- **On the tailnet, two things let a browser in:** one of the owner's tailnet users, and a
  session that was paired. The Hub asks its own node for the user of the connection, and
  refuses a connection that the node cannot name. **On loopback** only the session counts.
- **Pairing takes a link.** A command on the Hub's machine prints a link with a code that
  works once and for 10 minutes. The page trades the code for a session. The code is in the
  part of the address that browsers do not send to servers.
- **The session is a cookie** that scripts cannot read, for this host only, and never sent
  from another site. On the tailnet it is sent only over HTTPS. On loopback, where there is no
  TLS, it is a cookie of another name; a browser sends it to each program that listens on
  loopback there, so a browser is paired on loopback only on a machine whose programs the
  owner trusts. The Hub keeps only its hash, with a name, and can revoke it like a token.
- **Each caller can do only its part:**

  | Caller | Signs in with | Can do |
  | --- | --- | --- |
  | A browser | the two things above | read; start, retry, cancel and order deliveries |
  | The CLI | a client token | all of the API for clients, as before |
  | A runner | a runner token | only the runner's connection and endpoints |
  | A command on the Hub's machine | access to the Hub's files | pair a browser, make and revoke tokens |

  The tailnet user counts only for browsers. Tokens work as before, from each address that can
  reach the Hub.
- **A start in the web app is an approval by the owner,** beside the label on GitHub that
  [ADR-0018](0018-deliver-changes-through-a-state-machine-in-the-hub.md) names. It is for the
  exact title and text of the issue that the page has shown, by their digest. It is stored as
  the owner's, with the browser that it came from.
- **Each change is a `POST` with JSON from the page's own origin.** The web app has few
  origins, each with its scheme, name and port: the node's name over HTTPS, and `localhost`
  and the loopback addresses with the port of `-listen`. The Hub serves the app and takes a
  session only for these, and checks the host and the origin of each request. The API with
  tokens works on each address, as before.
- **Each change has an id** that the page makes. The Hub stores it with the outcome, in the
  transaction that makes the change. The same id again changes nothing and gets the stored
  outcome, so a page that lost the answer can ask again. An id has the time when it was made.
  The Hub refuses one that is older than a day, and keeps the outcomes for longer than that.
- **Events only signal.** The page shows what the Hub answered to a `GET`. An event tells the
  page to ask again, and it also asks at fixed intervals, so an event that is missed delays
  the page and cannot leave it wrong. The transcript of a task is the exception: it is the
  events of one stream, from the first one.
- **A page that has no fresh answer says so,** with the time of what it shows, and its actions
  are off until it has one.

## Consequences

- Somebody who holds an unlocked, paired device can start and stop work, but cannot change
  what a project allows, and merges nothing.
- A program on one of the owner's devices cannot use the Hub as a browser just by being there.
  One that can read the browser's own files, or a token, still can.
- A new device needs one command at the Hub's machine first.
- The page asks the Hub more often than one that applies events. The answers are small, and
  several signals in a short time become one request.
- The Hub keeps the ids of changes, and has to remove old ones.
- The status page with its password goes away when the web app replaces it.

## Alternatives considered

- **The tailnet's identity alone,** as lodge does: nothing to pair. But each program on the
  owner's devices could then start work as the owner.
- **Client tokens in the browser:** one kind of token less, but too strong for a phone.
- **Passkeys:** stronger against a stolen cookie. They need more code and a way back when a
  device is lost. They can come later in front of the same session.
- **State from events, with cursors:** fewer requests, but each missed event is a wrong page.

## References

- Shapes: [Chief session](../design/chief-session.md), [Web app](../design/web-app.md), [Hub core](../design/hub-core.md), [Deliveries](../design/deliveries.md), [Chief](../design/chief.md), [Roadmap](../plans/roadmap.md)
- Builds on: [ADR-0010](0010-serve-a-state-snapshot-beside-the-event-stream.md), [ADR-0018](0018-deliver-changes-through-a-state-machine-in-the-hub.md), [ADR-0021](0021-serve-the-hub-on-a-tailnet-address-of-its-own.md)
