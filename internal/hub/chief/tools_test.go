package chief

import (
	"context"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/bketelsen/constellation/pkg/schema/api"
)

type many struct{ Hub }

func (many) Issues(context.Context) (api.IssueList, error) {
	p := api.ProjectIssues{Project: "web"}
	for n := range 2000 {
		p.Issues = append(p.Issues, api.IssueLine{Number: n + 1, Title: "A long title that takes some place"})
	}
	return api.IssueList{Projects: []api.ProjectIssues{p}}, nil
}

func (many) Issue(context.Context, string, int) (api.Issue, error) {
	return api.Issue{Project: "web", Number: 1, Title: "Title", Body: strings.Repeat("ä", maxPart+1), By: "bob"}, nil
}

// A result that is too long is cut, and the model has not read what is cut off, so it cannot name it.
func TestLongResults(t *testing.T) {
	got, err := Call(t.Context(), many{}, "issues", nil)
	text, refs := got.Text, got.Refs
	if err != nil || utf8.RuneCountInString(text) > maxResult+100 || !strings.HasSuffix(text, "[cut here, because the text is longer]") {
		t.Errorf("%d characters, %v", utf8.RuneCountInString(text), err)
	}
	if len(refs) < 100 || len(refs) > 1000 {
		t.Errorf("%d references", len(refs))
	}
	// Wherever the cut is, the last record that counts is there to its end.
	if whole := strings.Count(text, `"createdAt":"0001-01-01T00:00:00Z"}}`); whole != len(refs) {
		t.Errorf("%d references, and %d whole records", len(refs), whole)
	}
	if begun := strings.Count(text, `{"ref":`); begun != len(refs)+1 {
		t.Errorf("the cut is not in a record, so this test shows nothing: %d begun, %d references", begun, len(refs))
	}
	got, err = Call(t.Context(), many{}, "issue", map[string]any{"project": "web", "number": 1.0})
	text = got.Text
	if err != nil || strings.Count(text, "ä") != maxPart || !strings.Contains(text, "[cut here") {
		t.Errorf("%d characters, %v", utf8.RuneCountInString(text), err)
	}
}

// The rules tell of the tools only a chief that has them, and have no hole left.
func TestRules(t *testing.T) {
	for _, tools := range []bool{true, false} {
		rules := Rules(tools)
		if strings.Contains(rules, "%") || strings.Contains(rules, "  ") || strings.Contains(rules, "tool") != tools {
			t.Errorf("with tools %t: %s", tools, rules)
		}
	}
}
