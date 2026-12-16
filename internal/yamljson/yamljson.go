// Package yamljson reads and writes the YAML files of the contracts, whose
// schemas and decoders are for JSON.
package yamljson

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"

	"github.com/bketelsen/constellation/internal/cleantext"
	"github.com/bketelsen/constellation/pkg/jsonint"
)

// escapes finds each escape of a JSON text: a surrogate pair such as
// \ud83d\ude00, the half of one, or any other. Only a half has a first group.
var escapes = regexp.MustCompile(`\\(?:u[dD][89abAB][[:xdigit:]]{2}\\u[dD][c-fC-F][[:xdigit:]]{2}|(u[dD][89a-fA-F][[:xdigit:]]{2})|.)`)

// ToJSON reads one YAML document, which can be JSON. It checks no schema.
func ToJSON(raw []byte) (json.RawMessage, error) {
	// JSON stays as it is, because YAML does not have all of it: its \u escapes
	// cannot be surrogate pairs. Like YAML, it must be UTF-8 and repeat no key, and
	// a half of a pair, which Go reads as U+FFFD, is an error.
	if utf8.Valid(raw) && json.Valid(raw) {
		for _, m := range escapes.FindAllSubmatch(raw, -1) {
			if m[1] != nil {
				return nil, fmt.Errorf("the escape %s is half a character", m[0])
			}
		}
		return jsonint.Canonical(raw)
	}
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

// ToYAML shows a spec as a file that hub project apply takes, with a comment on
// its first line.
func ToYAML(comment string, spec json.RawMessage) (string, error) {
	return toYAML(comment, spec, cleantext.Clean)
}

// ToASCII is ToYAML without a comment for a spec that somebody approves: two specs that differ
// also look different.
func ToASCII(spec json.RawMessage) (string, error) {
	text, err := toYAML("", spec, cleantext.ASCII)
	_, text, _ = strings.Cut(text, "\n")
	return text, err
}

func toYAML(comment string, spec json.RawMessage, clean func(string) string) (string, error) {
	// JSON is YAML, once the characters that YAML allows only as escapes are ones.
	// Only its style changes, so the fields keep their order.
	var document yaml.Node
	if err := yaml.Unmarshal([]byte(clean(string(spec))), &document); err != nil {
		return "", err
	}
	each(&document, func(n *yaml.Node) {
		n.Style = 0
		if clean(n.Value) != n.Value {
			n.Style = yaml.DoubleQuotedStyle // where the escapes have a meaning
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
