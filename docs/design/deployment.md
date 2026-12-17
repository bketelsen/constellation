# Deployment

Living document. Rationale:
[ADR-0023](../adr/0023-run-each-runner-in-a-vm-that-reaches-only-the-hub.md) (runners in VMs),
[ADR-0021](../adr/0021-serve-the-hub-on-a-tailnet-address-of-its-own.md) (the Hub's address),
[ADR-0027](../adr/0027-release-by-the-owners-tag-and-update-from-attested-archives.md) (releases).
Contracts: none of its own; the flags are those of `hubd serve` and `runner`.

## Overview

One machine has the Hub. Each machine for agents has a VM with a runner. The files are in
[`deploy/`](../../deploy). The scripts put programs, units and folders in place, and start
neither the Hub nor a runner. Which file goes where is in `deploy/hub/files` and
`deploy/runner/files`.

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
| `/usr/local/lib/constellation` | the [updater](updater.md), `gh`, which checks releases for it, and the installed `VERSION` | everybody |
| `/etc/constellation/updater.env` | the updater's flags and [its token](updater.md#the-token), empty at first | root |
| `/etc/constellation/deliveries.json` | the [settings for deliveries](deliveries.md#settings) | the Hub's user |
| `/etc/constellation/app.private-key.pem` | the key of the GitHub App | only the Hub's user, who owns it |
| `/var/lib/constellation` | the database, and the node's key for the tailnet | only the Hub's user |

The heartbeat is a minute. A runner then keeps its work for at least a minute without the Hub, and
may wait up to half of it before it tries to connect again. So a restart of the Hub that takes a
few seconds costs no work, and a longer one can. A task of a runner that is lost waits about three minutes for its next attempt.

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
- **Programs that a project's checks need** come from its [tool files](task-sandbox.md#tools-and-dependencies)
  or its `sandbox.prepare`, because a task cannot install packages. What only Debian has must be in the
  VM, such as `erofs-utils` for `frostyard/updex`, and Pango with a font for the window tests of
  `frostyard/chairlift`. It goes into the last line of `create.sh`, and by hand into each VM that
  is there already, with `incus exec constellation-runner -- apt-get install PACKAGE`. Do not put it into
  `setup.sh`: a release that changes that file [has to be installed by hand](updater.md#design).

The VM has the settings in `/etc/constellation/runner.env`, the token in `token.env` beside it
for root only, and the sign-ins in `/home/runner/signin`. The updater and its settings are in the
same places as on the Hub's machine.

## Operational notes

### The first start

1. **The programs.** Download the archive of the newest
   [release](https://github.com/bketelsen/constellation/releases), `SHA256SUMS` and the attestation, and check them
   before anything else, with your own `gh`, the release's tag as `V`, and `amd64` or `arm64` as `ARCH`:

   ```
   sha256sum --check --ignore-missing SHA256SUMS
   gh attestation verify constellation_${V}_linux_$ARCH.tar.gz --bundle constellation_$V.attestation.json \
     --repo bketelsen/constellation --source-ref refs/tags/$V --deny-self-hosted-runners \
     --cert-identity https://github.com/bketelsen/constellation/.github/workflows/release.yml@refs/tags/$V
   ```

   Copy the archive to the machines and unpack it. Run the scripts in its folder, where `DIR` is `.`.

   Programs that are no release, for a trial, come from the repository, on a machine of the same
   architecture. The updater leaves them alone:

   ```
   mise install
   mise exec -- npm ci --ignore-scripts
   mise exec -- make release-files
   ```

2. **The Hub.** Run `sudo ./deploy/hub/install.sh DIR`. Write `deliveries.json`, with
   `/etc/constellation/app.private-key.pem` as the key and your users in `owner.tailnet`. Put the App's key there, for the Hub's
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
7. **The token.** It goes from the Hub to the VM without a screen or a file on the way. From a
   machine that has SSH to both, with `HUBHOST` and `VMHOST` for them and a `NAME` that is new.
   `sudo` must work there without a password; where it does not, run the first half on the Hub's
   machine itself:

   ```
   ssh HUBHOST sudo -u constellation hubd token runner -db /var/lib/constellation/hub.db -isolation sandbox NAME |
     ssh VMHOST incus exec -T constellation-runner -- sh /root/deploy/token.sh
   ```

8. **Start it** with `incus exec constellation-runner -- systemctl enable --now constellation-runner`.
   The Hub's log has `runner connected`.

Hosts that every task needs, such as `proxy.golang.org`, go into `RUNNER_ARGS` in `runner.env`:
`RUNNER_ARGS=-hosts proxy.golang.org,sum.golang.org`.

**A browser** is paired with the link from `sudo -u constellation hubd browser -db
/var/lib/constellation/hub.db NAME` ([Browsers](hub-core.md#browsers)). The [web app](web-app.md) is at the Hub's full name on
the tailnet.

**The command line** needs a token of its own: `sudo -u constellation hubd token client -db
/var/lib/constellation/hub.db NAME`. [`hub`](cli.md) takes it from `CONSTELLATION_CLIENT_TOKEN`, and
the address from `CONSTELLATION_HUB`: `http://127.0.0.1:7717` on the Hub's machine, and the
tailnet address elsewhere.

### The chief

[The chief](chief.md) is off until all of this is done. Update the Hub and the runner first. One runner is enough.

A runner that is there already keeps its VM and its sign-ins, and goes on with coding tasks.

1. **The Hub.** Add `"chief": [{ "runtime": "claude", "id": "sonnet" }]` to `models` in `deliveries.json`,
   beside the entries that are there, and restart `constellation-hub`. Its log then has `listening`. If it does not
   start, `journalctl -u constellation-hub` says what is wrong with the file. The home page now has the
   button "Ask the chief", and a question fails until the runner is ready too.
2. **No task runs.** Otherwise one is lost and tried again when the runner starts under its new name:

   ```
   hub drain start -for 3h "the chief"
   hub drain show      # go on when it says: 0 tasks run
   ```
3. **The token.** Trust is set when a runner is registered, so this runner needs a new token. Run the
   command of step 7 above with `-chief` after `-isolation sandbox`, with the `-owners`, `-projects` and `-slots` that
   this runner was registered with, if any, and a new `NAME`. The runner goes on with its old token until it starts again.
4. **The runner.** Put `-chief` at the end of `RUNNER_ARGS` in `/etc/constellation/runner.env` in the VM, after what is
   there, as in `RUNNER_ARGS=-hosts proxy.golang.org,sum.golang.org -chief`. Then start it again:

   ```
   incus exec constellation-runner -- systemctl restart constellation-runner
   ```

   The Hub's log has `runner connected` with the new name, and the runner's log no line `this runner gets no
   questions for the chief`. Then `hub drain end`.
5. **The old token.** Only after that, end it with `sudo -u constellation hubd token revoke -db
   /var/lib/constellation/hub.db runner OLDNAME`.
6. Do [the first real run](chief.md#the-first-real-run).

If the runner does not connect, take `-chief` out of `RUNNER_ARGS` and start it again. The new token is good
for coding tasks too.

**Before a step back to a version without the chief,** take both settings out: a runner of such a version does not
start with `-chief` in `RUNNER_ARGS`, and a Hub does not start with `chief` in `models`.

### The chief session

The [Claude session](chief-session.md) that operates Constellation from the web app. It is off until all of this is done, on the Hub's machine. It needs `curl`, `git`, `nft`, `tar` and about 1.2 GB (2 versions) in `/var/lib`.

1. **The Hub** has to be on a version that has it, and has to have run once.
2. **Make its place** with `deploy/chief/install.sh` of this release: `sudo ./deploy/chief/install.sh`. It makes the user `constellation-chief` and the settings `/etc/constellation/chief.env` with a new token of the Hub, which no screen shows, and turns
   the service on. It starts nothing. A second run changes nothing that is there.
3. **Sign it in** to Claude, with your own account: `sudo -u constellation-chief /usr/local/lib/constellation/chief-start sign-in`. It shows an address, and takes the code that you get there.
4. **Tell the Hub:** put `-chief-socket /run/constellation-chief/chief.sock` at the end of `HUB_ARGS` in `/etc/constellation/hub.env`.
5. **Start both** with `sudo systemctl restart constellation-hub`. `journalctl -u constellation-chief` then ends with `the chief listens`, and the home page of the web app has the chat.

- **Private addresses** that the chief may reach, such as a test machine, go into `/etc/constellation/chief.nft`, each in a line: `add element inet constellation_chief allowed { 10.0.0.7 }`. Then
  `sudo systemctl restart constellation-chief`. The script has put the name servers of the machine there, in the set `resolvers`. When the machine gets others with a private address, change them there too.
- **The model** for a new start of the service is `CHIEF_MODEL` in `chief.env`. The chat can change it until then.
- **Turn it off** with `sudo systemctl disable --now constellation-chief`, and take the flag out of `HUB_ARGS`. To end its access too, revoke its token:
  `sudo -u constellation hubd token revoke -db /var/lib/constellation/hub.db chief chief`. Its conversations stay in `/var/lib/constellation-chief`.

### A new version

The [updater](updater.md) installs each release once [it is turned on](updater.md#operational-notes), first on the runners and then on the Hub. Or by hand, as below. A release that
changes the setup of the VMs always needs the steps by hand.

1. `hub drain start -for 12h "new version"`. Go on when `hub drain show` says `draining` and that
   no task runs. The length has to cover the tasks that run and the work below: when the drain
   ends early, new tasks start and the next step stops them.
2. Stop the runner in each VM and run `create.sh` again with the new programs. Settings, token
   and sign-ins stay.
3. Run `install.sh` again and restart `constellation-hub`. Then start the runners, and end the
   drain.

Both scripts change none of the programs when a file of `deploy/` or a program is missing, or while the
updater works. Only `updater`, `gh` and `VERSION` may be missing, in a folder that is no release.

A step back to an older Hub needs the database from before: a Hub refuses one whose schema a newer Hub
has changed. So copy `/var/lib/constellation` while the Hub is stopped.

### Moving the Hub

Two Hubs with the same App and the same projects would both start work for one label. So stop the
old one for good first. Then copy `hub.db`, with `hub.db-wal` and `hub.db-shm` if they are there, and
the folder `tailnet` when the new Hub takes over the address. Tokens, projects and deliveries move with the
database.

### What can go wrong

- **The runner does not start:** `journalctl -u constellation-runner` in the VM says why, for
  example which sign-in is missing. It tries again every 30 seconds.
- **The runner does not reach the Hub:** `systemctl status constellation-runner` in the VM says whether it is
  connected. If not, on the VM's host, look at `constellation-hub-link.socket`,
  at `getent hosts` for the Hub's name, and at `tailscale status`. An error about the certificate
  means that something else answered.
- **The Hub runs, but its tailnet address does not answer:** it goes on without the address after
  a failure there, and the log says so. Restart `constellation-hub` when the cause is gone.
- **A start of the Hub that fails** is tried again every 10 seconds. The log has the reason.

## References

- Rationale: [ADR-0035](../adr/0035-make-the-chief-a-claude-session-that-operates-constellation.md) (a second service on the Hub's machine), [ADR-0021](../adr/0021-serve-the-hub-on-a-tailnet-address-of-its-own.md), [ADR-0023](../adr/0023-run-each-runner-in-a-vm-that-reaches-only-the-hub.md), [ADR-0027](../adr/0027-release-by-the-owners-tag-and-update-from-attested-archives.md)
- Related: [Updater](updater.md), [Hub core](hub-core.md), [Task sandbox](task-sandbox.md), [Deliveries](deliveries.md), [Chief](chief.md), [Chief session](chief-session.md)
- Built in: [Roadmap, Phase 4](../plans/roadmap.md#phase-4--what-needs-me)
