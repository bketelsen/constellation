#!/bin/sh
# Regenerates the Go and TypeScript types from schema/*.schema.json.
# Output: pkg/schema/<name>/ (Go) and ts/schema/src/ (TypeScript). Both
# directories hold only generated files, so they are emptied first and a
# removed schema leaves no stale output behind.
#
# Go fields use omitzero but not omitempty, so an explicit empty list (for
# example tools: [], meaning no tools) survives a round trip.
set -eu
cd "$(dirname "$0")/.."

base=https://github.com/bketelsen/constellation/schema
module=github.com/bketelsen/constellation/pkg/schema

rm -rf pkg/schema ts/schema/src
mkdir -p pkg/schema ts/schema/src

set --
for file in schema/*.schema.json; do
	name=$(basename "$file" .schema.json)
	mkdir -p "pkg/schema/$name"
	set -- "$@" \
		--schema-package "$base/$name.schema.json=$module/$name" \
		--schema-output "$base/$name.schema.json=pkg/schema/$name/$name.gen.go"
done

go tool go-jsonschema --tags json --disable-omitempty --capitalization ID --capitalization TS --capitalization UI \
	--schema-root-type "$base/events.schema.json=Event" \
	"$@" schema/*.schema.json

# Decode via pkg/jsonint: JSON Schema counts 1.0 as an integer, encoding/json not.
for file in pkg/schema/*/*.gen.go; do
	sed -e 's/json\.Unmarshal(/jsonint.Unmarshal(/g' -e '/^import "encoding\/json"$/a\
import "github.com/bketelsen/constellation/pkg/jsonint"' "$file" >"$file.tmp"
	grep -Ev '^[[:space:]]*//' "$file.tmp" | grep -q '[^a-z]json\.' || sed -i.bak '/^import "encoding\/json"$/d' "$file.tmp"
	mv "$file.tmp" "$file"
done
rm -f pkg/schema/*/*.bak

for file in schema/*.schema.json; do
	name=$(basename "$file" .schema.json)
	go run ./internal/tools/genunions "$file" "pkg/schema/$name/unions.gen.go"
done

node ts/schema/scripts/generate.mjs schema ts/schema/src
