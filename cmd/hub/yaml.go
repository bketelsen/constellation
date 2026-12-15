package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/bketelsen/constellation/pkg/schema/api"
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

// toYAML shows a version as a file that hub project apply takes.
func toYAML(v api.ProjectVersion) (string, error) {
	raw, err := json.Marshal(v.Spec)
	if err != nil {
		return "", err
	}
	// JSON is YAML, once the characters that YAML allows only as escapes are ones.
	// Only its style changes, so the fields keep their order.
	var document yaml.Node
	if err := yaml.Unmarshal([]byte(clean(string(raw))), &document); err != nil {
		return "", err
	}
	each(&document, func(n *yaml.Node) {
		n.Style = 0
		if clean(n.Value) != n.Value {
			n.Style = yaml.DoubleQuotedStyle // where the escapes of clean have a meaning
		}
	})
	var spec strings.Builder
	out := yaml.NewEncoder(&spec)
	out.SetIndent(2)
	if err := errors.Join(out.Encode(&document), out.Close()); err != nil {
		return "", err
	}
	about := fmt.Sprintf("version %d, saved %s by %s", v.Version, v.CreatedAt.UTC().Format("2006-01-02 15:04:05 UTC"), v.Author)
	if v.Reason != "" {
		about += ": " + v.Reason
	}
	return "# " + strings.ReplaceAll(clean(about), "\n", " ") + "\n" + clean(spec.String()), nil
}

// each calls f for a node and all below it. An alias has no nodes of its own.
func each(n *yaml.Node, f func(*yaml.Node)) {
	f(n)
	for _, child := range n.Content {
		each(child, f)
	}
}
