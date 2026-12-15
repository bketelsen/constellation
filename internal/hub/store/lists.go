package store

import "encoding/json"

// Lists of plain strings are stored as JSON. They are not wire input, and this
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
