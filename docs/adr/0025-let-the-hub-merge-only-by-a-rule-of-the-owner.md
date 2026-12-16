# 0025 — Let the Hub merge only by a rule of the owner

- **Status:** Accepted
- **Date:** 2026-12-16

## Context

- [ADR-0018](0018-deliver-changes-through-a-state-machine-in-the-hub.md) says that the Hub merges
  nothing by default, and that the owner can turn it on for a repository, a plan or a risk level.
  The [vision](../design/vision.md#scope) says the same.
- A merge cannot be taken back, only followed by another one. With a rule, nobody reads the change before.
- The GitHub App can already write contents in each repository that it is installed on, because the runners push with
  it ([ADR-0020](0020-give-a-runner-github-access-for-one-lease.md)). GitHub asks for this same
  permission for a merge. The Hub's own token can only read code.
- GitHub merges a pull request only at the commit that the request names, if it names one. An empty list of checks
  looks like one in which nothing has failed.
- A client token can be that of an agent, and so can an edit of a project. A paired browser is the
  owner's ([ADR-0022](0022-pair-each-browser-and-let-events-only-signal.md)).

## Decision

**Without a rule the Hub merges nothing,** and there is none until the owner turns one on.

**What a rule says.** One branch of one repository, and the strictest risk level that the Hub may
merge into it: `L4`, or `L3` for both `L3` and `L4`. `L1` and `L2` are always the owner's, and no rule can name
them. So no rule merges a change to a path that the repository or the floor of the organization
counts as governance, secrets or a contract, and the list of these paths is one of them.

**A plan comes later.** It means an approved plan of several issues, which is built in
[Phase 6](../plans/roadmap.md), and does not exist yet.

**Who changes a rule.** Only a paired browser, with the id of a change. Not a client token, a task, a
label or the settings of a project. Rules are in the Hub's database, which keeps each one with the browser that
turned it on and the one that ended it. A project that moves to another repository or branch does not take its
rule with it, and the owner approves each such move ([ADR-0031](0031-let-the-owner-approve-what-weakens-a-project.md)). The rule stays where it is and holds for
who comes next. So a new project for a branch with a rule waits for the owner too, also when no other project has its
repository any more, and what the owner reads before an approval names the rule. A request to turn a rule on says how often that rule had changed when the page showed it. After another
change it is refused, so one that was lost on the way cannot turn a rule on again after the owner has ended it.

**Which commits it counts for.** One that passes everything while the rule holds. What was ready
before stays the owner's, also when it stops and comes back to the same commit. The rule takes up each commit of a delivery once. After it has left one to the
owner, only a new commit can be merged by a rule.

**What must be true at the moment of the merge.** The engine looks at all of this again each time
before it asks, and at what GitHub says last, right before the request:

- The rule is the same one as when it took up the commit.
- The pull request is open, at exactly the commit that was checked, for the same base, with the title
  and the text that were checked.
- A coder has reported this commit, and its gates, the Hub's own checks and the reviews have passed it. A commit that
  somebody else pushed had no gates, and is the owner's.
- CI of this commit is over without a failure ([when that is](../design/deliveries.md#github)), and at least one check that
  ran by itself for this change ended in success. One that was skipped or neutral does not count for this, nor one that
  somebody started by hand, nor one of `pull_request_target`, which runs from the base branch.
- The risk level is computed again, with the list that the base has now. The stricter one of both counts.
- The issue was not marked as `L1` or `L2` when the owner approved it, and no note for the agents can have come with a client token. Nobody knows
  that of a delivery from before this decision, so those are the owner's.
- No label that the issue or the pull request has now asks for a stricter level than the rule's, whoever set it. A label never
  makes anything less strict.
- The pull request is no draft, and nobody has made it one since the Hub opened it. Nobody asks for changes at GitHub, also nobody without the right to write. No
  review of a person that a rule of GitHub requires is missing. GitHub itself says that it can be merged.

**How.** A squash of exactly that commit. Its title is the checked one with the number of the pull request. The Hub writes the rest of
the message itself: the line that closes the approved issue, and the address of the pull request. Programs read commands in
a message, such as `[skip ci]` and words that close an issue, so no text of a coder goes in. A commit whose title has square
brackets or `***`, where such commands stand, is the owner's. The token for it has only the
right to write contents in this repository. It is made for the one request and not kept. The App gets no new
permission. Where it has less than the settings ask for, the delivery goes to the owner with this reason.

**When it does not work.**

- What only somebody else can change, such as a request for changes or a missing permission, leaves the commit
  to the owner at once. What can pass by itself, such as a base that has just changed, is tried again for 15
  minutes, or for an hour after a retry, and then the same happens. The delivery is then `ready` as without a rule, with its label, its
  notification and the reason.
- When GitHub does not answer for that long, or CI runs again and does not end, the delivery stops and needs
  the owner, as everywhere else. A retry goes on with the merge.
- After a lost answer, or a restart, the engine first looks whether the pull request is merged. If not, it looks
  at everything again and asks again. GitHub merges a pull request only once.
- A new commit starts the checks again, and a failed CI goes to the coder, as everywhere else.

**How the owner stops it.** Turning the rule off ends it: when the page shows it as off, no merge by
it is on its way and none will be asked for. The one exception is a request that GitHub never answered and may
still do. For one change, the owner can at any time make the pull request a draft, ask for changes at GitHub, or
cancel the delivery.

**How it shows.** The database keeps for each commit which rule took it up, when GitHub was asked, and why the owner
has it after all. The page of the delivery and `hub delivery show` have it.

## Consequences

- With a rule, the gates, CI and the review of another vendor are all that stands before the base branch. Rules of
  the branch at GitHub stay a second barrier, and the Hub does not go around them.
- A paired browser could not merge before ([ADR-0022](0022-pair-each-browser-and-let-events-only-signal.md)). Now
  who holds an unlocked one can turn on a rule. `hubd token revoke browser NAME` does not end the
  rules of that browser: the page of the rules has to.
- A client token cannot take a gate out of a project without the owner ([ADR-0031](0031-let-the-owner-approve-what-weakens-a-project.md)). It can still start a task by
  hand, and make a project without gates for a repository that has neither a project nor a rule for its branch.
- The level is only as good as the repository's list of risky paths. Without a list each path is `L3` or what the floor
  says, so a rule up to `L3` then merges nearly everything.
- The paths are those that the pull request names. When the base has renamed one of them to a risky path since, GitHub may put
  the change there, and the level does not show it.
- GitHub makes sure of the commit only. Somebody who asks for changes, or sends the pull request to another branch, in
  the moment between the last look and the request comes too late, as with a merge by hand.
- The Hub cannot know what a check tests. The success of another app that tests nothing, such as a bot that looks for a signed
  agreement, counts as tested. So does that of any commit status, and that of one job when the one with the tests was skipped.
  The protection against this is at GitHub: the rules of the branch have to require the checks that matter.
- The text of the coder stays at the pull request and is not in the history of the base branch.
- The base can have moved since CI ran, as with a merge by hand. Only a rule of GitHub that wants the
  branch up to date prevents that. The Hub does not update the branch, so the owner gets such a pull request.
- Notes of a passing review are read by nobody before the merge. They stay on the page of the delivery.
- The label `ready-for-human` and the notification do not come for what the Hub merges.
- A repository that allows no squash merges cannot be merged into by a rule.

## Alternatives considered

- **Auto-merge of GitHub:** it waits for the rules of the branch only. A repository without any merges at once,
  it does not know the reviews of the Hub, and turning it off means a request for each pull request.
- **Rules in the project spec:** there is a place for settings already, but a client token can change it, and so can an
  agent that has one.
- **Rules in the settings file of the Hub:** safe, but the owner could not stop it from a phone, and not without a restart.
- **Rules for `L1` and `L2` too:** these are the changes that can weaken what a rule depends on.
- **Merging what is ready already when a rule is turned on:** one click would merge several changes that the
  owner may have left open on purpose.
- **A wait before each merge, with a notification:** time to object, but a message for each change, which is what the
  rule is to avoid. It can be added later.

## References

- Shapes: [Deliveries](../design/deliveries.md#merging-by-a-rule), [Web app](../design/web-app.md#merge-rules), [Hub core](../design/hub-core.md#merge-rules-in-the-api), [Product vision](../design/vision.md#scope), [Roadmap](../plans/roadmap.md#phase-4--what-needs-me), [schema/README.md](../../schema/README.md)
- Related: [ADR-0031](0031-let-the-owner-approve-what-weakens-a-project.md), for the projects that a rule holds for
- Builds on: [ADR-0018](0018-deliver-changes-through-a-state-machine-in-the-hub.md), [ADR-0020](0020-give-a-runner-github-access-for-one-lease.md), [ADR-0022](0022-pair-each-browser-and-let-events-only-signal.md)
