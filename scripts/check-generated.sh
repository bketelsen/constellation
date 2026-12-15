#!/bin/sh
# Fails when pkg/schema or ts/schema/src differ from a fresh run of
# scripts/generate.sh: stale, missing or extra files, and files there that are
# not committed. It generates into a scratch directory outside the working
# tree and never changes the working tree.
set -eu
cd "$(dirname "$0")/.."
root=$(pwd -P)
out=$(cd "$(mktemp -d)" && pwd -P)
trap 'rm -rf "$out"' EXIT
case "$out/" in "$root"/*)
	echo "FAIL generated: scratch directory $out is inside the working tree; set TMPDIR"
	exit 1 ;;
esac

fail=0
dirs="pkg/schema ts/schema/src"
# shellcheck disable=SC2086 # $dirs is a list of paths without spaces.
uncommitted=$(git status --porcelain --untracked-files=all --ignored -- $dirs)
if [ -n "$uncommitted" ]; then
	echo "FAIL generated: commit, move or remove these files:"
	echo "$uncommitted"
	fail=1
fi
./scripts/generate.sh "$out"
for dir in $dirs; do
	if ! drift=$(diff -rq "$out/$dir" "$dir" 2>&1); then
		echo "FAIL generated: $dir differs from schema/*.schema.json; run make generate and commit:"
		echo "$drift" | sed "s|$out/|fresh |g"
		fail=1
	fi
done
[ "$fail" -eq 0 ] || exit 1
echo "ok   generated: pkg/schema and ts/schema/src match schema/*.schema.json"
