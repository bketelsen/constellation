#!/bin/sh
# Sets up the VM of a runner, as root in the VM. create.sh calls it.
#
# usage: setup.sh HOST HUB      HOST is the address of the VM's host on its bridge
set -eu
[ $# = 2 ] || { sed -n 's/^# usage: /usage: /p' "$0" >&2; exit 2; }
host=$1 hub=$2
cd "$(dirname "$0")"

# Nothing changes when a file is not there. Only these can be missing, in a folder that is no release.
while read -r source _; do
  case $source in '' | '#'* | updater | gh | VERSION) continue ;; esac
  [ -f "${source##*/}" ] || { echo "nothing is installed, because this file is missing: $source" >&2; exit 1; }
done <files
# And nothing changes while the updater works.
install -d -m 0700 /var/lib/constellation-updater
exec 9>/var/lib/constellation-updater/lock
flock -n 9 || { echo "nothing is installed, because the updater runs: see journalctl -u constellation-updater" >&2; exit 1; }

# Change these together, and then the versions in docs/design/task-sandbox.md.
node=24.24.0 mise=2026.11.6 claude=2.1.346 codex=0.171.0
case $(uname -m) in
  x86_64) arch=x64
    node_sum=dde10a3a9dc4b3a942ecd0aef322dd9ed3ad869eebe7988cfba8101efd6ea937
    mise_sum=5fb74f80aab81e0a5ca20eb6414cc69b78ae0cab1deaeb521572ed26d8d4a6e3 ;;
  aarch64) arch=arm64
    node_sum=b6f6681e3560e4d61ffbcd6686e25640624276f4b6b28015647bbeee0fb9a5a8
    mise_sum=85dc0c3514151f8c950745f9cafaec424dd7f13f379108fb60adb1402394a3c1 ;;
  *) echo "no versions for $(uname -m)" >&2; exit 1 ;;
esac
fetch() { # URL SUM FILE
  curl -fsSL --proto '=https' -o "$3" "$1"
  echo "$2  $3" | sha256sum --check --quiet
}

export DEBIAN_FRONTEND=noninteractive
apt-get update -qq
# erofs-utils is for the checks of a project: mise does not have it, and a task cannot install packages.
apt-get install -qq --yes --no-install-recommends bubblewrap ca-certificates curl erofs-utils gcc git jq libc6-dev make nftables \
  ripgrep socat unattended-upgrades xz-utils >/dev/null

# The runner's user, who cannot sign in, and the folders for its sign-ins.
getent passwd runner >/dev/null || useradd --create-home --shell /bin/bash runner
chmod 0700 /home/runner
install -d -o runner -g runner -m 0700 /home/runner/signin /home/runner/signin/claude /home/runner/signin/codex

# The firewall comes before anything that runs as this user.
sed "s/@HOST@/$host/" nftables.conf >/etc/nftables.conf
systemctl enable --quiet nftables.service
systemctl restart nftables.service
echo 'kernel.yama.ptrace_scope = 1' >/etc/sysctl.d/60-constellation.conf
sysctl --quiet --load /etc/sysctl.d/60-constellation.conf
# The Hub's name leads to the host, which passes the connection on (port 7717).
sed -i '/# constellation$/d' /etc/hosts
echo "$host $hub # constellation" >>/etc/hosts

# The agent programs, where the runner's user cannot change them.
install -d -m 0755 /opt/constellation /opt/constellation/bin
if [ "$(/opt/constellation/node/bin/node --version 2>/dev/null)" != "v$node" ]; then
  fetch "https://nodejs.org/dist/v$node/node-v$node-linux-$arch.tar.gz" "$node_sum" node.tar.gz
  rm -rf /opt/constellation/node
  install -d -m 0755 /opt/constellation/node
  tar -xzf node.tar.gz -C /opt/constellation/node --strip-components=1 --no-same-owner
  rm node.tar.gz
fi
if ! echo "$mise_sum  /usr/local/bin/mise" | sha256sum --check --status 2>/dev/null; then
  fetch "https://github.com/jdx/mise/releases/download/v$mise/mise-v$mise-linux-$arch" "$mise_sum" mise
  install -m 0755 mise /usr/local/bin/mise
  rm mise
fi
PATH=/opt/constellation/node/bin:$PATH npm install --global --prefix /opt/constellation/agents --no-audit --no-fund --loglevel error \
  "@anthropic-ai/claude-code@$claude" "@openai/codex@$codex"
modules=/opt/constellation/agents/lib/node_modules
printf '#!/bin/sh\nexec %s "$@"\n' "$modules/@anthropic-ai/claude-code/bin/claude.exe" >/opt/constellation/bin/claude
printf '#!/bin/sh\nexec %s "$@"\n' "/opt/constellation/node/bin/node $modules/@openai/codex/bin/codex.js" >/opt/constellation/bin/codex
chmod 0755 /opt/constellation/bin/claude /opt/constellation/bin/codex

while read -r source target mode _; do
  case $source in '' | '#'*) continue ;; esac
  file=${source##*/} # create.sh puts them all in one folder
  if [ -f "$file" ]; then
    install -D -m "$mode" "$file" "$target.new"
    mv "$target.new" "$target"
  elif [ "$source" = VERSION ]; then
    rm -f "$target" # these programs are no release, so the updater installs nothing over them
  else
    echo "not there, so nothing changes: $target"
  fi
done <files
rm -f /var/lib/constellation-updater/state.json # an update that was cut off is over now
install -d -m 0700 /etc/constellation
[ -e /etc/constellation/runner.env ] ||
  printf 'CONSTELLATION_HUB=https://%s:7717\nRUNNER_ARGS=\n' "$hub" >/etc/constellation/runner.env
[ -e /etc/constellation/updater.env ] || (
  umask 077
  printf 'UPDATER_ARGS=-role runner\nCONSTELLATION_HUB=https://%s:7717\nCONSTELLATION_CLIENT_TOKEN=\n' "$hub" >/etc/constellation/updater.env
)
systemctl daemon-reload
echo "in place, not started: it needs the two sign-ins, and its token in /etc/constellation/token.env"
