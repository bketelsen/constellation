package hub_test

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/bketelsen/constellation/internal/hub"
	"github.com/bketelsen/constellation/internal/hub/auth"
	"github.com/bketelsen/constellation/internal/hub/delivery"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
)

// tapped has real merge rules, and plays the pull requests at GitHub.
type tapped struct {
	*delivery.Engine
	pull    delivery.Candidate
	merged  []string
	merging error
	during  func() // called while GitHub merges
}

func (m *tapped) Look(context.Context, string, int) (delivery.Candidate, error) { return m.pull, nil }
func (m *tapped) MergeTapped(_ context.Context, repo string, number int, base, commit, title string) error {
	m.merged = append(m.merged, fmt.Sprintf("%s %d %s %s %s", repo, number, base, commit[:3], title))
	if m.during != nil {
		m.during()
	}
	return m.merging
}

func TestTaps(t *testing.T) {
	f := start(t, hub.Limits{}, withBrowsers)
	phone := with(f.pair("phone"))
	token, err := auth.NewChief(t.Context(), f.db, "chief")
	f.ok(err)
	d := f.admit("Title", "why") // in the project web, with pull request 9
	m := &tapped{Engine: &delivery.Engine{Config: delivery.Config{Store: f.db, Logger: slog.New(slog.DiscardHandler)}},
		pull: delivery.Candidate{Title: "fix: x", By: "ann", State: delivery.PullOpen, Base: "main", Head: strings.Repeat("a", 40), Files: 2, Additions: 5, Removed: 1, Checks: delivery.ChecksPassed, Level: "L3"}}
	f.hub.Merges = m
	id := func() string { return ulid.MustNew(ulid.Timestamp(f.clock.Now()), rand.Reader).String() }
	ask := func(body string) (api.Tap, int, string) {
		t.Helper()
		status, answer := f.request("POST", "/v1/taps", token, `{"changeId":"`+id()+`",`+body+`}`)
		var tap api.Tap
		if status == http.StatusOK {
			f.ok(json.Unmarshal([]byte(answer), &tap))
		}
		return tap, status, answer
	}
	shown := "L3" // the level on the card
	decide := func(tap api.Tap, what, changeID string) (int, string) {
		t.Helper()
		resp := f.fromPage("POST", "/v1/taps/"+string(tap.ID)+"/"+what, `{"changeId":"`+changeID+`","level":"`+shown+`"}`, phone)
		body, err := io.ReadAll(resp.Body)
		f.ok(err)
		return resp.StatusCode, string(body)
	}
	card := func(tap api.Tap) (page api.TapPage) {
		t.Helper()
		f.ok(json.NewDecoder(f.fromPage("GET", "/v1/taps/"+string(tap.ID), "", phone).Body).Decode(&page))
		return page
	}
	home := func() []api.Tap {
		t.Helper()
		var h api.Home
		f.ok(json.NewDecoder(f.fromPage("GET", "/v1/home", "", phone).Body).Decode(&h))
		return h.Taps
	}

	const merge12 = `"kind":"merge","repo":"Acme/Web","pull":12`
	one, status, answer := ask(merge12)
	if status != http.StatusOK || one.State != api.TapStateOpen || *one.Repo != "acme/web" || *one.Title != "fix: x" || *one.Head != m.pull.Head || one.Author != "chief" {
		t.Fatalf("%d %s", status, answer)
	}
	if page := card(one); page.Hindrance != nil || page.Pull == nil || page.Pull.Level != "L3" || page.Pull.Files != 2 || *page.Pull.Checks != api.TapPullChecksPassed {
		t.Errorf("the card is %+v", page)
	}
	if all := home(); len(all) != 1 || all[0].ID != one.ID {
		t.Errorf("the home page has %+v", all)
	}

	// Whatever the chief sends, nothing happens.
	client := f.client("cli")
	for _, what := range []string{"approve", "reject"} {
		for _, tok := range []string{token, client} {
			if status, _ := f.request("POST", "/v1/taps/"+string(one.ID)+"/"+what, tok, `{"changeId":"`+id()+`"}`); status != http.StatusForbidden {
				t.Errorf("%s with a token: %d", what, status)
			}
		}
	}
	for name, body := range map[string]string{
		"a merge without a pull request": `"kind":"merge","repo":"acme/web"`,
		"a merge of a commit":            merge12 + `,"head":"` + strings.Repeat("b", 40) + `"`,
		"a merge with a rule":            merge12 + `,"upTo":"L3"`,
		"another repository":             `"kind":"merge","repo":"acme/other","pull":12`,
		"a rule without a branch":        `"kind":"rule","repo":"acme/web","upTo":"L3"`,
		"a rule for a branch of none":    `"kind":"rule","repo":"acme/web","base":"next","upTo":"L3"`,
		"a rule for risky changes":       `"kind":"rule","repo":"acme/web","base":"main","upTo":"L2"`,
		"the rule that holds":            `"kind":"rule","repo":"acme/web","base":"main"`,
	} {
		if _, status, answer := ask(body); status != http.StatusConflict && status != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, status, answer)
		}
	}
	if status, _ := f.request("POST", "/v1/taps", client, `{"changeId":"`+id()+`",`+merge12+`}`); status != http.StatusForbidden {
		t.Errorf("a client asks: %d", status)
	}
	if len(m.merged) != 0 {
		t.Fatalf("merged %v", m.merged)
	}

	// The same again is the same one, and another commit makes another one.
	if again, _, _ := ask(merge12); again.ID != one.ID {
		t.Errorf("asked twice: %s and %s", one.ID, again.ID)
	}
	m.pull.Head = strings.Repeat("b", 40)
	if page := card(one); page.Outdated == nil || page.Hindrance == nil {
		t.Errorf("with another commit: %+v", page)
	}
	two, _, _ := ask(merge12)
	if two.ID == one.ID || *two.Head != m.pull.Head || len(home()) != 1 {
		t.Errorf("for another commit: %+v, home has %d", two, len(home()))
	}
	if status, _ := decide(one, "approve", id()); status != http.StatusConflict || len(m.merged) != 0 {
		t.Errorf("the old one: %d, merged %v", status, m.merged)
	}

	// While the card was on the screen, somebody has given it a stricter level.
	m.pull.Level = "L1"
	if status, answer := decide(two, "approve", id()); status != http.StatusConflict || !strings.Contains(answer, "its level is L1 now") || len(m.merged) != 0 {
		t.Errorf("with a stricter level: %d %s", status, answer)
	}
	m.pull.Level = "L4"               // this is no harm
	m.pull.Title = "fix: x [skip ci]" // the owner has not read this one
	// The request of the chief whose answer got lost gives the same card, also when the pull request is not open any more.
	lost := `{"changeId":"` + id() + `",` + merge12 + `}`
	_, first := f.request("POST", "/v1/taps", token, lost)
	m.pull.State, m.pull.Hindrance = delivery.PullClosed, "it is closed"
	if status, again := f.request("POST", "/v1/taps", token, lost); status != http.StatusOK || again != first {
		t.Errorf("asked again after a lost answer: %d %s, want %s", status, again, first)
	}
	m.pull.State, m.pull.Hindrance = delivery.PullOpen, ""

	// The answer of GitHub gets lost, and the page asks again with the same id.
	change := id()
	m.merging = errors.New("the connection broke")
	if status, _ := decide(two, "approve", change); status != http.StatusInternalServerError {
		t.Errorf("a lost answer: %d", status)
	}
	m.merging = &delivery.Hindrance{Why: "a check has failed"}
	if status, answer := decide(two, "approve", id()); status != http.StatusConflict || !strings.Contains(answer, "a check has failed") || len(home()) != 1 {
		t.Errorf("a hindrance: %d %s", status, answer)
	}
	m.merging = nil
	if status, answer := decide(two, "approve", change); status != http.StatusOK || !strings.Contains(answer, `"state":"done"`) || !strings.Contains(answer, `"decidedBy":"phone"`) {
		t.Errorf("the tap: %d %s", status, answer)
	}
	tries := len(m.merged)
	if status, _ := decide(two, "approve", change); status != http.StatusOK || len(m.merged) != tries {
		t.Errorf("the same tap again: %d", status)
	}
	if status, _ := decide(two, "reject", id()); status != http.StatusConflict {
		t.Errorf("a second decision: %d", status)
	}
	if want := "acme/web 12 main bbb fix: x"; !slices.Equal(m.merged, []string{want, want, want}) || len(home()) != 0 {
		t.Errorf("merged %v", m.merged)
	}

	// While agents work on a pull request, the tap would merge what nobody has reviewed.
	three, _, _ := ask(`"kind":"merge","repo":"acme/web","pull":9`)
	if page := card(three); page.Hindrance == nil || !strings.Contains(*page.Hindrance, "its delivery is not ready: it is needs owner") || page.Outdated != nil {
		t.Errorf("of a delivery that is not ready: %+v", page)
	}
	if status, _ := decide(three, "approve", id()); status != http.StatusConflict || len(m.merged) != tries {
		t.Errorf("of a delivery that is not ready: %d", status)
	}
	d.State = events.DeliveryStateStateReady
	_, err = f.db.SaveDelivery(t.Context(), store.DeliveryChange{Delivery: d})
	f.ok(err)
	if page := card(three); page.Hindrance != nil {
		t.Errorf("of one that is ready: %s", *page.Hindrance)
	}
	if status, _ := decide(three, "reject", id()); status != http.StatusOK || len(m.merged) != tries {
		t.Errorf("no: %d, merged %v", status, m.merged)
	}

	// A rule.
	rule := func() string {
		r, err := f.db.MergeRule(t.Context(), "acme/web", "main")
		f.ok(err)
		if r == nil {
			return ""
		}
		return r.UpTo + " by " + r.Browser
	}
	four, status, answer := ask(`"kind":"rule","repo":"acme/web","base":"main","upTo":"L4"`)
	if status != http.StatusOK || rule() != "" {
		t.Fatalf("%d %s, and the rule is %q", status, answer, rule())
	}
	change = id()
	for range 2 { // also when the first answer gets lost
		if status, answer := decide(four, "approve", change); status != http.StatusOK || rule() != "L4 by phone" {
			t.Errorf("%d %s, and the rule is %q", status, answer, rule())
		}
	}
	five, _, _ := ask(`"kind":"rule","repo":"acme/web","base":"main","upTo":"L3"`)
	if page := card(five); page.Now == nil || *page.Now != "L4" || page.Hindrance != nil {
		t.Errorf("the card is %+v", page)
	}
	f.ok(m.SetMergeRule(t.Context(), "acme/web", "main", "", delivery.NotSeen, "laptop", id()))
	if page := card(five); page.Outdated == nil {
		t.Errorf("after another change: %+v", page)
	}
	if status, _ := decide(five, "approve", id()); status != http.StatusConflict || rule() != "" {
		t.Errorf("after another change: %d, and the rule is %q", status, rule())
	}

	// What the chief reads, and for how long.
	list := func() (out []string) {
		t.Helper()
		status, answer := f.request("GET", "/v1/taps", token, "")
		var all api.TapList
		if status != http.StatusOK || json.Unmarshal([]byte(answer), &all) != nil {
			t.Fatalf("%d %s", status, answer)
		}
		for _, t := range all.Taps {
			out = append(out, string(t.Kind)+" "+string(t.State))
		}
		return out
	}
	if got := list(); !slices.Equal(got, []string{"merge done", "merge rejected", "rule done", "rule open"}) {
		t.Errorf("the list is %q", got)
	}
	f.clock.Advance(25 * time.Hour)
	if got := list(); !slices.Equal(got, []string{"rule open"}) {
		t.Errorf("a day later the list is %q", got)
	}

	// Too many of them are refused.
	for n := 100; n < 119; n++ {
		if _, status, answer := ask(fmt.Sprintf(`"kind":"merge","repo":"acme/web","pull":%d`, n)); status != http.StatusOK {
			t.Fatalf("%d: %d %s", n, status, answer)
		}
	}
	if _, status, _ := ask(`"kind":"merge","repo":"acme/web","pull":200`); status != http.StatusConflict {
		t.Errorf("one more: %d", status)
	}
	if _, status, _ := ask(`"kind":"merge","repo":"acme/web","pull":100`); status != http.StatusOK {
		t.Errorf("one that waits already: %d", status)
	}
}

// Neither a new request of the chief nor another browser comes between a merge and its record.
func TestATapIsDoneInOnePiece(t *testing.T) {
	f := start(t, hub.Limits{}, withBrowsers)
	phone, laptop := with(f.pair("phone")), with(f.pair("laptop"))
	token, err := auth.NewChief(t.Context(), f.db, "chief")
	f.ok(err)
	f.admit("Title", "why")
	m := &tapped{Engine: &delivery.Engine{Config: delivery.Config{Store: f.db, Logger: slog.New(slog.DiscardHandler)}},
		pull: delivery.Candidate{Title: "fix: x", By: "ann", State: delivery.PullOpen, Base: "main", Head: strings.Repeat("a", 40), Level: "L3"}}
	f.hub.Merges = m
	id := func() string { return ulid.MustNew(ulid.Timestamp(f.clock.Now()), rand.Reader).String() }
	ask := func() (int, string) {
		return f.request("POST", "/v1/taps", token, `{"changeId":"`+id()+`","kind":"merge","repo":"acme/web","pull":12}`)
	}
	_, answer := ask()
	var tap api.Tap
	f.ok(json.Unmarshal([]byte(answer), &tap))
	asked, rejected := make(chan int, 1), make(chan int, 1)
	m.during = func() {
		m.pull.Head = strings.Repeat("b", 40) // somebody pushes
		go func() { status, _ := ask(); asked <- status }()
		go func() {
			rejected <- f.fromPage("POST", "/v1/taps/"+string(tap.ID)+"/reject", `{"changeId":"`+id()+`"}`, laptop).StatusCode
		}()
		for range 20 { // both have all the time they need to come in between
			f.request("GET", "/v1/taps", token, "")
		}
		if len(asked)+len(rejected) > 0 {
			t.Error("something came in between")
		}
	}
	resp := f.fromPage("POST", "/v1/taps/"+string(tap.ID)+"/approve", `{"changeId":"`+id()+`","level":"L3"}`, phone)
	if resp.StatusCode != http.StatusOK {
		t.Errorf("the tap: %d", resp.StatusCode)
	}
	if got := <-rejected; got != http.StatusConflict {
		t.Errorf("no after yes: %d", got)
	}
	if got := <-asked; got != http.StatusOK {
		t.Errorf("the next request: %d", got)
	}
	if got, err := f.db.Tap(t.Context(), string(tap.ID)); err != nil || got.Outcome != "done" || got.By != "phone" {
		t.Errorf("the record is %+v, %v", got, err)
	}
}
