package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"go.yaml.in/yaml/v3"
)

// toJSON reads one YAML document, which can be JSON. The Hub checks what it says.
func toJSON(raw []byte) (json.RawMessage, error) {
	documents := yaml.NewDecoder(bytes.NewReader(raw))
	var document yaml.Node
	if err := documents.Decode(&document); errors.Is(err, io.EOF) {
		return nil, errors.New("the file is empty")
	} else if err != nil {
		return nil, err
	}
	if err := documents.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return nil, errors.New("the file must have one document")
	}
	each(&document, func(n *yaml.Node) {
		if n.Tag == "!!timestamp" { // JSON has no dates, so it is what the file says
			n.Tag = "!!str"
		}
	})
	var spec any
	if err := document.Decode(&spec); err != nil {
		return nil, err
	}
	return json.Marshal(spec)
}

// toYAML shows a spec as a file that hub project apply takes, with a comment on
// its first line.
func toYAML(comment string, spec json.RawMessage) (string, error) {
	// JSON is YAML, once the characters that YAML allows only as escapes are ones.
	// Only its style changes, so the fields keep their order.
	var document yaml.Node
	if err := yaml.Unmarshal([]byte(clean(string(spec))), &document); err != nil {
		return "", err
	}
	each(&document, func(n *yaml.Node) {
		n.Style = 0
		if clean(n.Value) != n.Value {
			n.Style = yaml.DoubleQuotedStyle // where the escapes of clean have a meaning
		}
	})
	var text strings.Builder
	out := yaml.NewEncoder(&text)
	out.SetIndent(2)
	if err := errors.Join(out.Encode(&document), out.Close()); err != nil {
		return "", err
	}
	return "# " + strings.ReplaceAll(clean(comment), "\n", " ") + "\n" + clean(text.String()), nil
}

// each calls f for a node and all below it. An alias has no nodes of its own.
func each(n *yaml.Node, f func(*yaml.Node)) {
	f(n)
	for _, child := range n.Content {
		each(child, f)
	}
}
