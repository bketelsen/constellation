package chief

import (
	"context"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/bketelsen/constellation/pkg/schema/api"
)

type many struct{ Records }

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
	text, refs, err := Call(t.Context(), many{}, "issues", nil)
	if err != nil || utf8.RuneCountInString(text) > maxResult+100 || !strings.HasSuffix(text, "[cut here, because the text is longer]") {
		t.Errorf("%d characters, %v", utf8.RuneCountInString(text), err)
	}
	if len(refs) < 100 || len(refs) > 1000 {
		t.Errorf("%d references", len(refs))
	}
	for _, ref := range refs {
		if !strings.Contains(text, `"`+ref+`"`) {
			t.Errorf("%s is not in the text", ref)
		}
	}
	text, _, err = Call(t.Context(), many{}, "issue", map[string]any{"project": "web", "number": 1.0})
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
