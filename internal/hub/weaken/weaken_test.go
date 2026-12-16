package weaken

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/bketelsen/constellation/pkg/jsonint"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/wire"
	"github.com/bketelsen/constellation/schema"
)

// change is an old and a new spec, as JSON without the names and the repository, which both have.
// A new spec replaces only what it names.
type change struct {
	old, new string
	asks     bool
}

const lint = `{"name":"lint","run":"make lint"}`

// cases has the changes of each field of the schema. A field that is new there has none, and then
// TestEachFieldHasItsCases fails until somebody has thought about it.
var cases = map[string][]change{
	"project": {{"", `"project":"other"`, true}},
	"owner":   {{"", `"owner":"other"`, true}},
	"repo":    {{"", `"repo":"https://example.com/other.git"`, true}},
	"branch":  {{"", `"branch":"next"`, true}, {`"branch":"next"`, "", true}, {"", `"branch":"main"`, false}},

	"runner": {{"", `"runner":{}`, false}, {`"runner":{}`, "", false}},
	"runner.isolation": {
		{"", `"runner":{"isolation":"host"}`, true}, {`"runner":{"isolation":"sandbox"}`, `"runner":{"isolation":"host"}`, true},
		{`"runner":{"isolation":"host"}`, "", false}, {`"runner":{"isolation":"host"}`, `"runner":{"isolation":"sandbox"}`, false},
		{"", `"runner":{"isolation":"sandbox"}`, false},
	},
	"runner.labels": {
		{`"runner":{"labels":["sandbox","gpu"]}`, `"runner":{"labels":["gpu"]}`, true}, {`"runner":{"labels":["sandbox"]}`, "", true},
		{`"runner":{"labels":["gpu"]}`, `"runner":{"labels":["sandbox"]}`, true},
		{`"runner":{"labels":["a","b"]}`, `"runner":{"labels":["b","a","c"]}`, false}, {"", `"runner":{"labels":["gpu"]}`, false},
	},
	"runner.resources":           {{"", `"runner":{"resources":{}}`, false}, {`"runner":{"resources":{"cpus":2}}`, "", false}},
	"runner.resources.cpus":      {{"", `"runner":{"resources":{"cpus":2}}`, false}, {`"runner":{"resources":{"cpus":2}}`, `"runner":{"resources":{"cpus":1}}`, false}},
	"runner.resources.memoryMiB": {{"", `"runner":{"resources":{"memoryMiB":2}}`, false}, {`"runner":{"resources":{"memoryMiB":2}}`, `"runner":{"resources":{"memoryMiB":1}}`, false}},

	// Without the block, a plain task can go to a runner that gives it no sandbox.
	"sandbox": {{`"sandbox":{}`, "", true}, {`"sandbox":{"hosts":["a.example"]}`, "", true}, {"", `"sandbox":{}`, false}},
	"sandbox.hosts": {
		{"", `"sandbox":{"hosts":["a.example"]}`, true},
		{`"sandbox":{"hosts":["a.example"]}`, `"sandbox":{"hosts":["b.example"]}`, true},
		{`"sandbox":{"hosts":["b.a.example"]}`, `"sandbox":{"hosts":["*.a.example"]}`, true},
		{`"sandbox":{"hosts":["*.a.example"]}`, `"sandbox":{"hosts":["a.example"]}`, true},
		{`"sandbox":{"hosts":["*.a.example"]}`, `"sandbox":{"hosts":["ba.example"]}`, true},
		{`"sandbox":{"hosts":["a.example","b.example"]}`, `"sandbox":{"hosts":["b.example"]}`, false},
		{`"sandbox":{"hosts":["a.example","b.example"]}`, `"sandbox":{"hosts":["b.example","a.example"]}`, false},
		{`"sandbox":{"hosts":["*.a.example"]}`, `"sandbox":{"hosts":["c.b.a.example","*.b.a.example"]}`, false},
		{`"sandbox":{"hosts":["a.example"]}`, `"sandbox":{}`, false},
	},
	"sandbox.prepare": {
		{`"sandbox":{}`, `"sandbox":{"prepare":"true"}`, true}, {`"sandbox":{"prepare":"true"}`, `"sandbox":{"prepare":"false"}`, true},
		{`"sandbox":{"prepare":"true"}`, `"sandbox":{}`, false},
	},

	"limits":       {{"", `"limits":{}`, false}, {`"limits":{"slots":1}`, "", false}},
	"limits.slots": {{"", `"limits":{"slots":9}`, false}, {`"limits":{"slots":9}`, `"limits":{"slots":1}`, false}},

	"gates": {
		{`"gates":[` + lint + `]`, "", true}, {`"gates":[` + lint + `]`, `"gates":[]`, true},
		{`"gates":[` + lint + `,{"name":"test","run":"make test"}]`, `"gates":[{"name":"test","run":"make test"}]`, true},
		{`"gates":[` + lint + `]`, `"gates":[{"name":"test","run":"make test"},` + lint + `]`, true},
		{"", `"gates":[` + lint + `]`, false}, {`"gates":[` + lint + `]`, `"gates":[` + lint + `,{"name":"test","run":"make test"}]`, false},
	},
	"hooks": {
		{"", `"hooks":[{"on":"tool.before","run":"true"}]`, true}, {`"hooks":[{"on":"tool.before","run":"true"}]`, "", true},
		{`"hooks":[{"on":"tool.before","run":"true","match":{"tool":"x"}}]`, `"hooks":[{"on":"tool.before","run":"true","match":{"tool":"y"}}]`, true},
		{"", `"hooks":[]`, false},
	},
	"tools":     {{"", `"tools":{}`, false}, {`"tools":{}`, "", false}},
	"tools.mcp": {{"", `"tools":{"mcp":["a"]}`, true}, {`"tools":{"mcp":["a","b"]}`, `"tools":{"mcp":["b"]}`, false}},
	"secrets":   {{"", `"secrets":["A"]`, true}, {`"secrets":["A"]`, `"secrets":["B"]`, true}, {`"secrets":["A","B"]`, `"secrets":["B"]`, false}},
}

// gateCases are the changes of one field of a gate, which is `{"name":"lint","run":"make lint"}`
// with the old value. They all ask, but for a hint that becomes a gate that blocks.
var gateCases = map[string][]change{
	"use":         {{"", `"use":"lint"`, true}},
	"name":        {{"", `"name":"x"`, true}},
	"run":         {{"", `"run":"true"`, true}},
	"when":        {{"", `"when":"tool.after","match":{"tool":"x"}`, true}, {"", `"when":"done"`, false}},
	"match":       {{`"when":"tool.after","match":{"tool":"x"}`, `"when":"tool.after","match":{"tool":"y"}`, true}},
	"timeout":     {{"", `"timeout":"1h"`, true}, {`"timeout":"1h"`, "", true}},
	"required":    {{"", `"required":false`, true}, {`"required":true`, `"required":false`, true}, {`"required":false`, "", false}, {"", `"required":true`, false}, {`"required":false`, `"required":true`, false}},
	"maxAttempts": {{"", `"maxAttempts":3`, true}, {`"maxAttempts":3`, "", true}},
}

// object joins parts of a JSON object. A later value replaces an earlier one.
func object(t *testing.T, parts ...string) json.RawMessage {
	t.Helper()
	all := map[string]json.RawMessage{}
	for _, part := range parts {
		if err := json.Unmarshal([]byte("{"+part+"}"), &all); err != nil {
			t.Fatalf("%s: %v", part, err)
		}
	}
	raw, err := json.Marshal(all)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func decode(t *testing.T, raw json.RawMessage) (p project.ProjectSpec) {
	t.Helper()
	if err := wire.Project.Decode(raw, &p); err != nil {
		t.Fatalf("%s: %v", raw, err)
	}
	return p
}

const names = `"project":"web","owner":"acme","repo":"https://example.com/r.git"`

func weakens(t *testing.T, old *project.ProjectSpec, spec project.ProjectSpec) (fields []string) {
	t.Helper()
	found, err := Weakens(old, spec)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range found {
		fields = append(fields, w.Field)
		if w.Why == "" {
			t.Errorf("%s has no reason", w.Field)
		}
	}
	return fields
}

func TestWhatWeakens(t *testing.T) {
	check := func(field string, c change, old, spec project.ProjectSpec) {
		t.Helper()
		var want []string
		if c.asks {
			want = []string{field}
		}
		got := weakens(t, &old, spec)
		if !slices.Equal(got, want) {
			t.Errorf("%s: %s becomes %s: %q, want %q", field, c.old, c.new, got, want)
		}
		if got := weakens(t, &spec, spec); got != nil {
			t.Errorf("%s: no change asks for %q", field, got)
		}
	}
	for field, all := range cases {
		for _, c := range all {
			check(field, c, decode(t, object(t, names, c.old)), decode(t, object(t, names, c.new)))
		}
	}
	const gate = `"name":"lint","run":"make lint"`
	for _, all := range gateCases {
		for _, c := range all {
			of := func(more string) project.ProjectSpec {
				fields := object(t, gate, more)
				if strings.Contains(more, `"use"`) {
					fields = object(t, more)
				}
				return decode(t, object(t, names, `"gates":[`+string(fields)+`]`))
			}
			check("gates", c, of(c.old), of(c.new))
		}
	}
}

// What passes in two steps passes in one, so nobody weakens a project in small steps.
func TestNoSmallSteps(t *testing.T) {
	for field, all := range cases {
		var specs []project.ProjectSpec
		for _, c := range all {
			specs = append(specs, decode(t, object(t, names, c.old)), decode(t, object(t, names, c.new)))
		}
		passes := func(a, b project.ProjectSpec) bool { return weakens(t, &a, b) == nil }
		for _, a := range specs {
			for _, b := range specs {
				for _, c := range specs {
					if passes(a, b) && passes(b, c) && !passes(a, c) {
						t.Errorf("%s: %+v, %+v, %+v", field, a, b, c)
					}
				}
			}
		}
	}
}

// Each field of the schema has a rule and its cases here, and no rule is for a field that is gone.
func TestEachFieldHasItsCases(t *testing.T) {
	raw, err := schema.Files.ReadFile("project.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	type def struct {
		Ref        string `json:"$ref"`
		Properties map[string]*def
		Defs       map[string]*def `json:"$defs"`
	}
	var root def
	if err := jsonint.Unmarshal(raw, &root); err != nil {
		t.Fatal(err)
	}
	var fields []string
	var walk func(prefix string, d *def)
	walk = func(prefix string, d *def) {
		for name, p := range d.Properties {
			fields = append(fields, prefix+name)
			if in, ok := strings.CutPrefix(p.Ref, "#/$defs/"); ok {
				p = root.Defs[in]
			}
			walk(prefix+name+".", p)
		}
	}
	walk("", &root)
	slices.Sort(fields)
	if len(fields) < 20 {
		t.Fatalf("the schema has only %q", fields)
	}
	if got := slices.Sorted(maps.Keys(rules)); !slices.Equal(got, fields) {
		t.Errorf("rules for %q, the schema has %q", got, fields)
	}
	if got := slices.Sorted(maps.Keys(cases)); !slices.Equal(got, fields) {
		t.Errorf("cases for %q, the schema has %q", got, fields)
	}
	if got, want := slices.Sorted(maps.Keys(gateCases)), slices.Sorted(maps.Keys(root.Defs["Gate"].Properties)); !slices.Equal(got, want) {
		t.Errorf("cases for the gate's %q, the schema has %q", got, want)
	}
}

// A field that nobody has thought about asks with each change, at each depth.
func TestAnUnknownFieldAsks(t *testing.T) {
	for _, c := range [][2]string{
		{`{}`, `{"new":1}`}, {`{"new":1}`, `{}`}, {`{"new":{"a":1}}`, `{"new":{"a":2}}`},
		{`{"sandbox":{}}`, `{"sandbox":{"new":true}}`}, {`{"runner":{"resources":{"new":1}}}`, `{"runner":{"resources":{"new":2}}}`},
	} {
		var old, spec map[string]any
		if err := jsonint.Unmarshal([]byte(c[0]), &old); err != nil {
			t.Fatal(err)
		}
		if err := jsonint.Unmarshal([]byte(c[1]), &spec); err != nil {
			t.Fatal(err)
		}
		if got := compare("", old, spec); len(got) != 1 || !strings.HasSuffix(got[0].Field, "new") || !strings.Contains(got[0].Why, "no rule") {
			t.Errorf("%s becomes %s: %+v", c[0], c[1], got)
		}
	}
}

// A new project needs no approval for its names, its repository and its gates, and needs one for
// what it allows beyond that.
func TestANewProject(t *testing.T) {
	for spec, want := range map[string][]string{
		"": nil,
		`"branch":"next","gates":[` + lint + `],"sandbox":{}`: nil,
		`"runner":{"isolation":"host","labels":["gpu"]}`:      {"runner.isolation"},
		`"sandbox":{"hosts":["a.example"],"prepare":"true"},"secrets":["A"],"tools":{"mcp":["x"]},"hooks":[{"on":"tool.before","run":"true"}]`: {"hooks", "sandbox.hosts", "sandbox.prepare", "secrets", "tools.mcp"},
	} {
		if got := weakens(t, nil, decode(t, object(t, names, spec))); !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", spec, got, want)
		}
	}
}

// What the owner reads names what comes new.
func TestTheReasonNamesWhatIsNew(t *testing.T) {
	old := decode(t, object(t, names, `"sandbox":{"hosts":["a.example"]}`))
	got, err := Weakens(&old, decode(t, object(t, names, `"sandbox":{"hosts":["a.example","b.example","*.c.example"]}`)))
	if want := (api.Weakening{Field: "sandbox.hosts", Why: "its tasks can reach b.example, *.c.example"}); err != nil || len(got) != 1 || got[0] != want {
		t.Errorf("%+v, %v, want %+v", got, err, want)
	}
}
