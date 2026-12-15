package github_test

import (
	"slices"
	"testing"

	"github.com/bketelsen/constellation/pkg/schema/runner"
)

// Each runner gets a token of its own with only the rights that it needs. The Hub does
// not use it, and does not give its own one away.
func TestAccess(t *testing.T) {
	s, app := newServer(t)
	s.answers["GET /users/robot[bot]"] = answer{200, nil, map[string]any{"id": 42}}
	s.answers["PATCH /repos/acme/web/pulls/4"] = answer{200, nil, map[string]any{}}
	want := runner.GitAccess{Url: "https://github.com/acme/web.git", Token: "token-1", AuthorName: "robot[bot]", AuthorEmail: "42+robot[bot]@users.noreply.github.com"}
	if got, err := app.Access(ctx, repo, false); err != nil || got != want {
		t.Errorf("got %+v, %v", got, err)
	}
	want.Token = "token-2"
	if got, err := app.Access(ctx, repo, true); err != nil || got != want {
		t.Errorf("got %+v, %v", got, err)
	}
	if want := []string{"map[contents:read]", "map[contents:write workflows:write]"}; !slices.Equal(s.access, want) {
		t.Errorf("rights %q", s.access)
	}
	if n := len(slices.DeleteFunc(slices.Clone(s.asked), func(name string) bool { return name != "GET /app" })); n != 1 {
		t.Errorf("it asked %d times who it is", n)
	}
	if err := app.DescribePull(ctx, repo, 4, "t", "b"); err != nil || s.tokens != 3 {
		t.Errorf("the Hub works with the token of a runner: %d tokens, %v", s.tokens, err)
	}
	for _, bad := range []string{"acme/other", "acme/..", "acme"} {
		if got, err := app.Access(ctx, bad, true); err == nil || got.Token != "" {
			t.Errorf("%s: %+v, %v", bad, got, err)
		}
	}
}
