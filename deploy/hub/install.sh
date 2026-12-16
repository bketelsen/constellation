#!/bin/sh
# Puts the Hub in place on this machine, or a new version of it. It starts nothing and
# restarts nothing, and it keeps the settings that are there.
#
# usage: sudo ./install.sh DIR      DIR has the programs hubd and hub, as the folder of a release
set -eu
[ $# = 1 ] && [ -f "$1/hubd" ] && [ -f "$1/hub" ] || { sed -n 's/^# usage: /usage: /p' "$0" >&2; exit 2; }
here=$(dirname "$0")
in_release() { # SOURCE, as in the list: prints where it is
  case $1 in deploy/*) echo "$here/../../$1" ;; *) echo "$programs/$1" ;; esac
}
programs=$1

# Nothing changes when a file is not there. Only these can be missing, in a folder that is no release.
while read -r source _; do
  case $source in '' | '#'* | updater | gh | VERSION) continue ;; esac
  [ -f "$(in_release "$source")" ] || { echo "nothing is installed, because this file is missing: $source" >&2; exit 1; }
done <"$here/files"
# And nothing changes while the updater works.
install -d -o root -g root -m 0700 /var/lib/constellation-updater
exec 9>/var/lib/constellation-updater/lock
flock -n 9 || { echo "nothing is installed, because the updater runs: see journalctl -u constellation-updater" >&2; exit 1; }

getent passwd constellation >/dev/null ||
  useradd --system --user-group --home-dir /var/lib/constellation --shell /usr/sbin/nologin constellation
install -d -o root -g constellation -m 0750 /etc/constellation
[ -e /etc/constellation/hub.env ] ||
  printf '# More flags for hubd serve, such as -tailnet constellation\nHUB_ARGS=\n' |
    install -o root -g root -m 0600 /dev/stdin /etc/constellation/hub.env
[ -e /etc/constellation/updater.env ] ||
  printf 'UPDATER_ARGS=-role hub\nCONSTELLATION_HUB=http://127.0.0.1:7717\nCONSTELLATION_CLIENT_TOKEN=\n' |
    install -o root -g root -m 0600 /dev/stdin /etc/constellation/updater.env
while read -r source target mode _; do
  case $source in '' | '#'*) continue ;; esac
  file=$(in_release "$source")
  if [ -f "$file" ]; then
    # By another name first, because the old program may run.
    install -D -o root -g root -m "$mode" "$file" "$target.new"
    mv "$target.new" "$target"
  elif [ "$source" = VERSION ]; then
    rm -f "$target" # these programs are no release, so the updater installs nothing over them
  else
    echo "not in $programs, so nothing changes there: $target"
  fi
done <"$here/files"
rm -f /var/lib/constellation-updater/state.json # an update that was cut off is over now
systemctl daemon-reload
echo "in place, not started: /etc/constellation needs deliveries.json and the App's key"
