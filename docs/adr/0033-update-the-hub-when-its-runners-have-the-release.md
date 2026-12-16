# 0033 — Update the Hub when its runners have the release

- **Status:** Accepted
- **Date:** 2026-12-16

## Context

- [ADR-0027](0027-release-by-the-owners-tag-and-update-from-attested-archives.md) lets each machine look for a
  release once a day. A runner takes it at once, and the Hub when it is 36 hours old, so that the runners come
  first. Nothing checks that they did.
- The project moves fast. On 2026-12-16 the owner said that 36 hours do not work, and that the Hub should
  update when its runners are shown to have the release.
- A runner says the version of its program each time it connects, so the Hub knows it. The token of an updater opens
  only the drain, and so cannot ask.
- A look once a day would make the Hub wait for up to another day after its runners, and each runner for up
  to a day after the release.
- A look is one request to GitHub, which allows 60 in an hour from one address without a sign-in. The
  archive is large, and a drain keeps new work from starting.

## Decision

This replaces "Runners come first, as a rule" in ADR-0027. All else there stays.

- **The Hub takes a release when all runners that are connected have it,** or a newer one, and at least one is
  connected. The updater on the Hub's machine asks the Hub.
- **Without that, 36 hours after the release.** So a runner that is off, broken, or waits for the owner's
  `create.sh` does not hold up the Hub for good. `-age` sets this time.
- **A runner takes a release at once,** as before.
- **Each machine looks every 15 minutes.** The owner has approved the release a moment before, so it needs no hour of
  its own.
- **A try in vain is not repeated for 3 hours,** such as when tasks run for too long, somebody ends the drain, or the
  release does not pass its check.
- **The Hub says which runners are connected, with their versions,** at `GET /v1/runners`. A client token and
  an updater's open it.

Both orders must still work: a runner of one release with the Hub of the release before or after it.

## Consequences

- A release is on all machines as soon as the running tasks have ended, with the runners first. Nobody waits for a night.
- An update can come at any time of the day. New work then waits until the running tasks have ended, for up to 3 hours on
  each machine.
- A release that does not work on one runner does not reach the Hub in the first 36 hours, when that runner
  went back and is connected. The owner has that time to make the next release.
- The owner has less time to take back a release that works on the runners and not on the Hub. The Hub's own
  way back after a bad start stays as it is.
- Root in a runner's VM can see the names and versions of the other runners.
- A machine gets the new rule only with the release that has it. The first such release still waits for
  the 36 hours on a Hub whose `-age` the owner has not changed.

## Alternatives considered

- **Only a shorter time:** it is still a guess. Too short, and the Hub comes first. Too long, and the owner waits.
- **No limit of 36 hours at all:** one runner that cannot update would keep the Hub on its old version, and
  nobody is told.
- **The Hub starts the update of its runners:** it would need a way to run something as root in their VMs, which ADR-0027
  and [ADR-0023](0023-run-each-runner-in-a-vm-that-reaches-only-the-hub.md) avoid.
- **The versions in the answer of `GET /v1/drain`:** the command `hub` refuses a field that it does not know, so an older one
  could not end a drain any more.

## References

- Shapes: [Updater](../design/updater.md), [Hub core](../design/hub-core.md), [Roadmap](../plans/roadmap.md)
- Builds on: [ADR-0027](0027-release-by-the-owners-tag-and-update-from-attested-archives.md), [ADR-0023](0023-run-each-runner-in-a-vm-that-reaches-only-the-hub.md)
