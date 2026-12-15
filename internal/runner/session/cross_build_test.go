package session

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// A session refuses to run on Darwin, but every package and the non-Linux
// supervisor stubs must still build there.
func TestDarwinBuilds(t *testing.T) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot find this test's file")
	}
	root := filepath.Clean(filepath.Join(filepath.Dir(file), "..", "..", ".."))
	cmd := exec.CommandContext(t.Context(), "go", "build", "-o", t.TempDir()+string(filepath.Separator), "./...")
	env := make([]string, 0, len(os.Environ())+3)
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		switch name {
		case "GOOS", "GOARCH", "CGO_ENABLED":
			continue
		}
		env = append(env, entry)
	}
	cmd.Env = append(env, "GOOS=darwin", "GOARCH=arm64", "CGO_ENABLED=0")
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("GOOS=darwin GOARCH=arm64 go build ./...: %v\n%s", err, out)
	}
}
