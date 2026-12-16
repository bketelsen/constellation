// Package sandboxtest has what the tests that run a real sandbox share.
package sandboxtest

import (
	"errors"
	"fmt"
	"os"
	"testing"

	"github.com/bketelsen/constellation/internal/runner/sandbox"
)

// Need skips a test on a machine that cannot run a sandbox, or where the sandbox lacks
// one of the programs. It also does so in a task's own sandbox, where the checkout is at the
// same path as the one of a sandbox in it. With the variable SANDBOX_TESTS=required, as in CI, the
// test fails there instead.
func Need(t testing.TB, programs ...string) {
	t.Helper()
	err := sandbox.Check(t.Context(), nil)
	if _, missing := os.Stat(sandbox.Work + "/go.mod"); err == nil && missing == nil {
		err = errors.New("this is the sandbox of a task")
	}
	for _, name := range programs {
		if _, missing := sandbox.Try(t.Context(), sandbox.Sandbox{}, "sh", "-c", `command -v "$1"`, "sh", name); err == nil && missing != nil {
			err = fmt.Errorf("no %s in the sandbox: %w", name, missing)
		}
	}
	if err != nil {
		if os.Getenv("SANDBOX_TESTS") == "required" {
			t.Fatal(err)
		}
		t.Skip(err)
	}
}
