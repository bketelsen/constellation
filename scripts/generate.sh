#!/bin/sh
# Regenerates the Go and TypeScript types from schema/*.schema.json.
# Usage: scripts/generate.sh [OUT]. Output goes to OUT/pkg/schema/<name>/ (Go)
# and OUT/ts/schema/src/ (TypeScript); OUT defaults to the repository root,
# and check-generated.sh passes a scratch directory. Both directories hold
# only generated files, so they are emptied first and a removed schema leaves
# no stale output behind.
#
# Go fields use omitzero but not omitempty, so an explicit empty list (for
# example tools: [], meaning no tools) survives a round trip.
set -eu
cd "$(dirname "$0")/.."

base=https://github.com/bketelsen/constellation/schema
module=github.com/bketelsen/constellation/pkg/schema

out=${1:-.}
gen=$out/pkg/schema
ts=$out/ts/schema/src
rm -rf "$gen" "$ts"
mkdir -p "$gen" "$ts"

set --
for file in schema/*.schema.json; do
	name=$(basename "$file" .schema.json)
	mkdir -p "$gen/$name"
	set -- "$@" \
		--schema-package "$base/$name.schema.json=$module/$name" \
		--schema-output "$base/$name.schema.json=$gen/$name/$name.gen.go"
done

go tool go-jsonschema --tags json --disable-omitempty --capitalization ID --capitalization TS --capitalization UI \
	--schema-root-type "$base/events.schema.json=Event" \
	--schema-root-type "$base/sidecar.schema.json=Message" \
	--schema-root-type "$base/project.schema.json=ProjectSpec" \
	--schema-root-type "$base/plugin.schema.json=Message" \
	--schema-root-type "$base/runner.schema.json=Message" \
	--schema-root-type "$base/snapshot.schema.json=Snapshot" \
	--schema-root-type "$base/api.schema.json=ProjectVersion" \
	"$@" schema/*.schema.json

# Decode via pkg/jsonint: JSON Schema counts 1.0 as an integer, encoding/json not.
for file in "$gen"/*/*.gen.go; do
	sed -e 's/json\.Unmarshal(/jsonint.Unmarshal(/g' -e '/^import "encoding\/json"$/a\
import "github.com/bketelsen/constellation/pkg/jsonint"' "$file" >"$file.tmp"
	grep -Ev '^[[:space:]]*//' "$file.tmp" | grep -q '[^a-z]json\.' || sed -i.bak '/^import "encoding\/json"$/d' "$file.tmp"
	mv "$file.tmp" "$file"
done
rm -f "$gen"/*/*.bak

for file in schema/*.schema.json; do
	name=$(basename "$file" .schema.json)
	go run ./internal/tools/genunions "$file" "$gen/$name/unions.gen.go"
done

node ts/schema/scripts/generate.mjs schema "$ts"
