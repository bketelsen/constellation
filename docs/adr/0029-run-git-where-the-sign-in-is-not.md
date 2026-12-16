# 0029 — Run git where the sign-in is not

- **Status:** Accepted
- **Date:** 2026-12-16

## Context

- The sandbox of a task has the sign-in of its agent program. The program's own sandbox keeps it
  from the commands of the agent
  ([ADR-0019](0019-run-vendor-agent-programs-beside-pi-in-a-sandbox.md)).
- Claude Code and Codex also run git themselves, outside of that inner sandbox. Git starts
  commands that its settings name: filters, monitors, hooks, aliases and more, some of them under
  names that anybody can make up.
- The agent can write those settings, because it has to commit: in the checkout, in its home, and
  in any other repository that it makes.
- Both programs turn off some of these settings on git's command line, but not all. A trial on
  2026-12-16 with the real programs, a made-up sign-in and a made-up model showed that a filter in
  the home's `.gitconfig` read the sign-in with each of them, and one in `.git/config` with Codex.
- A second trial had `.git` as a mount, with its `config` and `hooks` read-only. A filter still
  read the sign-in in three ways: from the home's `.gitconfig`, from a repository that
  `.git/commondir` names, and from a repository in the checkout that the index has as a submodule.
  And `git config`, `git checkout --track` and the setup of hooks no longer worked.

## Decision

- **In a sandbox with a sign-in, the runner's own program stands in for git:** at `/usr/bin/git`,
  and as `git` in a read-only directory that is the first in `PATH`, before the tools that the
  agent can change.
- **It runs the real git in one more bubblewrap sandbox,** in which the folder of the sign-in is
  empty and the processes of the agent program are not there. There is no network in it but the
  socket of the runner's proxy. All other files are at their place and as writable as before, and
  the agent's settings work.
- **Git gets none of the files that the agent program has open.** SIGTERM, SIGHUP and SIGINT reach
  it, so that it can take its locks away. What it leaves behind ends with it.
- **Where the sign-in is closed already,** as for the commands of the agent, it becomes the real
  git at once. Only an empty folder, a missing one, or one that it may not open counts as closed.
- **The runner checks it at its start** with the real sign-in: a command that git starts must not
  be able to read it. Otherwise the runner does not start.
- **The settings of the checkout stay the agent's.** Nothing outside a sandbox runs git there, as
  ADR-0019 says, and the runner reads the commits in a sandbox without a sign-in.

## Consequences

- It does not matter which settings git has, or will have, that name a command.
- Agents and the setup of projects use git without a new limit.
- What git starts for the agent program is still outside the program's own sandbox: it can write
  to all that the task can write to, and reach the runner's proxy. It has no sign-in to use there.
- Each call of git takes some milliseconds more.
- It covers git alone. Another program that an agent program would start by itself, and that takes
  commands from files, needs the same.
- `/usr/bin/git` has to be there on a runner's machine. Claude Code and Codex themselves get this
  git, and only the agent's commands get one that a project brings.

## Alternatives considered

- **Settings and hooks that the agent cannot change:** the second trial above. More mounts would
  close the ways that we know, and break more of an agent's normal work.
- **Turning off each setting that names a command:** the names of filters and others are free, and
  a new version of git can have more.
- **`GIT_CONFIG_*` and `GIT_DIR` in the environment of the program:** they reach the agent's
  commands and the tests of a project too, and do not reach a repository in the checkout.
- **No git for the program:** the agent's commands get theirs from the same `/usr`, and the
  programs expect one.

## References

- Shapes: [Task sandbox](../design/task-sandbox.md)
- Builds on: [ADR-0019](0019-run-vendor-agent-programs-beside-pi-in-a-sandbox.md)
