package store

import (
	"encoding/json"
	"slices"
	"time"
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

func parseTitles(raw string) (titles map[int]string, err error) {
	err = json.Unmarshal([]byte(raw), &titles)
	return titles, err
}

// ChiefRefs are the references that a run of the chief got with its records, as chief.Refs.
type ChiefRefs struct {
	All      []string `json:"all,omitempty"`
	NeedsYou []string `json:"needsYou,omitempty"`
	// Calls are those of the tools, by the number of the call.
	Calls map[int]ChiefGiven `json:"calls,omitempty"`
	// Got are the calls whose result the runner has got and passed on to the program.
	Got []int `json:"got,omitempty"`
}

// ChiefGiven is what the last answer of a call of a tool had. Try counts how often the runner has sent it.
type ChiefGiven struct {
	Try  int      `json:"try"`
	Refs []string `json:"refs,omitempty"`
	// Offer is what the call prepared for the owner.
	Offer *ChiefOffer `json:"offer,omitempty"`
}

// ChiefOffer is a change that the chief has prepared, as chief.Offer. Only the owner makes it.
type ChiefOffer struct {
	Kind     string `json:"kind"`
	Project  string `json:"project,omitempty"`
	Number   int    `json:"number,omitempty"`
	Delivery string `json:"delivery,omitempty"`
	Note     string `json:"note,omitempty"`
	// Since is when the delivery had last changed.
	Since time.Time `json:"since,omitzero"`
	// Repo is the repository of an issue, also of a new one.
	Repo string `json:"repo,omitempty"`
	// ID is that of the card of a new issue, which has the rest too.
	ID    string `json:"id,omitempty"`
	Title string `json:"title,omitempty"`
	Text  string `json:"text,omitempty"`
}

// Offers returns what the calls have prepared whose results the runner has got. Of two for the same issue or
// delivery the later one counts. A new issue is the same when it has the same title.
func (r ChiefRefs) Offers() (all []ChiefOffer) {
	for _, id := range r.Got {
		if o := r.Calls[id].Offer; o != nil {
			all = slices.DeleteFunc(all, func(b ChiefOffer) bool {
				return b.Delivery == o.Delivery && b.Project == o.Project && b.Number == o.Number && b.Title == o.Title
			})
			all = append(all, *o)
		}
	}
	return all
}

// chiefMove is a delivery that the chief has moved, with its place before and after.
type chiefMove struct {
	ID     string `json:"id"`
	Before int64  `json:"before"`
	After  int64  `json:"after"`
}

func formatMoves(moves []chiefMove) string {
	raw, _ := json.Marshal(moves) // strings and numbers always encode
	return string(raw)
}

func parseMoves(raw string) (moves []chiefMove, err error) {
	err = json.Unmarshal([]byte(raw), &moves)
	return moves, err
}

// Read returns the references of all that the runner has got. What the Hub has only sent can be lost.
func (r ChiefRefs) Read() []string {
	all := slices.Clone(r.All)
	for _, id := range r.Got {
		all = append(all, r.Calls[id].Refs...)
	}
	return all
}

func (r ChiefRefs) format() string {
	raw, _ := json.Marshal(r) // lists of strings always encode
	return string(raw)
}

func (r *ChiefRefs) parse(raw string) error { return json.Unmarshal([]byte(raw), r) }

func (r *ChiefRefs) give(id int, given ChiefGiven) {
	if r.Calls == nil {
		r.Calls = map[int]ChiefGiven{}
	}
	r.Calls[id] = given
}
