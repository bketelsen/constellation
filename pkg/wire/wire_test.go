package wire_test

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/project"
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
	if body := params.(*events.Body); body.Type != "text.delta" {
		t.Errorf("params decoded as %+v", body)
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

// TestTargets pins which types a contract decodes: its own whole messages and
// their payloads.
func TestTargets(t *testing.T) {
	for name, v := range map[string]any{"another contract": new(project.ProjectSpec), "untyped": new(any), "not a pointer": sidecar.Message{},
		"nil": (*sidecar.Message)(nil), "part of a message": new(sidecar.ShutdownCall)} {
		if err := wire.Sidecar.Decode([]byte(`{"jsonrpc":"2.0","id":1,"method":"shutdown","params":{}}`), v); err == nil {
			t.Errorf("%s: decoded into %T", name, v)
		}
	}
}

// TestOnlyDecoder fails when a Go file that imports the generated types also
// decodes by itself instead of through this package.
func TestOnlyDecoder(t *testing.T) {
	if got := decodes(t, "x.go", `package x; import s "github.com/bketelsen/constellation/pkg/schema/sidecar"; func f() { j.Unmarshal(b, new(s.Message)) }`); got == "" {
		t.Error("the check misses a direct decode")
	}
	err := filepath.WalkDir("../..", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		switch rel := filepath.ToSlash(strings.TrimPrefix(path, filepath.FromSlash("../../"))); {
		case d.IsDir() && (d.Name() == "node_modules" || d.Name() == ".git" || rel == "pkg/schema" || rel == "pkg/wire"):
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
