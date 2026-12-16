// Package sidecartest has what the tests that run the real sidecar share. The
// sidecar and pi are real there; only the model is scripted.
package sidecartest

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bketelsen/constellation/pkg/schema/sidecar"
)

// Root returns the repository's root directory.
func Root(t testing.TB) string {
	t.Helper()
	dir, err := os.Getwd()
	for err == nil {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		if dir == filepath.Dir(dir) {
			t.Fatal("no go.mod above the test")
		}
		dir = filepath.Dir(dir)
	}
	t.Fatal(err)
	return ""
}

// Command starts the sidecar: the command in SIDECAR_CMD (space-separated), such
// as the single executable, or else the TypeScript source on the host's Node.
func Command(t testing.TB) []string {
	t.Helper()
	if command := strings.Fields(os.Getenv("SIDECAR_CMD")); len(command) > 0 {
		return command
	}
	return []string{"node", "--disable-sigusr1", "--no-global-search-paths", filepath.Join(Root(t), "sidecar/src/main.ts")}
}

// Scripted is a model that answers each request with the next step.
func Scripted(steps ...sidecar.ModelScriptElem) sidecar.Model {
	return sidecar.Model{Kind: sidecar.ModelKindScripted, Script: append([]sidecar.ModelScriptElem{}, steps...)}
}

// Text is a step in which the model ends its turn with this answer.
func Text(text string) sidecar.ModelScriptElem { return sidecar.ModelScriptElem{"text": text} }

// Submit is a step in which the model hands over this JSON object as its result.
func Submit(result string) sidecar.ModelScriptElem {
	return sidecar.ModelScriptElem{"toolCalls": []map[string]any{{"name": "submit_result", "argsText": result}}}
}

// Reflect is a step in which the model answers with the tool results it got.
func Reflect() sidecar.ModelScriptElem { return sidecar.ModelScriptElem{"reflect": true} }

// Bash is a step in which the model runs a shell command.
func Bash(command string) sidecar.ModelScriptElem {
	return sidecar.ModelScriptElem{"toolCalls": []map[string]any{{"name": "bash", "args": map[string]any{"command": command}}}}
}

// Git runs git in a directory and returns what it prints, without the end of
// the last line.
func Git(t testing.TB, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=test", "-c", "user.email=test@example.invalid"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// Remote makes a bare repository with one commit on each branch, which has the
// file name.txt with the branch's name. It returns its directory.
func Remote(t testing.TB, branches ...string) string {
	t.Helper()
	bare, source := t.TempDir(), t.TempDir()
	Git(t, bare, "init", "--quiet", "--bare", "--initial-branch="+branches[0])
	for _, branch := range branches {
		Git(t, source, "init", "--quiet", "--initial-branch="+branch)
		Git(t, source, "checkout", "--quiet", "-B", branch)
		if err := os.WriteFile(filepath.Join(source, "name.txt"), []byte(branch+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		Git(t, source, "add", ".")
		Git(t, source, "commit", "--quiet", "--message="+branch)
		Git(t, source, "push", "--quiet", bare, branch)
	}
	return bare
}
