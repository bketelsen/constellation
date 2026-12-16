# 0026 — Remove only the transcripts of work that ended long ago

- **Status:** Accepted
- **Date:** 2026-12-16

## Context

- The Hub's event log only grows, and triggers refuse each change of a row
  ([ADR-0007](0007-keep-hub-state-in-sqlite-through-a-pure-go-driver.md)). The Hub now runs all
  the time.
- What makes it large is the transcripts, the streams `task/<id>` that the runners write. In a
  made-up database of 50 deliveries with 8 tasks each, and 2342 events for each task, the file had
  529 MiB. Without the transcripts 6 MiB were left. The Hub's own events, the tasks and their prompts are in those.
- Who needs the log later: the page of a delivery takes the states, times and tokens of each task from
  it. A client goes on after the last event that it has, and one that has a
  [snapshot](0010-serve-a-state-snapshot-beside-the-event-stream.md) never asks for the state
  again. A notification looks up since when a delivery waits
  ([ADR-0024](0024-notify-the-owner-through-the-browsers-push-service.md)).
- An earlier design was taken back because of two defects
  ([issue 26](https://github.com/bketelsen/constellation/issues/26)). It could delete the event
  that ends a task while a client was before it, and the client never learned of the end. And it
  took the age from the time in the events, which for a runner's events is the runner's time, so
  one wrong clock could make recent events old.
- What is deleted cannot come back.

## Decision

- **It is off.** `hubd serve -keep-transcripts DAYS` turns it on. It takes at least 7 days, so that a
  wrong number does not remove the work of this week.
- **Only transcripts go.** All events of the Hub stay for ever: those of tasks, deliveries, projects
  and plugins. Of a transcript three things stay: `turn.started` and `turn.finished`, which have the tokens,
  and the last event, so that the stream ends with the number that it had. Nothing that a client can
  hold as state is ever removed.
- **The age counts from the end of the work.** That is the end of the task, and for a step the end of
  its delivery, if that is later. A delivery that has not ended keeps the transcripts of all its tasks,
  however old they are.
- **The place in the log decides what is old.** The Hub looks for the first of its own events about a
  task or a delivery that is not older than the age. Only work that ended before that place is old. The time
  of a runner is never read. When the Hub's clock was behind for a while, what ended then comes after something
  recent, and so it stays.
- **Each removal leaves a row** in the table `removals`: the stream and the last place where something
  went. It is stored in the same transaction. The database refuses to delete an event without it,
  and refuses the row while the work goes on.
- **A client that is before such a place gets `reset`,** and then the log from its first event, when the
  place is in one of the streams that it asked for. This holds when it comes back and while it is connected:
  the Hub looks after each read of the log, before it sends what it has read. A client that began after a removal has missed nothing.
- **The Hub does it** when it starts and then once a day, in transactions of at most 500 events. Other
  writers get their turn between two of them.
- **The file does not get smaller.** SQLite uses the free pages again for new events, so it stops
  growing. `VACUUM` gives the space back, with the Hub stopped. The Hub never runs it.

## Consequences

- The page of an old delivery still has its steps, evidence, times and tokens, and says
  that the transcript was removed. `hub tail` says how many events are missing.
- The numbers in a stream `task/<id>` have holes then. In each other stream they have none.
- Prompts and the texts of issues, plans and findings stay. They are small beside the transcripts.
- The removal is no way to erase a secret: the bytes stay in the file until SQLite writes over them, and in each copy
  of the database.
- If the Hub's clock is far ahead when it looks, work looks old that is not. Nothing in the log can show that.
- A client that loses its connection again and again while it reads an old part of the log without
  a filter starts anew each time. The clients in this repository always have a filter.
- A plugin that is behind by more than the age misses the events that were removed, and is not told.
- The first time removes all that is old at once. In the database above that were 2000 transactions on a laptop's disk:
  3 ms each in the middle, 34 ms the longest, 7 seconds together.

## Alternatives considered

- **Delete the log up to one place,** for all streams: one number says what is gone. But one long
  delivery would stop it, and the states, times and evidence of old work would go too.
- **Store the time when the Hub received each event:** exact for each row. It needs a value for
  the rows that are there already, and the only one is the time of the runner, which is the second defect.
- **Count from the age of each event:** simpler, but it would cut a long delivery in the middle of its
  work.
- **Delete by size and not by age:** it bounds the disk, but nobody can say what will still be there
  tomorrow.
- **Pack old transcripts into a file instead:** nothing is lost, but the disk still fills, and the
  page would need a second way to read. It can come later in place of the deletion.
- **On by default with a long time:** nobody would have agreed to it.

## References

- Shapes: [Hub core](../design/hub-core.md#old-transcripts), [Web app](../design/web-app.md#what-the-owner-sees), [Command-line client](../design/cli.md#following-a-task), [Plugin host](../design/plugin-host.md#events)
- Builds on: [ADR-0007](0007-keep-hub-state-in-sqlite-through-a-pure-go-driver.md), [ADR-0010](0010-serve-a-state-snapshot-beside-the-event-stream.md), [ADR-0022](0022-pair-each-browser-and-let-events-only-signal.md), [ADR-0024](0024-notify-the-owner-through-the-browsers-push-service.md)
