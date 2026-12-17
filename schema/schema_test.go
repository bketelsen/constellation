package schema_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/bketelsen/constellation/pkg/jsonint"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/plugin"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/schema/runner"
	"github.com/bketelsen/constellation/pkg/schema/sidecar"
	"github.com/bketelsen/constellation/pkg/schema/snapshot"
	"github.com/bketelsen/constellation/pkg/wire"
	"github.com/bketelsen/constellation/schema"
)

// goTypes maps "file#def" (def empty for the root) to the generated Go type.
var goTypes = map[string]func() any{
	"events#":                   func() any { return new(events.Event) },
	"events#Body":               func() any { return new(events.Body) },
	"sidecar#":                  func() any { return new(sidecar.Message) },
	"sidecar#Response":          func() any { return new(sidecar.Response) },
	"sidecar#Verdict":           func() any { return new(sidecar.Verdict) },
	"sidecar#PromptResult":      func() any { return new(sidecar.PromptResult) },
	"sidecar#InitializeResult":  func() any { return new(sidecar.InitializeResult) },
	"project#":                  func() any { return new(project.ProjectSpec) },
	"plugin#":                   func() any { return new(plugin.Message) },
	"plugin#Manifest":           func() any { return new(plugin.Manifest) },
	"plugin#Registration":       func() any { return new(plugin.Registration) },
	"plugin#HookVerdict":        func() any { return new(plugin.HookVerdict) },
	"plugin#Response":           func() any { return new(plugin.Response) },
	"plugin#TasksGetParams":     func() any { return new(plugin.TasksGetParams) },
	"plugin#TasksGetResult":     func() any { return new(plugin.TasksGetResult) },
	"runner#":                   func() any { return new(runner.Message) },
	"snapshot#":                 func() any { return new(snapshot.Snapshot) },
	"api#":                      func() any { return new(api.ProjectVersion) },
	"api#ApplyProject":          func() any { return new(api.ApplyProject) },
	"api#ProjectProposal":       func() any { return new(api.ProjectProposal) },
	"api#ProjectProposalPage":   func() any { return new(api.ProjectProposalPage) },
	"api#DecideProjectProposal": func() any { return new(api.DecideProjectProposal) },
	"api#NewTask":               func() any { return new(api.NewTask) },
	"api#NewTap":                func() any { return new(api.NewTap) },
	"api#TapPage":               func() any { return new(api.TapPage) },
	"api#StewardList":           func() any { return new(api.StewardList) },
	"api#StewardPage":           func() any { return new(api.StewardPage) },
	"api#IdeaList":              func() any { return new(api.IdeaList) },
	"api#IdeaPage":              func() any { return new(api.IdeaPage) },
	"api#ChangeIdea":            func() any { return new(api.ChangeIdea) },
	"api#PickIdea":              func() any { return new(api.PickIdea) },
	"api#LookNow":               func() any { return new(api.LookNow) },
	"api#DecideLine":            func() any { return new(api.DecideLine) },
	"api#SaveSteward":           func() any { return new(api.SaveSteward) },
	"api#SaveNotebook":          func() any { return new(api.SaveNotebook) },
	"api#TaskCreated":           func() any { return new(api.TaskCreated) },
	"api#DeliveryList":          func() any { return new(api.DeliveryList) },
	"api#DeliverySummary":       func() any { return new(api.DeliverySummary) },
	"api#Delivery":              func() any { return new(api.Delivery) },
	"api#RunnerList":            func() any { return new(api.RunnerList) },
	"api#RetryDelivery":         func() any { return new(api.RetryDelivery) },
	"api#ReopenDelivery":        func() any { return new(api.ReopenDelivery) },
	"api#CancelDelivery":        func() any { return new(api.CancelDelivery) },
	"api#NewIssue":              func() any { return new(api.NewIssue) },
	"api#StartIssue":            func() any { return new(api.StartIssue) },
	"api#RefineIssue":           func() any { return new(api.RefineIssue) },
	"api#AnswerRefinement":      func() any { return new(api.AnswerRefinement) },
	"api#UpdateIssue":           func() any { return new(api.UpdateIssue) },
	"api#EndRefinement":         func() any { return new(api.EndRefinement) },
	"api#RefinementLine":        func() any { return new(api.RefinementLine) },
	"api#Refinement":            func() any { return new(api.Refinement) },
	"api#Home":                  func() any { return new(api.Home) },
	"api#PushState":             func() any { return new(api.PushState) },
	"api#PushSubscription":      func() any { return new(api.PushSubscription) },
	"api#EndPush":               func() any { return new(api.EndPush) },
	"api#PushMessage":           func() any { return new(api.PushMessage) },
	"api#IssueList":             func() any { return new(api.IssueList) },
	"api#MergeRules":            func() any { return new(api.MergeRules) },
	"api#SetMergeRule":          func() any { return new(api.SetMergeRule) },
	"api#Issue":                 func() any { return new(api.Issue) },
	"runner#ChiefTurn":          func() any { return new(runner.ChiefTurn) },
	"runner#ChiefNext":          func() any { return new(runner.ChiefNext) },
	"runner#ChiefToolCall":      func() any { return new(runner.ChiefToolCall) },
	"runner#ChiefToolResult":    func() any { return new(runner.ChiefToolResult) },
	"runner#ChiefProgress":      func() any { return new(runner.ChiefProgress) },
	"runner#ChiefGoOn":          func() any { return new(runner.ChiefGoOn) },
	"runner#ChiefDone":          func() any { return new(runner.ChiefDone) },
	"api#AskChief":              func() any { return new(api.AskChief) },
	"api#Chief":                 func() any { return new(api.Chief) },
}

// payloads names, per schema, the tag and payload fields of the root union
// and the generated lookup table for the payload's Go type.
var payloads = map[string]struct {
	tag, field string
	types      map[string]func() any
}{
	"events":  {"type", "data", events.DataTypes},
	"sidecar": {"method", "params", sidecar.ParamsTypes},
	"plugin":  {"method", "params", plugin.ParamsTypes},
	"runner":  {"type", "data", runner.DataTypes},
}

// contracts are the decoders of wire input, by schema.
var contracts = map[string]wire.Contract{"events": wire.Events, "sidecar": wire.Sidecar, "project": wire.Project, "plugin": wire.Plugin, "runner": wire.Runner, "snapshot": wire.Snapshot, "api": wire.API}

// GoRejects marks an invalid fixture that the Go types must refuse too.
type fixture struct {
	Name      string          `json:"name"`
	Def       string          `json:"def"`
	GoRejects bool            `json:"goRejects"`
	Value     json.RawMessage `json:"value"`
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
	for _, set := range fixtureSets(t) {
		name := set.Name
		for _, f := range set.Valid {
			t.Run(name+"/valid/"+f.Name, func(t *testing.T) {
				sch := compile(t, c, name, f.Def)
				if err := validate(sch, f.Value); err != nil {
					t.Fatalf("rejected: %v", err)
				}
				roundTrip(t, sch, name, f)
				if !accepts(t, c, name, f) {
					t.Fatal("pkg/wire refused it")
				}
			})
		}
		for _, f := range set.Invalid {
			t.Run(name+"/invalid/"+f.Name, func(t *testing.T) {
				if validate(compile(t, c, name, f.Def), f.Value) == nil {
					t.Fatal("accepted")
				}
				if accepts(t, c, name, f) {
					t.Fatal("pkg/wire accepted it")
				}
				if f.GoRejects && decodesInGo(t, name, f) {
					t.Fatal("the Go types accepted it")
				}
			})
		}
	}
}

type fixtureSet struct {
	Name           string
	Valid, Invalid []fixture
}

// fixtureSets reads schema/testdata/<name>.json, sorted by name.
func fixtureSets(t *testing.T) []fixtureSet {
	t.Helper()
	files, err := filepath.Glob("testdata/*.json")
	if err != nil || len(files) == 0 {
		t.Fatalf("no fixtures: %v", err)
	}
	var sets []fixtureSet
	for _, file := range files {
		set := fixtureSet{Name: strings.TrimSuffix(filepath.Base(file), ".json")}
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &set); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		if len(set.Valid) == 0 || len(set.Invalid) == 0 {
			t.Fatalf("%s: needs valid and invalid cases", file)
		}
		sets = append(sets, set)
	}
	return sets
}

// literals replace each number of each valid fixture in TestVerdicts: the
// number rule's edge cases, exponents, the ±(2^53-1) and Go int limits, and
// text that is not JSON.
var literals = []string{
	"1.00000000000000001", "0.99999999999999999", "1e-400", "-1e-400", "4503599627370497.5", "1.5", "0.5",
	"1e0", "1E+0", "10e-1", "2E0", "1.0", "-0", "-0.0", "0", "-1", "1e400", "1e309", "1e19",
	"9007199254740991", "9007199254740992", "-9007199254740992", "9223372036854775808", "18446744073709551616",
	"01", "-01", "1.", ".5", "+1",
}

// TestVerdicts writes, for the differential test in
// ts/schema/test/fixtures.test.ts, every fixture and every valid fixture with
// one number replaced by one of literals, each with the Go verdict, which is
// that of pkg/wire.
func TestVerdicts(t *testing.T) {
	out := os.Getenv("SCHEMA_VERDICTS")
	if out == "" {
		t.Skip("run by the differential test in ts/schema/test/fixtures.test.ts")
	}
	type input struct {
		Name   string `json:"name"`
		Schema string `json:"schema"`
		Def    string `json:"def,omitempty"`
		Text   string `json:"text"`
		Accept bool   `json:"accept"`
	}
	c := compiler(t)
	var inputs []input
	add := func(name, file string, f fixture) {
		inputs = append(inputs, input{name, file, f.Def, string(f.Value), accepts(t, c, file, f)})
	}
	for _, set := range fixtureSets(t) {
		for _, f := range set.Invalid {
			add(set.Name+"/invalid/"+f.Name, set.Name, f)
		}
		for _, f := range set.Valid {
			add(set.Name+"/valid/"+f.Name, set.Name, f)
			for _, at := range numbers(f.Value) {
				for _, lit := range literals {
					g := f
					g.Value = slices.Concat(f.Value[:at[0]], []byte(lit), f.Value[at[1]:])
					add(fmt.Sprintf("%s/valid/%s, number at %d as %s", set.Name, f.Name, at[0], lit), set.Name, g)
				}
			}
		}
	}
	for _, extra := range []struct{ name, schema, text string }{
		{"sidecar duplicate key", "sidecar", `{"jsonrpc":"2.0","id":1,"method":"prompt","params":{"text":"x","text":"y"}}`},
		{"sidecar escaped duplicate key", "sidecar", `{"jsonrpc":"2.0","id":1,"method":"prompt","params":{"text":"x","\u0074ext":"y"}}`},
		{"sidecar free-form whole number beyond 2^53-1", "sidecar", `{"jsonrpc":"2.0","id":1,"method":"tool.before","params":{"callId":"c1","name":"calc","args":{"n":18446744073709551616}}}`},
	} {
		f := fixture{Name: extra.name, Value: json.RawMessage(extra.text)}
		inputs = append(inputs, input{extra.name, extra.schema, "", extra.text, accepts(t, c, extra.schema, f)})
	}
	data, err := json.Marshal(inputs)
	if err == nil {
		err = os.WriteFile(out, data, 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// numbers returns the start and end of each number in a JSON text.
func numbers(raw []byte) (spans [][2]int) {
	for i := 0; i < len(raw); i++ {
		switch c := raw[i]; {
		case c == '"':
			for i++; raw[i] != '"'; i++ {
				if raw[i] == '\\' {
					i++
				}
			}
		case c == '-' || '0' <= c && c <= '9':
			j := i
			for j < len(raw) && strings.IndexByte("+-.eE0123456789", raw[j]) >= 0 {
				j++
			}
			spans = append(spans, [2]int{i, j})
			i = j - 1
		}
	}
	return spans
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

// validate reads raw with the number rule of pkg/jsonint, as the TypeScript
// harness does with lib/json.ts, and validates it.
func validate(sch *jsonschema.Schema, raw []byte) error {
	if err := jsonint.Check(raw); err != nil {
		return err
	}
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
	if newPayload, raw := payloadOf(t, name, f); newPayload != nil {
		recode(t, newPayload(), raw)
	}
}

// payloadOf returns the Go type and raw value of a root union's payload, or
// nil when the fixture is not a root union.
func payloadOf(t *testing.T, name string, f fixture) (func() any, json.RawMessage) {
	t.Helper()
	p, ok := payloads[name]
	if !ok || f.Def != "" {
		return nil, nil
	}
	var msg map[string]json.RawMessage
	var tag string
	if err := json.Unmarshal(f.Value, &msg); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(msg[p.tag], &tag); err != nil || p.types[tag] == nil {
		t.Fatalf("no payload type for %s %q", p.tag, tag)
	}
	return p.types[tag], msg[p.field]
}

// decodesInGo reports whether a value decodes into its Go type and, for a
// root union, its payload into the payload's Go type.
func decodesInGo(t *testing.T, name string, f fixture) bool {
	if json.Unmarshal(f.Value, goTypes[name+"#"+f.Def]()) != nil {
		return false
	}
	newPayload, raw := payloadOf(t, name, f)
	return newPayload == nil || json.Unmarshal(raw, newPayload()) == nil
}

// accepts reports whether pkg/wire decodes a value and, for a root union, its
// payload. It refuses events#Body, an open definition that only the root
// closes, so that one is checked against the schema and the Go type.
func accepts(t *testing.T, c *jsonschema.Compiler, name string, f fixture) bool {
	if f.Def == "Body" {
		return validate(compile(t, c, name, f.Def), f.Value) == nil && decodesInGo(t, name, f)
	}
	if contracts[name].Decode(f.Value, goTypes[name+"#"+f.Def]()) != nil {
		return false
	}
	newPayload, raw := payloadOf(t, name, f)
	return newPayload == nil || contracts[name].Decode(raw, newPayload()) == nil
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

// TestIntegersBounded checks that every integer in every schema has a fixed
// set of values or a range within ±(2^53-1), which JavaScript and Go both
// hold exactly.
func TestIntegersBounded(t *testing.T) {
	const maxSafe = 1<<53 - 1
	var walk func(v any, path string)
	walk = func(v any, path string) {
		switch n := v.(type) {
		case map[string]any:
			types, _ := n["type"].([]any)
			lo, okLo := n["minimum"].(float64)
			hi, okHi := n["maximum"].(float64)
			isInt := n["type"] == "integer" || slices.Contains(types, any("integer"))
			if isInt && n["enum"] == nil && n["const"] == nil && (!okLo || !okHi || lo < -maxSafe || hi > maxSafe) {
				t.Errorf("%s: integer needs a minimum and maximum within ±(2^53-1)", path)
			}
			for k, child := range n {
				walk(child, path+"/"+k)
			}
		case []any:
			for i, child := range n {
				walk(child, fmt.Sprintf("%s/%d", path, i))
			}
		}
	}
	names, _ := fs.Glob(schema.Files, "*.schema.json")
	for _, name := range names {
		var doc any
		raw, _ := schema.Files.ReadFile(name)
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		walk(doc, name)
	}
}
