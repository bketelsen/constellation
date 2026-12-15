package pluginhost

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const valid = `# what it is
id: guard
version: 0.1.0
protocolVersion: 1
command: ./bin/guard --stdio
provides: [subscriber]
subscribes: [task.state]
permissions:
  hub: [tasks.read]
`

func TestRead(t *testing.T) {
	json := `{"id": "guard", "version": "0.1.0", "protocolVersion": 1, "command": "guard", "provides": ["subscriber"]}`
	with := func(old, new string) string { return strings.Replace(valid, old, new, 1) }
	for name, tc := range map[string]struct{ in, want string }{
		"valid":                {valid, ""},
		"JSON":                 {json, ""},
		"a key twice":          {valid + "id: other\n", "already defined"},
		"a key twice in JSON":  {strings.Replace(json, "{", `{"id": "other", `, 1), "duplicate"},
		"an unknown key":       {valid + "sandbox: true\n", "sandbox"},
		"an unknown protocol":  {with("protocolVersion: 1", "protocolVersion: 2"), "protocolVersion"},
		"two documents":        {valid + "---\nid: other\n", "one document"},
		"nothing":              {"", "empty"},
		"too large":            {valid + strings.Repeat("# more\n", maxManifestBytes/7), "larger than"},
		"a hook":               {with("provides: [subscriber]", "provides: [subscriber, hook]\nhooks: [task.queued]"), "provides hook: this Hub has only"},
		"a later point":        {with("provides: [subscriber]", "provides: [subscriber, gate]"), "provides gate: this Hub has only"},
		"events without point": {with("provides: [subscriber]", "provides: [notifier]"), "provides notifier"},
		"an unknown right":     {with("tasks.read", "projects.write"), "no API for it"},
		"secrets":              {valid + "  secrets: [API_KEY]\n", "cannot hand over secrets yet"},
		"program outside":      {with("./bin/guard", "../guard"), "must be in the plugin's directory"},
		"program anywhere":     {with("./bin/guard", "/bin/sh"), "must be in the plugin's directory"},
		"no program":           {with("./bin/guard --stdio", "'  '"), "names no program"},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, ManifestFile), []byte(tc.in), 0o600); err != nil {
			t.Fatal(err)
		}
		p, err := Read(dir)
		if tc.want == "" && (err != nil || p.Manifest.ID != "guard" || string(p.Raw) != tc.in || !filepath.IsAbs(p.Dir)) {
			t.Errorf("%s: %+v, %v", name, p, err)
		} else if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
}

// A name that is no file cannot keep the Hub waiting.
func TestReadNoFile(t *testing.T) {
	dir := t.TempDir()
	if _, err := Read(dir); err == nil {
		t.Error("there is no manifest")
	}
	if err := os.Mkdir(filepath.Join(dir, ManifestFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(dir); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Errorf("got %v", err)
	}
}

func TestProgram(t *testing.T) {
	p, err := parse("/plugins/guard", []byte(valid))
	if err != nil {
		t.Fatal(err)
	}
	path, args, err := p.program()
	if want := filepath.Join("/plugins/guard", "bin", "guard"); err != nil || path != want || len(args) != 1 || args[0] != "--stdio" {
		t.Errorf("program = %s %q, %v", path, args, err)
	}
}
