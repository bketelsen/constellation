package executor

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/bketelsen/constellation/pkg/jsonint"
)

// object finds the JSON object in an agent's message: the whole message, or the last code
// block in it. It returns the object with kind as its kind and without a head, because the
// runner knows both better. Nothing else is checked here.
func object(message, kind string) ([]byte, error) {
	body := strings.TrimSpace(message)
	if !strings.HasPrefix(body, "{") {
		if blocks := strings.Split("\n"+body, "\n```"); len(blocks) >= 3 {
			_, body, _ = strings.Cut(blocks[len(blocks)-2], "\n")
		}
	}
	var fields map[string]any
	// It refuses a name that is there twice: which one counts would be a guess.
	if err := jsonint.Unmarshal([]byte(body), &fields); err != nil {
		return nil, err
	}
	if fields == nil { // the text was null
		return nil, errors.New("it is no object")
	}
	drop(fields)
	if findings, ok := fields["findings"].([]any); ok {
		for _, f := range findings {
			if finding, ok := f.(map[string]any); ok {
				drop(finding)
			}
		}
	}
	if ideas, ok := fields["ideas"].([]any); ok {
		for _, i := range ideas {
			idea, ok := i.(map[string]any)
			if !ok {
				continue
			}
			drop(idea)
			if evidence, ok := idea["evidence"].([]any); ok {
				for _, e := range evidence {
					if e, ok := e.(map[string]any); ok {
						drop(e)
					}
				}
			}
		}
	}
	fields["kind"] = kind
	delete(fields, "head")
	return json.Marshal(fields)
}

// drop removes the fields that say that there is nothing: an agent must fill each one of an
// answer whose form is forced.
func drop(fields map[string]any) {
	for name, value := range fields {
		empty := value == "" && (name == "blocked" || name == "path")
		if n, ok := value.(float64); ok && (name == "line" || name == "number" || name == "issue") && n < 1 {
			empty = true
		}
		if value == nil || empty {
			delete(fields, name)
		}
	}
}
