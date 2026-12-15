// Package sandboxtest has what the tests that run a real sandbox share.
package sandboxtest

import (
	"os"
	"testing"

	"github.com/bketelsen/constellation/internal/runner/sandbox"
)

// Need skips a test on a machine that cannot run a sandbox. With the variable
// SANDBOX_TESTS=required, as in CI, the test fails there instead.
func Need(t testing.TB) {
	t.Helper()
	if err := sandbox.Check(t.Context(), nil); err != nil {
		if os.Getenv("SANDBOX_TESTS") == "required" {
			t.Fatal(err)
		}
		t.Skip(err)
	}
}
