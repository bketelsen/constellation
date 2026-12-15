# 0014 — Pin a task to its project version at the first lease

- **Status:** Accepted
- **Date:** 2026-12-15

## Context

A client started a task by sending a whole project spec with it. Two clients
could send two specs for the same project, and no record said which one was
right. The spec holds what protects the machine and the project: the isolation,
the owner, the resources and the repository.

A task can wait a long time in the queue, and it can run more than once, because
a lost lease puts it back there. The project's spec can change at each of these
moments. A task that runs holds the spec that came with its lease.

## Decision

The Hub keeps the project specs in a registry. A client names the project of a
task, and the Hub alone looks up the spec.

- Each save of a changed spec is a new version, numbered from 1. The database
  refuses to change or delete a version. It has the name of the client token
  that saved it, the time and the reason that the client gave.
- A save of a spec that equals the current version writes nothing and returns
  that version. Two specs are equal when they are the same after the schema's
  defaults are filled in.
- A project's name is unique on the Hub, and its first version fixes its owner.
- A task that never had a lease follows its project: each new version replaces
  the spec that it will get. **The first lease pins the task** to the version that
  the scheduler matched with the runner, in the same transaction. Each later lease of the
  task uses that version.
- The Hub refuses a spec whose repository URL could hold a credential, with the
  check that the runner makes before it clones.

Resources count as reserved: a runner has free what its `hello` says, less what
the projects of the tasks on it ask for.

## Consequences

- All attempts of a task run the same spec, and the version that a task used can
  be read later.
- A fixed spec does not reach a task that has had a lease. Such a task must be
  cancelled and started again.
- An offer that the runner rejects was a lease too, so it also pins.
- A wrong spec can only be replaced by a newer version. It stays readable for
  each client, so nothing secret may be in a spec.
- The order of a list and an empty list that was left out before count as a
  change, so such a save makes a version that says the same.
- A task that was in the queue before the registry existed keeps the spec that
  it came with.
- Each client token can change each project. An edit can give a project a weaker
  isolation, and nothing asks a second person yet.
- The resources are what projects ask for. The Hub does not measure use, and a
  project that asks for nothing reserves nothing.

## Alternatives considered

- **Pin when the task is created:** rejected because a spec that cannot run, such
  as one with a label that no runner has, could not be corrected for the tasks
  that already wait for it.
- **Take the current version at each lease:** rejected because the second attempt
  of a task could then run in another repository or with another isolation than
  the first.
- **A new version for each save:** rejected because a script that applies a file
  on each run would fill the history with equal versions.

## References

- Shapes: [design: Hub core](../design/hub-core.md), [design: command-line client](../design/cli.md), [schema/README.md](../../schema/README.md)
- Builds on: [ADR-0007](0007-keep-hub-state-in-sqlite-through-a-pure-go-driver.md), [ADR-0008](0008-connect-runners-over-a-versioned-websocket-with-fenced-leases.md)
