# 0017 — Run approved plugins as unsandboxed child processes of the Hub

- **Status:** Accepted
- **Date:** 2026-12-15

## Context

The Hub must be extensible in any language: a plugin follows the event log, or
decides about a task before it runs. The contract for this is JSON-RPC over stdio
([plugin.schema.json](../../schema/plugin.schema.json)) with a manifest that says
what a plugin does and needs.

A plugin is a program that somebody else wrote. It can hang, crash, write without
end, or ask for more than its manifest says. The Hub's environment can hold keys,
and later the Hub holds provider sign-ins. The Hub has no user interface that
could ask the user, and it runs on Linux and macOS, which have no common sandbox.

## Decision

**A plugin is a child process of the Hub, in a process group of its own.** It runs
as the Hub's user and is not sandboxed.

- **The user approves the exact manifest.** `hubd plugin approve` shows it with a
  digest, and stores the approval only when it is called again with that digest.
  The Hub compares the bytes of `plugin.yaml` before each start of the plugin. Any
  difference keeps the plugin from starting until it is approved again. No message
  of the plugin protocol can approve anything.
- **A plugin gets what its manifest declares, and nothing else.** Its answers to
  `initialize` and `register` must stay within the manifest, or it is disabled.
  A `hub.call` without the permission gets error -32003. Its environment is a short
  allow list of variables. A manifest that asks for something that this Hub does
  not have, such as a secret or a later extension point, cannot be approved.
- **One registry has all extensions.** What is built into the Hub registers through
  the same Go interfaces as the adapter for plugins.
- **A plugin can only harm itself.** Each has its own goroutines, queue and limits.
  A plugin that breaks the protocol, or that does not answer in time, is
  stopped and started again with a growing pause. After 5 crashes in a row it is
  disabled until the Hub starts again.
- **A hook that cannot answer denies.** A timeout, an error and an invalid verdict
  are a deny. While its plugin starts again, the task waits, and it fails when the
  plugin is disabled. A change by a hook is limited to the agent, the model and the
  prompt of a task.

## Consequences

- A plugin can do what the Hub's user can do: read the Hub's database and files,
  use the network, and also run `hubd plugin approve`. The permissions limit the
  protocol, not the program. The approval text says so.
- The approval does not cover the program's content. An exchanged program with the
  same manifest starts.
- A change of one comment in `plugin.yaml` needs a new approval.
- A disabled plugin needs a restart of the Hub, which interrupts the connections
  of all runners for a short time.
- A process that leaves the plugin's process group survives its plugin.
- An event reaches a plugin at most once. One that was on its way when the plugin
  crashed is lost for it, and so are the events from before the Hub's start.
- A broken hook plugin stops new tasks from running. This is the price of a hook
  that cannot be skipped.
- Credentials of providers need a channel of their own. No `hub.call` and no event
  may carry one, whatever a manifest asks for.

## Alternatives considered

- **Go plugins or a linked-in library:** rejected because a crash ends the Hub, and
  only Go could be used.
- **A WASM runtime:** rejected for now because common languages and their libraries
  do not run in it without changes.
- **A container for each plugin:** rejected for now because the Hub would need a
  container runtime on each machine.
- **An approval by version or by name:** rejected because the plugin's author could
  then change the permissions after the user saw them.
- **Allow when a hook does not answer:** rejected because a plugin that a task can
  crash would then be no barrier.

## References

- Shapes: [design: Plugin host](../design/plugin-host.md), [schema/README.md](../../schema/README.md)
- Builds on: [ADR-0005](0005-refuse-duplicate-object-members-and-out-of-range-whole-numbers.md), [ADR-0007](0007-keep-hub-state-in-sqlite-through-a-pure-go-driver.md)
