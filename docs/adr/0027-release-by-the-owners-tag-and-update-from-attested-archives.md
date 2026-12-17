# 0027 — Release by the owner's tag, and update machines from attested archives

- **Status:** Accepted
- **Date:** 2026-12-16

## Context

- Constellation has no release. A new version is built by hand and copied to the machines
  ([Deployment](../design/deployment.md#a-new-version)).
- Constellation works on its own repository. An update can stop the programs that do the work, and
  a program that an agent wrote could become the next Hub.
- Agents never tag. They push branches, with a token of the GitHub App, which can write contents
  and workflows and so also push tags, or with the sign-in of the person they work for.
- A pushed tag runs the workflow file of its own commit, and not the one on `main`. `main` has no
  protection on GitHub on 2026-12-16.
- [Core ADR-0012](https://github.com/frostyard/core/blob/main/docs/adr/0012-svu-versioning-and-rolling-dev-prerelease.md)
  binds this repository from its first release: versions come from `svu` over Conventional
  Commits, `make bump` is the only way to a tag, and each repository has a rolling `dev`
  prerelease.
- The owner, who also owns core, accepted on 2026-12-16 that this repository has no `dev` prerelease.
- The Hub is on one machine and each runner in a VM of its own
  ([ADR-0023](0023-run-each-runner-in-a-vm-that-reaches-only-the-hub.md)). An older Hub refuses a
  database whose schema a newer one has changed.
- The sidecar holds the Node of the machine that builds it
  ([ADR-0004](0004-ship-the-sidecar-as-a-node-single-executable.md)), so each architecture needs a
  build of its own.

## Decision

**What a release is**

- **The version** is the tag `vMAJOR.MINOR.PATCH`, from `svu next`. `v0: true` in `.svu.yml` keeps the
  major version at 0 until an ADR changes that. No prerelease, and no `dev` release: nothing that
  comes from a merge alone is published.
- **The owner starts it, with `make bump`.** It takes only a clean `main` that is the same as
  GitHub's, runs the gate, and makes and pushes the tag after the owner has typed the version at
  a terminal. Agents do not run it.
- **The pushed tag starts the workflow `release.yml`,** and nothing else does. As it is on `main`, it goes on only when
  the owner of the repository pushed the tag, the commit is on `main`, and CI passed there.
  The job that publishes uses the environment `release`, which waits for the owner's approval.
- **Two settings on GitHub belong to this,** and the workflow cannot set them:
  - **A ruleset for the tags `v*`:** active, it restricts creation, update and deletion, and only the role
    "Repository admin", which is the owner, may pass it. It is the only barrier against a release by somebody
    else. `make bump` refuses while it is missing.
  - **The environment `release`** with the owner as its reviewer. It is a second look at a release of the
    unchanged workflow, and no barrier against a changed one.
- **No release is made and no updater turned on before the ruleset is there.** The commands for both settings are in
  [Updater](../design/updater.md#the-two-settings-on-github).
- **The files** are one archive for linux amd64 and one for arm64, `SHA256SUMS`, and the
  attestation. An archive has `hubd`, `hub`, `runner`, `updater`, the sidecar, GitHub's program `gh`, the
  folder `deploy/` with units and scripts, the licenses and the file `VERSION`.
- **Only the publishing job may write,** and it runs no code of the repository. The jobs that
  build can only read. `make release-files` builds the same archive on a machine, for tests.

**How a machine takes it**

- **The first release is installed by hand.** The owner checks its attestation with their own `gh`.
- **After that, a program of its own can do it:** `updater`, started by a systemd timer that is
  installed and not enabled. It is not a task of Constellation.
- **Before anything is unpacked,** the archive must have the sum in `SHA256SUMS`, and `gh
  attestation verify` must say that this repository's `release.yml` built it, on a runner of
  GitHub, for exactly this tag. The `gh` that is asked is the one from the installed release. Any
  other answer, and no answer, installs nothing.
- **An update** drains the Hub, waits until no task runs, stops the service, copies the database
  and the old files, installs, starts, and looks whether the new version works. If not, the old
  files and the copy come back, and that version is not tried again. The database that the new version
  leaves is kept. When the drain is over, the Hub may have new work, and the owner decides.
- **Runners come first, as a rule.** Each machine looks once a day. A runner's takes a release at
  once, and the Hub's only when the release is 36 hours old. Nothing checks that the runners have it
  by then, so both orders must work: a runner of one release with the Hub of the release before or
  after it. A change that breaks this is made in two releases, or the version of the runner protocol
  refuses the connection.
- **What an update does not change:** the setup of a runner's VM, such as the versions of the agent
  programs and the firewall. A release that changes it waits for the owner and `create.sh`.

## Consequences

- A release costs the owner one command, one typed version and one approval.
- The check of the attestation adds no Go module and no cryptography of ours. It adds a program of
  about 15 MB to each archive, whose version and sums are in
  [`scripts/release.sh`](../../scripts/release.sh) and have to be raised by hand. It needs the
  internet for the roots of trust.
- The attestation names the file, the tag and the repository of the workflow, and not what the file had in
  it. A commit whose `release.yml` has neither the job `allowed` nor the environment gets the same
  identity, and the updater takes its archive. So who can push a tag `v*` can make a release.
- Without the ruleset, every runner with a token to push can do that, and with it a task that gets hold of the
  token. With the ruleset, GitHub refuses such a tag. The environment changes nothing about either.
- The ruleset does not stop an agent that runs with the owner's sign-in: for GitHub it is the owner. For
  that case there is only the rule.
- Each machine with an updater has a client token that only root can read. A client token can start
  tasks, so root in a runner's VM can do more to the Hub than before. A token for the drain alone
  would be better, and does not exist yet.
- A runner's machine cannot tell whether its release also suits a Hub that is two releases behind.
- `make bump` and no `dev` release follow core ADR-0012 in its first part and not in its second.
  The owner has accepted this exception. Core's own documents do not name it yet.
- The name of the repository and of its owner are part of the checks. After a move to an organization
  nothing is released or installed until a new ADR and a release by hand.

## Alternatives considered

- **A button (`workflow_dispatch`) that tags and releases:** no local command, but the workflow would
  need the right to push tags, and everybody who can write, the App included, can press it.
- **A release with each merge, as core's `dev`:** agents merge here, so the next Hub would be
  installed without an act of the owner.
- **The library `sigstore-go` in the updater:** no second program, but dozens of new modules in
  `go.mod`, and a policy for certificates that we would write.
- **A signature with a key of ours (minisign, cosign with a key):** one small check, and a private key
  that somebody must keep, and that says nothing about how the files were built.
- **The updater also asks whether the commit of the tag is on `main`** (the source digest of the
  attestation, and GitHub's comparison of that commit with `main`): two more requests and one more flag for `gh`. It would
  stop a tag on a commit that is nowhere else. But `main` has no protection, so who can push such a
  tag can push the commit to `main` first. It is worth adding on the day when a ruleset keeps direct pushes
  from `main`.
- **Debian packages:** `dpkg` replaces files well, but it does not drain, does not copy the
  database, and cannot go back after a migration. The updater would still be needed around it.
- **Only checksums:** they come from the same place as the archive, so who replaces one
  replaces both.

## References

- Shapes: [Deployment](../design/deployment.md), [Updater](../design/updater.md), [Roadmap](../plans/roadmap.md), [Chief session](../design/chief-session.md)
- Builds on: [ADR-0004](0004-ship-the-sidecar-as-a-node-single-executable.md), [ADR-0011](0011-add-runner-protocol-v2-for-resent-offers.md), [ADR-0023](0023-run-each-runner-in-a-vm-that-reaches-only-the-hub.md)
- Amended in part by: [ADR-0033](0033-update-the-hub-when-its-runners-have-the-release.md), in when a machine takes a release
