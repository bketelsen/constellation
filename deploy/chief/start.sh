#!/bin/sh
# Starts the service of the chief, as its own user. Before that it gets Node and the packages from npm that this
# release names, when they are not there yet. They are in no release, because the license of the Agent SDK does not allow it.
#
# usage: chief-start            the service, which systemd starts
#        chief-start sign-in    signs it in to Claude, at a terminal
set -eu
case ${1-} in '' | sign-in) ;; *) sed -n 's/^# \(usage: \|       \)/\1/p' "$0" >&2; exit 2 ;; esac
[ "$(id -un)" = constellation-chief ] || { echo "this has to run as constellation-chief: sudo -u constellation-chief $0 ${1-}" >&2; exit 1; }
release=/usr/local/lib/constellation/chief.tar.gz
export HOME=/var/lib/constellation-chief
cd "$HOME"
umask 077

# Change these together.
node=24.24.0
case $(uname -m) in
  x86_64) arch=x64 node_sum=dde10a3a9dc4b3a942ecd0aef322dd9ed3ad869eebe7988cfba8101efd6ea937 ;;
  aarch64) arch=arm64 node_sum=b6f6681e3560e4d61ffbcd6686e25640624276f4b6b28015647bbeee0fb9a5a8 ;;
  *) echo "no version of Node for $(uname -m)" >&2; exit 1 ;;
esac

name=$(sha256sum "$release" | cut -c1-16)-node-$node
program=$HOME/program/$name
if [ ! -e "$program/complete" ]; then
  echo "getting Node $node and the packages from npm" >&2
  mkdir -p program
  exec 9>program/lock # a sign-in and the service can start at the same time
  flock 9
fi
if [ ! -e "$program/complete" ]; then
  rm -rf "$program"
  mkdir -p "$program/node"
  curl -fsSL --proto '=https' --retry 3 -o "$program/node.tar.gz" "https://nodejs.org/dist/v$node/node-v$node-linux-$arch.tar.gz"
  echo "$node_sum  $program/node.tar.gz" | sha256sum --check --quiet
  tar -xzf "$program/node.tar.gz" -C "$program/node" --strip-components=1
  rm "$program/node.tar.gz"
  tar -xzf "$release" -C "$program"
  (cd "$program" && PATH=$program/node/bin:$PATH npm ci --no-update-notifier --ignore-scripts --no-audit --no-fund --loglevel error)
  touch "$program/complete"
fi
exec 9>&-

if [ "${1-}" = sign-in ]; then
  for claude in "$program"/node_modules/@anthropic-ai/claude-agent-sdk-linux-"$arch"/claude; do exec "$claude" auth login; done
fi
# The version that ran before this one stays, so that a step back needs no internet.
touch "$program/complete"
before=$(ls -t program/*/complete | sed -n 2p)
find program -mindepth 1 -maxdepth 1 -type d ! -name "$name" ! -path "${before%/complete}" -exec rm -rf {} +

export CHIEF_HOME=$HOME CHIEF_SOCKET=/run/constellation-chief/chief.sock CHIEF_HUB=http://127.0.0.1:7717 CHIEF_DOCS=$program/docs
# Its shell has Node, and gh of the release.
export PATH=/usr/local/lib/constellation:$program/node/bin:$PATH
exec "$program/node/bin/node" "$program/main.mjs"
