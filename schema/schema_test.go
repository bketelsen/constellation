package schema_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/schema"
)

// goTypes maps "file#def" (def empty for the root) to the generated Go type.
var goTypes = map[string]func() any{
	"events#":     func() any { return new(events.Event) },
	"events#Body": func() any { return new(events.Body) },
}

// payloads names, per schema, the tag and payload fields of the root union
// and the generated lookup table for the payload's Go type.
var payloads = map[string]struct {
	tag, field string
	types      map[string]func() any
}{
	"events": {"type", "data", events.DataTypes},
}

type fixture struct {
	Name  string          `json:"name"`
	Def   string          `json:"def"`
	Value json.RawMessage `json:"value"`
}

func compiler(t *testing.T) *jsonschema.Compiler {
	t.Helper()
	c := jsonschema.NewCompiler()
	c.AssertFormat()
	err := fs.WalkDir(schema.Files, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := schema.Files.ReadFile(path)
		if err != nil {
			return err
		}
		doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		return c.AddResource(schema.Base+path, doc)
	})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestSchemasCompile(t *testing.T) {
	c := compiler(t)
	names, err := fs.Glob(schema.Files, "*.schema.json")
	if err != nil || len(names) == 0 {
		t.Fatalf("no schemas: %v", err)
	}
	for _, name := range names {
		if _, err := c.Compile(schema.Base + name); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestFixtures(t *testing.T) {
	c := compiler(t)
	files, err := filepath.Glob("testdata/*.json")
	if err != nil || len(files) == 0 {
		t.Fatalf("no fixtures: %v", err)
	}
	for _, file := range files {
		name := strings.TrimSuffix(filepath.Base(file), ".json")
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var set struct{ Valid, Invalid []fixture }
		if err := json.Unmarshal(raw, &set); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		if len(set.Valid) == 0 || len(set.Invalid) == 0 {
			t.Fatalf("%s: needs valid and invalid cases", file)
		}
		for _, f := range set.Valid {
			t.Run(name+"/valid/"+f.Name, func(t *testing.T) {
				sch := compile(t, c, name, f.Def)
				if err := validate(sch, f.Value); err != nil {
					t.Fatalf("rejected: %v", err)
				}
				roundTrip(t, sch, name, f)
			})
		}
		for _, f := range set.Invalid {
			t.Run(name+"/invalid/"+f.Name, func(t *testing.T) {
				if validate(compile(t, c, name, f.Def), f.Value) == nil {
					t.Fatal("accepted")
				}
			})
		}
	}
}

func compile(t *testing.T, c *jsonschema.Compiler, name, def string) *jsonschema.Schema {
	t.Helper()
	loc := schema.Base + name + ".schema.json"
	if def != "" {
		loc += "#/$defs/" + def
	}
	sch, err := c.Compile(loc)
	if err != nil {
		t.Fatal(err)
	}
	return sch
}

func validate(sch *jsonschema.Schema, raw []byte) error {
	v, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return err
	}
	return sch.Validate(v)
}

// roundTrip decodes a valid value into its generated Go type (and the root
// union's payload into its Go type), encodes it again, and checks that the
// result is still valid and keeps every field of the input. Defaults may be
// added.
func roundTrip(t *testing.T, sch *jsonschema.Schema, name string, f fixture) {
	t.Helper()
	newType, ok := goTypes[name+"#"+f.Def]
	if !ok {
		t.Fatalf("no Go type registered for %s#%s", name, f.Def)
	}
	out := recode(t, newType(), f.Value)
	if err := validate(sch, out); err != nil {
		t.Fatalf("Go round trip is invalid: %v\n%s", err, out)
	}
	p, ok := payloads[name]
	if !ok || f.Def != "" {
		return
	}
	var msg map[string]json.RawMessage
	if err := json.Unmarshal(f.Value, &msg); err != nil {
		t.Fatal(err)
	}
	var tag string
	if err := json.Unmarshal(msg[p.tag], &tag); err != nil {
		t.Fatal(err)
	}
	newPayload, ok := p.types[tag]
	if !ok {
		t.Fatalf("no payload type for %s %q", p.tag, tag)
	}
	recode(t, newPayload(), msg[p.field])
}

func sameInstant(a, b string) bool {
	ta, errA := time.Parse(time.RFC3339Nano, a)
	tb, errB := time.Parse(time.RFC3339Nano, b)
	return errA == nil && errB == nil && ta.Equal(tb)
}

func recode(t *testing.T, v any, in []byte) []byte {
	t.Helper()
	if err := json.Unmarshal(in, v); err != nil {
		t.Fatalf("decode into %T: %v", v, err)
	}
	out, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("encode %T: %v", v, err)
	}
	var want, got any
	if err := json.Unmarshal(in, &want); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	if path, ok := subset(want, got, "$"); !ok {
		t.Fatalf("%T round trip lost or changed %s\nin:  %s\nout: %s", v, path, in, out)
	}
	return out
}

// subset reports whether every object member in want is in got with the
// same value; arrays must match element by element.
func subset(want, got any, path string) (string, bool) {
	switch w := want.(type) {
	case map[string]any:
		g, ok := got.(map[string]any)
		if !ok {
			return path, false
		}
		for k, wv := range w {
			gv, ok := g[k]
			if !ok {
				return path + "." + k, false
			}
			if p, ok := subset(wv, gv, path+"."+k); !ok {
				return p, false
			}
		}
		return "", true
	case []any:
		g, ok := got.([]any)
		if !ok || len(g) != len(w) {
			return path, false
		}
		for i := range w {
			if p, ok := subset(w[i], g[i], fmt.Sprintf("%s[%d]", path, i)); !ok {
				return p, false
			}
		}
		return "", true
	case string:
		// date-time fields decode to time.Time, which may re-encode the same
		// instant differently (trailing zeros in fractions).
		if g, ok := got.(string); ok && sameInstant(w, g) {
			return "", true
		}
		return path, want == got
	default:
		return path, reflect.DeepEqual(want, got)
	}
}
