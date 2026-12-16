#!/bin/sh
# Puts the Hub in place on this machine, or a new version of it. It starts nothing and
# restarts nothing, and it keeps the settings that are there.
#
# usage: sudo ./install.sh DIR      DIR has the programs hubd and hub
set -eu
[ $# = 1 ] && [ -f "$1/hubd" ] && [ -f "$1/hub" ] || { sed -n 's/^# usage: /usage: /p' "$0" >&2; exit 2; }
here=$(dirname "$0")

getent passwd constellation >/dev/null ||
  useradd --system --user-group --home-dir /var/lib/constellation --shell /usr/sbin/nologin constellation
install -d -o root -g constellation -m 0750 /etc/constellation
[ -e /etc/constellation/hub.env ] ||
  printf '# More flags for hubd serve, such as -tailnet constellation\nHUB_ARGS=\n' |
    install -o root -g root -m 0600 /dev/stdin /etc/constellation/hub.env
for program in hubd hub; do
  # By another name first, because the old program may run.
  install -o root -g root -m 0755 "$1/$program" "/usr/local/bin/$program.new"
  mv "/usr/local/bin/$program.new" "/usr/local/bin/$program"
done
install -o root -g root -m 0644 "$here/constellation-hub.service" /etc/systemd/system/constellation-hub.service
systemctl daemon-reload
echo "in place, not started: /etc/constellation needs deliveries.json and the App's key"
