#!/bin/sh
# Builds the archive of a release for this machine's platform in dist/ (ADR-0027). It
# publishes nothing: that is the job of .github/workflows/release.yml.
#
# usage: scripts/release.sh VERSION      VERSION is a tag such as v0.1.0, or any other word
#        for an archive that no updater takes for a release
set -eu
[ $# = 1 ] || { sed -n 's/^# \(usage: \|       \)/\1/p' "$0" >&2; exit 2; }
version=$1
case $version in '' | *[!A-Za-z0-9.-]*) echo "not a version: $version" >&2; exit 2 ;; esac
cd "$(dirname "$0")/.."

# The program that checks the attestation of the next release. Change these together.
gh=2.107.0
case $(uname -s)-$(uname -m) in
  Linux-x86_64) arch=amd64 gh_sum=3ff57ee1d323cf8ccb836f8fa4e59b9490aec0ebf596478e90f2ddd796bbb270 ;;
  Linux-aarch64) arch=arm64 gh_sum=2aa49071b5cc4665ae6f3af7d513f874fa9a648daf0aa4107f0630444ffbca1f ;;
  *) echo "no release for $(uname -s) on $(uname -m)" >&2; exit 1 ;;
esac

name=constellation_${version}_linux_$arch
out=dist/$name
rm -rf "$out" "$out.tar.gz"
mkdir -p "$out" dist/download

"${MAKE:-make}" --no-print-directory web sidecar chief
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${version#v}" -o "$out/" ./cmd/hubd ./cmd/hub ./cmd/runner ./cmd/updater
install -m 0755 sidecar/dist/constellation-sidecar "$out/constellation-sidecar"
install -m 0644 sidecar/dist/sidecar.cjs.LEGAL.txt "$out/constellation-sidecar.LEGAL.txt"

install -m 0644 chief/dist/chief.tar.gz "$out/chief.tar.gz"

archive=dist/download/gh_${gh}_linux_$arch.tar.gz
if ! echo "$gh_sum  $archive" | sha256sum --check --status 2>/dev/null; then
  curl -fsSL --proto '=https' -o "$archive" "https://github.com/cli/cli/releases/download/v$gh/gh_${gh}_linux_$arch.tar.gz"
  echo "$gh_sum  $archive" | sha256sum --check --quiet
fi
tar -xzf "$archive" -C "$out" --strip-components=2 "gh_${gh}_linux_$arch/bin/gh"
tar -xzf "$archive" -C dist/download --strip-components=1 "gh_${gh}_linux_$arch/LICENSE"
install -m 0644 dist/download/LICENSE "$out/gh.LICENSE"

install -m 0644 LICENSE "$out/LICENSE"
cp -R deploy "$out/deploy"
echo "$version" >"$out/VERSION"

# The same files make the same archive, whoever builds it and when.
tar --sort=name --owner=0 --group=0 --numeric-owner --mtime="@$(git log -1 --format=%ct)" --mode='u=rwX,go=rX' \
  -C dist -cf - "$name" | gzip -n >"$out.tar.gz"
echo "$out.tar.gz"
