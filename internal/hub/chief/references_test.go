package chief

import (
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/wire"
)

// An answer has no reference but those that the run was given, whatever the model writes.
func TestWrite(t *testing.T) {
	all := Refs{All: []string{"proposal/P", "delivery/A", "delivery/B", "pull/acme/web/7"}, NeedsYou: []string{"proposal/P", "delivery/A"}}
	for _, tc := range []struct{ name, in, want string }{
		{"given ones", "Merge [[delivery/A]] first.\n- [[pull/acme/web/7]]", "Merge [[delivery/A]] first.\n- [[pull/acme/web/7]]"},
		{"a made-up one", "See [[delivery/C]], [[pull/acme/web/8]] and [[issue/web/83]].", "See delivery/C (not in the records), pull/acme/web/8 (not in the records) and issue/web/83 (not in the records)."},
		{"with blanks", "[[ delivery/A ]] [[ delivery/C ]]", "[[delivery/A]] delivery/C (not in the records)"},
		{"hidden characters", "[[delivery/A\u200b]]", "delivery/A\u200b (not in the records)"},
		{"what needs the owner", "Two things.\n[[needs-you]]\nThat is all.", "Two things.\n[[proposal/P]]\n[[delivery/A]]\nThat is all."},
		{"the same as a point", "  - [[ needs-you ]] ", "[[proposal/P]]\n[[delivery/A]]"},
		{"the same in a sentence", "Look at [[needs-you]].", "Look at [[proposal/P]], [[delivery/A]]."},
		{"the same twice", "[[needs-you]]\n[[needs-you]]", "[[proposal/P]]\n[[delivery/A]]\nwhat needs you"},
		{"other brackets", "if [[ -f x ]]; a[[1]], [[", "if [[ -f x ]]; a[[1]], [["},
	} {
		if got := all.Write(tc.in, true); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
	if got := (Refs{}).Write("[[needs-you]]\n[[delivery/A]]", true); got != "Nothing needs you.\ndelivery/A (not in the records)" {
		t.Errorf("without any: %q", got)
	}
}

// While an answer is written, the owner sees no half of a reference.
func TestWriteWhatHasBegun(t *testing.T) {
	r := Refs{All: []string{"delivery/A"}}
	const answer = "First:\n- [[delivery/A]]"
	for n := len("First:\n"); n < len(answer); n++ {
		if got := r.Write(answer[:n], false); got != "First:\n" && got != "First:\n-" && got != "First:\n- " {
			t.Errorf("%q: %q", answer[:n], got)
		}
	}
	if got := r.Write(answer, false); got != answer {
		t.Errorf("%q", got)
	}
}

// What the brief has can be named, in the order of the page, and nothing else can.
func TestTheBriefHasTheReferences(t *testing.T) {
	raw, err := os.ReadFile("testdata/home.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name string
		Home json.RawMessage
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		var home api.Home
		if err := wire.API.Decode(tc.Home, &home); err != nil {
			t.Fatalf("%s: %v", tc.Name, err)
		}
		got := recordsOf(t, home, "q")
		_, refs, err := Prompt(home, nil, "q")
		if err != nil {
			t.Fatal(err)
		}
		var all []string
		for _, c := range got.ProjectChanges {
			if c.Ref != "proposal/"+string(c.Record.ID) {
				t.Errorf("%s: %s", tc.Name, c.Ref)
			}
			all = append(all, c.Ref)
		}
		waiting := len(all) + len(got.NeedsYou)
		for _, d := range slices.Concat(got.NeedsYou, got.Moving, got.Recent) {
			if d.Ref != "delivery/"+string(d.Record.ID) {
				t.Errorf("%s: %s", tc.Name, d.Ref)
			}
			all = append(all, d.Ref)
		}
		for _, p := range got.OtherPulls {
			all = append(all, p.Ref)
		}
		if !slices.Equal(refs.All, all) || !slices.Equal(refs.NeedsYou, all[:waiting]) {
			t.Errorf("%s: %+v, want %q", tc.Name, refs, all)
		}
	}
}

// The page has no card for a pull request (answerParts in web/src/words.ts), so an answer with nothing
// but its reference would leave out the title. The rules must say so.
func TestTheRulesOnPullRequests(t *testing.T) {
	for _, want := range []string{"A pull request has no card", "For a pull request, write its title"} {
		if !strings.Contains(Rules(true), want) || !strings.Contains(Rules(false), want) {
			t.Errorf("the rules do not say %q", want)
		}
	}
}

// An older answer has names and no reference, so the chief cannot take one from there.
func TestNames(t *testing.T) {
	deliveries := []api.DeliverySummary{{ID: "A", Repo: "acme/web", Issue: 12, Title: `Fix "it"`}}
	changes := []api.ProjectProposal{{ID: "P", Project: "web"}, {ID: "Q", Project: "web"}}
	text := "[[delivery/A]]\n[[delivery/B]], [[proposal/Q]], [[proposal/R]], [[pull/acme/web/7]]"
	want := "acme/web#12 \"Fix \\\"it\\\"\"\na delivery, the change of web with the id Q, a change of a project that does not wait any more, with the id R, pull request acme/web#7"
	if got := Names(text, deliveries, changes); got != want {
		t.Errorf("%q, want %q", got, want)
	}
	if got := Deliveries(text); !reflect.DeepEqual(got, []string{"A", "B"}) {
		t.Errorf("%q", got)
	}
}
