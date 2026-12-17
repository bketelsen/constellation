# Updater

Living document. Rationale:
[ADR-0027](../adr/0027-release-by-the-owners-tag-and-update-from-attested-archives.md) and
[ADR-0033](../adr/0033-update-the-hub-when-its-runners-have-the-release.md) (when).
On 2026-12-16 it installed its first release, `v0.1.1`, on a Hub and two runners, see
[the first updates](#the-first-updates). The step back after a bad start has only run in tests.
Contracts: none of its own; the list of files is in `deploy/hub/files` and `deploy/runner/files`.

## Overview

`updater` installs a new release on a machine that has the Hub or a runner, when no task runs. A
systemd timer starts it as root, each quarter of an hour. No task of Constellation can start, stop or change it.

```
timer ──► updater ──► GitHub: release, sums, attestation
              ├─────► Hub: drain, wait, is it well
              └─────► systemd and files: stop, copy, replace, start
```

## Design

The program is [`cmd/updater`](../../cmd/updater/main.go), and its work is in
[`internal/updater`](../../internal/updater/updater.go). Each start does this:

1. **Is there one?** It reads the installed version from `/usr/local/lib/constellation/VERSION`, and
   asks GitHub for the newest release. When there is no version, because the programs are no release, it
   installs nothing and its unit fails. A release that you installed by hand is updated like any other.
   - **A runner's machine** takes a new release at once.
   - **The Hub's** takes it when all runners that are connected have it or a newer one, which the Hub
     says (`GET /v1/runners`), and at least one is connected. Otherwise it takes it 36 hours after the release. So one
     runner that is off or cannot update does not hold up the Hub for good. Both orders work.
   - While the Hub drains for somebody else, and on the Hub's machine also while another machine
     updates, it downloads nothing and looks again at the next start.
2. **Where does it come from?** It downloads the archive into its own folder, and checks the sum
   and the attestation. Only then does it unpack it. What this check says, and what it does not, is
   [below](#what-the-attestation-says).
3. **Drain.** It starts a [drain](hub-core.md#draining-the-hub) with the reason
   `updater NAME: update to VERSION`, where NAME ends with a part of the id of its token, which the Hub's page and `hub drain show` have, and waits
   until no task runs.
   - When tasks still run after `-wait`, it gives up [for 3 hours](#operational-notes).
   - It stops the service only after it has seen that the Hub drains for it and no task runs. When somebody
     ends the drain in the moment after that look, a task that starts then is stopped with the service, and
     goes back to the queue when its lease ends.
   - It waits for the drain of another updater to end. A drain of somebody else, or its own one that
     somebody ends by hand, makes it give up for 3 hours too.
   - The Hub keeps one drain and no owner of it. So one that starts in the moment in which the updater starts
     or ends its own can be replaced, or ended with it.
   - The drain is 30 minutes longer than the wait, so an updater that is gone holds up no work for long.
4. **Copy.** It stops the service, and copies the files that the release replaces, and on the
   Hub's machine the database.
5. **Install.** It puts the files in place, the service's program after the others and then
   `VERSION`, and starts the service.
6. **Is it well?** The service has to run for 45 seconds without a break. On the Hub's machine, the Hub has
   to answer. On a runner's machine, this machine's runner has to be connected to the Hub, if it was before: the
   runner tells systemd, and `systemctl status constellation-runner` shows it. Other machines do not
   count. What is still or again wrong after 5 minutes ends the try.
7. **If not,** the old files and the copy of the database come back, and the old version starts. The
   version is noted in `refused`, and is not tried again on this machine.
   - The database as the new version left it is kept beside the old one, as `hub.db.of-VERSION-TIME`, with its
     changes in a second file that ends with `-wal`. The log names it, and nothing deletes it.
   - This happens only while the drain of the update is on. A Hub that does not answer is taken to drain
     until the time of the drain is over. After that the Hub may have new work, which the copy does not
     have. So the updater [leaves the decision to you](#when-you-have-to-decide).
   - A runner has no database. Its updater drains the Hub again, waits until no task runs, looks once more,
     and only then goes back. When tasks run for too long, it tries that again 3 hours later, and not at each start.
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
| both, with the program of the release | the new version may have run, and may have new work | puts the files in place that are not there yet, starts the service if it does not run, and looks whether it is well; if not, see 7. It looks at each start, also in the 3 hours after a try in vain |
| both, with any other program | somebody has installed another version by hand | forgets the update, leaves that version as it is, and begins from the start |
| `return`, without the program | the database is half back | puts the copy and the old files back |

On the way back, the service's program goes away first and comes back last. So the service cannot start
with a database that is half back. If the machine loses its power in these moments, the service
starts only when the updater has run again.

After a kill, the updater stops the service only to go back from a version that is not well, and only as 7
says: the machine may have been off for longer than the drain, and its service may have work.

Two updaters on one machine exclude each other with the file `lock`. `install.sh` and `setup.sh` take
it too, so they change nothing while the updater works, and they remove the `state.json` of an update that was cut off.

### What the attestation says

It says that the file `release.yml` of this repository built the archive, at this tag, on a runner of GitHub. It does not say
what that file had in it. **A tag runs the workflow of its own commit.** So who can push a tag `v*` can put a
changed `release.yml` into that commit, without the job `allowed` and without `environment: release`, and
the updater takes what it builds. Runners get tokens of the App that can push tags and change workflows.

| Setting on GitHub | What it stops | What it does not stop |
| --- | --- | --- |
| A ruleset for the tags `v*`: active, restricts creation, update and deletion, and only the role "Repository admin" may pass it | a tag from a token of the App, so also from a task, and from everybody else who can push | somebody or something with the owner's sign-in, such as an agent on the owner's machine |
| The environment `release` with the owner as its reviewer | a run of the unchanged workflow, until the owner approves it, such as after a tag by mistake | a changed workflow, which leaves the environment out |

How to set both is [below](#the-two-settings-on-github).

So the ruleset is the only barrier. `make bump` refuses to make a tag while it is not there
([`scripts/check-tag-rules.mjs`](../../scripts/check-tag-rules.mjs)). That protects nothing by itself: without the
ruleset, others can still push tags. Do not turn an updater on before the ruleset is there.

A signal to stop ends the wait. From the stop of the service on, it changes nothing, and what
fails after it is not held against the new version.

With a made-up systemd, Hub, GitHub and clock, `TestKilledAtEachStep` kills the updater before each
change, and then the next one too, at every fifth of its changes. `TestFailureAtEachStep` lets each change fail once, and
kills the updater after it.

### The chief session on the Hub's machine

The files of the [chief session](chief-session.md#the-service) are in `deploy/hub/files`. Where its service is turned on, systemd stops and starts it with the Hub, so the updater has nothing more to do for it. It does not look whether the
chief is well: a chief that does not start brings no old version back, and the web app says that its service does not answer.

## Operational notes

- **Turn it on,** for each machine by itself. It needs [a token](#the-token) of its own, which the Hub's machine makes:
  `sudo -u constellation hubd token updater -db /var/lib/constellation/hub.db NAME`. Put it into
  `/etc/constellation/updater.env` as `CONSTELLATION_CLIENT_TOKEN`, as root, on the Hub's machine or in the VM
  (`incus exec constellation-runner -- bash`). There, as root:

  ```
  systemctl start constellation-updater     # once, to see what it says
  systemctl enable --now constellation-updater.timer
  ```

- **Each quarter of an hour** the timer starts it, and 2 minutes after the machine starts. So an update comes soon after the
  release, at any time of the day, and new work waits meanwhile for the tasks that run.
- **After a try in vain** it leaves that release alone for 3 hours, so that work goes on and nothing is downloaded again and
  again. Such a try is one in which tasks ran for too long, somebody ended the drain, the release did not pass its check, needs a
  hand, or could not be put in place. The file `/var/lib/constellation-updater/later` has the version and the time. Remove it and start
  `constellation-updater` to try it now.
- **The flags** are in `UPDATER_ARGS` in that file: `-role`, `-name` for the reason of the drain, `-wait`
  (3 hours), and `-age`, how old a release has to be. It is 0 for a runner. For a Hub it is 36 hours, and counts only while not
  all connected runners have the release. With `-age 0` a Hub does not wait for them.
- **The folder `old`** there has the files and the database from before the last update. The
  next update replaces them. What the Hub did since then is not in it.
- **"Well" is not everything.** The updater asks the Hub at its own machine. It does not see that the Hub has no
  address on the tailnet, or that a delivery goes wrong.
- **What the Hub takes in while the new version is tried,** such as a new task, a token or a browser's link, is
  not in the database that comes back, and only in the one that is kept. So run no `hubd` command while the Hub drains for an update. No task starts in that time, and an issue that got its label then is found again.
- **The databases that are kept** as `hub.db.of-VERSION-TIME` in `/var/lib/constellation` are yours to delete, each with its
  `-wal`.

### The token

ADR-0027 asks for a token for the drain alone, and ADR-0033 adds the list of connected runners. `hubd token updater` makes it, and the Hub takes it only for
`GET`, `POST` and `DELETE /v1/drain`, and for `GET /v1/runners`. Every other endpoint that takes a token in the header `Authorization` answers 403. It is
no browser's session either, and what needs no token, such as the files of the web app, stays as it is. Who has it, such as root in a runner's VM, can:

- see whether the Hub drains, why, and how many tasks run
- see the name and the version of each runner that is connected
- keep every task that waits from starting, with any reason, for up to 24 hours at a time, and do so again until the
  token is revoked. The Hub still takes in new tasks and deliveries, and [the chief](chief.md) still answers
- end a drain that somebody else has started, also one of another update

It can do nothing more: it starts, stops and shows no task, and changes no project or delivery.

- **Revoke it** with `sudo -u constellation hubd token revoke -db /var/lib/constellation/hub.db updater NAME`. A drain that
  it has started goes on until its time, or until `hub drain end`.
- **The name** is for one updater at a time, and free again after the revocation. A client or a runner can have the same.
- **A client's token** works too, so a machine that has one goes on. It can do much more, so replace it: put the new token into
  `updater.env`, and then revoke the old one with `client` in place of `updater`. The variable keeps its name.

### The two settings on GitHub

For the owner, once, before the first release. Agents do not run this. Both need a
sign-in of `gh` as the owner.

**The ruleset for the tags.** One command:

```
gh api --method POST repos/bketelsen/constellation/rulesets --input - <<'END'
{
  "name": "Release tags",
  "target": "tag",
  "enforcement": "active",
  "bypass_actors": [{ "actor_type": "RepositoryRole", "actor_id": 5, "bypass_mode": "always" }],
  "conditions": { "ref_name": { "include": ["refs/tags/v*"], "exclude": [] } },
  "rules": [
    { "type": "creation" },
    { "type": "update", "parameters": { "update_allows_fetch_and_merge": false } },
    { "type": "deletion" }
  ]
}
END
```

5 is GitHub's number for the role "Repository admin". Or by hand: **Settings**, **Rulesets**, **New ruleset**, **New tag ruleset**.

1. Ruleset name: `Release tags`. Enforcement status: **Active** (it begins as Disabled).
2. Bypass list: **Add bypass**, "Repository admin", and nobody else.
3. Target tags: **Add a target**, include by pattern, `v*`.
4. Tag protections: restrict creations, restrict updates and restrict deletions. Then **Create**.

`node scripts/check-tag-rules.mjs` says nothing and ends with 0 when it is right. `make bump` asks the same.

**The environment `release`.** One command, which makes you its reviewer:

```
gh api --method PUT repos/bketelsen/constellation/environments/release --input - <<END
{ "reviewers": [{ "type": "User", "id": $(gh api user --jq .id) }], "prevent_self_review": false }
END
```

Or by hand: **Settings**, **Environments**, **New environment**, `release`, **Configure environment**, **Required
reviewers** with your own name, **Save protection rules**. Leave **Prevent self-review** off: you push the tag, so you could
not approve your own release.

### What you see

Nobody is told. The Hub's page shows the drain with its reason, and nothing else of an update. Look at
`systemctl status constellation-updater` and `journalctl -u constellation-updater` on each machine.

| What happened | The unit | What the log says | What to do |
| --- | --- | --- | --- |
| nothing new, or updated | ends well | `nothing to do`, `updated` | nothing |
| the Hub waits for its runners or for a drain, or a try was in vain less than 3 hours ago | ends well | `the release waits`, with the reason | nothing; a runner that it names for long has a reason in its own log |
| tasks ran for too long, the Hub drained for somebody else, or somebody ended the drain | ends well | `the update waits` | nothing; it tries again after 3 hours. When it is so each time, raise `-wait`. Until it gives up, no new task starts |
| the release did not work, and the old version is back | fails once | `release … does not work here, and … is back`, with the reason | look at the log of the service from that time |
| the same release after that | ends well | a warning: `this release did not work here and is not tried again` | wait for the next release, or remove the file `/var/lib/constellation-updater/refused` to try it again |
| the release is not attested, GitHub or the Hub does not answer, or the disk is full | fails | `release … is not installed`, with the reason | it tries it again after 3 hours. At the next start, when GitHub did not even name the release, or when the disk has no room for the note of the 3 hours: the download then ends at its first write |
| the release changes a file with `hand` | fails each 3 hours | `it has to be installed by hand` | run `create.sh`. Until then this runner stays on its version, and the Hub takes the release after 36 hours |
| the programs are no release | fails each time | `the programs on this machine are no release` | install a release by hand, or turn the timer off |
| you installed another version after an update that was cut off | goes on | a warning: `somebody has installed another version since then` | nothing |
| the new Hub does not work, and the drain is over | fails each time | `you decide whether … comes back` | see below |
| a new Hub or runner was being looked at, and the updater got a signal to stop, as when the machine goes down | fails | `interrupted: context canceled` | start `constellation-updater` again, which 2 minutes after a start of the machine the timer does. [Until then the Hub drains](#when-the-updater-was-interrupted) |
| the release did not work, and the disk is full on the way back | fails | `The way back to … is not finished, and … is stopped`, with `no space left on device` | **the service is stopped.** Make room and start `constellation-updater` again: it finishes the way back. Delete neither `state.json` nor the folder `old`. With `has not begun` instead, the new version is still in place; do the same |
| the old version is back, and the disk is full for the note in `refused` | fails | `… is back`, and `That is not noted yet` | make room. The old version works on, and the next start writes the note |
| the old version does not work either | fails | `the old version … does not work either` | the service is stopped or not well; look at its log |

### When the updater was interrupted

The new version is in place and may run, but nobody has seen that it is well. The Hub stays drained, so that the
updater can still go back, until the time of the drain is over: `-wait` and 30 minutes from its start, which is
3.5 hours. No new task starts in that time.

- **Start `constellation-updater` again** as the rule. It looks at the new version, and then ends the drain or goes back.
- **`hub drain end` ends the drain by hand.** That is right when you have seen yourself that the new version works, and work
  cannot wait for the updater. Afterwards the updater of the Hub does not go back by itself any more. Start it all the same: it
  still has to end the update.
- Do not end the drain by hand when the Hub or the runner is not well. Let the updater go back first.

### When you have to decide

The Hub of the new version is in place and is not well, and the time of the drain is over, such as
after the machine was off in the middle of an update. The updater has changed nothing since then and installs nothing new. Each start looks
again, and the update ends by itself when the Hub is well.

- **To keep the new version,** remove the cause that the log names, such as a token that is not valid, and start
  `constellation-updater` again.
- **To go back,** you give up what the Hub has done since the update. As root, with the folder of the old release:

  ```
  systemctl stop constellation-hub
  cd /var/lib/constellation
  mkdir newer && mv hub.db* newer/
  cp -p /var/lib/constellation-updater/old/0-hub.db hub.db
  [ ! -e /var/lib/constellation-updater/old/1-hub.db-wal ] || cp -p /var/lib/constellation-updater/old/1-hub.db-wal hub.db-wal
  OLD_RELEASE/deploy/hub/install.sh OLD_RELEASE
  echo "NEW_VERSION by hand" >/var/lib/constellation-updater/refused
  systemctl start constellation-hub
  ```

  `install.sh` makes the updater forget the update. The line in `refused`, with a version such as `v0.2.0`, keeps it from
  installing the same release again.

### The first updates

On 2026-12-16 a Hub and two runners, each in a VM, had `v0.1.0`, installed by hand, and `v0.1.1` came out.
The age that a release must have was set to 0 for these runs.

- **The runners** took turns: the second one waited until the drain of the first had ended. Each update
  took 51 s, and each runner was connected again.
- **The Hub** waited 8 min 45 s for the one task that ran, a coder in the middle of its work, and then stopped. It
  listened again less than a second after the stop, and both runners were back within 8 s. No task started until the 45 s of watching were over.
- **The delivery of that task** went on in the new version with the review, and ended in a pull request that
  the owner merged.

## References

- Rationale: [ADR-0027](../adr/0027-release-by-the-owners-tag-and-update-from-attested-archives.md), [ADR-0033](../adr/0033-update-the-hub-when-its-runners-have-the-release.md)
- Related: [Deployment](deployment.md), [Hub core](hub-core.md)
- Built in: [Roadmap, Phase 4](../plans/roadmap.md#phase-4--what-needs-me)
