package store

import (
	"encoding/json"
	"maps"
	"slices"
)

// Lists of plain strings are stored as JSON, also two in one object. They are not wire input, and this
// file does not import pkg/schema, so it may decode them by itself.

func formatList(list []string) string {
	if list == nil {
		list = []string{}
	}
	raw, _ := json.Marshal(list) // a list of strings always encodes
	return string(raw)
}

func formatFacts(facts any) string {
	raw, _ := json.Marshal(facts) // facts came from JSON
	return string(raw)
}

// parseItems returns each item of a list as it is, for a decoder that knows it.
func parseItems(raw string) (items []json.RawMessage, err error) {
	err = json.Unmarshal([]byte(raw), &items)
	return items, err
}

func parseList(raw string) (list []string, err error) {
	err = json.Unmarshal([]byte(raw), &list)
	return list, err
}

// ChiefRefs are the references that a run of the chief got with its records, as chief.Refs.
type ChiefRefs struct {
	All      []string `json:"all,omitempty"`
	NeedsYou []string `json:"needsYou,omitempty"`
	// Calls are those of the tools, by the id of the call.
	Calls map[string]ChiefGiven `json:"calls,omitempty"`
}

// ChiefGiven is what a call of a tool has returned. Try counts how often the runner has sent it.
type ChiefGiven struct {
	Try  int      `json:"try"`
	Refs []string `json:"refs,omitempty"`
}

// Read returns all references that the run has got.
func (r ChiefRefs) Read() []string {
	all := slices.Clone(r.All)
	for _, id := range slices.Sorted(maps.Keys(r.Calls)) {
		all = append(all, r.Calls[id].Refs...)
	}
	return all
}

func (r ChiefRefs) format() string {
	raw, _ := json.Marshal(r) // lists of strings always encode
	return string(raw)
}

func (r *ChiefRefs) parse(raw string) error { return json.Unmarshal([]byte(raw), r) }

func (r *ChiefRefs) give(id string, given ChiefGiven) {
	if r.Calls == nil {
		r.Calls = map[string]ChiefGiven{}
	}
	r.Calls[id] = given
}
