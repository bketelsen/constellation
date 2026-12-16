# 0024 — Notify the owner through the browser's push service

- **Status:** Accepted
- **Date:** 2026-12-16

## Context

- A delivery that is ready or has stopped waits until the owner looks at the
  [web app](../design/web-app.md). [Phase 4](../plans/roadmap.md#phase-4--what-needs-me) wants a
  notification for what needs the owner.
- A phone stops a page that is not in front, and its connections. Only the push service of the
  browser's maker can wake it: Apple's for Safari, Google's for Chrome, Mozilla's for Firefox.
- The Hub is reached only over the tailnet
  ([ADR-0021](0021-serve-the-hub-on-a-tailnet-address-of-its-own.md)). A push service needs no way
  to the Hub, because the Hub sends to the service.
- Push services ask the sender for a contact, and Apple refuses a message without one.

## Decision

- **The Hub sends Web Push itself:** RFC 8030, with the text encrypted for the one browser
  (RFC 8291) and the sender shown by a key of the Hub (RFC 8292). The code uses only Go's standard
  library. There is no other company between the Hub and the push service.
- **The owner turns it on in each browser,** which has to be paired
  ([ADR-0022](0022-pair-each-browser-and-let-events-only-signal.md)). A browser whose session has
  ended gets nothing more.
- **The contact is the address of this repository,** for every Hub. It is public, and it is neither the
  address of a person nor that of the Hub. The owner of the project decided that on 2026-12-16.
- **The Hub sends only to known push services,** by the name of the host and over HTTPS. A browser names
  the address that it wants its messages at, and a Hub that sent anywhere could be used
  to reach into the private network.
- **A notification says what the database says when it is sent.** It is about deliveries that
  wait for the owner at that moment. When the service does not answer, the Hub tries again later
  with what is true then. So none is lost for a delivery that still waits, and one can come twice
  when an answer is lost.

## Consequences

- The push service learns that there was a message, when, about how many there are, and for which
  browser. It does not learn the text, and all messages have the same length.
- The title of the issue is on the lock screen of the phone, if the phone is set to show it.
- The Hub's database has a private key more. It can only sign messages to browsers that have
  turned notifications on for it.
- Another push service needs a new version of the Hub.
- On an iPhone the app must be on the home screen before it can ask.

## Alternatives considered

- **A notification service** such as ntfy or Pushover: little code, but one more account and app, and
  the text goes through another company, or through a server that the owner has to run.
- **E-mail:** nothing new on the phone, but it needs a server that sends it, and it has the text in
  the clear.
- **GitHub's own notifications:** they are there already for the label `ready-for-human`, but among
  all others, and a delivery that has stopped may have nothing at GitHub.
- **A library for Web Push:** less code here, but a dependency that handles keys, for about 100 lines.
- **An own app for the phone:** it needs the same push service, and a store.

## References

- Shapes: [Web app](../design/web-app.md#notifications), [Hub core](../design/hub-core.md#notifications), [Roadmap](../plans/roadmap.md#phase-4--what-needs-me)
- Builds on: [ADR-0021](0021-serve-the-hub-on-a-tailnet-address-of-its-own.md), [ADR-0022](0022-pair-each-browser-and-let-events-only-signal.md)
