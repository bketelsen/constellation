#!/bin/sh
# Takes what `hubd token runner` prints, an id and the token, and keeps the token for the
# service. With anything else it changes nothing. As root, in the VM.
#
# usage: ... | token.sh [FILE]
set -eu
file=${1:-/etc/constellation/token.env}
read -r id && read -r token && [ -n "$id" ] && [ -n "$token" ] || { echo "no token on the input, nothing is changed" >&2; exit 1; }
umask 077
# printf is part of the shell, so the token is on no command line.
printf 'CONSTELLATION_RUNNER_TOKEN=%s\n' "$token" >"$file.new"
mv "$file.new" "$file"
echo "the token of the runner $id is in place"
