#!/bin/sh
# Makes a VM for a runner with Incus on this machine, or puts a new version into one that is
# there. It starts no runner, and stops none: do that first for a new version.
#
# usage: ./create.sh VM HUB DIR      HUB is the Hub's name on the tailnet, such as
#        constellation.example.ts.net. DIR has the programs runner and
#        constellation-sidecar, as the folder of a release
set -eu
[ $# = 3 ] && [ -f "$3/runner" ] && [ -f "$3/constellation-sidecar" ] || { sed -n 's/^# \(usage: \|       \)/\1/p' "$0" >&2; exit 2; }
vm=$1 hub=$2 programs=$3 here=$(dirname "$0")
case $hub in *[!a-z0-9.-]* | -*) echo "not the name of a host: $hub" >&2; exit 2 ;; esac

# This machine passes the VMs on to the Hub.
host=$(incus network get incusbr0 ipv4.address | cut -d/ -f1)
[ -n "$host" ] || { echo "the bridge incusbr0 has no IPv4 address" >&2; exit 1; }
for unit in socket service; do
  sed -e "s/@HOST@/$host/" -e "s/@HUB@/$hub/" "$here/constellation-hub-link.$unit" |
    sudo install -o root -g root -m 0644 /dev/stdin "/etc/systemd/system/constellation-hub-link.$unit"
done
sudo systemctl daemon-reload
sudo systemctl enable --quiet constellation-hub-link.socket
sudo systemctl stop constellation-hub-link.service
sudo systemctl restart constellation-hub-link.socket

# Incus would wait for settings on its input.
if ! incus info "$vm" >/dev/null 2>&1; then
  incus launch images:debian/13/cloud "$vm" --vm -c limits.cpu=4 -c limits.memory=8GiB -c boot.autostart=true -d root,size=60GiB </dev/null
fi
timeout 180 sh -c 'until incus exec "$1" -- true </dev/null 2>/dev/null; do sleep 1; done' wait "$vm"
incus exec "$vm" -- cloud-init status --wait </dev/null >/dev/null

# An older version must leave nothing behind, such as its VERSION.
incus exec "$vm" -- rm -rf /root/deploy </dev/null
incus exec "$vm" -- install -d -m 0700 /root/deploy </dev/null
incus file push -q "$here/files" "$here/token.sh" "$vm/root/deploy/" </dev/null
while read -r source _; do
  case $source in
    '' | '#'*) continue ;;
    deploy/*) file=$here/../../$source ;;
    *) file=$programs/$source ;;
  esac
  # setup.sh says what is missing, and changes nothing then.
  if [ -f "$file" ]; then incus file push -q "$file" "$vm/root/deploy/${source##*/}" </dev/null; fi
done <"$here/files"
incus exec "$vm" -- sh /root/deploy/setup.sh "$host" "$hub" </dev/null

# What the checks of a project need and only Debian has: a task cannot install packages. Not in setup.sh,
# because the updater does not install a release that changes that file.
incus exec "$vm" -- env DEBIAN_FRONTEND=noninteractive apt-get install -qq --yes --no-install-recommends \
  erofs-utils fonts-dejavu-core libpangocairo-1.0-0 </dev/null >/dev/null
