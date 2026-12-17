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

// A reviewer hears that a commit was read before only together with what was asked for then.
// Otherwise it could let a finding pass that nobody has settled.
func TestReviewedNeedsWhatWasAsked(t *testing.T) {
	asks := runner.Findings{{Title: "wrong"}}
	a, b := store.DeliveryResult{Kind: "review", Head: "a", Pass: true}, store.DeliveryResult{Kind: "review", Head: "b", Findings: asks}
	for name, c := range map[string]struct {
		results []store.DeliveryResult
		head    string
		pass    bool
	}{
		"none":                       {nil, "", false},
		"passed":                     {[]store.DeliveryResult{a}, "a", true},
		"asked for something":        {[]store.DeliveryResult{a, b}, "b", false},
		"then a check of another":    {[]store.DeliveryResult{a, b, {Kind: "accept", Head: "a", Pass: true}}, "", false},
		"then a check that asks too": {[]store.DeliveryResult{a, b, {Kind: "accept", Head: "a", Findings: asks}}, "", false},
		"passed, the check asks":     {[]store.DeliveryResult{a, {Kind: "accept", Head: "a", Findings: asks}}, "a", true},
		"only of this commit":        {[]store.DeliveryResult{{Kind: "review", Head: "c", Pass: true}}, "", false},
	} {
		d := store.Delivery{Head: "c"}
		if head, pass := reviewed(d, c.results, earlier(d, c.results)); head != c.head || pass != c.pass {
			t.Errorf("%s: %q, %t", name, head, pass)
		}
	}
}

// The steward once sent a change back because the coder's text had no risk level, which the Hub adds.
func TestAgentsKnowWhatTheHubAdds(t *testing.T) {
	d := store.Delivery{Head: "a", Level: "L1", PullTitle: "fix: x", PullBody: "It is fast."}
	for kind, want := range map[runner.StepKind]string{
		runner.StepKindCode:   "The Hub adds\nthe line that closes the issue, the risk level, and the first paths that set it",
		runner.StepKindReview: "the Hub adds the line that closes the issue, the risk level, which is L1, and the first paths that set it.",
		runner.StepKindAccept: "the Hub adds the line that closes the issue, the risk level, which is L1, and the first paths that set it.",
	} {
		if got := prompt(d, kind, nil, "", ""); !strings.Contains(got, want) {
			t.Errorf("%s does not say %q:\n%s", kind, want, got)
		}
	}
}
