# Documentation

Docs are split by the question they answer:

| Directory | Question | Contents |
| --- | --- | --- |
| [adr/](adr/) | **Why** did we choose this? | Architecture Decision Records — immutable once accepted; superseded, never edited |
| [design/](design/) | **How** does it fit together? | Living documents describing the current architecture |
| [specs/](specs/) | **What exactly** is the contract? | Precise, testable interface definitions |
| [plans/](plans/) | **When/in what order** do we build? | Roadmaps and phase plans; updated as work lands |

## Index

### Decisions (ADRs)

- [0001 — Record architecture decisions](adr/0001-record-architecture-decisions.md)
- [0002 — Agent-portable instruction surface](adr/0002-agent-portable-instruction-surface.md)
- [0003 — Verify gate, risk paths and corrections](adr/0003-verify-gate-risk-paths-and-corrections.md)
- [0004 — Ship the pi sidecar as a Node single executable](adr/0004-ship-the-sidecar-as-a-node-single-executable.md)
- [0005 — Refuse duplicate object members and out-of-range whole numbers on the wire](adr/0005-refuse-duplicate-object-members-and-out-of-range-whole-numbers.md)
- [0006 — Supervise each session and keep credentials out of it](adr/0006-supervise-each-session-and-keep-credentials-out-of-it.md)
- [0007 — Keep the Hub's state in SQLite through a pure Go driver](adr/0007-keep-hub-state-in-sqlite-through-a-pure-go-driver.md)
- [0008 — Connect runners over a versioned WebSocket with fenced leases](adr/0008-connect-runners-over-a-versioned-websocket-with-fenced-leases.md)
- [0009 — Harden the Hub against runner loss and restarts](adr/0009-harden-the-hub-against-runner-loss-and-restarts.md)
- [0010 — Serve a state snapshot beside the event stream](adr/0010-serve-a-state-snapshot-beside-the-event-stream.md)
- [0011 — Add runner protocol v2 for resent lease offers](adr/0011-add-runner-protocol-v2-for-resent-offers.md)
- [0012 — End a task one heartbeat before its lease](adr/0012-end-a-task-one-heartbeat-before-its-lease.md)
- [0013 — Stamp events only in the Hub client](adr/0013-stamp-events-only-in-the-hub-client.md)
- [0014 — Lock the session core limit with a seccomp filter](adr/0014-lock-the-session-core-limit-with-seccomp.md)
- [0015 — Close the session's protocol pipes with socket pairs](adr/0015-close-session-protocol-pipes-with-sockets.md)
- [0016 — Pin a task to its project version at the first lease](adr/0016-pin-a-task-to-its-project-version-at-the-first-lease.md)
- [0017 — Run approved plugins as unsandboxed child processes of the Hub](adr/0017-run-approved-plugins-as-unsandboxed-child-processes.md)
- [0018 — Deliver changes through a state machine in the Hub](adr/0018-deliver-changes-through-a-state-machine-in-the-hub.md)
- [0019 — Run vendor agent programs beside pi, each task in a sandbox](adr/0019-run-vendor-agent-programs-beside-pi-in-a-sandbox.md)
- [0020 — Give a runner GitHub access for one lease, over HTTP](adr/0020-give-a-runner-github-access-for-one-lease.md)
- [0021 — Serve the Hub on a tailnet address of its own](adr/0021-serve-the-hub-on-a-tailnet-address-of-its-own.md)
- [0022 — Pair each browser with the Hub, and let events only signal](adr/0022-pair-each-browser-and-let-events-only-signal.md)
- [0023 — Run each runner in a VM that reaches only the Hub and the internet](adr/0023-run-each-runner-in-a-vm-that-reaches-only-the-hub.md)
- [0024 — Notify the owner through the browser's push service](adr/0024-notify-the-owner-through-the-browsers-push-service.md)
- [0025 — Let the Hub merge only by a rule of the owner](adr/0025-let-the-hub-merge-only-by-a-rule-of-the-owner.md)
- [0026 — Remove only the transcripts of work that ended long ago](adr/0026-remove-only-the-transcripts-of-work-that-ended-long-ago.md)
- [0027 — Release by the owner's tag, and update machines from attested archives](adr/0027-release-by-the-owners-tag-and-update-from-attested-archives.md)
- [0029 — Run git where the sign-in is not](adr/0029-run-git-where-the-sign-in-is-not.md)
- [0030 — Let the chief read and prepare, and the owner tap](adr/0030-let-the-chief-read-and-prepare-and-the-owner-tap.md)
- [0031 — Let the owner approve what weakens a project](adr/0031-let-the-owner-approve-what-weakens-a-project.md)
- [0032 — Send notifications through channels](adr/0032-send-notifications-through-channels.md)
- [0033 — Update the Hub when its runners have the release](adr/0033-update-the-hub-when-its-runners-have-the-release.md)
- [0034 — Refine an issue in steps that read the code](adr/0034-refine-an-issue-in-steps-that-read-the-code.md)
- [0035 — Make the chief a Claude session that operates Constellation](adr/0035-make-the-chief-a-claude-session-that-operates-constellation.md)
- [0036 — Build the web app with React and shadcn/ui](adr/0036-build-the-web-app-with-react-and-shadcn-ui.md)
- [0037 — Let stewards look in a sandbox and only return ideas](adr/0037-let-stewards-look-in-a-sandbox-and-only-return-ideas.md)
- [0038 — Let a cancelled or closed delivery go on from its branch](adr/0038-let-a-cancelled-or-closed-delivery-go-on-from-its-branch.md)

### Org-wide decisions

- [Org-wide decisions (frostyard/core ADRs)](org-adrs.md)

### Guides

- [Repository settings](new-repository.md)

### Design

- [Product vision](design/vision.md) — intended users, experience and scope
- [Agent-ready repository](design/agent-ready-repository.md)
- [Hub core](design/hub-core.md) — event log, projects, tasks, scheduler, runner connections and event stream
- [Deliveries](design/deliveries.md) — how an approved issue becomes a pull request that is ready: its states, limits and restarts
- [Runner and sidecar](design/runner-sidecar.md) — the runner program, its checkouts, the agent session and its limits
- [Task sandbox](design/task-sandbox.md) — what a task sees and can reach, its tools, and how its commits get to GitHub
- [Web app](design/web-app.md) — the page that says what needs the owner: what it shows, how it stays right, and how a browser signs in
- [Chief](design/chief.md) — the chat with one chief of staff: how a question gets to a runner and back, with the cards of the records, the tools that read more, what it prepares for a tap, and the order of the work (built, off by default)
- [Chief session](design/chief-session.md) — the chief as a Claude session that operates Constellation from the web app: its service, its tools, what needs a tap, and the steps
- [Stewards](design/stewards.md) — ideas for work that agents find on a schedule, the notebook of each group of repositories, and shifts of what the owner picks (the notebook, looks and ideas are built, schedules and shifts are planned)
- [Deployment](design/deployment.md) — the Hub as a service, runners in VMs, the first start, and a new version
- [Updater](design/updater.md) — how a machine takes a new release by itself, goes back from a bad one, and survives being killed
- [Command-line client](design/cli.md) — the `hub` commands, how it follows a task, its output and exit codes
- [Plugin host](design/plugin-host.md) — how a plugin is approved, started, watched and stopped, and what it may ask the Hub for

### Specs

*(none yet)*

### Plans

- [Roadmap](plans/roadmap.md) — the phases and when each is done

## Conventions

- **New docs start from their category's `TEMPLATE.md`** (in each directory).
- New decision → new ADR with the next number; if it reverses an old one, mark
  the old one `Superseded by NNNN` rather than editing it.
- Design docs are updated in place to always reflect reality.
- Specs change only alongside the code that implements them.
- Cross-links between categories are mandatory in both directions — see the
  documentation rules in [AGENTS.md](../AGENTS.md) (CLAUDE.md/GEMINI.md are
  symlinks to it, ADR-0002).
- Adding a doc means adding it to the index above.
