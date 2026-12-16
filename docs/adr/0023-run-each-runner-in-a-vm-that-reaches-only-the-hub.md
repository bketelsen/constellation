# 0023 — Run each runner in a VM that reaches only the Hub and the internet

- **Status:** Accepted
- **Date:** 2026-12-16

## Context

- A runner starts programs that agents wrote. Each task has a sandbox
  ([ADR-0019](0019-run-vendor-agent-programs-beside-pi-in-a-sandbox.md)), but a flaw in it, or in
  the runner, would open whatever the runner's user can reach.
- The machines for the runners are the owner's. They have other work on them, and a network with
  private services.
- The Hub is on the tailnet with HTTPS and a name of its own
  ([ADR-0021](0021-serve-the-hub-on-a-tailnet-address-of-its-own.md)). The runner refuses plain
  HTTP to another machine, and checks that the certificate is for the Hub's name.

## Decision

- **Each runner has a VM of its own,** made with Incus, with nothing else in it.
- **The VM is not on the tailnet.** Its host is, and passes connections on: a systemd socket on
  the host's side of the VM's bridge leads to port 443 of the Hub and to nothing else. TLS goes
  from the runner to the Hub, so the host sees and changes nothing. In the VM, the Hub's name
  leads to the host.
- **A firewall in the VM** refuses private networks for the runner's user, with that one socket
  as the exception.
- **The Hub runs as a systemd service** of the machine, with a user of its own that has no
  rights outside its folder.
- **The repository has the units and the scripts** that put this in place. They start nothing.
  Names, keys and tokens of an installation are never in the repository.

## Consequences

- A command that leaves the sandbox still has a VM around it, and can reach the internet and the
  Hub's port, where it needs a token.
- A runner's VM takes memory and disk also when it does nothing.
- To the Hub, a connection from a VM looks like one from its host. So the tailnet user of a
  connection says little about who is there when the host belongs to the owner. The session that
  a browser needs beside it ([ADR-0022](0022-pair-each-browser-and-let-events-only-signal.md))
  is what keeps a VM out, and other VMs and containers on the same bridge.
- A new version comes by running the scripts again, while the Hub drains. Doing that by itself
  needs releases, which do not exist yet.

## Alternatives considered

- **The VM on the tailnet, with a tag:** no socket on the host. But then the rules of the whole
  tailnet stand between an agent and the owner's machines, and each VM has a key that expires
  or that can be stolen.
- **An Incus proxy device:** for a VM it can only listen on the host, and not lead from the VM to
  another address.
- **Containers:** lighter, but they share the host's kernel with what the agents run, and a
  sandbox inside them needs more rights.
- **The runner on the machine itself:** nothing to set up, and everything on the machine within
  reach of one flaw.

## References

- Shapes: [Deployment](../design/deployment.md), [Task sandbox](../design/task-sandbox.md), [Hub core](../design/hub-core.md), [Roadmap](../plans/roadmap.md)
- Builds on: [ADR-0019](0019-run-vendor-agent-programs-beside-pi-in-a-sandbox.md), [ADR-0021](0021-serve-the-hub-on-a-tailnet-address-of-its-own.md), [ADR-0022](0022-pair-each-browser-and-let-events-only-signal.md)
