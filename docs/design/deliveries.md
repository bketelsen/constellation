# Deliveries

Living document. Rationale: [ADR-0018](../adr/0018-deliver-changes-through-a-state-machine-in-the-hub.md),
for merges by the Hub [ADR-0025](../adr/0025-let-the-hub-merge-only-by-a-rule-of-the-owner.md)
for changes of a project [ADR-0031](../adr/0031-let-the-owner-approve-what-weakens-a-project.md)
and, for taking an end other than a merge back, [ADR-0038](../adr/0038-let-a-cancelled-or-closed-delivery-go-on-from-its-branch.md).
Contracts: [runner.schema.json](../../schema/runner.schema.json) (`Step` and
`StepResult`), [events.schema.json](../../schema/events.schema.json) (`delivery.state`),
[api.schema.json](../../schema/api.schema.json) (`Delivery` and what belongs to it)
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
    └── changes: pull request, label, merge ────►  GitHub
```

**What is built:** the engine, its record in the store, the two contracts, and GitHub:
the App, the label that starts a delivery, pull requests and CI. The
[checks](#checks-of-a-change) are there too, the [home page](#on-the-home-page), and [merging by a rule](#merging-by-a-rule). `hubd` starts them all with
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
| `verifying` | A draft pull request opens. CI and the review run, for the same commit, and then the draft ends. For `L1` and `L2` a steward then checks the change against the issue | the task of the review, then CI, then the merge if a [rule](#merging-by-a-rule) has it | `ready`, or `coding` with all findings that ask for a change, or `merged` |
| `ready` | The pull request has `ready-for-human` | the owner | `merged`, `closed` or `coding` |
| `needs_owner` | Nothing, and the reason says why | the owner | where it stopped |
| `merged` | The end | nothing | |
| `closed`, `cancelled` | The end, which the owner can take back | nothing | `coding` or `planning`, with [a reopen](#who-may-start-retry-and-cancel) |

- **The level.** The issue can have the label `level:L1` to `level:L4`, or `risk:high`, which
  counts as `L2`. The strictest one is the level that is expected, so it decides whether a
  steward plans the change. From `checking` on, the [level of the real diff](#checks-of-a-change)
  counts. A change that turns out to be `L1` or `L2` then gets no plan any more, but it gets
  the steward's check.
- **Findings are settled together.** `verifying` goes back to `coding` only when the
  review and CI have both spoken about the commit. A steward looks only at what the
  reviewer has passed.
- **A commit that nobody reported**, such as one that the owner pushed, leads back to
  `checking`, also from `ready` and `needs_owner`. No result of the old commit counts for
  it. While the coder works, only the runner is expected to push.
- **The label.** When CI and the reviews have passed, and the Hub does not [merge by a rule](#merging-by-a-rule), it stores that a label is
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
| `event` | a limit | `needs_owner` after 15 min for what the Hub does at GitHub, such as the label, and after 1 h for CI. For a merge by a rule see [there](#merging-by-a-rule) |
| `owner` | a reason | it waits |

The other ways to `needs_owner`:

- **Rounds.** Findings that ask for a change remain after 3 coding rounds.
- **Tries.** 2 tasks for one step ended without a usable result: they failed, or
  returned nothing, a result of another kind or about another commit, or a result that
  lacks a field. The second task goes to the next model in the list, if there is one.
- **Blocked.** An agent returns `blocked`, with what only the owner can decide.
- **No new commit.** The coder answers findings without a commit. Its text is the reason. The
  exceptions are findings of the checks: another title or text goes to `checking` again, and so
  does a commit whose failed gate passes now. A gate that fails again on the same commit goes to
  the owner at once, with what the coder says about it.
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
  login can change hands, and an app can have the same one as a person. To start again from nothing after a delivery has ended, the owner takes
  the label away and sets it again. To go on from the branch of one that was cancelled or closed, the owner [reopens it](#who-may-start-retry-and-cancel) instead.
- **Changed after the label.** When the title or the text changed after the owner set the
  label, nothing starts: the Hub takes the label away and says why in a comment. This also
  holds for a change by the owner, which can hide an earlier one by somebody else, for an
  issue that came from another repository, and for one that somebody else opened again. A
  change in the same second counts as later. What the Hub cannot see is a change
  that came shortly before the label, while the owner still looked at the old text.
- **The web app.** A [page](web-app.md#design) shows an open issue, and the owner starts it there
  with the session of a paired browser. This is an approval by the owner too, so a client token
  cannot do it, and what [the chief](chief-session.md) starts is marked. The page sends the digest of the repository, the title and the text that were on the screen, and
  the Hub reads the issue again: when it has changed or is closed, or the project has another
  repository, nothing starts. A [new issue](chief.md#a-new-issue) that the owner opens from a draft of the chief starts in the same way, with the title and the text of the request, and so do an issue that the owner [has refined](chief.md#refining-an-issue) and an [idea of a steward](stewards.md#to-pick) that they pick. The store keeps
  the id of the request as the key of the approval, with the name of the browser. The labels of the
  issue give the expected level at that moment. The label `ready-for-agent` is not needed and not
  set. Unlike a label, a start names the project, so it also works in a repository of more than one.
- **What was approved never changes:** the title and the text of the issue are stored,
  and the database refuses an update of them. Agents get these, not the issue as it
  reads later.
- **The repository stays.** The issue must be in the repository of its project, and that
  project cannot get another repository while it has an open delivery. Another repository or branch, and a
  gate that goes or changes, but for a hint that becomes required, [need the owner's approval](hub-core.md#changes-that-need-an-approval) at any time.
- **Retry** works for `ready` and `needs_owner`. It gives a full set of rounds and goes
  on where the delivery stopped. A note from the owner goes to the coder as a finding, or
  to the steward when there is no plan yet. A `ready` delivery needs a note.
- **Reopen** takes a delivery up again that is `cancelled` or `closed`. One that is `merged` cannot be, and neither can one whose
  pull request was merged in the meantime. A note is required. It goes to the coder as a finding "From the owner", with the findings
  that were open at the end, and the delivery gets a full set of rounds ([ADR-0038](../adr/0038-let-a-cancelled-or-closed-delivery-go-on-from-its-branch.md)).
  - It goes on with the same branch, the same pull request and the same approved title and text, and to the end of the [order](#the-order-of-the-work).
  - With a commit on the branch, the next step is `coding`, from the newest commit of the branch. That can be one that nobody
    reported, so the rules for such a commit apply: no result of an older commit counts, and every vendor that may have written it
    does not review it. Without a commit it goes on as a retry does for a delivery without code: to the steward with the note when
    it needs a plan and has none, else to the coder.
  - When its pull request was closed, the Hub opens the same one again at GitHub first, because the engine ends an open delivery
    whose pull request is closed. Asked again after a stop between GitHub and the store, it finds the pull request open and
    stores the delivery: there is never a second pull request. An admission for the same issue waits for the reopen (one lock for each issue, taken after the one of the delivery), and then gets the reopened delivery. The label `ready-for-human` stays off until it is `ready` again.
  - It is refused, and nothing changes in the store or at GitHub, when the delivery is open or merged; the issue has another open
    delivery or is closed; the project is gone or has another repository or base branch than at the approval; the delivery had a commit
    and its branch is gone; GitHub does not open the pull request again, with GitHub's reason, or does not answer; or the note is empty.
    A conflict with the base branch is no reason: the coder gets it.
  - After a reopen by the chief or with a client token no merge rule merges the delivery, as after a retry with a note from there.
- **A note with a client token** is not surely the owner's, so no [merge rule](#merging-by-a-rule) merges that
  delivery after it, and none from before there were rules, because the Hub did not store this then.
- **The chief** can start an issue too, with [a token of its own](chief-session.md#tools). The owner has asked it for work, and may not have read this text. So
  no merge rule merges such a delivery, and none that the chief has let go on, with a note or without one.
- **Cancel** ends the delivery and its task. The pull request stays open. [Reopen](#who-may-start-retry-and-cancel) takes it back. While the Hub waits for the answer to a
  [merge](#merging-by-a-rule), it asks GitHub first, and the delivery ends as merged if GitHub has done it by then.
- **How.** [`hub delivery retry`, `reopen` and `cancel`](cli.md#deliveries) do it, with a
  client token, and so does the page of a delivery in the [web app](web-app.md), with the session
  of a paired browser. Both can do the same, except that a token can be an agent's, as said above. The Hub does not ask who the person is: who has such a token can already
  start any task, and a paired browser is the owner's. Its log has the name of the token or the
  browser.

### The order of the work

Each delivery has a place, which is stored, and a new one goes to the end. When steps of several
deliveries wait for a runner, the one whose delivery comes first starts first
([the queue](hub-core.md#scheduler)). The owner changes it on the
[home page](web-app.md#what-the-owner-sees) with "Do this first". Any order can be reached with that. [The chief](chief.md#the-order) can change it when
the owner asks, and one tap puts the old order back.
A step that the Hub starts in the same moment can still be the one of the old order.
The limits stay as they are, a running task is never stopped for another, and a first step that no
runner can take does not hold up the others.

### Checks of a change

These are programs, and no model has a say in them. What they find goes to the coder in one
round, before a pull request opens and before a reviewer spends anything.

- **The project's gates.** A [project spec](../../schema/project.schema.json) names commands in
  `gates`, such as `make verify`. After the push, the runner runs each one
  [on the commit](task-sandbox.md#the-projects-gates), and the result of the step has what it
  said. A required gate that passed a commit and fails on it later counts as failed. A gate with
  `required: false` is only a hint: its failure is kept as a note. When the
  runner says nothing about a gate, the result of the step cannot be used. A coder is told
  at the start which commands will run. On a commit that no coder reported, such as one that the
  owner pushed, no gate runs: CI and a review decide, and the text of the pull request says so.
- **The risk level.** [`internal/hub/checks`](../../internal/hub/checks/risk.go) has the rules
  of frostyard/core
  ([spec](https://github.com/frostyard/core/blob/main/docs/specs/risk-paths.md)): the strictest
  level of all changed paths counts, with both names of a renamed file, and the floor of the
  organization for words such as `signing`. It reads `.github/risk-paths.json` from the base
  branch, so no change makes itself less strict. Without the file, a path is `L3` or what the
  floor says. A file that is not valid makes each change `L1`: nobody knows how strict it was
  meant to be, and the change that repairs it must be possible. The level is the one at the time of
  the check: a list that becomes stricter on the base branch later counts from the next check on,
  and not for a commit that was checked already, except for a [merge by the Hub](#merging-by-a-rule). The vendored code of core,
  which sets the label in CI, and the Go code here are tested with
  [the same cases](../../internal/hub/checks/testdata/levels.json).
- **The size.** More than 2000 new lines are a finding that names the largest files. It comes
  only once for each delivery, because the coder can have a good reason. A change without any
  difference to the base is a finding too.
- **The title** must be a Conventional Commit. The messages of the commits are not checked:
  the runner pushes no rewritten history, so a coder could never settle such a finding. With
  a squash merge, the title is what stays.
- **The length.** The text can have 50,000 characters, because GitHub has a limit and the Hub adds
  some lines.
- **Closing words.** The title and the text may not close another issue than the approved one, also not
  as `GH-9`, without a space or with an unusual one.

### Merging by a rule

Without a rule the Hub merges nothing by itself, and there is none until the owner turns one on in the
[web app](web-app.md#merge-rules), or taps the [card](chief-session.md#what-needs-a-tap) of one that the chief has asked for. The same kind of card merges one pull request once. All conditions and the reasons are in
[ADR-0025](../adr/0025-let-the-hub-merge-only-by-a-rule-of-the-owner.md). In short:

- **A rule** is for one branch of one repository and goes up to `L4`, or up to `L3` for both. `L1` and `L2` are always the
  owner's. It stays when its project moves away, and a project that comes to its branch
  [needs an approval](hub-core.md#changes-that-need-an-approval). A delivery keeps the branch that it was started for.
- **When.** At the point where the Hub would set the label, a rule that holds takes the commit up, once. This is
  stored first. The delivery stays in `verifying` and waits for the merge, without the label. A delivery that is
  `ready` already stays the owner's.
- **The last look.** Each pass of the engine looks again at the pull request, its reviews and its CI, then at the rule, the
  diff and its level. With the token for the merge in hand it looks once more at the pull request and its base, and at what GitHub says about a merge. Labels count there too: one on the issue or the pull
  request that asks for a stricter level than the rule's leaves the commit to the owner. Then it asks for a squash of exactly this commit.
- **The message** is the Hub's own: the checked title, the line that closes the issue, and the address of the pull request. A title
  with square brackets or `***` is the owner's to merge, because commands such as `[skip ci]` stand there.
- **Not now** for what can pass by itself, such as a base that has just changed: every 30 s for 15 minutes. After that, and at once for
  what only a person can change, the commit is the owner's: the label is set, and the reason of `ready` goes on with `The Hub did not merge it: …`.
- **CI that runs again** and does not end in that time, or a GitHub that does not answer, leads to `needs_owner` as for any
  other step. A retry goes on with the merge, with an hour of time.
- **A restart or a lost answer:** the next pass sees the pull request first, and whether it is merged.
- **The record** is in the tables of [`merges.sql`](../../internal/hub/store/merges.sql): the rules that held once, with who turned
  them on and off, and for each commit its rule, when GitHub was first asked (stored right before the request, so also when the Hub stopped in between) and why it is the owner's after all. The log of the Hub has
  a line `the Hub merges` for each request.

### What each agent knows

An agent starts fresh at each step, so its prompt has what the last ones found out. The two steps of a steward also get [the notebook](stewards.md#the-notebook) of the one that looks after the repository, if there is one.

| Agent | Beside the issue as it was approved |
| --- | --- |
| Steward, for the plan | the notebook, and the owner's note, if there is one |
| Coder | the plan, the title and the text until now, each finding that is open, and the project's gates |
| Reviewer, and steward for the check, who also has the notebook | the plan, the command that shows the whole difference, the coder's title and text as a claim, the paths that are `L1` or `L2` and why, and what the last review of an older commit asked for |
| Each, at a second try | why the first one was of no use |
| Each, when there is a pull request | its number, because a repository can ask for it in a file and no agent can look it up |

A reviewer asks for a change only when it can name what goes wrong without it, and when that
can happen in real use or through an attacker. A later reviewer gets the last commit that a
reviewer has read, and whether it passed. It still reads the whole change, and what the last
review asked for must be settled. But for anything else in the older part it asks for a change
only when that does real harm; when nothing must change it returns the rest with its pass, and
`hub delivery show` has it. Without this rule each round could start on something that was
there from the first one. It ignores the rule when the branch does not contain that commit any
more. The steward passes a change in which only small things are left that mislead nobody, and
names them: `hub delivery show` has them. After a review or the steward has sent a commit
back, each later coder is told to look for what the repository asks for after a blocking
finding, beside the fix, and to say what it added. It gets the title of each such finding
until then, with the commit.

The text of the pull request ends with the line that closes the issue, the level, and at most
the first 50 paths that are `L1` or `L2`, or as many as fit in 10,000 bytes, each with the
reason that the repository gives. The coder, the reviewer and the steward are told so, because
the text that they see does not have that part yet. The title and the text belong to a commit:
each result is stored with those of its time. When somebody sets the branch back to an older
commit, the ones that were checked with it come back too. A review that passed a commit counts
only together with the title and the text that it has read, so after a new text there is a new
review.

### GitHub

[`internal/github`](../../internal/github/app.go) is the only part that talks to GitHub.

- **Sign-in.** The App signs a proof with its private key and gets a token for one
  repository that ends after an hour. This token can read code and cannot push any. For a [merge by a rule](#merging-by-a-rule) the Hub gets one that can, for
  this one request. A runner gets tokens of its own, for one repository and one lease, see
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
  somebody started by hand does not count for that. The App cannot read an old branch protection:
  there, a check that never starts is not missed. A rule that requires a workflow of
  another repository needs the owner, because the Hub cannot tell whether it passed.
- **Was anything tested?** Only when a check of a `pull_request` or `push` run, a check of another app or a commit status ended
  in success. A skipped or neutral one is no failure and no test. The Hub opens a draft, so a job that waits for its end is
  skipped, and no new run starts then unless the workflow asks for one. Such a commit becomes `ready` with a reason that
  says so, and no [rule](#merging-by-a-rule) merges it. The Hub cannot know what a check tests: the success of an app that tests nothing,
  such as a bot that looks for a signed agreement, and of any commit status counts. Who uses a rule should let the rules of the branch at
  GitHub require the checks that matter.
- **One pull request for a branch.** With a second one for the same commit, nobody can tell
  whose CI it is, so the delivery waits and then needs the owner.
- **Not CI:** the job `pr-triage` of frostyard/core, which judges CI.
- **The draft ends** when the reviews have spoken and before the last look at CI, because
  some workflows start only then.
- **A conflict with the base branch** goes to the coder, since GitHub then starts no CI.
- **In `ready`** the Hub no longer reads CI and merges nothing. A check that fails later, for example because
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
the pause stays after a restart of the Hub. An answer of [the chief](chief.md) that ends at the limit pauses `claude`
in the same way, and during a pause of `claude` the chief does not start.

### Notes of a passing review

A reviewer or the steward can pass a commit and still name small things. `hub delivery show`
prints them in a part `Notes:` after the open findings, in the form of open findings. The part
has the findings of the reviews and of the steward's check that passed the current commit of the
delivery. Notes about an older commit stay in the evidence, and without any note the part is
missing. The API has them as `Delivery.notes`, and the count as `DeliverySummary.notes` for a
delivery that is `ready`. The Hub does not write them to GitHub, and they change no verdict, so a rule merges a commit that has some.

### On the home page

The [web app](web-app.md#what-the-owner-sees) shows the open deliveries and the last 10 that have
ended. While one waits for a task, its card also says with which model, and why a task is still in
the queue, such as `the limit of claude is reached, next try at …` or `the Hub drains, …`. One that
is `ready` says how many [notes](#checks-of-a-change) it has. Text of issues and agents is shown as
text, with a character that could hide or turn it around written as an escape.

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
- **One at a time.** A retry, a reopen or a cancel waits until the engine has done what it does with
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
  "owner": { "login": "ann", "id": 1234567, "tailnet": ["ann@example.com"] },
  "label": "ready-for-agent",
  "app": { "id": 1234567, "key": "app.private-key.pem" },
  "providers": {
    "claude":   { "code": "sonnet", "review": "opus" },
    "codex":    { "code": "…", "review": "…" },
    "deepseek": { "vendor": "deepseek", "code": "…", "review": "…" }
  },
  "models": {
    "plan":   [{ "runtime": "claude" }],
    "code":   [{ "runtime": "claude" }, { "provider": "deepseek" }],
    "review": [{ "runtime": "codex" }, { "runtime": "claude", "id": "opus" }],
    "accept": [{ "runtime": "codex" }]
  }
}
```

- `owner` is the one person whose label counts. `gh api user --jq .id` prints the id.
  `tailnet` has the same person's users on the tailnet, and can be left out: then no
  [browser](hub-core.md#browsers) can come in over the tailnet.
- `label` can be left out. A relative `key` counts from the folder of the file. The Hub
  refuses a key that other accounts of the machine can read.
- `providers` says once for each provider which model codes (`code`) and which one reviews
  (`review`). `claude` and `codex` are the programs, whose vendors are known; any other name is
  a provider of pi, and needs a `vendor`. The plan and [the look](stewards.md#a-look) take the `code` model of their provider, and
  the steward's check (`accept`) the `review` model. A provider can leave out a default, and
  then it has none.
- `models` has a list for each kind of step, the preferred one first. Without `look`, a look takes the list of the plan. An entry without an `id`
  is the default of its provider for that kind of step (`{ "runtime": "claude" }`, or
  `{ "provider": "deepseek" }` for pi); an entry with an `id` names its model, whatever the
  default is. The Hub refuses to start when an entry has no `id` and its provider has no default
  for the step. No vendor default is ever used, also not for the sub-agents of a program.
  Claude Code runs with `CLAUDE_CODE_SUBAGENT_MODEL` set to the model of the task and with
  `CLAUDE_CODE_SUBAGENT_MODEL_FORCE=1`, so that every sub-agent uses it, also when it names a
  model itself or its agent definition does. Codex runs with its multi-agent feature off
  (`--disable multi_agent`).
- `runtime` is `claude` or `codex`, whose vendors are known: `anthropic` and `openai`. Without
  it the model is one of pi: `provider` is the name that pi has for it, and `vendor` says who
  made the model, also when somebody else runs it. Write each vendor in one way. A list cannot
  have a model twice.
- `models.chief` is no step of a delivery. It turns on [the chief](chief.md) and has exactly one entry,
  with the runtime `claude` and an `id`, such as `[{ "runtime": "claude", "id": "sonnet" }]`. Without
  it there is no chief.
- **The App** needs these permissions for repositories: read and write for contents, issues,
  pull requests and workflows, and read for actions, checks and commit statuses. It needs no
  webhook. It must be installed on each repository.
- **A repository with two projects:** labels start nothing in it, and the Hub's log says so. A
  project that the Hub cannot read counts too beside one that it can, when what is stored still names
  its repository.

### What can go wrong

- **Follow one delivery:** `hub delivery show` prints its state, its plan, its open findings, its notes
  (below) and all evidence. Its `delivery.state` events are in the stream `delivery/<id>`, with the state,
  what it waits for and until when, the reason, the round, the level, the commit and the pull
  request. The last one is its end: when the label goes later, there is no event.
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

- **The Hub has not merged what a rule covers:** the card, the page of the delivery and `hub delivery show` say why. When
  the App may not write contents in the repository, the reason says that.

## References

- Rationale: [ADR-0018](../adr/0018-deliver-changes-through-a-state-machine-in-the-hub.md), [ADR-0020](../adr/0020-give-a-runner-github-access-for-one-lease.md), [ADR-0022](../adr/0022-pair-each-browser-and-let-events-only-signal.md) (a start in the web app), [ADR-0025](../adr/0025-let-the-hub-merge-only-by-a-rule-of-the-owner.md) (merges by a rule), [ADR-0034](../adr/0034-refine-an-issue-in-steps-that-read-the-code.md), [ADR-0038](../adr/0038-let-a-cancelled-or-closed-delivery-go-on-from-its-branch.md) (reopen), [ADR-0037](../adr/0037-let-stewards-look-in-a-sandbox-and-only-return-ideas.md) (stewards)
- Contracts: [runner.schema.json](../../schema/runner.schema.json), [events.schema.json](../../schema/events.schema.json), [api.schema.json](../../schema/api.schema.json), [schema/README.md](../../schema/README.md)
- Beside it: [Hub core](hub-core.md), [Task sandbox](task-sandbox.md), [Chief](chief.md), [Stewards](stewards.md), [Command-line client](cli.md)
- Built in: [roadmap — Phase 3](../plans/roadmap.md#phase-3--one-issue-to-a-ready-pull-request), and merging by a rule in [Phase 4](../plans/roadmap.md#phase-4--what-needs-me)
