package delivery

import (
	"strings"
	"testing"

	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/runner"
)

// GitHub refuses a text of more than 65536 characters, and the coder's can have 50000.
func TestThePullBodyFits(t *testing.T) {
	d := store.Delivery{Head: "a", Level: "L1", PullBody: strings.Repeat("x", 50_000)}
	checks := store.DeliveryResult{Kind: store.ResultChecks, Head: "a", Pass: true}
	for range 60 {
		checks.Findings = append(checks.Findings, runner.Finding{Title: "a.go", Detail: "L1, auth"})
	}
	code := store.DeliveryResult{Kind: "code", Head: "a", Pass: true}
	if body := pullBody(d, []store.DeliveryResult{code, checks}); strings.Count(body, "- `a.go`") != 50 || !strings.HasSuffix(body, "\n- and 10 more\n") {
		t.Errorf("it ends with %q", body[50_000:])
	}
	for i := range checks.Findings {
		checks.Findings[i].Title = strings.Repeat("y", 1000)
	}
	if body := pullBody(d, []store.DeliveryResult{code, checks}); len(body) > 62_000 || !strings.HasSuffix(body, " more\n") {
		t.Errorf("%d bytes, which end with %q", len(body), body[len(body)-50:])
	}
}
