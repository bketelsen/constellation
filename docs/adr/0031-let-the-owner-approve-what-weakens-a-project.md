# 0031 — Let the owner approve what weakens a project

- **Status:** Accepted
- **Date:** 2026-12-16

## Context

- A project's spec says where its tasks run, what they can reach and which gates a change must
  pass. Each client token can save a new version of it
  ([ADR-0016](0016-pin-a-task-to-its-project-version-at-the-first-lease.md)), and nothing asks a
  second person. A client token can be that of an agent.
- A paired browser is the owner
  ([ADR-0022](0022-pair-each-browser-and-let-events-only-signal.md)), and so is who has the files
  of the Hub on its machine. A client token is neither.
- Most edits change no protection: slots, resources, one more gate. An approval for each of them
  would soon be given without reading.
- The schema of the spec grows. Who adds a field may not think of this rule.

## Decision

**A change that weakens a project waits for the owner. Any other change applies at once, as
before.** A program decides which is which, from the old and the new version:

| Field | Weakens |
| --- | --- |
| `project`, `owner` | a project keeps both, so they never change |
| `repo`, `branch` | each change: the tasks work on something else, and the checks read their rules from the base branch |
| `runner.isolation` | from `sandbox` to `host` |
| `runner.labels` | a label is gone, because one such as `sandbox` can stand for a protection |
| `sandbox` | the block is gone, because without it a task that is no step of a delivery can run outside a sandbox |
| `sandbox.hosts` | a host that no old entry covers; `*.example.com` covers the names below it |
| `sandbox.prepare` | a new or another script, because it makes the tools of the tasks and can reach every public host |
| `gates` | the old gates are not all there, unchanged and first. `required` may become true |
| `hooks` | each change, because a hook can allow and can forbid. An empty list is the same as none |
| `tools.mcp`, `secrets` | a new one |
| `runner.resources`, `limits` | never: they say how much runs, and the Hub has limits of its own |

- **A field that the program does not know weakens a project with each change.** A test fails until a
  new field of the spec has its rule and its cases, and a new field of a gate its cases. Inside a hook and a
  matcher each change counts, also that of a new field.
- **No small steps.** Each rule lets through only what allows the same or less, so several
  changes that need no approval never add up to one that does.
- **A new project** is compared with one that has only its names, its repository and its branch.
  It needs no approval for these, because nobody has put trust into it yet, and needs one for a
  host, a secret or `isolation: host`. Else an agent would make a second project instead.
- **A new project for a repository that another project has** always waits, whatever it says. The gates
  belong to a project, but the changes go to the repository. So a second project with fewer gates, or with
  another branch, would be a way around what the owner has asked of the first one. Addresses count as the same
  without a look at the protocol, the user, the port and the case.

**What waits is a proposal.** It is stored with the spec, the version that it changes, the client
and its reason, and the database refuses a change of these.

- **Only the owner decides:** in a paired browser, whose session is checked again in the transaction of the
  decision, or with `hubd project approve` on the Hub's machine. The second way also works
  before any browser is paired. A client token gets 403.
- **An approval is for exactly what was shown.** The page has the whole difference, never cut and with
  each character that is not ASCII as its number, because some are invisible or look like another one. The signs
  have a column of their own, and long runs of spaces are counted, so that no text can look like another
  line where the screen breaks it. And
  the approval names the id of the proposal. It works only while the project still has the version that
  the difference was made against. After any newer version the proposal is outdated and must be asked for
  again.
- **One for each client and project.** The next proposal of the same client replaces the one that waits. A save that
  needs no approval makes it outdated, and the spec as it is takes it back. The same spec again keeps the one that waits. Proposals of several clients can wait
  side by side, and when one is approved, the others are outdated.
- **The approved version** has the name of the client that asked as its author. The proposal keeps
  who approved it, when, and which version it became.

A paired browser can now change what a project allows, which ADR-0022 still excluded, but only to
what a client has proposed.

## Consequences

- An agent with a client token cannot give itself another host, a secret or a weaker machine.
- Somebody who holds an unlocked, paired device can approve what waits.
- A script that applies a spec has to expect that it waits. `hub project apply` then exits with
  a code of its own.
- A client that keeps saving harmless versions can keep another's proposal from being approved. The
  owner sees that in the versions and revokes its token.
- An added gate needs no approval, although its command is shown to the coder and what it prints
  can become a finding. It runs in a sandbox without a sign-in, and a client token can already
  give the coder a note with a retry.
- A client token can still make projects and start tasks within the defaults, with any repository that
  no project has.
- A repository that its server also serves under an old or another name is not seen as the same. Only the server
  knows that.
- Projects that are weak already stay as they are: only changes are compared.

## Alternatives considered

- **An approval for each change:** simpler, but the owner would learn to click it away.
- **Let only the owner save projects:** a spec is a file that agents can improve, and most
  improvements need nobody.
- **Compare a second project of a repository with the first:** one that is as strict would need nobody.
  But there can be several to compare with, and a later change of the first would not reach the second.
- **A list of the fields that need an approval:** a new field would pass unseen.
- **Apply a proposal to a newer version too, as a merge:** the owner would approve a result that
  nobody has shown.

## References

- Shapes: [Chief session](../design/chief-session.md), [Hub core](../design/hub-core.md#changes-that-need-an-approval), [Web app](../design/web-app.md#what-the-owner-sees), [Command-line client](../design/cli.md), [Deliveries](../design/deliveries.md#who-may-start-retry-and-cancel)
- Builds on: [ADR-0016](0016-pin-a-task-to-its-project-version-at-the-first-lease.md), [ADR-0022](0022-pair-each-browser-and-let-events-only-signal.md)
- Related: [ADR-0025](0025-let-the-hub-merge-only-by-a-rule-of-the-owner.md), merge rules for a repository and a branch
