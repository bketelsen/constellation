// Package schema embeds the JSON Schemas for Constellation's contracts.
// Generated Go types live in pkg/schema; see README.md in this directory.
package schema

import "embed"

// Base is the URI prefix of every schema $id.
const Base = "https://github.com/bketelsen/constellation/schema/"

// Files holds the *.schema.json files.
//
//go:embed *.schema.json
var Files embed.FS
