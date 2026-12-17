package github_test

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bketelsen/constellation/internal/hub/delivery"
)

const mergePath = "PUT /repos/acme/web/pulls/4/merge"

// checked is what the Hub wants to have merged.
var checked = delivery.Merge{Number: 4, Issue: 7, UpTo: "L3", Title: "fix: x", Body: "Text.\n\nCloses #7", Commit: sha, Base: "main", BaseCommit: strings.Repeat("d", 40),
	SquashTitle: "fix: x (#4)", SquashText: "Text."}

// mergeable is what GitHub says of it, with a change.
func mergeable(change obj) func(string, obj) any {
	p := obj{"state": "OPEN", "title": checked.Title, "body": checked.Body + "\n", "baseRefName": "main", "baseRef": obj{"target": obj{"oid": checked.BaseCommit}},
		"headRefOid": sha, "isDraft": false, "mergeStateStatus": "CLEAN", "reviewDecision": nil, "latestOpinionatedReviews": reviews(), "timelineItems": obj{"nodes": []obj{}}, "labels": names("ready-for-human", "level:L3")}
	issue := names("level:L4")
	if on, ok := change["issue"].(obj); ok {
		issue = on
	}
	maps.Copy(p, change)
	delete(p, "issue")
	return func(query string, _ obj) any {
		shown := obj{}
		for field, value := range p { // as GitHub does: only what was asked for
			if regexp.MustCompile(`\b` + field + `\b`).MatchString(query) {
				shown[field] = value
			}
		}
		if !strings.Contains(query, "pageInfo{hasNextPage}") {
			delete(shown, "latestOpinionatedReviews")
		}
		if !strings.Contains(query, "issue(number:$issue){labels(") {
			issue = nil
		}
		return repository(obj{"squashMergeAllowed": change["squash"] == nil, "issue": obj{"labels": issue}, "pullRequest": shown})
	}
}

func TestTheLookBeforeAMerge(t *testing.T) {
	s, app := newServer(t)
	s.answers[mergePath] = answer{200, nil, obj{"merged": true}}
	merge := func() (asked bool, err error) {
		before := s.count(mergePath)
		err = app.Merge(ctx, repo, checked, func() error { asked = true; return nil })
		if (s.count(mergePath) > before) != asked {
			t.Errorf("asked %t, with %d requests", asked, s.count(mergePath)-before)
		}
		return asked, err
	}
	for name, c := range map[string]struct {
		change obj // of what GitHub says of a pull request that can be merged
		why    string
		stays  bool
	}{
		"it may":                     {},
		"it may, with hooks":         {change: obj{"mergeStateStatus": "HAS_HOOKS"}},
		"approved":                   {change: obj{"reviewDecision": "APPROVED", "latestOpinionatedReviews": reviews("APPROVED")}},
		"another commit":             {obj{"headRefOid": strings.Repeat("b", 40)}, "has changed", false},
		"closed":                     {obj{"state": "CLOSED"}, "has changed", false},
		"another base":               {obj{"baseRefName": "release"}, "has changed", false},
		"another title":              {obj{"title": "feat: x"}, "has changed", false},
		"another text":               {obj{"body": "Text.\n\nCloses #8"}, "has changed", false},
		"a newer base":               {obj{"baseRef": obj{"target": obj{"oid": sha}}}, "main has just changed", false},
		"no base":                    {obj{"baseRef": nil}, "main has just changed", false},
		"a draft":                    {obj{"isDraft": true}, "draft", true},
		"a draft before":             {obj{"timelineItems": obj{"nodes": []obj{{"__typename": "ConvertToDraftEvent"}}}}, "draft", true},
		"changes asked for":          {obj{"reviewDecision": "CHANGES_REQUESTED"}, "asked for changes", true},
		"changes, no rule":           {obj{"latestOpinionatedReviews": reviews("APPROVED", "CHANGES_REQUESTED")}, "bob asked for changes", true},
		"more reviews than it reads": {obj{"latestOpinionatedReviews": obj{"pageInfo": obj{"hasNextPage": true}, "nodes": []obj{}}}, "too many reviews", true},
		"a review is required":       {obj{"reviewDecision": "REVIEW_REQUIRED", "mergeStateStatus": "BLOCKED"}, "review of a person", true},
		"behind":                     {obj{"mergeStateStatus": "BEHIND"}, "behind its base", true},
		"blocked":                    {obj{"mergeStateStatus": "BLOCKED"}, "blocks the merge", false},
		"a check runs":               {obj{"mergeStateStatus": "UNSTABLE"}, "has not passed", false},
		"not known yet":              {obj{"mergeStateStatus": "UNKNOWN"}, "UNKNOWN", false},
		"a conflict":                 {obj{"mergeStateStatus": "DIRTY"}, "DIRTY", false},
		"a state of later":           {obj{"mergeStateStatus": "NEW"}, "NEW", false},
		"a stricter label":           {obj{"labels": names("level:L4", "level:L2")}, "a label asks for L2", true},
		"a high risk":                {obj{"labels": names("risk:high")}, "a label asks for L2", true},
		"the issue is stricter":      {obj{"issue": names("level:L1")}, "a label asks for L1", true},
		"no squash":                  {obj{"squash": false}, "squash", true},
	} {
		s.graph = mergeable(c.change)
		asked, err := merge()
		hindered(t, name, err, c.why, c.stays)
		if asked != (c.why == "") {
			t.Errorf("%s: asked %t", name, asked)
		}
	}
	s.graph = func(string, obj) any { return repository(obj{"pullRequest": nil}) }
	if asked, err := merge(); asked || err == nil || errors.As(err, new(*delivery.Hindrance)) {
		t.Errorf("no pull request: %v", err)
	}

	s.graph = func(string, obj) any {
		return obj{"errors": []obj{{"type": "NOT_FOUND", "message": "Could not resolve to an Issue with the number of 7."}}}
	}
	asked, err := merge()
	hindered(t, "the issue is gone", err, "an Issue with the number of 7", true)
	if asked {
		t.Error("the issue is gone, and it asked")
	}

	// Without one of these no label could hold it back.
	s.graph = mergeable(nil)
	for name, change := range map[string]func(*delivery.Merge){
		"no level": func(m *delivery.Merge) { m.UpTo = "" }, "another level": func(m *delivery.Merge) { m.UpTo = "L2" }, "a level of later": func(m *delivery.Merge) { m.UpTo = "L5" },
		"no issue": func(m *delivery.Merge) { m.Issue = 0 },
	} {
		m, before := checked, s.count(mergePath)
		change(&m)
		err := app.Merge(ctx, repo, m, func() error { t.Errorf("%s: asked", name); return nil })
		hindered(t, name, err, "which cannot be", true)
		if s.count(mergePath) != before {
			t.Errorf("%s: a request", name)
		}
	}

	// The rule has ended in the meantime.
	s.graph = mergeable(nil)
	before, ended := s.count(mergePath), errors.New("ended")
	if err := app.Merge(ctx, repo, checked, func() error { return ended }); !errors.Is(err, ended) || s.count(mergePath) != before {
		t.Errorf("%v, and %d requests", err, s.count(mergePath)-before)
	}
}

func reviews(states ...string) obj {
	nodes := []obj{}
	for _, state := range states {
		nodes = append(nodes, obj{"state": state, "author": obj{"__typename": "User", "login": "bob", "databaseId": 2}})
	}
	return obj{"pageInfo": obj{"hasNextPage": false}, "nodes": nodes}
}

// hindered checks for a Hindrance, or for no error without a why.
func hindered(t *testing.T, name string, err error, why string, stays bool) {
	t.Helper()
	var h *delivery.Hindrance
	if why == "" && err == nil {
		return
	}
	if !errors.As(err, &h) || why == "" || !strings.Contains(h.Why, why) || h.Stays != stays {
		t.Errorf("%s: %v, want %q, stays %t", name, err, why, stays)
	}
}

func TestMerge(t *testing.T) {
	s, app := newServer(t)
	asked := 0
	s.graph = func(query string, in obj) any {
		if len(s.access) != asked+1 {
			t.Error("the last look comes before the token, which can take long")
		}
		return mergeable(nil)(query, in)
	}
	merge := func() error { return app.Merge(ctx, repo, checked, func() error { asked++; return nil }) }
	s.answers[mergePath] = func(_ map[string][]string, in obj) answer {
		if want := (obj{"sha": sha, "merge_method": "squash", "commit_title": "fix: x (#4)", "commit_message": "Text."}); !maps.Equal(in, want) {
			t.Errorf("asked for %v", in)
		}
		return answer{200, nil, obj{"merged": true, "sha": strings.Repeat("c", 40)}}
	}
	if err := merge(); err != nil {
		t.Error(err)
	}
	if err := merge(); err != nil || !slices.Equal(s.access, []string{"map[contents:write]", "map[contents:write]"}) || asked != 2 {
		t.Errorf("%v, tokens with %v", err, s.access)
	}
	// The token for merges is for nothing else.
	if s.tokens != 3 {
		t.Errorf("%d tokens, want one for each merge and one to look", s.tokens)
	}

	for status, c := range map[int]struct {
		why   string
		stays bool
	}{403: {"Said so", true}, 404: {"Said so", true}, 422: {"Said so", true}, 405: {"Said so", false}, 409: {"Said so", false}} {
		s.answers[mergePath] = answer{status, nil, obj{"message": "Said so"}}
		hindered(t, fmt.Sprint(status), merge(), c.why, c.stays)
	}
	for name, a := range map[string]answer{
		"GitHub fails":  {502, nil, "<html>"},
		"not merged":    {200, nil, obj{"merged": false}},
		"half a answer": {200, nil, `{"merged":`},
		"a pause":       {403, nil, obj{"message": "You have exceeded a secondary rate limit"}},
	} {
		s.answers[mergePath] = a
		if err := merge(); err == nil || errors.As(err, new(*delivery.Hindrance)) {
			t.Errorf("%s: %v", name, err)
		}
		s.clock.Advance(2 * time.Minute)
	}

	// The last look has used up what GitHub allows for now.
	before := asked
	s.graph = func(query string, in obj) any {
		return answer{200, map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": fmt.Sprint(s.clock.Now().Add(time.Minute).Unix())}, mergeable(nil)(query, in)}
	}
	if err := merge(); err == nil || asked != before {
		t.Errorf("%v, and it is stored that GitHub was asked", err)
	}
	s.clock.Advance(2 * time.Minute)

	s.lacks = true
	before = asked
	hindered(t, "no permission", merge(), "permission to write contents", true)
	if asked != before {
		t.Error("it asks for a merge without the permission")
	}
}

// tappable is what GitHub says of a pull request that the owner can merge with a tap, with a change.
func tappable(change obj) func(string, obj) any {
	p := obj{"number": 4, "state": "OPEN", "title": "fix: x", "isDraft": false, "baseRefName": "main", "headRefOid": sha, "mergeStateStatus": "CLEAN", "changedFiles": 3, "additions": 10, "deletions": 2,
		"author": obj{"__typename": "User", "login": "bob", "databaseId": 2}, "labels": names("level:L2"), "reviewDecision": nil, "latestOpinionatedReviews": reviews(),
		"commits": obj{"nodes": []obj{{"commit": obj{"statusCheckRollup": obj{"state": "SUCCESS"}}}}}}
	maps.Copy(p, change)
	delete(p, "squash")
	return func(string, obj) any {
		return repository(obj{"squashMergeAllowed": change["squash"] == nil, "pullRequest": p})
	}
}

func TestMergeTapped(t *testing.T) {
	s, app := newServer(t)
	s.answers[mergePath] = func(_ map[string][]string, in obj) answer {
		want := obj{"sha": sha, "merge_method": "squash", "commit_title": "fix: x (#4)", "commit_message": "https://github.com/" + repo + "/pull/4"}
		if !maps.Equal(in, want) {
			t.Errorf("asked for %v", in)
		}
		return answer{200, nil, obj{"merged": true}}
	}
	s.graph = tappable(nil)
	want := delivery.Candidate{Title: "fix: x", By: "bob", State: delivery.PullOpen, Base: "main", Head: sha, Files: 3, Additions: 10, Removed: 2, Checks: delivery.ChecksPassed, Level: "L2"}
	if got, err := app.Candidate(ctx, repo, 4); err != nil || got != want {
		t.Errorf("got %+v, %v", got, err)
	}
	checks := func(state string) obj {
		return obj{"commits": obj{"nodes": []obj{{"commit": obj{"statusCheckRollup": obj{"state": state}}}}}}
	}
	for name, c := range map[string]struct {
		change obj
		why    string
		stays  bool
	}{
		"it may":                  {},
		"with hooks":              {change: obj{"mergeStateStatus": "HAS_HOOKS"}},
		"without checks":          {change: obj{"commits": obj{"nodes": []obj{{"commit": obj{"statusCheckRollup": nil}}}}}},
		"another commit":          {obj{"headRefOid": strings.Repeat("b", 40)}, "has changed", true},
		"another commit, merged":  {obj{"headRefOid": strings.Repeat("b", 40), "state": "MERGED"}, "has changed", true},
		"another base":            {obj{"baseRefName": "release"}, "has changed", true},
		"closed":                  {obj{"state": "CLOSED"}, "closed", false},
		"a draft":                 {obj{"isDraft": true}, "draft", false},
		"no squash":               {obj{"squash": false}, "squash", false},
		"changes asked for":       {obj{"latestOpinionatedReviews": reviews("CHANGES_REQUESTED")}, "asked for changes", false},
		"a check failed":          {checks("FAILURE"), "has failed", false},
		"a check runs":            {checks("PENDING"), "still run", false},
		"a conflict":              {obj{"mergeStateStatus": "DIRTY"}, "conflict", false},
		"behind":                  {obj{"mergeStateStatus": "BEHIND"}, "behind main", false},
		"blocked":                 {obj{"mergeStateStatus": "BLOCKED"}, "blocks the merge", false},
		"a check is not required": {obj{"mergeStateStatus": "UNSTABLE"}, "UNSTABLE", false},
		"not known yet":           {obj{"mergeStateStatus": "UNKNOWN"}, "UNKNOWN", false},
	} {
		s.graph = tappable(c.change)
		before := s.count(mergePath)
		hindered(t, name, app.MergeTapped(ctx, repo, 4, "main", sha, "fix: x"), c.why, c.stays)
		if asked := s.count(mergePath) > before; asked != (c.why == "") {
			t.Errorf("%s: asked %t", name, asked)
		}
	}
	// The answer to the request before got lost.
	s.graph = tappable(obj{"state": "MERGED"})
	before := s.count(mergePath)
	if err := app.MergeTapped(ctx, repo, 4, "main", sha, "fix: x"); err != nil || s.count(mergePath) != before {
		t.Errorf("merged before: %v", err)
	}
	// GitHub has the last word, such as for a changed workflow.
	s.graph = tappable(nil)
	s.answers[mergePath] = answer{403, nil, obj{"message": "refusing to allow a GitHub App to update workflow"}}
	hindered(t, "refused", app.MergeTapped(ctx, repo, 4, "main", sha, "fix: x"), "update workflow", true)
}
