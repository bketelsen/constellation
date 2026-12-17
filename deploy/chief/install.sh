#!/bin/sh
# Makes a place for the chief on the Hub's machine, once. Its files came with the Hub (deploy/hub/install.sh or the
# updater), and new versions come with it too. It starts nothing.
#
# usage: sudo ./install.sh
set -eu
[ $# = 0 ] || { sed -n 's/^# usage: /usage: /p' "$0" >&2; exit 2; }
for command in curl flock git nft tar; do
  command -v "$command" >/dev/null || missing="${missing-} $command"
done
[ -z "${missing-}" ] || { echo "nothing is installed, because these programs are missing:$missing" >&2; exit 1; }
for file in /var/lib/constellation/hub.db /usr/local/lib/constellation/chief.tar.gz /etc/systemd/system/constellation-chief.service /etc/constellation/hub.env; do
  [ -f "$file" ] || { echo "nothing is installed, because $file is missing: install this version of the Hub, and start it once" >&2; exit 1; }
done
# A step back of the updater brings the old database of the Hub, without a token from after its copy.
install -d -o root -g root -m 0700 /var/lib/constellation-updater
exec 9>/var/lib/constellation-updater/lock
flock -n 9 || { echo "nothing is installed, because the updater runs: see journalctl -u constellation-updater" >&2; exit 1; }

getent passwd constellation-chief >/dev/null ||
  useradd --system --user-group --home-dir /var/lib/constellation-chief --shell /bin/bash constellation-chief
usermod --append --groups constellation-chief constellation # for the socket; its home is closed to the group
install -d -o constellation-chief -g constellation-chief -m 0700 /var/lib/constellation-chief
if [ ! -e /etc/constellation/chief.nft ]; then
  # It may ask the name servers of this machine, also where they have a private address.
  sed -nE 's/^nameserver[[:space:]]+([0-9.]+)[[:space:]]*$/add element inet constellation_chief resolvers { \1 }/p; s/^nameserver[[:space:]]+([0-9a-fA-F:]*:[0-9a-fA-F:.]*)[[:space:]]*$/add element inet constellation_chief resolvers6 { \1 }/p' /etc/resolv.conf |
    install -o root -g root -m 0644 /dev/stdin /etc/constellation/chief.nft
fi
if [ ! -e /etc/constellation/chief.env ]; then
  # The token goes from the Hub into the file, and to no screen.
  token=$(runuser -u constellation -- /usr/local/bin/hubd token chief -db /var/lib/constellation/hub.db chief)
  (umask 077 && printf '# The model of the chief: opus, sonnet or the full name of one\nCHIEF_MODEL=opus\nCHIEF_TOKEN=%s\n' "$token" >/etc/constellation/chief.env.new)
  mv /etc/constellation/chief.env.new /etc/constellation/chief.env
fi
systemctl daemon-reload
systemctl enable --quiet constellation-chief
cat <<'END'
in place, not started. What is left:
1. sudo -u constellation-chief /usr/local/lib/constellation/chief-start sign-in
2. -chief-socket /run/constellation-chief/chief.sock in HUB_ARGS in /etc/constellation/hub.env
3. sudo systemctl restart constellation-hub
END
