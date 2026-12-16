package yamljson

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/bketelsen/constellation/internal/cleantext"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/wire"
)

// What hub project get prints is what hub project apply reads, and nothing in it
// controls the terminal, whatever the spec says.
func TestProjectSurvivesYAML(t *testing.T) {
	for _, text := range []string{
		"", " ", "~", "null", "yes", "no", "true", "1", "1.0", "0x1f", "0o17", "1e3", ".inf", "2001-01-01", "2001-01-01T00:00:00Z",
		"- a", "-", "?", "---", "...", "# x", "a #b", "a: b", "a:", "<<", "=", "|", ">", "*a", "&a", "!a", "%a", "@a", "`a", "{a}", "[a]", "'q'", `"q"`, `\`, `\u001b`,
		" a", "a ", "a\nb", "a\n", "\n a\n\n", "  x\n y", "\t", "a\tb", "a\r\nb", "a\rb", "\r", "a\x1b[31mb", "a\x1b\nb\n", "\u009b", "\x7f", "a\u202eb", "\U000e0041", "\u2028", "\u0085", "\ufeff", "日本 👩\u200d💻", "\uffff",
	} {
		spec := project.ProjectSpec{Project: "web", Owner: "acme", Repo: text, Branch: "main", Tools: &project.Tools{Mcp: []string{text, "b"}}}
		want, err := json.Marshal(spec)
		if err != nil {
			t.Fatal(err)
		}
		out, err := ToYAML("version 3: "+text+"\nproject: other", want)
		if err != nil {
			t.Errorf("%q: %v", text, err)
			continue
		}
		if cleantext.Clean(out) != out {
			t.Errorf("%q: the output has control characters: %q", text, out)
		}
		shown, err := ToASCII(want)
		if again, err := ToJSON([]byte(shown)); err != nil || strings.ContainsFunc(shown, func(r rune) bool { return r >= 0x80 }) {
			t.Errorf("%q: %v in\n%s", text, err, shown)
		} else if once, err := ToJSON([]byte(out)); err != nil || !bytes.Equal(again, once) {
			t.Errorf("%q is shown as\n%s", text, shown)
		}
		if err != nil {
			t.Errorf("%q: %v", text, err)
		}
		back, err := ToJSON([]byte(out))
		if err != nil {
			t.Errorf("%q: %v in\n%s", text, err, out)
			continue
		}
		var got, was any
		if err := errors.Join(json.Unmarshal(back, &got), json.Unmarshal(want, &was)); err != nil || !reflect.DeepEqual(got, was) {
			t.Errorf("%q came back as %s, %v, from\n%s", text, back, err, out)
		}
	}
}

func TestToJSON(t *testing.T) {
	for name, tc := range map[string]struct{ in, want string }{
		"YAML":       {"project: web\ncontext: [a, b] # why\n", `{"context":["a","b"],"project":"web"}`},
		"JSON":       {`{"project": "web", "limits": {"turns": 3}}`, `{"project": "web", "limits": {"turns": 3}}`},
		"pair":       {`{"\ud83d\uDE00": "\\\uD83D\ude00 \/\u007f"}`, `{"\ud83d\uDE00": "\\\uD83D\ude00 \/\u007f"}`},
		"no pair":    {`{"a": "\\ud83d"}`, `{"a": "\\ud83d"}`},
		"high half":  {`{"a": "\ud83d \ude00"}`, `\ud83d is half a character`},
		"low half":   {`{"a": "\ud83d\ude00\ude00"}`, `\ude00 is half a character`},
		"JSON twice": {`{"a": {"b": "\ud83d\ude00", "b": 1}}`, "duplicate object key"},
		"not UTF-8":  {"{\"a\": \"\xff\"}", "yaml:"},
		"dates":      {"a: 2001-01-01\nyes: no\n", `{"a":"2001-01-01","yes":"no"}`},
		"alias":      {"a: &x [1]\nb: *x\n", `{"a":[1],"b":[1]}`},
		"twice":      {"a: 1\na: 2\n", "already defined"},
		"two":        {"a: 1\n---\na: 2\n", "one document"},
		"half":       {"a: 1\n---\na: [\n", "one document"},
		"empty":      {"# nothing\n", "empty"},
		"broken":     {"a: [1\n", "yaml:"},
		"number key": {"1: a\n", `{"1":"a"}`},
		"no number":  {"a: .nan\n", "unsupported value"},
	} {
		got, err := ToJSON([]byte(tc.in))
		if err != nil {
			got = []byte(err.Error())
		}
		if ok := string(got) == tc.want; !ok && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: %s, want %s", name, got, tc.want)
		}
	}
}

// A valid project in JSON reaches the Hub with the characters that its escapes
// mean.
func TestJSONProjectKeepsItsCharacters(t *testing.T) {
	raw, err := ToJSON([]byte(`{"project": "web", "owner": "acme", "repo": "r", "gates": [{"name": "hi", "run": "echo \ud83d\ude00 \u00e9"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	var spec project.ProjectSpec
	if err := wire.Project.Decode(raw, &spec); err != nil {
		t.Fatal(err)
	}
	if got := *spec.Gates[0].Run; got != "echo 😀 é" {
		t.Errorf("the gate runs %q", got)
	}
}
