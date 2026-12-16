package vendors

import (
	"encoding/json"
	"strings"

	"github.com/bketelsen/constellation/pkg/jsonint"
)

// What an event shows of a call, as in the sidecar (events.ts).
const (
	maxArgs    = 2000
	maxSummary = 200
)

// clipArgs returns the arguments of a call as an event can have them.
func clipArgs(raw json.RawMessage) any {
	var args any
	if len(raw) <= maxArgs && jsonint.Unmarshal(raw, &args) == nil {
		return args
	}
	return map[string]string{"_clipped": clip(string(raw), maxArgs)}
}

func clip(s string, most int) string {
	s = strings.ToValidUTF8(s, "?")
	if runes := []rune(s); len(runes) > most {
		s = string(runes[:most]) + "…"
	}
	return s
}
