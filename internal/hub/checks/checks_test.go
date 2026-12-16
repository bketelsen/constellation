package checks

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/bketelsen/constellation/internal/hub/delivery"
	"github.com/bketelsen/constellation/internal/hub/store"
)

// The cases are also held against core's own code, in test/risk-levels.test.mjs.
func TestLevels(t *testing.T) {
	raw, err := os.ReadFile("testdata/levels.json")
	if err != nil {
		t.Fatal(err)
	}
	var data struct {
		Lists map[string]string
		Globs struct{ Valid, Invalid []string }
		Cases []struct {
			List  string
			Paths []string
			Level *string
		}
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		t.Fatal(err)
	}
	if len(data.Cases) < 50 {
		t.Fatalf("only %d cases", len(data.Cases))
	}
	for _, tc := range data.Cases {
		list, ok := data.Lists[tc.List]
		if !ok {
			t.Fatalf("there is no list %q", tc.List)
		}
		if _, err := parseList([]byte(list)); (err != nil) != (tc.Level == nil) {
			t.Errorf("%s: %v", tc.List, err)
		}
		diff := delivery.Diff{RiskPaths: []byte(list)}
		for _, path := range tc.Paths {
			diff.Files = append(diff.Files, delivery.File{Path: path})
		}
		got := risk("main", diff)
		if tc.Level == nil {
			if got.Level != "L1" || len(got.Strict) != 1 || !strings.Contains(got.Strict[0].Detail, "the list on main cannot be used") {
				t.Errorf("%s, which is not valid: %+v", tc.List, got)
			}
			continue
		}
		if got.Level != *tc.Level {
			t.Errorf("%s: %q are %s, want %s", tc.List, tc.Paths, got.Level, *tc.Level)
		}
		if strict := got.Level < "L3" && len(tc.Paths) > 0; strict != (len(got.Strict) > 0) {
			t.Errorf("%s: %q are %s because of %v", tc.List, tc.Paths, got.Level, got.Strict)
		}
	}
	valid := func(glob string) bool {
		all := expand(glob)
		return glob != "" && all != nil && !slices.ContainsFunc(all, badGlob)
	}
	for _, glob := range data.Globs.Valid {
		if !valid(glob) {
			t.Errorf("%q is valid", glob)
		}
	}
	for _, glob := range data.Globs.Invalid {
		if valid(glob) {
			t.Errorf("%q is not valid", glob)
		}
	}
}

func TestWithoutAList(t *testing.T) {
	for path, want := range map[string]string{"main.go": "L3", "README.md": "L3", ".github/workflows/ci.yml": "L2", "signing/a.sh": "L1"} {
		if got := risk("main", delivery.Diff{Files: []delivery.File{{Path: path}}}); got.Level != want {
			t.Errorf("%s is %s, want %s", path, got.Level, want)
		}
	}
}

func TestChange(t *testing.T) {
	small := delivery.Diff{Files: []delivery.File{{Path: "a.go", Additions: 2000}, {Path: "old.go", Removed: 9000}}}
	large := delivery.Diff{Files: []delivery.File{{Path: "b.go", Additions: 1}, {Path: "a.js", Additions: 2000}}}
	const good, text = "fix(api)!: keep the order", "It is kept."
	for name, tc := range map[string]struct {
		title, body string
		diff        delivery.Diff
		asked       []string
		want        []string
	}{
		"good":                           {good, text, small, nil, nil},
		"every kind of title":            {"revert: feat: x", text, small, nil, nil},
		"no type":                        {"Keep the order", text, small, nil, []string{"The title is no Conventional Commit"}},
		"an unknown type":                {"wip: x", text, small, nil, []string{"The title is no Conventional Commit"}},
		"no text":                        {"fix: ", text, small, nil, []string{"The title is no Conventional Commit"}},
		"no space":                       {"fix:x", text, small, nil, []string{"The title is no Conventional Commit"}},
		"an empty scope":                 {"fix(): x", text, small, nil, []string{"The title is no Conventional Commit"}},
		"a scope of two lines":           {"fix(api\nclient): x", text, small, nil, []string{"The title is no Conventional Commit"}},
		"as long as possible":            {good, strings.Repeat("ü", 50000), small, nil, nil},
		"a long text":                    {good, strings.Repeat("x", 50001), small, nil, []string{"The text is too long"}},
		"two lines":                      {"fix: x\ny", text, small, nil, []string{"The title is no Conventional Commit"}},
		"nothing":                        {good, text, delivery.Diff{}, nil, []string{"The commits change nothing"}},
		"large":                          {good, text, large, nil, []string{tooLarge}},
		"large, and the coder was asked": {good, text, large, []string{"x", tooLarge}, nil},
		"its own issue":                  {good, "Fixes #7, closes acme/web#7 and resolves https://github.com/Acme/Web/issues/7.", small, nil, nil},
		"another issue":                  {good, "This fixes #8.", small, nil, []string{"The text closes another issue"}},
		"the same number elsewhere":      {good, "Closes: acme/api#7", small, nil, []string{"The text closes another issue"}},
		"by its address":                 {good, "resolved https://github.com/acme/api/issues/7", small, nil, []string{"The text closes another issue"}},
		"in the title":                   {"fix: #8 is slow", text, small, nil, []string{"The text closes another issue"}},
		"by the short name":              {good, "Closes GH-8", small, nil, []string{"The text closes another issue"}},
		"its own short name":             {good, "closes gh-7", small, nil, nil},
		"no space after the colon":       {good, "Closes:#8", small, nil, []string{"The text closes another issue"}},
		"no space at all":                {good, "Fixes#8", small, nil, []string{"The text closes another issue"}},
		"another kind of space":          {good, "Fixes\u00a0#8 and fixes\u2003#9", small, nil, []string{"The text closes another issue", "The text closes another issue"}},
		"in bold":                        {good, "**Closes** #8", small, nil, []string{"The text closes another issue"}},
		"a path that begins like one":    {good, "See fixtures/web#8, prefixes #8 and closes nothing in GH-8.", small, nil, nil},
		"only named":                     {good, "See #8. The prefix #9 and fixed 8 tests.", small, nil, nil},
	} {
		d := store.Delivery{Base: "main", PullTitle: tc.title, PullBody: tc.body, Approval: store.Approval{Repo: "acme/web", Issue: 7}}
		var got []string
		for _, f := range Change(d, tc.diff, tc.asked).Findings {
			got = append(got, f.Title)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
	if got := Change(store.Delivery{}, large, nil).Findings[0].Detail; !strings.Contains(got, "2001 lines in 2 files, most of them in: a.js (2000), b.go (1)") {
		t.Errorf("the coder does not see what is large: %s", got)
	}
}
