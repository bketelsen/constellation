package executor

import (
	"os"
	"strings"
	"testing"
)

// The design says which files make a new tool cache, and Deployment leads there.
func TestTheDocHasAllToolFiles(t *testing.T) {
	raw, err := os.ReadFile("../../../docs/design/task-sandbox.md")
	if err != nil {
		t.Fatal(err)
	}
	_, part, _ := strings.Cut(string(raw), "files of the base branch that name tools:")
	list, _, ok := strings.Cut(part, "in each\ndirectory")
	if !ok {
		t.Fatal("the list is not there any more")
	}
	for _, file := range toolFiles {
		if !strings.Contains(list, "`"+file+"`") {
			t.Errorf("docs/design/task-sandbox.md does not have %s", file)
		}
	}
}
