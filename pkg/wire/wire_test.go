package wire_test

import (
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/bketelsen/constellation/pkg/jsonint"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/plugin"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/schema/runner"
	"github.com/bketelsen/constellation/pkg/schema/sidecar"
	"github.com/bketelsen/constellation/pkg/wire"
)

// refuses checks that the contract refuses each input, names why, and leaves
// the target as it was. schema/schema_test.go runs every fixture as well.
func refuses[T any](t *testing.T, c wire.Contract, inputs map[string]string) {
	t.Helper()
	for name, in := range inputs {
		t.Run(name, func(t *testing.T) {
			var v, zero T
			err := c.Decode([]byte(in), &v)
			if err == nil {
				t.Fatalf("accepted as %+v", v)
			}
			if got, want := encode(t, v), encode(t, zero); got != want {
				t.Errorf("changed the target to %s", got)
			}
		})
	}
}

func encode(t *testing.T, v any) string {
	t.Helper()
	out, err := json.Marshal(v)
	if err != nil {
		return err.Error()
	}
	return string(out)
}

// badResponses are the JSON-RPC responses that plain json.Unmarshal accepts
// and every contract with a Response type refuses.
var badResponses = map[string]string{
	"result and error":           `{"jsonrpc":"2.0","id":1,"result":{},"error":{"code":-32603,"message":"x"}}`,
	"neither result nor error":   `{"jsonrpc":"2.0","id":1}`,
	"null id with a result":      `{"jsonrpc":"2.0","id":null,"result":{}}`,
	"null id with another error": `{"jsonrpc":"2.0","id":null,"error":{"code":-32603,"message":"x"}}`,
	"id above the range":         `{"jsonrpc":"2.0","id":9007199254740992,"result":{}}`,
	"id below the range":         `{"jsonrpc":"2.0","id":-9007199254740992,"result":{}}`,
}

func TestSidecar(t *testing.T) {
	refuses[sidecar.Response](t, wire.Sidecar, badResponses)
	refuses[sidecar.Message](t, wire.Sidecar, map[string]string{
		"request id above the range": `{"jsonrpc":"2.0","id":9007199254740992,"method":"prompt","params":{"text":"x"}}`,
		"params of another method":   `{"jsonrpc":"2.0","id":1,"method":"prompt","params":{"nope":1}}`,
	})

	var msg sidecar.Message
	in := `{"jsonrpc":"2.0","method":"event","params":{"ts":"2026-12-14T10:00:00Z","type":"text.delta","data":{"messageId":"m1","delta":"x"}}}`
	if err := wire.Sidecar.Decode([]byte(in), &msg); err != nil {
		t.Fatal(err)
	}
	params := sidecar.ParamsTypes[string(msg.Method)]()
	if err := wire.Sidecar.Decode(*msg.Params, params); err != nil {
		t.Fatal(err)
	}
	body := params.(*events.Body)
	decodesData(t, wire.Sidecar, string(body.Type), body.Data, &events.Delta{MessageID: "m1", Delta: "x"})

	for result, v := range map[string]any{
		`{"protocolVersion":1,"piVersion":"1","piReportedVersion":"1","node":"24","model":"p/m","tools":[]}`: new(sidecar.InitializeResult),
		`{"text":"done"}`:     new(sidecar.PromptResult),
		`{"verdict":"allow"}`: new(sidecar.Verdict),
		`{}`:                  new(sidecar.EmptyParams),
	} {
		var resp sidecar.Response
		if err := wire.Sidecar.Decode([]byte(`{"jsonrpc":"2.0","id":1,"result":`+result+`}`), &resp); err != nil {
			t.Fatal(err)
		}
		if err := wire.Sidecar.Decode(resp.Result, v); err != nil {
			t.Error(err)
		}
	}
}

// decodesData checks that the data of an event that came through the carrier
// contract decodes with Events, as schema/README.md says, and not with the
// carrier.
func decodesData(t *testing.T, carrier wire.Contract, typ string, data []byte, want any) {
	t.Helper()
	got := events.DataTypes[typ]()
	if err := carrier.Decode(data, got); err == nil {
		t.Errorf("the carrier contract decoded the data of %s", typ)
	}
	if err := wire.Events.Decode(data, got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("data of %s decoded as %+v, want %+v", typ, got, want)
	}
}

func TestPlugin(t *testing.T) {
	refuses[plugin.Response](t, wire.Plugin, badResponses)
	refuses[plugin.Message](t, wire.Plugin, map[string]string{
		"request id above the range": `{"jsonrpc":"2.0","id":9007199254740992,"method":"ping","params":{}}`,
		"params of another method":   `{"jsonrpc":"2.0","id":1,"method":"ping","params":{"nope":1}}`,
	})
	refuses[plugin.Manifest](t, wire.Plugin, map[string]string{
		"unknown manifest field": `{"id":"x","version":"1.0.0","protocolVersion":1,"command":"x","provides":["gate"],"image":"debian:13"}`,
	})

	var msg plugin.Message
	in := `{"jsonrpc":"2.0","method":"event","params":{"id":"01JF8Z5Y0Q4M3V7K2N6P9R1T3W","seq":1,"stream":"task/1","ts":"2026-12-14T10:00:00Z","type":"task.state","data":{"state":"done"}}}`
	if err := wire.Plugin.Decode([]byte(in), &msg); err != nil {
		t.Fatal(err)
	}
	params := plugin.ParamsTypes[string(msg.Method)]()
	if err := wire.Plugin.Decode(*msg.Params, params); err != nil {
		t.Fatal(err)
	}
	event := params.(*events.Event)
	decodesData(t, wire.Plugin, string(event.Type), event.Data, &events.TaskStateChange{State: "done"})

	for result, v := range map[string]any{
		`{"protocolVersion":1,"id":"x","version":"1.0.0"}`: new(plugin.InitializeResult),
		`{"subscriptions":["task.state"]}`:                 new(plugin.Registration),
		`{"verdict":"allow"}`:                              new(plugin.HookVerdict),
		`{}`:                                               new(plugin.EmptyParams),
	} {
		var resp plugin.Response
		if err := wire.Plugin.Decode([]byte(`{"jsonrpc":"2.0","id":1,"result":`+result+`}`), &resp); err != nil {
			t.Fatal(err)
		}
		if err := wire.Plugin.Decode(resp.Result, v); err != nil {
			t.Error(err)
		}
	}
}

func TestProject(t *testing.T) {
	const spec = `{"project":"web","owner":"acme","repo":"r","runner":`
	refuses[project.ProjectSpec](t, wire.Project, map[string]string{
		"legacy runner kind":  spec + `{"kind":"local"}}`,
		"legacy runner image": spec + `{"labels":["os:linux"],"image":"debian:13"}}`,
		"resources too large": spec + `{"resources":{"cpus":9007199254740992}}}`,
	})
	var got project.ProjectSpec
	if err := wire.Project.Decode([]byte(spec+`{"isolation":"host"}}`), &got); err != nil || got.Runner.Isolation != "host" {
		t.Errorf("Decode = %+v, %v", got, err)
	}
}

func TestRunner(t *testing.T) {
	hello := func(more string) string {
		return `{"type":"hello","id":"01JF8Z5Y0Q4M3V7K2N6P9R1T3W","data":{"runnerId":"01JF8Z5Y0Q4M3V7K2N6P9R1T3X","version":"1","slots":1,` +
			`"facts":{"os":"linux","arch":"amd64","cpus":1,"memoryMiB":1,"tools":{}},"labels":["gpu"]` + more + `}}`
	}
	// Trust lives on the Hub with the token: a runner cannot claim it.
	refuses[runner.Message](t, wire.Runner, map[string]string{
		"isolation":    hello(`,"isolation":"sandbox"`),
		"trust":        hello(`,"trust":{"isolation":"sandbox"}`),
		"allow-list":   hello(`,"allowList":{"owners":["acme"]}`),
		"another type": `{"type":"lease.reject","id":"01JF8Z5Y0Q4M3V7K2N6P9R1T3W","data":{"leaseId":"01JF8Z5Y0Q4M3V7K2N6P9R1T3X"}}`,
	})
	var msg runner.Message
	if err := wire.Runner.Decode([]byte(hello("")), &msg); err != nil {
		t.Fatal(err)
	}
	data := runner.DataTypes[string(msg.Type)]()
	if err := wire.Runner.Decode(msg.Data, data); err != nil {
		t.Fatal(err)
	}
	if got := data.(*runner.Hello); got.Slots != 1 || len(got.Labels) != 1 {
		t.Errorf("data decoded as %+v", got)
	}

	event := func(data string) string {
		return `{"type":"event","id":"01JF8Z5Y0Q4M3V7K2N6P9R1T3W","data":{"leaseId":"01JF8Z5Y0Q4M3V7K2N6P9R1T3X","event":{` +
			`"id":"01JF8Z5Y0Q4M3V7K2N6P9R1T3Y","seq":1,"stream":"task/1","ts":"2026-12-14T10:00:00Z","type":"text.delta","data":` + data + `}}}`
	}
	refuses[runner.Message](t, wire.Runner, map[string]string{"event data of another type": event(`{"state":"done"}`)})
	if err := wire.Runner.Decode([]byte(event(`{"messageId":"m1","delta":"x"}`)), &msg); err != nil {
		t.Fatal(err)
	}
	var sent runner.TaskEvent
	if err := wire.Runner.Decode(msg.Data, &sent); err != nil {
		t.Fatal(err)
	}
	decodesData(t, wire.Runner, string(sent.Event.Type), sent.Event.Data, &events.Delta{MessageID: "m1", Delta: "x"})
}

func TestEvents(t *testing.T) {
	event := func(cost string) string {
		return `{"id":"01JF8Z5Y0Q4M3V7K2N6P9R1T3W","seq":1,"stream":"task/1","ts":"2026-12-14T10:00:00Z","type":"turn.finished",` +
			`"data":{"durationMs":1,"aborted":false,"usage":{"input":1,"output":1,"cacheRead":0,"cacheWrite":0,"totalTokens":2,"cost":` + cost + `}}}`
	}
	var ok events.Event
	if err := wire.Events.Decode([]byte(event("0e99999999999999999999")), &ok); err != nil {
		t.Error(err)
	}
	refuses[events.Event](t, wire.Events, map[string]string{
		"negative cost":                         event("-1"),
		"exponent the validator cannot hold":    event("1e99999999999999999999"),
		"a million digits and such an exponent": event("1" + strings.Repeat("0", 1_000_001) + "e-1000002"),
	})
}

// TestDuplicateKeys checks that every contract refuses a repeated object key
// at any depth, including an escaped spelling, rather than keeping the last.
func TestDuplicateKeys(t *testing.T) {
	eventDup := `{"id":"01JF8Z5Y0Q4M3V7K2N6P9R1T3W","seq":1,"seq":2,"stream":"task/x","ts":"2026-12-14T10:00:00Z",` +
		`"type":"text.delta","data":{"messageId":"m1","delta":"x"}}`
	for name, tc := range map[string]struct {
		c    wire.Contract
		v    any
		text string
	}{
		"sidecar duplicate param": {wire.Sidecar, new(sidecar.Message),
			`{"jsonrpc":"2.0","id":1,"method":"prompt","params":{"text":"x","text":"y"}}`},
		"sidecar escaped key": {wire.Sidecar, new(sidecar.Message),
			`{"jsonrpc":"2.0","id":1,"method":"prompt","params":{"text":"x","\u0074ext":"y"}}`},
		"events duplicate seq": {wire.Events, new(events.Event), eventDup},
		"project duplicate project": {wire.Project, new(project.ProjectSpec),
			`{"project":"web","project":"api","owner":"acme","repo":"r"}`},
		"plugin duplicate method": {wire.Plugin, new(plugin.Message),
			`{"jsonrpc":"2.0","id":1,"method":"ping","method":"ping","params":{}}`},
		"runner duplicate runnerId": {wire.Runner, new(runner.Message),
			`{"type":"hello","id":"01JF8Z5Y0Q4M3V7K2N6P9R1T3W","data":{"runnerId":"01JF8Z5Y0Q4M3V7K2N6P9R1T3X","runnerId":"01JF8Z5Y0Q4M3V7K2N6P9R1T3X",` +
				`"version":"1","slots":1,"facts":{"os":"linux","arch":"amd64","cpus":1,"memoryMiB":1,"tools":{}},"labels":["gpu"]}}`},
	} {
		t.Run(name, func(t *testing.T) {
			if err := tc.c.Decode([]byte(tc.text), tc.v); !errors.Is(err, jsonint.ErrDuplicateKey) {
				t.Errorf("Decode(%s) = %v; want ErrDuplicateKey", tc.text, err)
			}
		})
	}
}

// TestTargets pins which types a contract decodes: its own whole messages and
// their params and results. Event data belongs to Events, see decodesData.
func TestTargets(t *testing.T) {
	for name, v := range map[string]any{"another contract": new(project.ProjectSpec), "untyped": new(any), "not a pointer": sidecar.Message{},
		"nil": (*sidecar.Message)(nil), "part of a message": new(sidecar.ShutdownCall)} {
		if err := wire.Sidecar.Decode([]byte(`{"jsonrpc":"2.0","id":1,"method":"shutdown","params":{}}`), v); err == nil {
			t.Errorf("%s: decoded into %T", name, v)
		}
	}
}

// TestOnlyDecoder fails when a Go file that imports the generated types also
// decodes by itself instead of through this package. A checkout can have others, with all these files,
// in .claude/worktrees: they are tested where they are.
func TestOnlyDecoder(t *testing.T) {
	if got := decodes(t, "x.go", `package x; import s "github.com/bketelsen/constellation/pkg/schema/sidecar"; func f() { j.Unmarshal(b, new(s.Message)) }`); got == "" {
		t.Error("the check misses a direct decode")
	}
	err := filepath.WalkDir("../..", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		switch rel := filepath.ToSlash(strings.TrimPrefix(path, filepath.FromSlash("../../"))); {
		case d.IsDir() && (d.Name() == "node_modules" || d.Name() == ".git" || rel == ".claude/worktrees" || rel == "pkg/schema" || rel == "pkg/wire"):
			return filepath.SkipDir
		case !d.IsDir() && strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go"):
			if call := decodes(t, path, nil); call != "" {
				t.Errorf("%s: %s in a file that imports pkg/schema; decode through pkg/wire", rel, call)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// decodes returns the first decoding call in a file that imports pkg/schema.
func decodes(t *testing.T, path string, src any) (call string) {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), path, src, 0)
	if err != nil {
		t.Fatal(err)
	}
	typed := false
	for _, imp := range file.Imports {
		typed = typed || strings.Contains(imp.Path.Value, "constellation/pkg/schema/")
	}
	ast.Inspect(file, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok && typed && call == "" {
			switch sel.Sel.Name {
			case "Unmarshal", "UnmarshalJSON", "UnmarshalRead", "UnmarshalDecode", "NewDecoder":
				call = sel.Sel.Name
			}
		}
		return true
	})
	return call
}
