package github_test

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bketelsen/constellation/internal/hub/delivery"
)

func TestMayMerge(t *testing.T) {
	s, app := newServer(t)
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
		"a draft":                    {obj{"isDraft": true}, "draft", true},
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
	} {
		p := obj{"state": "OPEN", "headRefOid": sha, "isDraft": false, "mergeStateStatus": "CLEAN", "reviewDecision": nil, "latestOpinionatedReviews": reviews()}
		maps.Copy(p, c.change)
		s.graph = func(string, obj) any { return repository(obj{"squashMergeAllowed": true, "pullRequest": p}) }
		hindered(t, name, app.MayMerge(ctx, repo, 4, sha), c.why, c.stays)
	}
	s.graph = func(string, obj) any {
		return repository(obj{"squashMergeAllowed": false, "pullRequest": obj{"state": "OPEN", "headRefOid": sha, "mergeStateStatus": "CLEAN"}})
	}
	hindered(t, "no squash", app.MayMerge(ctx, repo, 4, sha), "squash", true)
	s.graph = func(string, obj) any { return repository(obj{"pullRequest": nil}) }
	if err := app.MayMerge(ctx, repo, 4, sha); err == nil || errors.As(err, new(*delivery.Hindrance)) {
		t.Errorf("no pull request: %v", err)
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
	const path = "PUT /repos/acme/web/pulls/4/merge"
	merge := func() error { return app.Merge(ctx, repo, 4, sha, "fix: x (#4)", "Text.") }
	s.answers[path] = func(_ map[string][]string, in obj) answer {
		if want := (obj{"sha": sha, "merge_method": "squash", "commit_title": "fix: x (#4)", "commit_message": "Text."}); !maps.Equal(in, want) {
			t.Errorf("asked for %v", in)
		}
		return answer{200, nil, obj{"merged": true, "sha": strings.Repeat("c", 40)}}
	}
	if err := merge(); err != nil {
		t.Error(err)
	}
	if err := merge(); err != nil || !slices.Equal(s.access, []string{"map[contents:write]", "map[contents:write]"}) {
		t.Errorf("%v, tokens with %v", err, s.access)
	}
	// The token for merges is for nothing else.
	s.graph = func(string, obj) any { return repository(obj{"ref": nil}) }
	if _, err := app.Head(ctx, repo, "b"); err != nil || s.tokens != 3 {
		t.Errorf("%d tokens: %v", s.tokens, err)
	}

	for status, c := range map[int]struct {
		why   string
		stays bool
	}{403: {"Said so", true}, 404: {"Said so", true}, 422: {"Said so", true}, 405: {"Said so", false}, 409: {"Said so", false}} {
		s.answers[path] = answer{status, nil, obj{"message": "Said so"}}
		hindered(t, fmt.Sprint(status), merge(), c.why, c.stays)
	}
	for name, a := range map[string]answer{
		"GitHub fails":  {502, nil, "<html>"},
		"not merged":    {200, nil, obj{"merged": false}},
		"half a answer": {200, nil, `{"merged":`},
		"a pause":       {403, nil, obj{"message": "You have exceeded a secondary rate limit"}},
	} {
		s.answers[path] = a
		if err := merge(); err == nil || errors.As(err, new(*delivery.Hindrance)) {
			t.Errorf("%s: %v", name, err)
		}
		s.clock.Advance(2 * time.Minute)
	}

	s.lacks = true
	before := s.count(path)
	hindered(t, "no permission", merge(), "permission to write contents", true)
	if s.count(path) != before {
		t.Error("it asks for a merge without the permission")
	}
}
