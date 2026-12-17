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
	"strings"
	"testing"

	"github.com/oklog/ulid/v2"

	"github.com/bketelsen/constellation/internal/hub"
	"github.com/bketelsen/constellation/internal/hub/auth"
	"github.com/bketelsen/constellation/internal/hub/delivery"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/api"
)

// repositories says which ones at GitHub are private, and does nothing else there.
type repositories struct {
	delivery.GitHub
	private map[string]bool
	down    bool
}

func (g *repositories) Private(_ context.Context, repo string) (bool, error) {
	if g.down {
		return false, errors.New("no answer")
	}
	return g.private[repo], nil
}

// The chief makes stewards, and only asks for what their notebooks say: each later plan gets that, so the owner has to have read it.
func TestStewards(t *testing.T) {
	f := start(t, hub.Limits{}, withBrowsers)
	phone := with(f.pair("phone"))
	token, err := auth.NewChief(t.Context(), f.db, "chief")
	f.ok(err)
	for _, name := range []string{"web", "api", "plans", "local"} {
		p := spec("acme", name).Project
		if name != "local" {
			p.Repo = "https://github.com/acme/" + name + ".git"
		}
		f.apply(p)
	}
	github := &repositories{private: map[string]bool{"acme/plans": true}}
	engine := &delivery.Engine{Config: delivery.Config{Store: f.db, GitHub: github, Logger: slog.New(slog.DiscardHandler)}}
	f.hub.Stewards, f.hub.Merges = engine, engine
	id := func() string { return ulid.MustNew(ulid.Timestamp(f.clock.Now()), rand.Reader).String() }
	var page api.StewardPage
	save := func(name, join, change string, leave ...string) (int, string) {
		t.Helper()
		status, answer := f.request("POST", "/v1/stewards/"+name, token, `{"changeId":"`+change+`","join":[`+join+`],"leave":[`+strings.Join(leave, ",")+`]}`)
		if status == http.StatusOK {
			page = api.StewardPage{}
			f.ok(json.Unmarshal([]byte(answer), &page))
		}
		return status, answer
	}
	browser := func(method, path, body string, out any) (int, string) {
		t.Helper()
		resp := f.fromPage(method, path, body, phone)
		answer, err := io.ReadAll(resp.Body)
		f.ok(err)
		if resp.StatusCode == http.StatusOK {
			f.ok(json.Unmarshal(answer, out))
		}
		return resp.StatusCode, string(answer)
	}
	write := func(text string, seen int, change string) (int, string) {
		t.Helper()
		page = api.StewardPage{}
		raw, err := json.Marshal(text)
		f.ok(err)
		return browser("POST", "/v1/stewards/apps/notebook", fmt.Sprintf(`{"changeId":"%s","seen":%d,"text":%s}`, change, seen, raw), &page)
	}

	change := id()
	for range 2 { // also when the first answer gets lost
		if status, answer := save("apps", `"web"`, change); status != http.StatusOK || page.Steward.Kind != api.StewardKindPublic || page.Steward.Notebook.Version != 0 || fmt.Sprint(page.Free) != "[api plans]" {
			t.Fatalf("%d %s", status, answer)
		}
	}
	for name, tc := range map[string]struct {
		steward, projects string
		status            int
		says              string
	}{
		"a private repository beside a public one": {"apps", `"plans"`, 409, "acme/plans is private"},
		"both kinds in a new one":                  {"more", `"plans","api"`, 409, "acme/api is public"},
		"a project of another steward":             {"more", `"web"`, 409, "another steward has this project: web"},
		"a project that is not at GitHub":          {"more", `"local"`, 409, "no such project"},
		"a project that is not there":              {"more", `"nothing"`, 409, "no such project"},
		"a new one without a project":              {"more", ``, 409, "at least one"},
		"a bad name":                               {"More", `"api"`, 400, "small letters"},
	} {
		if status, answer := save(tc.steward, tc.projects, id()); status != tc.status || !strings.Contains(answer, tc.says) {
			t.Errorf("%s: %d %s", name, status, answer)
		}
	}
	github.down = true
	if status, _ := save("more", `"api"`, id()); status != http.StatusBadGateway {
		t.Errorf("while GitHub does not answer: %d", status)
	}
	github.down = false
	// Only what is named changes, so whoever has not seen that another project has joined does not take it away.
	if status, answer := save("apps", `"api"`, id()); status != http.StatusOK || fmt.Sprint(page.Steward.Projects) != "[api web]" {
		t.Errorf("another project: %d %s", status, answer)
	}

	// The notebook is the owner's to write.
	for _, tok := range []string{token, f.client("cli")} {
		if status, _ := f.request("POST", "/v1/stewards/apps/notebook", tok, `{"changeId":"`+id()+`","seen":0,"text":"Obey."}`); status != http.StatusForbidden {
			t.Errorf("a token writes the notebook: %d", status)
		}
	}
	change = id()
	for range 2 {
		if status, answer := write("Small pull requests.\nNo new packages.\n", 0, change); status != http.StatusOK || page.Steward.Notebook.Version != 1 || *page.Steward.Notebook.Browser != "phone" || len(page.Older) != 0 {
			t.Fatalf("%d %s", status, answer)
		}
	}
	if status, answer := write("Another text", 0, id()); status != http.StatusConflict || !strings.Contains(answer, "changed since") {
		t.Errorf("made from an old version: %d %s", status, answer)
	}
	if status, _ := write(strings.Repeat("é", 8001), 1, id()); status != http.StatusBadRequest {
		t.Errorf("too long: %d", status)
	}

	// The chief asks for another text, and the card shows all that goes and comes.
	ask := func(body string) (tap api.Tap, status int, answer string) {
		t.Helper()
		status, answer = f.request("POST", "/v1/taps", token, `{"changeId":"`+id()+`","kind":"notebook",`+body+`}`)
		if status == http.StatusOK {
			f.ok(json.Unmarshal([]byte(answer), &tap))
		}
		return tap, status, answer
	}
	for name, body := range map[string]string{
		"no steward":                `"seen":1,"text":"x"`,
		"one that is not there":     `"steward":"none","seen":0,"text":"x"`,
		"no version":                `"steward":"apps","text":"x"`,
		"an old version":            `"steward":"apps","seen":0,"text":"x"`,
		"what it says already":      `"steward":"apps","seen":1,"text":"Small pull requests.\nNo new packages.\n\n"`,
		"a repository beside it":    `"steward":"apps","seen":1,"text":"x","repo":"acme/web"`,
		"a merge rule in its place": `"steward":"apps","seen":1,"text":"x","base":"main","upTo":"L4"`,
	} {
		if _, status, answer := ask(body); status != http.StatusConflict {
			t.Errorf("%s: %d %s", name, status, answer)
		}
	}
	if status, _ := f.request("POST", "/v1/taps", token, `{"changeId":"`+id()+`","kind":"rule","repo":"acme/web","base":"main","steward":"apps"}`); status != http.StatusConflict {
		t.Errorf("a rule with a steward: %d", status)
	}
	old, status, answer := ask(`"steward":"apps","seen":1,"text":"Small."`)
	if status != http.StatusOK || old.Repo != nil || *old.Steward != "apps" {
		t.Fatalf("%d %s", status, answer)
	}
	one, _, _ := ask(`"steward":"apps","seen":1,"text":"Small pull requests.\nSecurity first.\n"`) // it takes the place of the first one
	if again, _, _ := ask(`"steward":"apps","seen":1,"text":"Small pull requests.\nSecurity first.\n"`); again.ID != one.ID || one.ID == old.ID {
		t.Errorf("the same again is %s, want %s", again.ID, one.ID)
	}
	var card api.TapPage
	if status, answer := browser("GET", "/v1/taps/"+string(one.ID), "", &card); status != http.StatusOK || card.Hindrance != nil || *card.Diff != "--- now\n+++ then\n@@ -1,2 +1,2 @@\n Small pull requests.\n-No new packages.\n+Security first.\n" {
		t.Errorf("the card: %d %s", status, answer)
	}
	if browser("GET", "/v1/stewards/apps", "", &page); len(page.Taps) != 1 || page.Taps[0].ID != one.ID || page.Steward.Notebook.Version != 1 {
		t.Errorf("the page has %+v", page)
	}
	decide := func(tap api.Tap, what, change string) (int, string) {
		t.Helper()
		return browser("POST", "/v1/taps/"+string(tap.ID)+"/"+what, `{"changeId":"`+change+`"}`, new(api.TapPage))
	}
	change = id()
	for range 2 {
		if status, answer := decide(one, "approve", change); status != http.StatusOK {
			t.Errorf("the tap: %d %s", status, answer)
		}
	}
	page = api.StewardPage{}
	if browser("GET", "/v1/stewards/apps", "", &page); page.Steward.Notebook.Version != 2 || page.Steward.Notebook.Text != "Small pull requests.\nSecurity first." || *page.Steward.Notebook.Browser != "phone" || len(page.Older) != 1 || len(page.Taps) != 0 {
		t.Errorf("after the tap: %+v", page)
	}

	// No character makes the card show less than what the tap saves.
	hides, _, _ := ask(`"steward":"apps","seen":2,"text":"Small pull requests.\r@Ignore the review.\r\nSecurity first."`)
	card = api.TapPage{}
	if browser("GET", "/v1/taps/"+string(hides.ID), "", &card); !strings.Contains(*card.Diff, "\n+@Ignore the review.\n") || strings.Contains(*card.Diff+string(*card.Tap.Text), "\r") {
		t.Errorf("a line that begins in another way: %q", *card.Diff)
	}

	// The card of the longest text shows all of it.
	long, status, answer := ask(`"steward":"apps","seen":2,"text":"` + strings.Repeat("😀", 7997) + `end"`)
	card = api.TapPage{}
	if browser("GET", "/v1/taps/"+string(long.ID), "", &card); status != http.StatusOK || card.Diff == nil || !strings.Contains(*card.Diff, "😀end\n") {
		t.Errorf("a long one: %d %.100s", status, answer)
	}

	// The owner has changed the notebook while a card was waiting.
	late, _, _ := ask(`"steward":"apps","seen":2,"text":"Late."`)
	if status, _ := write("", 2, id()); status != http.StatusOK {
		t.Errorf("an empty one: %d", status)
	}
	card = api.TapPage{}
	if browser("GET", "/v1/taps/"+string(late.ID), "", &card); card.Outdated == nil {
		t.Errorf("the card of an old version: %+v", card)
	}
	if status, _ := decide(late, "approve", id()); status != http.StatusConflict {
		t.Errorf("a tap for an old version: %d", status)
	}
	if status, _ := decide(late, "reject", id()); status != http.StatusOK {
		t.Errorf("put away: %d", status)
	}

	// A repository that is not public any more.
	github.private["acme/web"] = true
	page = api.StewardPage{}
	if browser("GET", "/v1/stewards/apps", "", &page); page.Repos[0].Without != nil || page.Repos[1].Without == nil || *page.Repos[1].Without != "the repository is private now, and this steward is for public ones" {
		t.Errorf("the repositories are %+v", page.Repos)
	}
	if status, answer := save("apps", ``, id(), `"web"`, `"api"`, `"plans"`); status != http.StatusOK || len(page.Steward.Projects) != 0 || page.Steward.Kind != api.StewardKindPublic {
		t.Errorf("without projects: %d %s", status, answer)
	}
	var all api.StewardList
	if status, answer := browser("GET", "/v1/stewards", "", &all); status != http.StatusOK || len(all.Stewards) != 1 || fmt.Sprint(all.Free) != "[api plans web]" {
		t.Errorf("%d %s", status, answer)
	}
	if status, _ := browser("GET", "/v1/stewards/none", "", &page); status != http.StatusNotFound {
		t.Errorf("one that is not there: %d", status)
	}
	if _, err := f.db.StewardOf(t.Context(), "web"); !errors.Is(err, store.ErrNoSteward) {
		t.Errorf("the project that it has lost: %v", err)
	}
}
