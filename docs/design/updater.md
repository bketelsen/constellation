# Updater

Living document. Rationale:
[ADR-0027](../adr/0027-release-by-the-owners-tag-and-update-from-attested-archives.md), which is
Proposed. There is no release yet, so nothing of this has run on a real machine.
Contracts: none of its own; the list of files is in `deploy/hub/files` and `deploy/runner/files`.

## Overview

`updater` installs a new release on a machine that has the Hub or a runner, when no task runs. A
systemd timer starts it as root. No task of Constellation can start, stop or change it.

```
timer ──► updater ──► GitHub: release, sums, attestation
              ├─────► Hub: drain, wait, is it well
              └─────► systemd and files: stop, copy, replace, start
```

## Design

The program is [`cmd/updater`](../../cmd/updater/main.go), and its work is in
[`internal/updater`](../../internal/updater/updater.go). Each start does this:

1. **Is there one?** It reads the installed version from `/usr/local/lib/constellation/VERSION`, and
   asks GitHub for the newest release. Programs that are no release are left alone.
2. **Where does it come from?** It downloads the archive into its own folder, and checks the sum
   and the attestation. Only then does it unpack it.
3. **Drain.** It starts a [drain](hub-core.md#draining-the-hub) with the reason
   `updater NAME: update to VERSION`, where NAME ends with a part of the id of its token, which the Hub's page and `hub drain show` have, and waits
   until no task runs.
   - When tasks still run after `-wait`, it gives up until the next time. It stops no task.
   - It waits for the drain of another updater to end. A drain of somebody else, or its own one that
     somebody ends by hand, makes it give up until the next time.
   - The Hub keeps one drain and no owner of it. So one that starts in the moment in which the updater starts
     or ends its own can be replaced, or ended with it.
   - The drain is 30 minutes longer than the wait, so an updater that is gone holds up no work for long.
4. **Copy.** It stops the service, and copies the files that the release replaces, and on the
   Hub's machine the database.
5. **Install.** It puts the files in place, the service's program after the others and then
   `VERSION`, and starts the service.
6. **Is it well?** The service has to run and the Hub has to answer for 45 seconds without a break. What
   is still or again wrong after 5 minutes ends the try. On a runner's machine, at least as many runners as before have to be connected.
7. **If not,** the old files and the copy of the database come back, and the old version starts. The
   version is noted in `refused`, and is not tried again on this machine.
8. The drain ends last.

A release that changes a file with `hand` behind it in the list, such as the setup of the VM or its
firewall, is not installed. The updater's unit fails and says so: run `create.sh`
([A new version](deployment.md#a-new-version)).

### When it is killed

Before each part, the updater writes to `state.json` what it is about to do. A file changes at once or not at
all. systemd starts an updater again that was killed, and the timer starts it after a start of
the machine. It then goes by the state:

| State | What can have happened | What it does |
| --- | --- | --- |
| none, or `drain` | nothing is changed | ends its drain, and begins from the start |
| `save` | the service may be stopped | starts the old version |
| `install`, with the old program | some files are new, and the new program never ran | puts the old files back, not the database |
| `return`, with the old program | the old version may have done new work | the same |
| both, with the new program | the new version may have run, and may have new work | puts its files in place again, and looks whether it is well |
| `return`, without the program | the database is half back | puts the copy and the old files back |

On the way back, the service's program goes away first and comes back last. So the service cannot start
with a database that is half back. If the machine loses its power in these moments, the service
starts only when the updater has run again.

After a kill, the updater stops the service only to go back from a version that is not well: the machine
may have been off for longer than the drain, and its service may have work.

A signal to stop ends the wait. From the stop of the service on, it changes nothing, and what
fails after it is not held against the new version.

With a made-up systemd, Hub, GitHub and clock, `TestKilledAtEachStep` kills the updater before each
change, and then the next one too, at every fifth of its changes. `TestFailureAtEachStep` lets each change fail once, and
kills the updater after it.

## Operational notes

- **Turn it on,** for each machine by itself. It needs a client token of its own, which the Hub's machine makes:
  `sudo -u constellation hubd token client -db /var/lib/constellation/hub.db NAME`. Put it into
  `/etc/constellation/updater.env` as `CONSTELLATION_CLIENT_TOKEN`, as root, on the Hub's machine or in the VM
  (`incus exec constellation-runner -- bash`). There, as root:

  ```
  systemctl start constellation-updater     # once, to see what it says
  systemctl enable --now constellation-updater.timer
  ```

- **Once a day** the timer starts it, at 04:00, and 2 minutes after the machine starts.
- **The flags** are in `UPDATER_ARGS` in that file: `-role`, `-name` for the reason of the drain, `-wait`
  (3 hours), and `-age`, how old a release has to be. It is 36 hours for a Hub, so that the runners come first.
- **What it did** is in `journalctl -u constellation-updater`. Something wrong, such as a release that is
  not attested, also makes the unit fail. The Hub's page shows the drain, and not that an update
  gave up.
- **A version in `refused`** is tried again when you remove the file
  `/var/lib/constellation-updater/refused`.
- **The folder `old`** there has the files and the database from before the last update. The
  next update replaces them. What the Hub did since then is not in it.
- **"Well" is not everything.** The updater asks the Hub at its own machine. It does not see that the Hub has no
  address on the tailnet, or that a delivery goes wrong.
- **An update that is cut off while the machine is off** goes on when it is on again. If the new version
  then turns out not to work, the database is from before the update.
- **What the Hub takes in while the new version is tried,** such as a new task, a token or a browser's link, is
  lost when the old one comes back. So run no `hubd` command while the Hub drains for an update. No task starts in that time, and an issue that got its label then is found again.

## References

- Rationale: [ADR-0027](../adr/0027-release-by-the-owners-tag-and-update-from-attested-archives.md)
- Related: [Deployment](deployment.md), [Hub core](hub-core.md)
- Built in: [Roadmap, Phase 4](../plans/roadmap.md#phase-4--what-needs-me)
