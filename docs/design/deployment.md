# Deployment

Living document. Rationale:
[ADR-0023](../adr/0023-run-each-runner-in-a-vm-that-reaches-only-the-hub.md) (runners in VMs),
[ADR-0021](../adr/0021-serve-the-hub-on-a-tailnet-address-of-its-own.md) (the Hub's address).
Contracts: none of its own; the flags are those of `hubd serve` and `runner`.

## Overview

One machine has the Hub. Each machine for agents has a VM with a runner. The files are in
[`deploy/`](../../deploy). The scripts put programs, units and folders in place, and start
neither the Hub nor a runner.

```
VM: runner ──TLS──► host, port 7717 ──tailnet──► Hub, port 443
        └─ internet, no private network         (constellation.<tailnet>.ts.net)
```

## Design

### The Hub

[`deploy/hub/install.sh`](../../deploy/hub/install.sh) makes the user `constellation`, the
service `constellation-hub` and these places:

| Place | What | Who can read it |
| --- | --- | --- |
| `/usr/local/bin/hubd`, `hub` | the programs | everybody |
| `/etc/constellation/hub.env` | `HUB_ARGS`, more flags for `hubd serve` | root |
| `/etc/constellation/deliveries.json` | the [settings for deliveries](deliveries.md#settings) | the Hub's user |
| `/etc/constellation/app.private-key.pem` | the key of the GitHub App | only the Hub's user, who owns it |
| `/var/lib/constellation` | the database, and the node's key for the tailnet | only the Hub's user |

The heartbeat is a minute, so a restart of the Hub takes no work from a runner. A task of a
runner that is lost waits about three minutes for its next attempt.

### A runner

[`deploy/runner/create.sh`](../../deploy/runner/create.sh) runs on the VM's host, for somebody
who may use Incus and `sudo` there:

- It makes a Debian VM with 4 CPUs, 8 GiB of memory and 60 GiB of disk.
- The units `constellation-hub-link` of the host pass connections from port 7717 of the VMs'
  bridge to the Hub. The port is not 443, because a host that runs Kubernetes, for example, has
  another program there for all of its addresses.
- In the VM, [`setup.sh`](../../deploy/runner/setup.sh) installs the packages, the agent programs
  in fixed versions, the firewall and the service `constellation-runner`. Node and `mise` are
  checked against sums in the script. The agent programs come from npm by their version.

The VM has the settings in `/etc/constellation/runner.env`, the token in `token.env` beside it
for root only, and the sign-ins in `/home/runner/signin`.

## Operational notes

### The first start

1. **The programs.** In the repository: `make sidecar`, and
   `CGO_ENABLED=0 go build -o DIR ./cmd/hubd ./cmd/hub ./cmd/runner`. Copy `deploy/` and `DIR`
   to the machines, with `sidecar/dist/constellation-sidecar` in `DIR`.
2. **The Hub.** Run `sudo ./deploy/hub/install.sh DIR`. Write `deliveries.json`, with
   `/etc/constellation/app.private-key.pem` as the key. Put the App's key there, for the Hub's
   user only, as in `sudo install -o constellation -g constellation -m 0400 KEY FILE`.
3. **The address.** Follow [the address on the tailnet](hub-core.md#the-address-on-the-tailnet).
   The auth key goes into a file like the App's key, and `hub.env` gets
   `HUB_ARGS=-tailnet constellation -tailnet-key /etc/constellation/tailnet.key`.
4. **Start it** with `sudo systemctl enable --now constellation-hub`, and wait for `listening on
   the tailnet` in `journalctl -u constellation-hub`. Then remove the auth key and its flag.
5. **A runner.** On the VM's host, run `./deploy/runner/create.sh constellation-runner HUB DIR`,
   with the Hub's full name on the tailnet.
6. **The sign-ins,** once for each VM. `incus exec constellation-runner -- su - runner`, and there
   `CLAUDE_CONFIG_DIR=~/signin/claude /opt/constellation/bin/claude` and
   `CODEX_HOME=~/signin/codex /opt/constellation/bin/codex login --device-auth`.
7. **The token.** On the Hub's machine, this makes one and prints an id and the token:
   `sudo -u constellation hubd token runner -db /var/lib/constellation/hub.db -isolation sandbox NAME`.
   Pipe it, so that it is on no screen and in no file on the way, into
   `incus exec -T constellation-runner -- sh -c 'umask 077; read -r id; read -r token; printf "CONSTELLATION_RUNNER_TOKEN=%s\n" "$token" >/etc/constellation/token.env'`.
8. **Start it** with `incus exec constellation-runner -- systemctl enable --now constellation-runner`.
   The Hub's log has `runner connected`.

Hosts that every task needs, such as `proxy.golang.org`, go into `RUNNER_ARGS` in `runner.env`:
`RUNNER_ARGS=-hosts proxy.golang.org,sum.golang.org`.

### A new version

1. `hub drain start -for 2h "new version"`, and wait until `hub drain show` says that no task runs.
2. Stop the runner in each VM and run `create.sh` again with the new programs. Settings, token
   and sign-ins stay.
3. Run `install.sh` again and restart `constellation-hub`. Then start the runners, and end the
   drain.

A step back to an older Hub needs the database from before: a Hub refuses one that a newer Hub has
changed. So copy `/var/lib/constellation` while the Hub is stopped.

### Moving the Hub

Two Hubs with the same App and the same projects would both start work for one label. So stop the
old one for good first. Then copy `hub.db`, `hub.db-wal` and `hub.db-shm` together, and the folder
`tailnet` when the new Hub takes over the address. Tokens, projects and deliveries move with the
database.

### What can go wrong

- **The runner does not start:** `journalctl -u constellation-runner` in the VM says why, for
  example which sign-in is missing. It tries again every 30 seconds.
- **The runner does not reach the Hub:** on the VM's host, look at `constellation-hub-link.socket`,
  at `getent hosts` for the Hub's name, and at `tailscale status`. An error about the certificate
  means that something else answered.
- **A start of the Hub that fails** is tried again every 10 seconds. The log has the reason.

## References

- Rationale: [ADR-0021](../adr/0021-serve-the-hub-on-a-tailnet-address-of-its-own.md), [ADR-0023](../adr/0023-run-each-runner-in-a-vm-that-reaches-only-the-hub.md)
- Related: [Hub core](hub-core.md), [Task sandbox](task-sandbox.md), [Deliveries](deliveries.md)
- Built in: [Roadmap, Phase 4](../plans/roadmap.md#phase-4--what-needs-me)
