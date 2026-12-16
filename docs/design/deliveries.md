# Deliveries

Living document. Rationale: [ADR-0018](../adr/0018-deliver-changes-through-a-state-machine-in-the-hub.md).
Contracts: [runner.schema.json](../../schema/runner.schema.json) (`Step` and
`StepResult`), [events.schema.json](../../schema/events.schema.json) (`delivery.state`)
and [schema/README.md](../../schema/README.md).

## Overview

A delivery takes one issue that the owner approved to a pull request that is ready for
a decision. Agents do the single steps, as tasks of the Hub. The engine in
[`internal/hub/delivery`](../../internal/hub/delivery/engine.go) decides what comes
next. It is a program, so it forgets nothing and does not stop to wait for a reminder.

```
            ┌── reads: tasks and their results ──  store (SQLite)
 engine ────┤
            └── reads: pull request, CI, diff ───  GitHub
    │
    ├── stores: the next state, its one next step, the evidence, the event
    ├── makes:  the task of the next step ──────►  scheduler ──► runner ──► agent
    └── changes: pull request, label ───────────►  GitHub
```

**What is built:** the engine, its record in the store, the two contracts, and GitHub:
the App, the label that starts a delivery, pull requests and CI. `hubd` starts them with
[`-deliveries`](#settings). Claude Code, Codex and pi do the steps, each in a
[sandbox](task-sandbox.md#runtimes). The rest of
[Phase 3](../plans/roadmap.md#phase-3--one-issue-to-a-ready-pull-request) is
[listed below](#not-built-yet).

## Design

### States

| State | What happens | Waits for | Then |
| --- | --- | --- | --- |
| `admitted` | The issue's text is stored | the engine | `planning` for `L1` and `L2`, else `coding` |
| `planning` | A steward returns a plan | its task | `coding` |
| `coding` | A coder commits, and the runner pushes | its task | `checking` |
| `checking` | The Hub reads the diff: the risk level, and what is wrong | GitHub | `verifying`, or `coding` with findings |
| `verifying` | A draft pull request opens. CI and the review run, for the same commit, and then the draft ends. For `L1` and `L2` a steward then checks the change against the issue | the task of the review, then CI | `ready`, or `coding` with all findings |
| `ready` | The pull request has `ready-for-human` | the owner | `merged`, `closed` or `coding` |
| `needs_owner` | Nothing, and the reason says why | the owner | where it stopped |
| `merged`, `closed`, `cancelled` | The end | nothing | |

- **The level.** An approval can bring the level that is expected. From `checking` on,
  the level of the real diff counts.
- **Findings are settled together.** `verifying` goes back to `coding` only when the
  review and CI have both spoken about the commit. A steward looks only at what the
  reviewer has passed.
- **A commit that nobody reported**, such as one that the owner pushed, leads back to
  `checking`, also from `ready` and `needs_owner`. No result of the old commit counts for
  it. While the coder works, only the runner is expected to push.
- **The label.** When CI and the reviews have passed, the Hub stores that a label is
  coming, sets `ready-for-human`, and then stores `ready`. When the owner takes the label
  away from a `ready` delivery, it stays away. When anybody else does, such as the
  triage workflow of frostyard/core
  ([ADR-0077](https://github.com/frostyard/core/blob/main/docs/adr/0077-bind-ready-for-human-to-the-head-commit.md)),
  the delivery needs the owner, who would not find the pull request without it. In every other state the Hub takes it away,
  also when the delivery has ended without a merge. When GitHub shows another commit or
  another base, the delivery is no longer `ready`, whether or not the label can be removed.
  GitHub cannot set a label for one commit only, so a push in the same moment can have it
  for a short time: the Hub looks at the commit before and after.
- **The base branch** is the one that the project had at the approval. A pull request that
  somebody sends to another branch needs the owner, because it was not checked for that one.
- **The end comes from GitHub.** When the pull request is merged or closed there, in any
  state, the delivery ends and its running task is cancelled.

### One next step

Each open delivery waits for exactly one of these. The database refuses a row with
none or with two (the `CHECK` in
[`deliveries.sql`](../../internal/hub/store/deliveries.sql)):

| `waits_for` | Has | When nothing comes |
| --- | --- | --- |
| `task` | a task and a limit | `needs_owner` after 24 h, and the task is cancelled |
| `event` | a limit | `needs_owner` after 15 min for what the Hub does at GitHub, such as the label, and after 1 h for CI |
| `owner` | a reason | it waits |

The other ways to `needs_owner`:

- **Rounds.** Findings remain after 3 coding rounds.
- **Tries.** 2 tasks for one step ended without a usable result: they failed, or
  returned nothing, a result of another kind or about another commit, or a result that
  lacks a field. The second task goes to the next model in the list, if there is one.
- **Blocked.** An agent returns `blocked`, with what only the owner can decide.
- **No new commit.** The coder answers findings without a commit. Its text is the reason.
- **Cancelled task.** Somebody cancelled the task itself. A commit that its coder has pushed
  is kept, and does not start the delivery again. The same holds for a coder that was given
  up.

### Who may start, retry and cancel

- **Admit** takes an approval only from the login that the engine has as its owner. An
  approval has a key, such as the id of the event that set a label. The store keeps each
  key, so the same approval never starts a second delivery. An issue has at most one open
  delivery.
- **The label.** The owner sets `ready-for-agent` on an open issue. The Hub reads each
  project's repository once a minute, and asks GitHub who set the label last. A label by
  anybody else starts nothing. The settings have the id of the owner's account, because a
  login can change hands, and an app can have the same one as a person. To start again after a delivery has ended, the owner takes
  the label away and sets it again.
- **Changed after the label.** When the title or the text changed after the owner set the
  label, nothing starts: the Hub takes the label away and says why in a comment. This also
  holds for a change by the owner, which can hide an earlier one by somebody else, for an
  issue that came from another repository, and for one that somebody else opened again. A
  change in the same second counts as later. What the Hub cannot see is a change
  that came shortly before the label, while the owner still looked at the old text.
- **What was approved never changes:** the title and the text of the issue are stored,
  and the database refuses an update of them. Agents get these, not the issue as it
  reads later.
- **The repository stays.** The issue must be in the repository of its project, and that
  project cannot get another repository while it has an open delivery.
- **Retry** works for `ready` and `needs_owner`. It gives a full set of rounds and goes
  on where the delivery stopped. A note from the owner goes to the coder as a finding, or
  to the steward when there is no plan yet. A `ready` delivery needs a note.
- **Cancel** ends the delivery and its task. The pull request stays open.

### GitHub

[`internal/github`](../../internal/github/app.go) is the only part that talks to GitHub.

- **Sign-in.** The App signs a proof with its private key and gets a token for one
  repository that ends after an hour. This token can read code and cannot push any. A
  runner gets tokens of its own, for one repository and one lease, see
  [ADR-0020](../adr/0020-give-a-runner-github-access-for-one-lease.md).
- **CI** counts the newest run of each workflow for each kind of event, the checks of other
  apps and the commit statuses, also those for what the merge would give. A workflow that
  could not start has no check, so the runs count and not only the checks. A coder gets
  each failed check as a finding, for a job with the log of the failed step.
- **When CI is over.** All have ended and there is at least one. A minute has passed since
  the first one began, since the pull request opened and since its draft ended, because
  GitHub starts them one after the other. And each check that the rules of the base branch
  require has passed. If the rule names an app, the check must come from it; a commit
  status does not say its app, so it counts only when the rule names none. A check that
  somebody started by hand does not count. The App cannot read an old branch protection:
  there, a check that never starts is not missed. A rule that requires a workflow of
  another repository needs the owner, because the Hub cannot tell whether it passed.
- **One pull request for a branch.** With a second one for the same commit, nobody can tell
  whose CI it is, so the delivery waits and then needs the owner.
- **Not CI:** the job `pr-triage` of frostyard/core, which judges CI.
- **The draft ends** when the reviews have spoken and before the last look at CI, because
  some workflows start only then.
- **A conflict with the base branch** goes to the coder, since GitHub then starts no CI.
- **In `ready`** the Hub no longer reads CI. A check that fails later, for example because
  somebody ran it again, shows on the pull request only.
- **The diff** must be complete, and all its parts are about one commit of the base. GitHub lists at most 300 files for a comparison, so a
  larger change needs the owner.
- **Limits.** When GitHub asks for a pause, the Hub sends nothing more for that account's
  repositories until it is over, at most an hour.
- **No redirects.** A repository that was renamed is not followed: the project needs its new
  address.

### Models

Each kind of step has a list of models, the preferred one first. The reviewer is the
first one that is of no vendor that may have written code since the last commit that a
review has read. Nobody says what is in a commit that was not reported, so every vendor
that wrote code for this delivery counts for it.

A coder without a usable result counts too, unless its runner ended the only attempt itself
and named no commit: a runner names each commit that it pushed or may have pushed, also when
the step then fails or is cancelled. Whether that commit is there, only GitHub says. So a coder whose runner was lost, or whose task was given up, counts
until a new commit is there. A task that never ran does not count, and one whose record
cannot be read does. The engine does not start when a coder in the list has no reviewer of
another vendor. When none is left for a commit, the delivery needs the owner.

### When a plan is used up

A task that ends at the [limit of a plan](task-sandbox.md#runtimes) is no failed try. The Hub
pauses the provider of its model for the time that the runner told, but for at least 1 min and
at most 6 h: `claude`, `codex`, or the provider of a model of pi. The next task of the step is
for the first model in the list that fits and is not paused. When all are paused, it is for
the one that comes back first, and waits in the queue with the reason. All tasks of the step
that come after a limit share the time limit that the first one had, also when the engine has
to look for a commit at GitHub in between, so the owner hears of a step that waits too long. A queued task of somebody else for the same provider waits too, and
the pause stays after a restart of the Hub.

### Results

A task of a delivery carries a `step`: its kind, the branch and the commit to start from.
It ends with a `result` beside its summary. The Hub trusts nothing in it: it checks that
the fields for the kind are there and that a review is about the current commit, and
reads the diff from GitHub itself. What each step, check and CI run said about a commit
is kept as evidence and never changes.

### Restarts

- **Stored first.** A change of a delivery, the task that it makes, its evidence and its
  event are one transaction. A change that starts from an older form of the row is
  refused.
- **Looked up before done.** The branch is named after the issue and the delivery, so the
  engine finds its pull request before it opens one. It looks at the title, the text and
  the label before it sets them.
- **A retry after a lost coder** first looks on the branch for its commit, so the next
  coder starts from it. When GitHub does not answer, the retry is refused and changes
  nothing.
- **One at a time.** A retry or a cancel waits until the engine has done what it does with
  the same delivery at that moment. What it does at GitHub takes at most a minute. So
  nothing is done at GitHub for a delivery that the owner has already cancelled, except
  that its label goes.
- **A short delay at GitHub is no push.** When GitHub shows a commit that the delivery was
  at before, the engine waits 2 min. After that, somebody went back to it.
- **A result needs no GitHub.** What a task returned is stored first, also while GitHub is
  down. Only a coding task without a usable result has to ask GitHub for its commit.
- **Late is not lost.** After a long stop of the Hub, the engine first looks whether what
  it waited for has come, and only then at the limit. A task that ends in the moment at
  which the engine gives it up still counts.
- **A commit without a report.** When a coding task fails after its push, the next one goes
  on from that commit.

A test kills the Hub before and after each change at GitHub and after each task that
it makes, in a delivery that goes through every state. Another lets the runner die in
each step. Each ends the same, with one pull request.

## Operational notes

### Settings

`hubd serve -deliveries FILE` reads this JSON. Without it, labels start nothing.

```json
{
  "owner": { "login": "ann", "id": 1234567 },
  "label": "ready-for-agent",
  "app": { "id": 1234567, "key": "app.private-key.pem" },
  "models": {
    "plan":   [{ "runtime": "claude", "id": "opus" }],
    "code":   [{ "runtime": "claude", "id": "opus" }, { "vendor": "deepseek", "provider": "deepseek", "id": "…" }],
    "review": [{ "runtime": "codex", "id": "…" }, { "runtime": "claude", "id": "opus" }],
    "accept": [{ "runtime": "claude", "id": "opus" }]
  }
}
```

- `owner` is the one person whose label counts. `gh api user --jq .id` prints the id.
- `label` can be left out. A relative `key` counts from the folder of the file. The Hub
  refuses a key that other accounts of the machine can read.
- `models` has a list for each kind of step, the preferred one first. `runtime` is `claude` or
  `codex`, whose vendors are known: `anthropic` and `openai`. Without it the model is one of
  pi: `provider` is the name that pi has for it, and `vendor` says who made the model, also
  when somebody else runs it. Write each vendor in one way. A list cannot have a model twice.
- **The App** needs these permissions for repositories: read and write for contents, issues,
  pull requests and workflows, and read for actions, checks and commit statuses. It needs no
  webhook. It must be installed on each repository.
- **A repository with two projects:** labels start nothing in it, and the Hub's log says so.

### What can go wrong

- **Follow one delivery:** its `delivery.state` events are in the stream
  `delivery/<id>`, with the state, what it waits for and until when, the reason, the
  round, the level, the commit and the pull request.
- **GitHub is down:** each delivery tries again every 30 s, and needs the owner after the
  limit. The reason has GitHub's last error. A retry goes on at the same place.
- **One broken delivery** does not hold up the others. The Hub's log has its id, with
  `delivery cannot go on`, `delivery cannot be read`, or `delivery moves without an end`
  when it made 20 moves in one pass. After that it pauses for 30 s.
- **The label of an ended delivery cannot be removed:** the Hub tries every 30 s, and only
  its log says so.
- **The owner removes the label while the Hub is down**, in the moment between the label
  and the store of `ready`: the Hub sets it once more. It cannot tell this from a label
  that was never set.

### Not built yet

- The checks of the diff, and the project's own gate. Until then each delivery stops at
  `checking` and needs the owner, with the reason `this Hub cannot check a change yet`.
- The status page and `hub delivery`.

## References

- Rationale: [ADR-0018](../adr/0018-deliver-changes-through-a-state-machine-in-the-hub.md), [ADR-0020](../adr/0020-give-a-runner-github-access-for-one-lease.md)
- Contracts: [runner.schema.json](../../schema/runner.schema.json), [events.schema.json](../../schema/events.schema.json), [schema/README.md](../../schema/README.md)
- Beside it: [Hub core](hub-core.md), [Task sandbox](task-sandbox.md)
- Built in: [roadmap — Phase 3](../plans/roadmap.md#phase-3--one-issue-to-a-ready-pull-request)
