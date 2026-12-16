#!/bin/sh
# Makes the tag of the next release and pushes it, which starts the release (ADR-0027).
# For the owner only, with `make bump`. Agents never run it.
set -eu
die() { echo "bump: $*" >&2; exit 1; }

node "$(dirname "$0")/check-tag-rules.mjs" || die "nothing is released"
[ -t 0 ] || die "only a person at a terminal makes a release"
[ "$(git symbolic-ref --quiet --short HEAD)" = main ] || die "switch to main first"
[ -z "$(git status --porcelain)" ] || die "the working tree is not clean"
git fetch --quiet --tags origin main
[ "$(git rev-parse HEAD)" = "$(git rev-parse FETCH_HEAD)" ] || die "main is not the same as GitHub's"

version=$(go run github.com/caarlos0/svu/v3@v3.4.4 next)
echo "$version" | grep -Eqx 'v[0-9]+\.[0-9]+\.[0-9]+' || die "svu gave no version: $version"
[ -z "$(git ls-remote origin "refs/tags/$version")" ] || die "$version is on GitHub already"
make --no-print-directory ci

printf 'This releases %s from %s. Type the version to go on: ' "$version" "$(git log -1 --format='%h %s')"
read -r typed
[ "$typed" = "$version" ] || die "nothing is released"
git tag -a "$version" -m "$version"
git push origin "refs/tags/$version" || { git tag -d "$version" >/dev/null; die "the push failed, look at the tags on GitHub before you try again"; }
echo "$version is on its way: approve it in the run of the workflow Release"
