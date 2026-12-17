# Command-line client

Living document. Rationale: [ADR-0016](../adr/0016-pin-a-task-to-its-project-version-at-the-first-lease.md),
[ADR-0026](../adr/0026-remove-only-the-transcripts-of-work-that-ended-long-ago.md) (old transcripts),
[ADR-0031](../adr/0031-let-the-owner-approve-what-weakens-a-project.md) (changes of projects),
[ADR-0038](../adr/0038-let-a-cancelled-or-closed-delivery-go-on-from-its-branch.md) (reopen).
Contracts: [api.schema.json](../../schema/api.schema.json), [project.schema.json](../../schema/project.schema.json),
[events.schema.json](../../schema/events.schema.json).

## Overview

`hub` saves projects on the Hub, starts tasks and follows them, and shows, retries and cancels
deliveries. It uses only the Hub's HTTP API with a client token, so it runs on any machine that
can reach the Hub.

```
project.yaml ──► hub project apply ──► Hub: registry
prompt ────────► hub task new ───────► Hub: queue ──► runner
terminal ◄────── hub tail ◄─────────── Hub: event stream
terminal ◄─────► hub delivery … ◄────► Hub: deliveries
```

```sh
export CONSTELLATION_HUB=https://hub.example.com
hub project apply -f project.yaml -reason "use the GPU runners"
task=$(hub task new -project web -model anthropic/claude-sonnet-5-5 "fix the build")
hub tail "$task"
```

## Design

- **[`cmd/hub`](../../cmd/hub/main.go)** reads the arguments, turns YAML into JSON
  and prints.
- **[`internal/client`](../../internal/client/client.go)** speaks to the Hub.
  [`tail.go`](../../internal/client/tail.go) is the event stream.
- **[`internal/huburl`](../../internal/huburl/huburl.go)** decides which Hub URL is
  allowed and makes the HTTP client. The runner uses the same code.

### Token and address

The token comes only from the environment variable `CONSTELLATION_CLIENT_TOKEN`.
There is no flag for it, because other users of a machine can read the arguments
of a process. No output has it: each message for the user goes through a filter
that replaces a token, also one that was given as an argument by mistake.
Processes of the same user can read the environment, so do not use `hub` as the
user that runs a runner.

The address is `-hub`, else `CONSTELLATION_HUB`, else `http://127.0.0.1:8484`.
The [rules of the Hub core](hub-core.md#tokens) apply: plaintext only to a
loopback address and not through a proxy, and no redirect is followed.

### Commands

| Command | What it does |
| --- | --- |
| `hub project apply -f FILE` | Saves the spec in a YAML or JSON file. Prints `web: saved as version 2`, or `web: unchanged, still version 2`. A change that [weakens the project](hub-core.md#changes-that-need-an-approval) is not saved: it prints `web: not changed yet. This waits for the owner's approval`, each field with the reason, and how the owner approves it, and exits with 5. The same file again finds the same proposal, as long as nobody has decided on it and the project has no newer version; another file replaces it |
| `hub project get NAME` | Prints the current version as YAML, or the one that `-version N` names. The output can be applied again |
| `hub task new -project NAME -model PROVIDER/ID PROMPT` | Queues a task and prints its id. `-model-file FILE` takes a whole `Model` of the sidecar contract instead of `-model`; `-agent ID` names another agent than `coder` |
| `hub task list` | Prints the tasks that have not ended, oldest first: the id, the state, the project and how long ago it was made, and below it the reason when there is one. Says `no tasks that have not ended` when there is none. Text that an agent wrote is cleaned as in `hub delivery list` |
| `hub task cancel TASK` | Cancels a task that is queued or running and prints its state after that. A queued task is `cancelled` at once; a running one shows `running, cancelling` until its runner has stopped. A task that has ended or does not exist is an error (exit 1). A task that is a step of a delivery is refused with the advice to use `hub delivery cancel`, because the delivery would start it again |
| `hub tail TASK` | Prints the task from its first event until it ends |
| `hub delivery list` | Prints the open [deliveries](deliveries.md) and the last 50 that have ended, what needs you first |
| `hub delivery show DELIVERY` | Prints all about one: its state, the plan, the open findings, the notes of a passing review, one line for each task and what each step and check said. A task's line has its step, round, state, model, time and tokens, with `at least` before the tokens when the sum is not complete (for example `code  round 2  done  claude/opus  4m12s  at least 81234 tokens`). When a [merge rule](deliveries.md#merging-by-a-rule) has taken up one of its commits, it says what came of that |
| `hub delivery retry DELIVERY` | Lets one go on that waits for you. `-note NOTE` tells the coder what to do, or the steward when there is no plan yet. Without it, the same step is tried again, such as waiting for CI |
| `hub delivery reopen -note NOTE DELIVERY` | Takes a delivery up again that was cancelled, or whose pull request was closed, from its branch and with the same pull request ([Deliveries](deliveries.md#who-may-start-retry-and-cancel)). The note is required and says what to do differently; `-note -` reads it from the standard input. A merged one cannot be taken up again. With no note it exits with 2. After it, no merge rule merges the delivery, because a client token may be an agent's |
| `hub delivery cancel DELIVERY` | Ends one and its task. The pull request stays open, and `hub delivery reopen` can take the delivery back |
| `hub drain start [-for DURATION] REASON` | [Drains the Hub](hub-core.md#draining-the-hub): no task is leased to a runner until the time comes, and the running ones go on. `DURATION` is such as `90m` or `2h`, from 1 ms to 24 h, and 1 h without `-for`. A second start replaces the first. Prints what `show` prints |
| `hub drain end` | Ends the drain, so the waiting tasks start. Without a drain it changes nothing |
| `hub drain show` | Says whether a drain is on, since when, until when, why, and how many tasks still run; else `no drain` and the number of tasks that run |

`-` as a file, prompt or note reads the standard input. The file of `project apply` is
one YAML or JSON document. A repeated key is an error, and a date stays text. JSON
goes to the Hub as it is, with every `\u` escape that JSON allows, also the pairs
that stand for one character. The Hub, not the client, checks the spec against the
schema, and its answer names the field that is wrong.

### Following a task

`hub tail` reads the streams `task/<id>` and `task-state/<id>`. It keeps the id of
the last event that it printed and sends it as `Last-Event-ID` after a lost
connection, so it prints each event once and leaves none out, unless the Hub says `reset` (below). It uses an event
only when all of it has arrived.

- It connects again 1 second after a connection ended, then after twice as long
  each time up to 30 seconds. A connection that is silent for 45 seconds, three of
  the Hub's keepalives, counts as lost.
- It stops with an error when the first connection fails, when the Hub refuses a
  request (status below 500), and when an event breaks its contract.
- The Hub sends all the events that it has before its first keepalive. When none
  came by then, the Hub has no such task.
- When the Hub no longer knows the last event, such as after a restored backup,
  or has [removed](hub-core.md#old-transcripts) something after it,
  it sends `reset`. `hub tail` says so and prints the task from its start.
- When the numbers of the events in `task/<id>` have a hole, the Hub has removed an
  [old transcript](hub-core.md#old-transcripts). `hub tail` says on the standard error how many events are missing.

The start of each line says who wrote it:

| Start | Line |
| --- | --- |
| `[state]` | The Hub: the task's new state and its reason |
| <code>&#124; </code> | The agent's answer |
| `$ ` | A tool call with its arguments |
| `> ` | What the tool printed. The sidecar cuts long output |
| `= ` | How the call ended |

The model's thinking is not shown. Text from the Hub and from the agent has its
control and invisible format characters replaced by escapes such as `\u001b`, so it
cannot move the cursor, change the window or the clipboard, or write a line in the
Hub's name. A long line wraps in the terminal, and its second row has no mark. So a
script and a careful reader use the exit code.

### Deliveries

`DELIVERY` is an id, `PROJECT#ISSUE` or `OWNER/REPO#ISSUE`, such as `web#57`. An issue stands for
its open delivery, or else for the last one that has ended. The command finds it in the same list
as `hub delivery list`, so an older one needs its id.

- [What a retry and a cancel do](deliveries.md#who-may-start-retry-and-cancel) is decided by the
  Hub. It refuses a retry of a delivery that does not wait for you, and one of a ready delivery
  without a note. The command itself refuses a note with a token of the Hub in it, because the
  note goes to an agent.
- They wait up to 3 minutes for the answer. When none comes, the Hub may have done it:
  `hub delivery show` says so.
- In the output of `show`, each line of a text that a person or an agent wrote starts with
  <code>&#124; </code>, or is the one-line title of a finding after `- `.

### Exit codes

| Code | Meaning |
| --- | --- |
| 0 | The command worked; for `hub tail`, the task is done |
| 1 | An error, such as a refused spec or a Hub that cannot be reached |
| 2 | Wrong usage |
| 3 | `hub tail`: the task failed |
| 4 | `hub tail`: the task was cancelled |
| 5 | `hub project apply`: nothing is changed yet, because the change waits for the owner's approval |
| 130 | An interrupt |

## Operational notes

- `hubd token client NAME` on the Hub's machine prints a client token once.
- Update `hub` together with the Hub. One from before the approvals says of a change that waits only
  that the answer is no `api.ProjectVersion`, and exits with 1, though the Hub has stored the proposal.
- No command says what became of a change that waited. `hub project get NAME` shows the current version,
  and `GET /v1/project-proposals/{proposal}` the [decision](hub-core.md#changes-that-need-an-approval).
- An interrupt of `hub tail` does not touch the task. Run it again to see the task
  from its start.
- A task that waits shows why in its `[queued]` line, such as
  `no runner with labels tool:podman`.
- While a drain is on, a queued task shows `the Hub drains, no task starts until …` in its
  `[queued]` line and in `hub task list`.
- `hub task list` shows the steps of deliveries too; only `hub delivery cancel` can end one.
- A request other than the event stream and a change of a delivery or a task ends after 30 seconds. When `hub task new`
  ends that way, the task may have been created.

## References

- Rationale: [ADR-0038](../adr/0038-let-a-cancelled-or-closed-delivery-go-on-from-its-branch.md), [ADR-0016](../adr/0016-pin-a-task-to-its-project-version-at-the-first-lease.md), [ADR-0026](../adr/0026-remove-only-the-transcripts-of-work-that-ended-long-ago.md), [ADR-0031](../adr/0031-let-the-owner-approve-what-weakens-a-project.md)
- Contracts: [schema/README.md](../../schema/README.md), [api.schema.json](../../schema/api.schema.json), [project.schema.json](../../schema/project.schema.json), [events.schema.json](../../schema/events.schema.json)
- Built in: [roadmap — Phase 1](../plans/roadmap.md#phase-1--hub-one-runner-one-agent)
- The commands for deliveries: [roadmap — Phase 3](../plans/roadmap.md#phase-3--one-issue-to-a-ready-pull-request)
- The Hub's side: [Hub core](hub-core.md), [Deliveries](deliveries.md)
