# Hub core

Living document. Rationale: [ADR-0007](../adr/0007-keep-hub-state-in-sqlite-through-a-pure-go-driver.md),
[ADR-0008](../adr/0008-connect-runners-over-a-versioned-websocket-with-fenced-leases.md),
[ADR-0009](../adr/0009-harden-the-hub-against-runner-loss-and-restarts.md),
[ADR-0010](../adr/0010-serve-a-state-snapshot-beside-the-event-stream.md),
[ADR-0011](../adr/0011-add-runner-protocol-v2-for-resent-offers.md),
[ADR-0012](../adr/0012-end-a-task-one-heartbeat-before-its-lease.md),
[ADR-0013](../adr/0013-stamp-events-only-in-the-hub-client.md),
[ADR-0016](../adr/0016-pin-a-task-to-its-project-version-at-the-first-lease.md),
[ADR-0026](../adr/0026-remove-only-the-transcripts-of-work-that-ended-long-ago.md),
[ADR-0031](../adr/0031-let-the-owner-approve-what-weakens-a-project.md).
Contracts: [schema/README.md](../../schema/README.md).

## Overview

The Hub keeps the project specs, queues tasks, gives each to a runner when every slot limit allows it,
and keeps what the runner reports in an event log that clients can follow.

```
client ─── /v1/projects ─────► Hub
client ─── POST /v1/tasks ───► Hub
client ─── /v1/deliveries ───► Hub
client ◄── SSE /v1/events ──── Hub ◄──── WebSocket /v1/runner ──── runner
                                │          leases, events          hubclient ──► Executor
                                ▼
                              SQLite (event log, projects, tasks, leases, tokens)
```

The client in this repository is [`hub`](cli.md).

## Design

- **[`internal/hub/store`](../../internal/hub/store/store.go)** is the database.
  A change of a task and its event are one transaction. Streams: the runner
  writes `task/<id>`, the Hub writes the task's states to `task-state/<id>`.
  `seq` has no gaps within a stream, but where an [old transcript](#old-transcripts) was removed. From a runner, the store takes only the
  types in [`RunnerMayWrite`](../../internal/runnerproto/events.go):
  `turn.started`, `turn.finished`, `text.delta`, `thinking.delta`,
  `message.completed`, `tool.started`, `tool.output` and `tool.finished`. It
  refuses all others, so `task.state`, `plugin.state`, `project.changed` and
  `approval.resolved` can only come from the Hub. A type that the schema gets
  later is refused until the change that makes a runner produce it adds it.
  Concurrent `AppendTaskEvent` calls share one transaction and disk sync, each
  in its own savepoint; `AppendTaskEvents` stores an explicit batch atomically.
  Decoded task specs are cached by task id and exact stored JSON, so an
  unchanged row is not decoded again on every scheduler pass; a changed or
  corrupt row misses the cache and is checked again.
- **[`internal/hub`](../../internal/hub/hub.go)** has the scheduler, the runner
  connections and the endpoints for clients. `CancelTask` is behind
  `POST /v1/tasks/{task}/cancel` for client tokens, and `GET /v1/tasks` lists
  the tasks that have not ended. `GET`, `POST` and `DELETE /v1/drain` are for client
  tokens too, and for the tokens of [updaters](updater.md#the-token): they [drain](#draining-the-hub) the Hub.
- **[`internal/runner/hubclient`](../../internal/runner/hubclient/hubclient.go)**
  is the runner's side. It hands each leased task to an `Executor`, which is
  [`internal/runner/executor`](runner-sidecar.md) in the runner program. It is
  the only part of the runner that gives events their `id`, `seq` and `stream`
  (ADR-0013).
- **[`internal/extension`](../../internal/extension/registry.go)** hands the events of
  the log to what extends the Hub. The plugins that do so are in
  [Plugin host](plugin-host.md); it writes their states to `plugin/<id>`.
- **[`internal/runnerproto`](../../internal/runnerproto/runnerproto.go)** frames
  the messages for both sides.

### Task states

```
queued ──► leased ──► running ──► done | failed | cancelled
  ▲          │           │
  └──────────┴───────────┘  rejected, or the lease ended
```

- `leased` is offered, `running` is accepted. `gated` is reserved for gates.
- An attempt counts when it is offered; a rejected offer does not count. A task
  fails when its 3rd attempt loses its lease.
- Cancelling a queued task ends it at once. A task on a runner keeps its slots
  until the runner reports the end or the lease ends.
- A lease is over at `now >= lease_until` on the Hub's clock. From then on every
  message under it gets the answer for a lost lease and changes nothing.
  `Expire` uses the same condition and alone takes the task back, so a task is
  requeued or ended once. A finished task has no `lease_until`: its runner may
  repeat what it sent until it reads the answer.

### Scheduler

Runner trust is stored on the Hub at registration, from the `-isolation`,
`-owners`, `-projects` and `-slots` of `hubd token runner`, and from its `-chief`, which lets the runner
answer for [the chief](chief.md) and changes nothing about tasks. A runner's labels
are hints for matching only: a label such as `sandbox` or `isolation:sandbox`
is never proof of trust and cannot change what the Hub stored.

A task starts only when each of these has room, checked in this order:
the limit of the model's plan ([Deliveries](deliveries.md#when-a-plan-is-used-up)),
global, owner, project, the provider's starts per minute, and a runner. A runner fits
when it is connected, `Config.Match` accepts it and it has a free slot. The
runner with the most free slots gets the task.

- The queue order is priority (lower first), then age. Only the steps of
  [deliveries](deliveries.md#the-order-of-the-work) change places among themselves, so that they stand
  in the order of the deliveries. All other tasks keep the place that their age gives them. The steps that
  [refine an issue](chief.md#refining-an-issue) have a priority before all others, because the owner waits for them. The [looks of the stewards](stewards.md#a-look) come after all others. The
  view `queue` in [`order.sql`](../../internal/hub/store/order.sql) is this rule, and the scheduler,
  the [snapshot](#snapshot) and the Hub's list of open tasks all read it. A task that cannot start
  does not hold up the ones behind it.
- A queued task's `reason` says what it waits for, such as `project slot full`.
- `project.limits.slots` of the task's spec sets a project's limit, else the
  Hub's default. 0 means no limit.
- A queued task whose stored spec or artifacts cannot be read is marked
  `failed` with the reason `unreadable task: ...`; the pass goes on with the
  next queued task instead of stalling.
- `hubd` matches with [`MatchProject`](../../internal/hub/match.go). It checks in
  this order, and the first check that fails is the task's `reason`:
  1. **Isolation.** A project gets a runner that was registered as `sandbox`,
     unless its spec says `runner.isolation: host`. Then both kinds fit.
  2. **Owner and project.** Each list from the registration must have the
     project's owner or name. An empty list allows all.
  3. **Steps.** A step of a [delivery](deliveries.md) needs a runner that was registered
     as `sandbox` and has the label `sandbox`, which `-sandbox` sets, also when the
     project allows a host. A project with a `sandbox` block needs the label for each task.
     A model of Claude Code or Codex needs `runtime:claude` or `runtime:codex`, and one of
     pi needs `provider:<name>` when the runner has the label `sandbox`, because the runner
     then gives it no other sign-in.
  4. **Labels.** The runner must have each label of `runner.labels`.
  5. **Resources.** `runner.resources` must fit in what the runner has free: the
     `cpus` and `memoryMiB` of its `hello`, less what the projects of the tasks on
     it ask for. The Hub does not measure what a task uses.
     A task from before the registry reserves what its stored spec says, and nothing
     for a value that is missing or not a whole number from 1.
  6. **What no runner does yet.** A project with `hooks`, `secrets` or
     `tools.mcp` waits in the queue, with a reason that names the field. It does
     not run without them. The same holds for a gate with `use`, `when: tool.after`
     or `maxAttempts`. Other gates run after a
     [coding step](task-sandbox.md#the-projects-gates).

  When no runner fits, the reason is from the one that came furthest, such as
  `no runner with labels tool:podman`.

### Draining the Hub

A drain stops the Hub from giving out new work, so the owner can wait until nothing runs and
then update or restart a part. It does not install anything and it is not a timer: the owner, or
the [updater](updater.md) for a new release, starts it and ends it, or its time ends it.

- **While it is on,** the scheduler leases no task to a runner. It makes no other check first, so
  a queued task has the `reason` `the Hub drains, no task starts until 2026-12-16 11:00 UTC`
  instead of the reason of a limit or a runner. New tasks and deliveries are still accepted and
  wait in the queue.
- **Running tasks go on.** Their runners still report, renew their leases and push, and a task
  that ends frees its slot as always. A lease that is lost is still requeued, but it waits like
  the others. The deliveries' own time limits are not changed by a drain; whether they should
  stop during one is for the [later part of the plan](../plans/roadmap.md) to decide.
- **It ends** by hand with `DELETE /v1/drain`, or by itself at its time: the scheduler's next
  pass is due at that time, so the waiting tasks start without another event. A drain whose time
  has passed is none, also when the Hub was down at that time.
- **A start** has a reason and a length, from 1 ms to 24 hours and 1 hour when it has none. A
  second start replaces the first one, with its own time.
- **It is stored** in the table `drain` (at most one row), so a restarted Hub is still draining.

The bodies are types of [`api.schema.json`](../../schema/api.schema.json). The requests need a
client token or an [updater's](updater.md#the-token): a runner's token gets 403 and no token gets 401.

| Request | Answer |
| --- | --- |
| `GET /v1/drain` | 200 with a `Drain`: `on`, and while it is on `since`, `until` and `reason`; and `running`, the number of tasks that hold a lease |
| `POST /v1/drain` with a `StartDrain` | 200 with the `Drain` after it. 400: the reason is empty or the length is not from 1 ms to 24 hours |
| `DELETE /v1/drain` | 200 with the `Drain` after it. Without a drain it changes nothing |
| `GET /v1/runners` | 200 with a `RunnerList`: the name of each runner that is connected, and the version that it said when it connected. The [updater](updater.md#design) of the Hub waits for these ([ADR-0033](../adr/0033-update-the-hub-when-its-runners-have-the-release.md)) |

### Projects

The registry has each version of each project spec
([ADR-0016](../adr/0016-pin-a-task-to-its-project-version-at-the-first-lease.md)).
The bodies are types of [`api.schema.json`](../../schema/api.schema.json), and the
answers a `ProjectVersion`: the spec, its version, author, reason and time, or the
`ProjectProposal` of a change that waits.

| Request | Answer |
| --- | --- |
| `POST /v1/projects` with an `ApplyProject` | 201: saved as a new version. 200: the current version already says the same, and no version was written. 202 with a `ProjectProposal`: it weakens the project, so it [waits for the owner](#changes-that-need-an-approval), and the project is as it was. 400: the spec breaks the schema, whose error is in the answer, or its `repo` is not allowed. 409: the project has another owner, or the spec another `repo` while the project has an open [delivery](deliveries.md), unless the same change waits already. 413: over 64 KiB |
| `GET /v1/projects/{project}` | 200: the current version, or the one of `?version=N`. 404: there is none |

- Specs are compared with their defaults filled in, so a spelled-out default or
  another order of the fields is no change. Another order of a list is one, and
  so is an empty list that was left out before. A new `reason` alone is none.
- The author is the name of the client token that saved or proposed the version. The client cannot
  set it.
- A `repo` must be an `https`, `ssh`, `user@host:path` or `file` URL without a
  password, a query or a fragment, and an `https` one without a user. The runner
  makes the same check before it clones
  ([`internal/repourl`](../../internal/repourl/repourl.go)).
- A task that never had a lease moves to each new version. The first lease pins
  it, and a later one keeps that version. The scheduler names the version that it
  matched, and the store refuses the lease when the task has another one by then.
- A new version writes one `project.changed` event to the stream `project/<id>`,
  in the transaction that stores the version, so both exist or neither does. A
  spec that changes nothing makes no version and no event. Its data is the
  `ProjectChanged` of [`events.schema.json`](../../schema/events.schema.json):
  `projectId`, the new `version`, the `author` (the name of the client token), the
  `reason` and the `diff`. An empty reason is written as `no reason given`,
  because the schema asks for one. The diff is a unified diff as YAML text from
  the version before to the new one (`--- version 1`, `+++ version 2`, hunks with
  3 lines of context); the first version has no version before, so the diff is
  `--- /dev/null` and all of the spec as added lines. It has at most 32 KiB
  (`store.MaxDiffBytes`): a longer one is cut after a whole line and ends with the
  line `\ diff cut here: N of M bytes are shown`. Versions that exist already get
  no event, and a runner may not write the type.

### Changes that need an approval

A change that gives a project more than it has waits until the owner approves it
([ADR-0031](../adr/0031-let-the-owner-approve-what-weakens-a-project.md) has the fields and why).
[`internal/hub/weaken`](../../internal/hub/weaken/weaken.go) compares the two versions, field by
field. A field without a rule there needs an approval for each change. A new project also waits when
another one has its repository, whatever it says. Two addresses are the same for this when their host and path are, as
`https://github.com/acme/web` and `git@github.com:Acme/web.git`. And it waits when a [merge rule](deliveries.md#merging-by-a-rule) holds
for its branch, because a rule stays when its last project goes. A move to such a branch has this as one more reason.

| Request | Who | Answer |
| --- | --- | --- |
| `GET /v1/project-proposals/{proposal}` | a paired browser or a client token | 200 with a `ProjectProposalPage`: the proposal, why it needs an approval, the whole difference and its state. 404: there is none, or its client has replaced it |
| `POST /v1/project-proposals/{proposal}/approve` with a `DecideProjectProposal` | a paired browser | 200 with the `ProjectProposalPage`: it is the next version now. 403: a client token. 409: it was decided already, its client has replaced it, the project has got another version since, the project has an open delivery and this changes its repository, or the id of the change is refused |
| `POST /v1/project-proposals/{proposal}/reject` with the same | a paired browser | 200 with the `ProjectProposalPage`: the project stays as it is. 403 and 409 as above, but an open delivery does not matter |

- A proposal never changes, and the database refuses to. It can be approved only while its
  `baseVersion` is the project's current version, 0 for a new project. Else its state is
  `outdated`, and the client has to ask again.
- Each character of a difference that is not ASCII is shown as its number, such as `\u200d`, so two
  names that look the same do not pass for one.
- The [web app](web-app.md#what-the-owner-sees) and `hubd project proposals` keep the signs of a difference in a
  column that no text can reach, also where a line is broken. They count a tab and more than 16 spaces
  in a row, such as `«40 spaces»`. `hubd` breaks the lines itself, so that they fit 80 columns: what goes on has
  the same sign once more and a `»`.
- Each client has at most one that waits for a project. The next one that it asks for
  replaces it. A save that needs no approval makes it outdated, and the spec as it is takes it back. The same spec again is answered with the
  proposal that waits.
- [`GET /v1/home`](#the-home-page) has those that wait, oldest first.
- The `changeId` has the rules of a [change of a delivery](#deliveries-in-the-api), so a page that
  lost the answer can ask again. But a decision that is not stored when the connection ends is not made. The Hub looks at the session once more in the transaction of the
  decision.
- A new proposal writes one `project.proposed` event to the stream `project/<id>`, of the kind
  `weaken`, with a diff that is cut as that of a version. An approval writes the
  `project.changed` of its version. A rejection has no event.
- **On the Hub's machine,** `hubd project proposals` prints each one that waits with all that it changes,
  and `hubd project approve ID` or `hubd project reject ID` decides. They work on the database, so
  they need no paired browser and no running Hub. A running Hub sees a new version at its next scheduler
  pass, within a lease time while a runner is connected. Its event streams send the event with the
  next one that the Hub writes itself.

### New tasks

`POST /v1/tasks` queues a task. The body is a `NewTask` of
[`api.schema.json`](../../schema/api.schema.json): the project's name, the agent,
the model and the prompt. It is read through `pkg/wire`, so an unknown or
duplicate field is refused. The Hub takes the spec from the registry. The answer
is 201 with a `TaskCreated`, the task's id. The events of the task are in the streams `task/<id>` and
`task-state/<id>`.

- 400: the body is not a `NewTask`. 401 and 403: see [Tokens](#tokens). 404: the
  registry does not have the project. 413: the task does not fit into the message
  that offers it to a runner, with room for the largest spec.
- Each client token can start a task for each project, make a project with any repository that no other project has, for a branch without a merge rule, and
  change one as long as that does not [weaken it](#changes-that-need-an-approval). So a client token
  is worth as much as access to the runners, within what the owner allows the projects.

### Listing and cancelling tasks

The bodies are types of [`api.schema.json`](../../schema/api.schema.json). Both requests need a client token.

| Request | Answer |
| --- | --- |
| `GET /v1/tasks` | 200 with a `TaskList`: the tasks that have not ended, oldest first, each a `TaskSummary` with its id, state, project, creation time and reason. The steps of deliveries are in it |
| `POST /v1/tasks/{task}/cancel` without a body | 200 with the `TaskSummary` after it. A queued task is `cancelled`; a task that a runner holds keeps its state and has `cancelling` set until the runner confirms or its lease ends. 404: there is no such task. 409: the task has ended, or it is a step of a delivery, which only `POST /v1/deliveries/{delivery}/cancel` ends, because the delivery would start the step again |

### Deliveries in the API

The bodies are types of [`api.schema.json`](../../schema/api.schema.json). What a delivery is and
what a retry and a reopen do is in [Deliveries](deliveries.md#who-may-start-retry-and-cancel).

| Request | Answer |
| --- | --- |
| `GET /v1/deliveries` | 200 with a `DeliveryList`: what waits for the owner, then the other open ones, each in [the order of the work](deliveries.md#the-order-of-the-work), then the last 50 that have ended |
| `GET /v1/deliveries/{delivery}` | 200 with a `Delivery`: also the text of the issue, the plan, the open findings, the notes of the passing reviews, all evidence and `tasks`: every task that the delivery has made, with its time and tokens (see below). 404: there is none |
| `POST /v1/deliveries/{delivery}/retry` with a `RetryDelivery` | 200 with the `DeliverySummary` after it. 404: there is none, or the Hub was started without `-deliveries`. 400: a client token with `updatedAt`. 409: it does not wait for the owner, it has changed since the `updatedAt` that a browser sends, it is ready and the request has no note, it has ended, or the id of the change is refused (see below). 502: the Hub could not do it, for example because GitHub did not answer |
| `POST /v1/deliveries/{delivery}/reopen` with a `ReopenDelivery` | 200 with the `DeliverySummary` after it. A paired browser, a client token and the chief may ask, and the note and the id of the change are as for a retry, but the note is required. 404: as for a retry. 409, with the reason in one sentence and nothing changed: the delivery is open or merged, or its pull request was merged meanwhile; the issue has another open delivery or is closed; the project is gone or has another repository or base branch than at the approval; the delivery had a commit and its branch is gone; the note is empty (also one of spaces); or the id of the change is refused. 502: GitHub does not open the pull request again, with its reason, or does not answer. See [Reopen](deliveries.md#who-may-start-retry-and-cancel) |
| `POST /v1/deliveries/{delivery}/cancel` with a `CancelDelivery`, or without a body | 200 with the `DeliverySummary` after it. 404: as for a retry. 409: it has already ended, or the id of the change is refused. 502: as for a retry |
| `POST /v1/deliveries/{delivery}/first` with a `CancelDelivery`, or without a body | 200 with the `DeliverySummary`. The delivery comes before all other open ones. 404, 409, 500 and 502: as for a cancel |

- Each answer is from one moment. A `Delivery` has the time of it, and the version of the web
  app's files as in a [`Home`](#the-home-page). A delivery that the engine cannot read is still
  in the list.
  `GET /v1/deliveries/{delivery}` reads in one read transaction, its `tasks` too.
- `tasks` of a `Delivery` has all tasks that the delivery has made, oldest first, also those that
  failed, were cancelled or were tried again; it is empty when there is none. Which they are, is in
  the delivery's own stream `delivery/<id>`: each `delivery.state` that waits for a `taskId` names
  one, and its `round` is the coding round that the delivery was in when it made the task. A task
  has its `id`, `state`, `reason` and `model` as in `DeliveryTask`, and:
  - `step`: the kind of the step, from the task's spec, and `round`.
  - `createdAt`, `startedAt` (the first `running`) and `endedAt` (when the task has ended), the
    times of the events in `task-state/<id>`. The last two are left out until they have happened.
  - `tokens`: `input`, `output`, `cacheRead`, `cacheWrite` and `total`, the sums over the
    `turn.finished` events of `task/<id>`. A task that was tried again has the sum of all its
    attempts, because the attempts share the stream.
  - `tokensComplete`: false when something is missing in the sum: no `turn.finished` at all, a
    `turn.started` without its `turn.finished`, or an attempt that ended without a report (the
    Hub took its lease back, `lease N of M lost`). A page says `at least` then.
  - `lastEvent`: the id of the newest event of `task/<id>`, left out when it has none. A page
    knows by it that it has the whole transcript, unless that was removed.
  - `transcriptRemoved`: true when the Hub has removed the [old transcript](#old-transcripts), else
    left out. All else in the answer stays as it was.
  Each sum is one read of the stream by the index of `(stream, seq)`, so the cost is that of the
  events of the delivery's tasks and not of the log; a test checks the query plans. A one-off
  measurement (no test asserts it): a delivery of 10 tasks of 5000 events each answered in 14 to 18 ms
  on a 4-core Linux machine, in the store, with the database in a temporary directory.
- A retry or a cancel can take some minutes, because the Hub first ends what it does with the
  delivery at that moment. When the connection ends before the answer, the change may have been
  made. An error from the Hub says that this request did not make it, except a 500: its text
  says that the change is done, or that the Hub cannot tell. For a request that is sent again, only
  409 and 502 say that the one before did not make it either.

- **The id of a change.** All three can have a `changeId`, a ULID that the caller made
  ([ADR-0022](../adr/0022-pair-each-browser-and-let-events-only-signal.md)), and a browser must
  send one.
  - The Hub stores it in the transaction that makes the change. The same request with the same id
    then changes nothing, and gets 200 with where the delivery is now.
  - A change with an id goes on for up to 5 minutes when the connection ends, so the next request
    finds it done.
  - 500: the Hub cannot tell whether an earlier request with this id made the change, because it
    could not look for the id or read the delivery. The same request can be sent again.
  - What was refused is not stored, and the same request can succeed later.
  - 409: the id was used for another change, or the Hub does not know the id and its time is more than
    a day from the Hub's. The Hub keeps an id for 3 days.

### Issues in the API

Only a paired browser can use these, because a start there is an approval by the owner, and a
client token can be that of an agent. What a start does is in
[Deliveries](deliveries.md#who-may-start-retry-and-cancel).

| Request | Answer |
| --- | --- |
| `GET /v1/issues` | 200 with an `IssueList`: for each project with a repository at GitHub its newest 100 open issues, without their texts, and the open delivery of each. A repository that cannot be read in time has an `error`, and so has a project that the Hub cannot read, which then has no `repo`. The others are there all the same. 404: the Hub was started without `-deliveries` |
| `GET /v1/issues/{project}/{number}` | 200 with an `Issue`: also the text, and the digest of the repository, the title and the text. 404: no such open issue. 502: GitHub does not answer |
| `POST /v1/issues/{project}/{number}/start` with a `StartIssue` | 200 with the `DeliverySummary` of the new delivery, or of the open one that the issue has. 409: the digest is not that of the issue now, for example since the project has another repository, the issue is not open any more, or the id of the change is refused. 500 and 502: as for a retry |
| `POST /v1/issues/{project}` with a `NewIssue` | 200 with the `DeliverySummary` of the delivery of [the new issue](chief.md#a-new-issue). 409: the project has another repository now, the card has its issue already or another page is just asking for it, nobody knows whether GitHub has opened it, it is open and could not start, or the id of the change is refused. 500: GitHub has not said yet what it did, so ask again with the same id. 502: GitHub has refused it or could not be asked, so there is none |
| `POST /v1/issues/{project}/{number}/refine` with a `RefineIssue` | 200 with the `RefinementLine` of [the refinement](chief.md#refining-an-issue) that has begun, or of the open one with the same text. 409: as for a start |
| `GET /v1/refinements/{id}` | 200 with a `Refinement`: the issue as it was, what both have said, the draft, and the open delivery. It does not ask GitHub. 404: there is none |
| `POST /v1/refinements/{id}/answer` with an `AnswerRefinement` | 200. 409: the conversation has gone on since, the agent still works, it has ended, or there are no words although the last try had a result |
| `POST /v1/refinements/{id}/update` with an `UpdateIssue` | 200: the issue has the new text, and with `start` a delivery. 409: the issue or its repository is another one than at the beginning, it is closed, the refinement has ended, or the text is too long for GitHub. 500: GitHub has not said yet what it did, so ask again with the same id. 502: GitHub has refused it or could not be asked |
| `POST /v1/refinements/{id}/end` with an `EndRefinement` | 200: it has ended, and its task is cancelled. The issue stays as it is |

- Each answer about issues asks GitHub, for at most 8 seconds. So a page asks for them when it opens or comes
  back to the front, after a start, every 30 seconds, and 5 seconds after a request without an
  answer, but not at each event.
- The Hub does one start at a time, and looks for the id once more when one fails. So the same
  request that comes twice at once is not refused when one of the two has started the delivery.
- The [id of a change](#deliveries-in-the-api) has the same rules here. A start that is sent again
  gets its delivery without a look at GitHub, also when that delivery has ended.

### Notifications

The Hub tells the owner when a delivery starts to wait for them. `internal/hub/notify` decides what is
news to whom and when to say it, and a channel brings it there
([ADR-0032](../adr/0032-send-notifications-through-channels.md)).

**For each channel:**

- **What is new to a target,** such as a browser: a delivery that waits for the owner and came into its
  state after the place in the log that the channel has stored for the target. A change within the
  state, such as that of the label, is not new. The Hub looks at each change of the log, and reads
  the targets and what waits anew for each target. When a target ends, it looks once more after a
  minute, because another one can have taken its place.
- **After a notification** the channel stores the new place. The next one for this target waits a minute.
  It is sent twice only when the answer of the service gets lost, or when the Hub ends between the
  answer and the store.
- **When the service does not answer, or refuses,** the Hub tries again after 1, 2, 4 and so on up to
  60 minutes, with what waits then. A Hub that starts again does not wait for the rest of such a time, or
  of the minute.

**Another channel** implements `Channel` in [`notify.go`](../../internal/hub/notify/notify.go), gets an ADR
that says who can read its messages on the way, and joins the list of channels in `cmd/hubd/main.go`.

**Browsers** are the first channel
([ADR-0024](../adr/0024-notify-the-owner-through-the-browsers-push-service.md),
[Web app](web-app.md#notifications)). Only a paired browser can use these, and only for itself:

| Request | Answer |
| --- | --- |
| `GET /v1/push` | 200 with a `PushState`: the Hub's public key, and the addresses where the notifications of this session go. 404: the Hub was started without `-deliveries` |
| `POST /v1/push` with a `PushSubscription` | 204 when the push service has taken a first notification. 400: the address is at no known push service, or the keys are wrong. 502: the service refused it or its answer did not come, and nothing is stored. 500: the service took it, and the Hub could not store it. 404 as above |
| `DELETE /v1/push` with an `EndPush` | 204, also when they were off at this address |

- **One session can have several addresses,** because Safari gives a copy of its session to an app that is
  installed from it. An address belongs to the session that has named it last. Naming it again
  loses nothing that was not sent yet.
- The Hub asks the service to keep a message for a day when the browser is away; it can keep it for
  less.
- **404 or 410 from the service** means that the browser has ended its subscription, and the Hub forgets
  it.
- `hubd token revoke browser NAME`, and pairing the name again, ends the notifications too.
- **Known services:** those of Apple, Google, Mozilla and Microsoft, by the name of the host, over HTTPS and
  without redirects. The list is in [`message.go`](../../internal/hub/push/message.go).
- The proof of the Hub's key changes at 0 and 12 hours UTC and stays the same over a restart, because
  Apple refuses a new one for each message.
- The log of the Hub never has the address of a browser at its service, because whoever knows it can try to
  write to it.

### The home page

`GET /v1/home` answers a paired browser or a client token with a `Home`: the open deliveries in
the order of `GET /v1/deliveries`, the last 10 that have ended, the [drain](#draining-the-hub),
whether the Hub moves deliveries, whether it has [a chief](#the-chief), how many runners are connected, the version of the app's
files, and in `proposals` the [changes of projects that wait for an
approval](#changes-that-need-an-approval), which is left out when there is none. `taps` has [what the chief has asked the owner for](#taps-in-the-api), left out in the same way. `chiefOrder` is there while an
[order of the chief](chief.md#the-order) can be put back. The deliveries, the drain, the proposals, the taps and that order are from one moment of the database, whose time is in the answer.

`otherPulls` has the open pull requests that belong to no open delivery, for the repository of each
project at GitHub, at most the newest 100 of each:

- The answer never waits for GitHub. The Hub reads them in the background: when it starts, every
  10 minutes, and after a `GET /v1/home`, but then at most once in a minute. So a page gets
  what was read last, and its request leads to a new read that a later request shows.
- `at` is when GitHub was asked. When a try fails, the pull requests of the last answer stay with
  their time, and `error` says why. They are kept in memory only.
- One repository holds up no other. Each has its place in the answer as soon as GitHub has answered
  for one of them, and `error` says which are still missing, for at most 30 seconds. For a project that the Hub cannot read, its
  repository has the `error` and the last pull requests, unless another project has the same repository. When
  what is stored does not say the repository either, the entry has `project` and no `repo`.
- One belongs to a delivery by its number, or by its branch, because it is at GitHub a moment before the
  delivery knows its number.
- One whose delivery has ended is left out when the delivery has changed since `at`, because it can
  be merged by now. The answer knows only the last 10 deliveries that have ended.
- `review` is GitHub's own decision. For a branch that requires no review GitHub makes none, and then
  the last reviews of people with write access count, of the first 100 of them: `changes` when one asks for changes, else
  `approved` when one approves, else `needed`.
- `otherPulls` is left out while the Hub waits for the first answer, and when the Hub was started without `-deliveries`.

`GET /` and `GET /app/{file}` are the files of the [web app](web-app.md), at the addresses that
[a browser](#browsers) may use. They are the same for everybody, so they need no session. 403: the
web app is not at this address. 404: there is no such file, or this `hubd` was built without
`make web`.

### The chief

The endpoints below `/v1/chat` are for a paired browser and pass the chat with [the chief's service](chief-session.md#between-the-page-and-the-service) on. The Hub stores nothing of it.

The endpoints below `/v1/github` and `/v1/git` are for the token of the kind `chief`, and for the repositories of projects ([GitHub](chief-session.md#github)):

| Request | Answer |
| --- | --- |
| `POST /v1/github/{owner}/{repo}/access` | 200 with a `GitAccess`, whose token pushes and merges nothing |
| `GET /v1/git/{owner}/{repo}/info/refs?service=git-receive-pack` | what git asks before a push, from GitHub. 403 for a fetch |
| `POST /v1/git/{owner}/{repo}/git-receive-pack` | the push. Git shows the reason when a branch is refused. 403: it is no push of git |

404: no project has the repository, or the Hub moves no deliveries. 502: GitHub gives no access, or refuses. The last two take the token as the password of any user, as git sends it. Without one they answer 401.

The endpoints below `/v1/chief` are for a paired browser, and those below `/v1/runner/chief` for a runner
that was registered with `-chief`. [Chief](chief.md#a-turn) has them all, with their answers. The Hub gives each question to one
runner at a time, beside the scheduler: it is no task, takes no slot, and goes on during a drain. Without
`models.chief` in the [settings](deliveries.md#settings) each of them answers 404. The [tools](chief.md#tools) of the
chief read what other endpoints of this page read, and change nothing but [the order of the work](chief.md#the-order).

The questions and answers are in the table `chief_turns`, and the orders that the chief made in `chief_orders`, not in the event log. They go
[90 days later](chief.md#the-conversation). Which [new issues](chief.md#a-new-issue) the Hub has opened at GitHub is in `new_issues`, which stays. What was said about [an issue that was refined](chief.md#refining-an-issue) is in `refinements` and `refinement_rounds`, which stay too.

### Leases

The lease time is 3 heartbeats, 15 seconds by default. A heartbeat extends the
leases it lists. When a lease ends, the task goes back to the queue, and a
message from its old runner is answered with `lease.lost`. The answer is the
same from the end of the lease until the scheduler takes the task back.

A start of the Hub gives every lease one new lease time, so runners can come
back. `hub.New` does this, so it is done before the Hub answers anyone.

A runner offers the subprotocols `constellation.runner.v2` then
`constellation.runner.v1`; the Hub serves both and prefers v2
([ADR-0011](../adr/0011-add-runner-protocol-v2-for-resent-offers.md)). On a v2
connection, when a runner connects, the Hub sends again every offer stored for
it that is still `leased`, not marked cancelled, and whose lease has not
ended. A v1 connection to the updated Hub gets no offer sent again, so an
older v1 runner continues its task across a reconnect without a duplicate
offer it would reject or restart. A task cancelled while its runner was away
ends when its lease runs out instead of being offered again. The Hub orders
each cancellation with the store change
and the queued message against offer leasing and resend, so a cancel cannot
pass a resend between its snapshot and its send; the runner also remembers
cancelled lease ids and rejects a stale offer if a cancel arrived first. A
runner takes each lease id at most once per connection, including after the
task finished and was acknowledged, so a delayed duplicate offer cannot run
the task again. The runner's client keeps unacknowledged
events per lease up to `Config.MaxBufferedBytes` (16 MiB by default); an event
past the cap fails with `ErrBufferFull` without taking a sequence number. It
ends a task two heartbeats after it sent the newest message that the Hub
answered, so one heartbeat before the Hub can give the task away. In that time
the task's processes are killed
([ADR-0012](../adr/0012-end-a-task-one-heartbeat-before-its-lease.md); what this
does not cover is in [Runner and sidecar](runner-sidecar.md#after-a-lost-lease)).
The client measures on the wall clock, which
counts suspend time. A timer that counts suspend time itself (`CLOCK_BOOTTIME`
on Linux) wakes its wait after a machine sleep, and a goroutine of its own
checks lease expiry independently of the connection and of a reconnect dial in
progress. After a connection drops or a machine sleeps past the deadline, it
cancels the task with `ErrLeaseLost` and drops the lease locally. Reconnect
waits are jittered between half and all of the current backoff (1 s to 30 s).

### Event stream

`GET /v1/events`, with `?stream=` (repeatable) for only some streams. A value is
a whole name, or `KIND/*`, which matches each stream that starts with `KIND/`,
also one that does not exist yet; the two can be mixed. `KIND` has at least one
character and no `/` (a `/` inside it gets 400, so each filter seeks on an index), and `*` is special only as the last character after a `/`: any other
`*` gets 400 with a text, because a filter that never matches is worse than an
error. `%` and `_` have no special meaning. The filter is part of the database
query, not applied after it: the index `events_kind` (the first name of the
stream, then the position) lets the query read only the events of that kind after
the reader's place; the index `events_stream_pos` (stream, then position) does
the same for whole names, so a long stream is not read again from its start.

The SSE `id` is the event's id. With `Last-Event-ID` the stream goes on after that
event. Without it, it starts at the first event, or, with `?from=end`, after the
newest event that the log has when the request arrives; each later event is sent.
Other values of `from` get 400. `Last-Event-ID` wins when both are given, so a
reconnect goes on where it was. For an id that the log does not have, the Hub sends an
SSE event `reset` and starts at the first event.

It does the same for a client that has missed something that was [removed](#old-transcripts) from one of
the streams that it asked for, also in the middle of a connection, and before it sends anything from after the gap. Its
`Last-Event-ID` can be in the log still. A client that asks for other streams gets no `reset`, and neither does
one that began after the removal, as long as it stays connected. One that has got no event yet has nothing to forget, and gets
what is left.

A client that has no event to wait for learns at once that it is connected: with
`from=end`, or with a filter that matches nothing yet, the Hub sends the headers
and the comment `: connected` right away. With `from=end` the place in the log is
fixed before that comment, so an event that is written after the client saw it is
always sent. An idle stream sends a comment every 15 seconds, the first one only
after every event that the log had. It waits on the log's changed signal across
keepalives instead of re-reading the log for every keepalive.

### Snapshot

`GET /v1/snapshot` returns the open tasks and the newest event id at one
consistent read, in the shape of
[`snapshot.schema.json`](../../schema/snapshot.schema.json)
([ADR-0010](../adr/0010-serve-a-state-snapshot-beside-the-event-stream.md)).
The tasks are first those holding a slot, then the queue in run order; finished
tasks are left out. A client continues with `Last-Event-ID` set to the snapshot
`cursor` (nil while the log is empty). A change of the order has no event, so only the next snapshot
shows it. If that id is not in the log, the stream
sends `reset` as for any unknown id.

### The log of hubd

`GET /v1/logs` streams the lines that `hubd` logs, as server-sent events, for a paired browser, a client token or [the chief](chief-session.md#tools). The Hub
keeps the newest 1000 lines in memory, so a restart empties them. A line is cut after 4096 bytes. The stream starts with
a `: connected` comment and the newest `?last=N` lines, 100 by default and at most 1000, oldest first, and then sends each new
line. With `?follow=false` the answer ends after the lines that are there. The `data` of a message is the line as a JSON string, and its `id` is the generation of the Hub's log, a random name that is new at each start, a dash and the number of the line, which counts up from 1. A client that
sends the id back as `Last-Event-ID` gets the lines after it, so it can stop and go on without a gap, as far as the Hub
still keeps them. After a restart of the Hub the numbers begin again, so for an id of another generation the Hub says
`reset` and starts with the newest lines, however low the number is. The Hub checks that the token is active before each line, so a revoked client gets no more. A comment comes every 15 seconds on a quiet stream. 400: `last` is
no number from 0 to 1000, `follow` is neither `true` nor `false`, or `Last-Event-ID` is not a generation and a number. 404: the Hub keeps no log.

### Merge rules in the API

Only a paired browser can use these, for the same reason as [issues](#issues-in-the-api). What a rule does is in
[Deliveries](deliveries.md#merging-by-a-rule).

| Request | Answer |
| --- | --- |
| `GET /v1/merge-rules` | 200 with a `MergeRules`: each branch that a project at GitHub delivers to, with its projects and the rule that holds, and each rule whose branch no project has any more. 404: the Hub was started without `-deliveries` |
| `POST /v1/merge-rules` with a `SetMergeRule` | 200 with the `MergeRules` after it. With `upTo` the rule is turned on or changed, without it turned off, also when there is none. To turn one on, `seen` has to be the `changes` of the branch. 400: it is missing. 409: no project has the branch, the rule was changed since, or the id of the change is refused. 500: the Hub cannot tell whether it is done |

- The [id of a change](#deliveries-in-the-api) has the same rules here.
- When a 200 comes, no merge by the rule before is on its way, except one that GitHub never answered. So the answer can take as long as GitHub needs for the
  one that was.
- `merges` of a `Delivery` says what rules did about its commits.

### Stewards in the API

[Stewards](stewards.md), their notebooks, looks and ideas. All of them answer 404 when the Hub was started without `-deliveries`.

| Request | Who | Answer |
| --- | --- | --- |
| `GET /v1/stewards` | a paired browser or the token of the kind `chief` | 200 with a `StewardList`, which also has the projects at GitHub that no steward has |
| `GET /v1/stewards/{steward}` | the same | 200 with a `StewardPage`. The Hub asks GitHub for the kind of each repository, and says it when it gets no answer. 404: there is none |
| `POST /v1/stewards/{steward}` with a `SaveSteward` | the same | 200 with the `StewardPage` after it. The projects in `join` join, and the steward is made when there is none. Those in `leave` leave, and the others stay. 400: the name is not allowed. 409: another steward has a project, it is not at GitHub, or not of the steward's kind, a new one has no project, there are 50, or the id of the change is refused. 502: GitHub does not tell the kind |
| `POST /v1/stewards/{steward}/notebook` with a `SaveNotebook` | a paired browser | 200 with the `StewardPage` after it. 400: the text is too long. 403: a token. 409: there is none, the notebook has another version than `seen`, or the id of the change is refused |
| `POST /v1/stewards/{steward}/look` with a `LookNow` | a paired browser or the token of the kind `chief` | 200 with the `StewardPage`: a look at each of its repositories waits, or with `stop` those that wait or run have ended. 409: it looks already, or with `stop` it does not, it has no project or 20 open ideas, or the id of the change is refused |
| `POST /v1/stewards/{steward}/lines/{line}` with a `DecideLine` | a paired browser | 200 with the `StewardPage`: the suggested line is at the end of the notebook, or away. 403: a token. 409: somebody has decided on it already, the notebook has another version than `seen` or would be too long, or the id of the change is refused |
| `GET /v1/ideas` | a paired browser or the token of the kind `chief` | 200 with an `IdeaList`: the open ones in [their order](stewards.md#an-idea), those for later, and the last 20 that were decided on |
| `GET /v1/ideas/{idea}` | the same | 200 with an `IdeaPage`, with the text, what shows it, its digest, and why it cannot be picked. 404: there is none |
| `POST /v1/ideas/{idea}` with a `ChangeIdea` | the same | 200 with the `IdeaPage` after it. 409: it cannot get this state from the one that it has, its text stands already, or the id of the change is refused |
| `POST /v1/ideas/{idea}/pick` with a `PickIdea`, which has either the title and the text or the digest of both | the same | 200 with the `DeliverySummary`, as [for a new issue](#issues-in-the-api). 409: it is not open, has another text than the digest, names an issue, which starts as such, or names a weakness of a public repository. 502: GitHub does not answer |

A change of a steward, its looks, its lines or its ideas writes the event `steward.changed` to the stream `steward/<name>`. It has only the name: the pages then ask again.

### Taps in the API

What the [chief](chief-session.md#what-needs-a-tap) has asked the owner for. Only a paired browser decides.

| Request | Who | Answer |
| --- | --- | --- |
| `POST /v1/taps` with a `NewTap` | the token of the kind `chief` | 200 with the `Tap`, also when the same one waits already. Nothing has happened then. 400 or 409: it cannot be asked for, with the reason. 404: the Hub was started without `-deliveries` |
| `GET /v1/taps` | a paired browser or that token | 200 with a `TapList`: those that wait, and those decided in the last 24 hours |
| `GET /v1/taps/{tap}` | the same | 200 with a `TapPage`, the card: what GitHub says now, or what goes and comes in a notebook, and why it cannot be done when it cannot. 404: there is none. 502: GitHub cannot be asked |
| `POST /v1/taps/{tap}/approve` with a `DecideTap`, for a merge with the `level` on the card | a paired browser | 200 with the `TapPage`: it is done. 403: a token. 409: it cannot be done now, with the reason, or was decided already. 500: the Hub cannot tell whether it is done |
| `POST /v1/taps/{tap}/reject` with the same | a paired browser | 200 with the `TapPage`: nothing was done. 403 and 409 as above |

- The [id of a change](#deliveries-in-the-api) has the same rules here.
- `taps` of a `Home` and of a `Chat` has those that wait.

### Old transcripts

With `-keep-transcripts DAYS` the Hub removes the transcripts of work that ended more than so many days ago
([ADR-0026](../adr/0026-remove-only-the-transcripts-of-work-that-ended-long-ago.md)). **It is off
without the flag,** and what is removed cannot come back. It takes 7 days or more.

- **What goes:** the events of `task/<id>`, but not `turn.started` and `turn.finished`, which have the
  tokens, and not the last event. The events of the Hub all stay.
- **When:** the work has ended when the task has, and for a step when its delivery has. The age is from the
  later one. A delivery that waits for the owner keeps all its transcripts. The view `ended_work` in
  [`removals.sql`](../../internal/hub/store/removals.sql) is this rule.
- **Days are counted.** Once a day, the Hub writes the end of the log into the table `days`. Old is what had
  ended at the row from so many days before ([`OldTranscripts`](../../internal/hub/store/removals.go)). The time in an
  event says nothing. A day begins at least 24 hours after the last one, also over a restart, and a change of the time of day while the Hub runs makes none shorter. So nothing goes in the first DAYS days after the
  flag is there, and days without the Hub do not count. A start without the flag forgets the count.
- **How:** at the begin of each day, the oldest first, in transactions of at most 500
  events. The Hub's log says how many went. What fails is tried again the next day.
- **The table `removals`** has one row for each stream, written in the same transaction. Triggers refuse the
  deletion of an event without it and of one with tokens, and the row for work that has not ended.
- **A runner that repeats an event** of a task that has ended, and whose event was removed, gets `lease.lost`
  instead of an acknowledgement, and drops the lease. Nothing is stored.

### Access to a repository

`POST /v1/runner/git-access` with a `GitAccessRequest` gives a runner access to the
repository of a delivery, for a step that it holds the lease of
([ADR-0020](../adr/0020-give-a-runner-github-access-for-one-lease.md)). The answer is a
`GitAccess` with a new token, which the Hub does not keep.

| Answer | When |
| --- | --- |
| 200 | the access |
| 400 | the body breaks the schema |
| 403 | the task is no step, or it wants to push and is no `code` step |
| 404 | the Hub runs no deliveries |
| 409 | the runner does not hold this lease, or the task is cancelled |
| 502 | GitHub or the database did not answer; the runner asks again, up to 8 times |

### Tokens

`Authorization: Bearer`, never in the URL. A paired [browser](#browsers) has a cookie instead. A token is for clients, for one
runner or for one [updater](updater.md#the-token). Each endpoint takes one kind, and only the
[drain](#draining-the-hub) and the list of connected runners take two, a client's and an updater's, which opens nothing else: 401 for a missing, wrong or revoked
token, 403 for the wrong kind. The Hub stores a SHA-256 hash and compares it in
constant time. A runner connection checks for a revoked token at each message, and a runner's request for a
question of the [chief](chief.md#a-turn) again before it gets one.
An event stream checks before each event, so after a revocation at most the
event that is being written still goes out, and the stream ends.

The runner and [`hub`](cli.md) send their tokens only to the configured URL. A Hub URL
must use `https` or `wss`, or `http`/`ws` only when its host is loopback: a
plaintext URL for any other host is refused before connecting
([`internal/huburl`](../../internal/huburl/huburl.go)), and a plaintext loopback
connection bypasses any HTTP proxy while keeping the default transport's dial
timeout and idle connection limits. Neither follows a redirect. The runner, also
with the caller's own `HTTPClient`, logs it and tries the same URL again later.

### Browsers

A browser of the owner has a session instead of a token
([ADR-0022](../adr/0022-pair-each-browser-and-let-events-only-signal.md)). The
[web app](web-app.md) uses it.

- **Pairing.** `hubd browser NAME` prints a link with a code, and in a terminal its QR code. The
  code works once and for 10 minutes. `POST /v1/session` with a `NewSession` trades it for a
  session, which comes as a cookie, and answers with a `Session`. Pairing a name again ends the
  session that it had. The Hub keeps only hashes, in tables of their own.
- **What a session opens:** `GET /v1/home`, `GET /v1/events`, [`GET /v1/logs`](#the-log-of-hubd), `GET /v1/deliveries`,
  `GET /v1/deliveries/{delivery}`, a retry, a cancel and the order of a delivery, and
  [issues](#issues-in-the-api), [merge rules](#merge-rules-in-the-api), [stewards](#stewards-in-the-api), [its notifications](#notifications), and [changes of projects that need
  an approval](#changes-that-need-an-approval). What changes a delivery or decides on such a change needs a `changeId` and a body of the type
  `application/json`, as each `POST` and `DELETE` does. All else takes only tokens. A session in the header `Authorization` gets 403, and a request with
  that header is never taken for one of a browser.
- **The door.** Before the Hub looks at a code or a session, the request must have come in one of
  two ways. Any other gets 403 with the reason:

  | Way | `Host` | Cookie | Also |
  | --- | --- | --- | --- |
  | loopback, without TLS | the address of `-listen` with its port, and `localhost` for `127.0.0.1` and `[::1]` | `constellation` | |
  | the Hub's node on the tailnet | the node's full name | `__Host-constellation`, only with TLS | the device belongs to a user in `owner.tailnet` of the [settings](deliveries.md#settings) |

  The headers `Origin` and `Sec-Fetch-Site` must not name another page, and a `POST` must have
  the `Origin` of the Hub itself.
- **The end of a session:** `hubd token revoke browser NAME`, or after 400 days, when the browser
  drops the cookie. An open event stream ends as for a token.

## Operational notes

- `hubd token client NAME` and `hubd token runner -isolation sandbox NAME` print
  a token once. The runner command prints the runner id and token on standard
  output; its usage and flag help say that trust is stored on the Hub at
  registration and that runner labels are not trust. `hubd token updater NAME`
  prints a token for [the drain alone](updater.md#the-token), and `hubd token chief NAME` one for [the chief's service](chief-session.md#tools). `hubd token revoke
  client|runner|updater|chief NAME` ends the token.
- `hubd serve` listens on `127.0.0.1:8484`, without TLS. For other machines, give it
  [an address on the tailnet](#the-address-on-the-tailnet), or put a proxy with TLS in
  front of another address. `-limits FILE` reads the slot
  limits, and `-deliveries FILE` the [settings for deliveries](deliveries.md#settings). `-chief-socket FILE` is the socket of [the chief's service](chief-session.md).
- `-keep-transcripts DAYS` removes [old transcripts](#old-transcripts) for good. Make a copy of the database
  before you turn it on. The file does not get smaller, but the free space in it is used again. To
  give it back to the disk, stop the Hub and run `sqlite3 hub.db VACUUM`, which can need
  free space of twice the size of the file. The removal does not erase a secret: the bytes can stay in the file and
  in its copies.
- `-heartbeat TIME` sets the time between a runner's heartbeats, 5 seconds by
  default. A lease is three of them. A task goes on without a connection for one
  to two of them, so a longer time helps with unstable connections, and the task
  of a lost runner then waits longer for its next attempt.
- The database is `hub.db` with `-wal` and `-shm` beside it. `hubd serve`
  holds an exclusive lock on `hub.db.lock` and refuses to start while another
  `hubd serve` has it; the path is made absolute and symlinks are resolved
  before deriving the lock file, so a symlink and its target share one lock.
  Token and project commands do not take the lock and still work while it runs. Copy the
  database with SQLite's backup, or stop the Hub first.
- A runner whose messages break the contract, or that sends an event type
  it may not write, is disconnected. The Hub's log has the reason, and the hub
  client stops instead of trying again. The hub client refuses such a type from
  its `Executor` with the same `RunnerMayWrite`, so the task goes on.

### The address on the tailnet

With `-tailnet NAME`, the Hub joins the owner's tailnet as a node of its own
([ADR-0021](../adr/0021-serve-the-hub-on-a-tailnet-address-of-its-own.md)). It then serves the
same as on loopback, at `https://NAME.<tailnet>.ts.net` on port 443, and `-listen` takes only
an address of this machine.

1. In the tailnet's settings, turn on MagicDNS and HTTPS certificates. In its policy, make a
   tag for the Hub, and let only your devices and the runners reach port 443 of that tag.
2. Make an auth key with that tag, for one use. Put it in a file that only the Hub's user can
   read, and start the Hub with `-tailnet constellation -tailnet-key FILE`.
3. The log has `listening on the tailnet` with the address. Remove the file and the flag
   `-tailnet-key`: the node keeps its place there.

- **The node's private key** is in the folder `tailnet` beside the database, for the Hub's user
  only. Who has it can take the Hub's place on the tailnet. Keep it when the Hub moves, and
  never start two Hubs with it.
- **Without a place on the tailnet,** while the node waits for an approval, or when the tailnet
  gives out no certificates, the log says what to do. The Hub goes on with its work and serves loopback only. It does not log
  Tailscale's link to sign in, because whoever opens it first owns the node.
- **Browsers** on the tailnet need `owner.tailnet` in the [settings](deliveries.md#settings), and
  each one is [paired](#browsers) first.
- **A node without a tag** belongs to a user, and its key expires. The log warns about that.
- **No logs go to Tailscale.** A test compares the Hub's node with one that sends them.
- The very first request to a new address can take more than 30 seconds, while Tailscale gets the
  certificate, so a browser may have to try twice.

## References

- Rationale: [ADR-0038](../adr/0038-let-a-cancelled-or-closed-delivery-go-on-from-its-branch.md), [ADR-0037](../adr/0037-let-stewards-look-in-a-sandbox-and-only-return-ideas.md), [ADR-0035](../adr/0035-make-the-chief-a-claude-session-that-operates-constellation.md), [ADR-0034](../adr/0034-refine-an-issue-in-steps-that-read-the-code.md), [ADR-0007](../adr/0007-keep-hub-state-in-sqlite-through-a-pure-go-driver.md), [ADR-0008](../adr/0008-connect-runners-over-a-versioned-websocket-with-fenced-leases.md), [ADR-0009](../adr/0009-harden-the-hub-against-runner-loss-and-restarts.md), [ADR-0010](../adr/0010-serve-a-state-snapshot-beside-the-event-stream.md), [ADR-0011](../adr/0011-add-runner-protocol-v2-for-resent-offers.md), [ADR-0012](../adr/0012-end-a-task-one-heartbeat-before-its-lease.md), [ADR-0013](../adr/0013-stamp-events-only-in-the-hub-client.md), [ADR-0016](../adr/0016-pin-a-task-to-its-project-version-at-the-first-lease.md), [ADR-0020](../adr/0020-give-a-runner-github-access-for-one-lease.md), [ADR-0021](../adr/0021-serve-the-hub-on-a-tailnet-address-of-its-own.md), [ADR-0022](../adr/0022-pair-each-browser-and-let-events-only-signal.md), [ADR-0024](../adr/0024-notify-the-owner-through-the-browsers-push-service.md), [ADR-0025](../adr/0025-let-the-hub-merge-only-by-a-rule-of-the-owner.md), [ADR-0026](../adr/0026-remove-only-the-transcripts-of-work-that-ended-long-ago.md), [ADR-0032](../adr/0032-send-notifications-through-channels.md), [ADR-0033](../adr/0033-update-the-hub-when-its-runners-have-the-release.md)
- Contracts: [schema/README.md](../../schema/README.md), [api.schema.json](../../schema/api.schema.json), [project.schema.json](../../schema/project.schema.json), [runner.schema.json](../../schema/runner.schema.json), [events.schema.json](../../schema/events.schema.json)
- Beside it: [Plugin host](plugin-host.md), [Stewards](stewards.md), [Chief](chief.md), [Chief session](chief-session.md), and [Deployment](deployment.md), which puts the Hub on a machine, and the [Updater](updater.md) ([ADR-0023](../adr/0023-run-each-runner-in-a-vm-that-reaches-only-the-hub.md))
- Built in: [roadmap — Phase 1](../plans/roadmap.md#phase-1--hub-one-runner-one-agent)
- Built on it: [Deliveries](deliveries.md), from [ADR-0018](../adr/0018-deliver-changes-through-a-state-machine-in-the-hub.md), in [Phase 3](../plans/roadmap.md#phase-3--one-issue-to-a-ready-pull-request)
