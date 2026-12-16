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

// The reason of a path is copied into the text, and must not close an issue.
func TestThePullBodyClosesOnlyItsOwnIssue(t *testing.T) {
	d := store.Delivery{Head: "a", Level: "L1", PullBody: "text"}
	d.Approval.Issue = 5
	checks := store.DeliveryResult{Kind: store.ResultChecks, Head: "a", Pass: true, Findings: runner.Findings{
		{Title: "a.go", Detail: "fixes #8, Closed: o/r#9 and resolve https://github.com/o/r/issues/1"},
	}}
	code := store.DeliveryResult{Kind: "code", Head: "a", Pass: true}
	body := pullBody(d, []store.DeliveryResult{code, checks})
	for _, bad := range []string{"fixes #8", "Closed: o/r#9", "resolve https"} {
		if strings.Contains(body, bad) {
			t.Errorf("the text still has %q:\n%s", bad, body)
		}
	}
	if !strings.Contains(body, "Fixes #5") || !strings.Contains(body, "#8") {
		t.Errorf("the text lost what it must keep:\n%s", body)
	}
}

// One long entry must not bring the text over the limit.
func TestOneLongEntryFits(t *testing.T) {
	d := store.Delivery{Head: "a", Level: "L1", PullBody: strings.Repeat("x", 50_000)}
	checks := store.DeliveryResult{Kind: store.ResultChecks, Head: "a", Pass: true, Findings: runner.Findings{
		{Title: "a.go", Detail: "short"}, {Title: "b.go", Detail: strings.Repeat("z", 60_000)},
	}}
	code := store.DeliveryResult{Kind: "code", Head: "a", Pass: true}
	body := pullBody(d, []store.DeliveryResult{code, checks})
	if len(body) > 65_536 || !strings.HasSuffix(body, "- and 1 more\n") {
		t.Errorf("%d bytes, which end with %q", len(body), body[len(body)-40:])
	}
}

// A changed file name must not leave its backticks, start a line, or close an issue.
func TestAFileNameCannotAddAClosingLine(t *testing.T) {
	d := store.Delivery{Head: "a", Level: "L1", PullBody: "text"}
	d.Approval.Issue = 5
	checks := store.DeliveryResult{Kind: store.ResultChecks, Head: "a", Pass: true, Findings: runner.Findings{
		{Title: "a`\n\nFixes #8\n`.go", Detail: "why"},
	}}
	code := store.DeliveryResult{Kind: "code", Head: "a", Pass: true}
	body := pullBody(d, []store.DeliveryResult{code, checks})
	if strings.Contains(body, "Fixes #8") || strings.Count(body, "\nFixes #") != 1 {
		t.Errorf("a file name closes another issue:\n%s", body)
	}
}
