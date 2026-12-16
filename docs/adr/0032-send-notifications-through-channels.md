# 0032 — Send notifications through channels

- **Status:** Accepted
- **Date:** 2026-12-16

## Context

- The Hub tells the owner what needs them through the push service of each browser
  ([ADR-0024](0024-notify-the-owner-through-the-browsers-push-service.md)). It is the only way so far.
- The owner wants to be able to choose other ways later, such as a chat or a notification service.
- Most of the work is the same for each way: what is news, to whom, when to say it, what to write,
  and what to do when it fails. Only the last step is different, and who can be reached.

## Decision

- **A channel is an interface in the Hub's code,** `notify.Channel`. It names its targets, sends one
  message to one target, stores what a target knows, and forgets a target. Web Push is the first
  channel, in `internal/hub/push`.
- **All else is in `internal/hub/notify`,** once for all channels: what is new to a target, the minute
  between two messages, the tries after a failure, and the texts.
- **Each channel has a notifier of its own.** A service that does not answer holds up only its own
  channel.
- **A channel keeps its own targets and settings,** in a table or in the Hub's settings. It also has its
  own way for the owner to turn it on.
- **A message is for the owner to read and has no secret.** Each channel still says in an ADR who else can
  read it on the way, because that is different for each.

## Consequences

- Another channel is one package, a place for its targets, and one line where the Hub starts.
- A message leads to a page of the web app. A channel outside of the browser has to make a full address
  of it, and only a device on the tailnet can open that.
- The same news comes once for each target of each channel. Nothing picks one way for the owner.
- A channel can only send. An answer from the owner, such as a click on "retry" in a chat, needs a decision of
  its own.

## Alternatives considered

- **A plugin of the [plugin host](../design/plugin-host.md) for each channel:** it could be added without a new Hub, but
  it would get the titles and reasons of all deliveries, and the settings with their secrets. It can
  still become one channel later.
- **One table of targets for all channels:** less code for the next channel, but a target of Web Push is
  bound to a paired browser and has keys, and another one is not and has not.
- **One service that sends to many others,** such as ntfy or Apprise: one more program to run, and it reads
  all texts. It can be one of the channels.

## References

- Shapes: [Hub core](../design/hub-core.md#notifications)
- Builds on: [ADR-0024](0024-notify-the-owner-through-the-browsers-push-service.md)
