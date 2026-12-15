package session

import (
	"encoding/json"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/bketelsen/constellation/pkg/schema/events"
)

// A type that is not in this list is refused, so one that is new in the schema
// stays refused until somebody lets the sidecar emit it on purpose.
func TestSidecarEmitsOnlyListedTypes(t *testing.T) {
	listed := []string{
		"turn.started", "turn.finished",
		"text.delta", "thinking.delta", "message.completed",
		"tool.started", "tool.output", "tool.finished",
	}
	var examples struct {
		Valid []struct {
			Value struct {
				Type events.EventType `json:"type"`
				Data json.RawMessage  `json:"data"`
			} `json:"value"`
		} `json:"valid"`
	}
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "schema", "testdata", "events.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &examples); err != nil {
		t.Fatal(err)
	}
	data := map[string]json.RawMessage{}
	for _, e := range examples.Valid {
		if len(e.Value.Data) > 0 {
			data[string(e.Value.Type)] = e.Value.Data
		}
	}

	for _, typ := range slices.Sorted(maps.Keys(events.DataTypes)) {
		if len(data[typ]) == 0 {
			t.Errorf("%s has no example in schema/testdata/events.json", typ)
			continue
		}
		line, err := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"method":  "event",
			"params": map[string]any{
				"ts":   "2026-01-02T03:04:05Z",
				"type": typ,
				"data": data[typ],
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		var got []events.Body
		p := newPeer(io.Discard, handlers{event: func(body events.Body) error {
			got = append(got, body)
			return nil
		}})
		err = p.receive(line)
		allowed := slices.Contains(listed, typ)
		if SidecarMayEmit(events.EventType(typ)) != allowed {
			t.Errorf("SidecarMayEmit(%s) = %t, want %t", typ, !allowed, allowed)
		}
		if allowed {
			if err != nil || len(got) != 1 || string(got[0].Type) != typ {
				t.Errorf("%s: err %v, %d events handed on, want it handed on", typ, err, len(got))
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), "may not emit "+typ) {
			t.Errorf("%s: err %v, want the sidecar refused", typ, err)
		}
		if len(got) != 0 {
			t.Errorf("%s: handed on %d events despite the refusal", typ, len(got))
		}
	}
}
