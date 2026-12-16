# 0027 — Release by the owner's tag, and update machines from attested archives

- **Status:** Proposed
- **Date:** 2026-12-16

## Context

- Constellation has no release. A new version is built by hand and copied to the machines
  ([Deployment](../design/deployment.md#a-new-version)).
- Constellation works on its own repository. An update can stop the programs that do the work, and
  a program that an agent wrote could become the next Hub.
- Agents never tag. They push branches, with a token of the GitHub App whose right to write
  contents also covers tags, or with the sign-in of the person they work for.
- [Core ADR-0012](https://github.com/frostyard/core/blob/main/docs/adr/0012-svu-versioning-and-rolling-dev-prerelease.md)
  binds this repository from its first release: versions come from `svu` over Conventional
  Commits, `make bump` is the only way to a tag, and each repository has a rolling `dev`
  prerelease.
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
- **The pushed tag starts the workflow `release.yml`,** and nothing else does. It goes on only when
  the owner of the repository pushed the tag, the commit is on `main`, and CI passed there.
  The job that publishes uses the environment `release`, which waits for the owner's approval.
- **Two settings on GitHub belong to this:** a ruleset that lets only the owner make tags `v*`, and
  the environment `release` with the owner as its reviewer. The workflow cannot set them.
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
  files and the copy come back, and that version is not tried again.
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
  about 14 MB to each archive, whose version and sums are in
  [`scripts/release.sh`](../../scripts/release.sh) and have to be raised by hand. It needs the
  internet for the roots of trust.
- The attestation says which workflow built an archive, and not that its code is good. Who can
  push a tag as the owner can make a release, until the two settings are there; an agent that runs
  with the owner's sign-in also passes them. For that case there is only the rule.
- Each machine with an updater has a client token that only root can read. A client token can start
  tasks, so root in a runner's VM can do more to the Hub than before. A token for the drain alone
  would be better, and does not exist yet.
- A runner's machine cannot tell whether its release also suits a Hub that is two releases behind.
- `make bump` and no `dev` release follow core ADR-0012 in its first part and not in its second.
  Core has to allow the difference, or this repository has to publish `dev`.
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
- **Debian packages:** `dpkg` replaces files well, but it does not drain, does not copy the
  database, and cannot go back after a migration. The updater would still be needed around it.
- **Only checksums:** they come from the same place as the archive, so who replaces one
  replaces both.

## References

- Shapes: [Deployment](../design/deployment.md), [Updater](../design/updater.md), [Roadmap](../plans/roadmap.md)
- Builds on: [ADR-0004](0004-ship-the-sidecar-as-a-node-single-executable.md), [ADR-0011](0011-add-runner-protocol-v2-for-resent-offers.md), [ADR-0023](0023-run-each-runner-in-a-vm-that-reaches-only-the-hub.md)
