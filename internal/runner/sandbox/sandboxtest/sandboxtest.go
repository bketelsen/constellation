// Package sandboxtest has what the tests that run a real sandbox share.
package sandboxtest

import (
	"fmt"
	"os"
	"testing"

	"github.com/bketelsen/constellation/internal/runner/sandbox"
)

// Need skips a test on a machine that cannot run a sandbox, or where the sandbox lacks
// one of the programs. With the variable SANDBOX_TESTS=required, as in CI, the
// test fails there instead.
func Need(t testing.TB, programs ...string) {
	t.Helper()
	err := sandbox.Check(t.Context(), nil)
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
