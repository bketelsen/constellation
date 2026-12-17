package hub_test

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/oklog/ulid/v2"

	"github.com/bketelsen/constellation/internal/hub"
	"github.com/bketelsen/constellation/internal/hub/auth"
	"github.com/bketelsen/constellation/internal/hub/delivery"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/runner"
)

// looking asks the store at once, without an engine.
type looking struct{ db *store.Store }

func (l looking) Ask(ctx context.Context, steward, by, changeID string) error {
	return l.db.AskLooks(ctx, steward, by, store.Change{ID: changeID, Request: "look " + steward})
}

// The owner and the chief ask for a look and decide on its ideas. A line for the notebook takes the owner.
func TestIdeas(t *testing.T) {
	var asked []string
	github := &desk{}
	f := start(t, hub.Limits{}, withBrowsers, func(cfg *hub.Config) {
		cfg.Issues = github
		cfg.GitAccess = func(_ context.Context, repo string, push bool) (runner.GitAccess, error) {
			asked = append(asked, fmt.Sprint(repo, " ", push))
			return runner.GitAccess{Url: "https://github.com/" + repo + ".git", Token: "t", AuthorName: "a", AuthorEmail: "a@b"}, nil
		}
	})
	phone := with(f.pair("phone"))
	token, err := auth.NewChief(t.Context(), f.db, "chief")
	f.ok(err)
	p := spec("acme", "web").Project
	p.Repo = "https://github.com/acme/web.git"
	f.apply(p)
	f.ok(f.db.SaveSteward(t.Context(), "apps", false, []string{"web"}, nil, "chief", store.Change{}))
	engine := &delivery.Engine{Config: delivery.Config{Store: f.db, GitHub: &repositories{}, Logger: slog.New(slog.DiscardHandler)}}
	f.hub.Stewards, f.hub.Looks, f.hub.Deliveries = engine, looking{f.db}, engine
	id := func() string { return ulid.MustNew(ulid.Timestamp(f.clock.Now()), rand.Reader).String() }
	browser := func(method, path, body string, out any) int {
		t.Helper()
		resp := f.fromPage(method, path, body, phone)
		raw, err := io.ReadAll(resp.Body)
		f.ok(err)
		if resp.StatusCode == http.StatusOK && out != nil {
			f.ok(json.Unmarshal(raw, out))
		}
		return resp.StatusCode
	}

	var page api.StewardPage
	change := id()
	for range 2 {
		if status, answer := f.request("POST", "/v1/stewards/apps/look", token, `{"changeId":"`+change+`"}`); status != http.StatusOK || json.Unmarshal([]byte(answer), &page) != nil || len(page.Looks) != 1 {
			t.Fatalf("%d %s", status, answer)
		}
	}
	if status := browser("POST", "/v1/stewards/apps/look", `{"changeId":"`+id()+`"}`, nil); status != http.StatusConflict {
		t.Errorf("a second look at the same time: %d", status)
	}
	if status, answer := f.request("POST", "/v1/stewards/apps/look", token, `{"changeId":"`+id()+`","stop":true}`); status != http.StatusOK || json.Unmarshal([]byte(answer), &page) != nil || page.Looks[0].State != api.LookStateDropped {
		t.Errorf("stopped: %d %s", status, answer)
	}
	if status, answer := f.request("POST", "/v1/stewards/apps/look", token, `{"changeId":"`+id()+`"}`); status != http.StatusOK || json.Unmarshal([]byte(answer), &page) != nil {
		t.Errorf("again: %d %s", status, answer)
	}
	look := string(page.Looks[0].ID)
	if page.Looks[0].State != api.LookStateWaiting || page.Looks[0].By != "chief" {
		t.Errorf("the look is %+v", page.Looks[0])
	}

	// Its runner can read the repository, and not write there.
	m := f.connected("box", 1)
	f.ok(f.db.BeginLook(t.Context(), look, 0, "acme/web", nil, store.DeliveryTask{Task: newTask(spec("acme", "web")), Step: runner.Step{Base: "main", Branch: "b"}}))
	f.hub.Wake()
	browser("GET", "/v1/stewards/apps", "", &page)
	lease := m.accept(string(page.Looks[0].Tasks[0].ID)).LeaseID
	if status, _ := f.access(m.token, lease, true); status != http.StatusForbidden || len(asked) != 0 {
		t.Errorf("a look pushes: %d %v", status, asked)
	}
	if status, _ := f.access(m.token, lease, false); status != http.StatusOK || fmt.Sprint(asked) != "[acme/web false]" {
		t.Errorf("a look reads: %d %v", status, asked)
	}
	// hub task cancel ends it too, because no delivery would start it again.
	if status, answer := f.request("POST", "/v1/tasks/"+string(page.Looks[0].Tasks[0].ID)+"/cancel", f.client("shell"), ""); status != http.StatusOK {
		t.Errorf("cancelled: %d %s", status, answer)
	}
	if got, err := m.read(); err != nil {
		t.Errorf("its runner hears of it: %v", err)
	} else if _, ok := got.(*runner.TaskCancel); !ok {
		t.Errorf("its runner gets %T", got)
	}
	m.end(lease, runner.TaskDoneStatusCancelled, "")
	ideas := []store.Idea{
		{Title: "a", Body: "Do a.", Why: "x", Benefit: "low", Size: "S", Evidence: []runner.Evidence{{Note: "n", Path: new("a b/#c.go"), Line: new(2)}, {Note: "m", Number: new(5)}, {Note: "o"}}},
		{Title: "b", Body: "Do b.", Why: "x", Benefit: "high", Size: "L", Weakness: true},
	}
	f.ok(f.db.EndLook(t.Context(), look, 1, store.LookEnd{State: api.LookStateDone, Head: "abc", Ideas: ideas, Lines: []string{"Small.", "Other."}}))

	var list api.IdeaList
	if status := browser("GET", "/v1/ideas", "", &list); status != http.StatusOK || len(list.Open) != 2 || list.Open[0].Title != "b" || !*list.Open[0].Weakness || list.Open[1].Weakness != nil {
		t.Fatalf("%d %+v", status, list)
	}
	one := "/v1/ideas/" + string(list.Open[1].ID)
	var shown api.IdeaPage
	if status := browser("GET", one, "", &shown); status != http.StatusOK || *shown.Text != "Do a." || shown.Stops != nil || shown.Task == nil {
		t.Errorf("%d %+v", status, shown)
	}
	var links []string
	for _, v := range shown.Evidence {
		for _, s := range []*string{v.Place, v.Url} {
			if s != nil {
				links = append(links, *s)
			}
		}
	}
	if want := []string{"a b/#c.go:2", "https://github.com/acme/web/blob/abc/a%20b/%23c.go#L2", "#5", "https://github.com/acme/web/issues/5"}; !slices.Equal(links, want) {
		t.Errorf("the evidence is %q, want %q", links, want)
	}
	var home api.Home
	if browser("GET", "/v1/home", "", &home); home.Ideas == nil || *home.Ideas != 2 {
		t.Errorf("the home page has %v ideas", home.Ideas)
	}

	// Each state can become only some others.
	for _, tc := range []struct {
		body   string
		status int
		want   api.IdeaState
	}{
		{`"state":"declined","reason":" Too big. "`, 200, "declined"},
		{`"state":"parked"`, 409, "declined"},
		{`"title":"c"`, 409, "declined"},
		{`"state":"open"`, 200, "open"},
		{`"state":"picked"`, 400, "open"},
		{`"state":"parked"`, 200, "parked"},
		{`"state":"open","title":"c","text":"Do c."`, 200, "open"},
		{`"title":" "`, 400, "open"},
	} {
		status, answer := f.request("POST", one, token, `{"changeId":"`+id()+`",`+tc.body+`}`)
		browser("GET", one, "", &shown)
		if status != tc.status || shown.Idea.State != tc.want {
			t.Errorf("%s: %d %s, and it is %s", tc.body, status, answer, shown.Idea.State)
		}
		if tc.want == api.IdeaStateDeclined && (shown.Idea.Reason == nil || *shown.Idea.Reason != "Too big.") {
			t.Errorf("%s: the reason is %v", tc.body, shown.Idea.Reason)
		}
	}
	if shown.Idea.Title != "c" || *shown.Text != "Do c." || *shown.Idea.By != "chief" {
		t.Errorf("after the changes: %+v", shown)
	}

	// A pick has the words, or stands for those that the idea has.
	d, _, err := f.db.Admit(t.Context(), store.Approval{Key: "k", By: "me", Project: "web", Repo: "acme/web", Issue: 7, Title: "T"}, f.clock.Now())
	f.ok(err)
	github.id = d.ID
	for _, body := range []string{`"title":"c"`, `"title":"c","text":"d","digest":"` + string(*shown.Digest) + `"`, `"x":1`} {
		if status, _ := f.request("POST", one+"/pick", token, `{"changeId":"`+id()+`",`+body+`}`); status != http.StatusBadRequest {
			t.Errorf("a pick with %s: %d", body, status)
		}
	}
	if status, answer := f.request("POST", one+"/pick", token, `{"changeId":"`+id()+`","digest":"`+string(*shown.Digest)+`"}`); status != http.StatusOK || !github.picks[0].Chief {
		t.Errorf("the chief picks: %d %s", status, answer)
	}
	if status := browser("POST", one+"/pick", `{"changeId":"`+id()+`","title":"c","text":"d"}`, nil); status != http.StatusOK || github.picks[1].Chief || github.picks[1].Body != "d" || github.picks[1].Browser != "phone" {
		t.Errorf("the owner picks: %d %+v", status, github.picks)
	}
	github.err = delivery.ErrWeakness
	if status := browser("POST", one+"/pick", `{"changeId":"`+id()+`","title":"c","text":"d"}`, nil); status != http.StatusConflict {
		t.Errorf("one that names a weakness: %d", status)
	}

	// A suggested line goes into the notebook only with a tap of the owner.
	page = api.StewardPage{}
	browser("GET", "/v1/stewards/apps", "", &page)
	if len(page.Lines) != 2 || *page.Steward.Ideas != 2 {
		t.Fatalf("the page has %+v", page)
	}
	line := func(n int) string { return "/v1/stewards/apps/lines/" + string(page.Lines[n].ID) }
	for _, tok := range []string{token, f.client("cli")} {
		if status, _ := f.request("POST", line(0), tok, `{"changeId":"`+id()+`","add":true,"seen":0}`); status != http.StatusForbidden {
			t.Errorf("a token adds a line: %d", status)
		}
	}
	f.ok(f.db.SaveNotebook(t.Context(), "apps", "First.", 0, "laptop", store.Change{}))
	if status := browser("POST", line(0), `{"changeId":"`+id()+`","add":true,"seen":0}`, nil); status != http.StatusConflict {
		t.Errorf("for a notebook that has changed: %d", status)
	}
	var after api.StewardPage
	change = id()
	for range 2 {
		if status := browser("POST", line(0), `{"changeId":"`+change+`","add":true,"seen":1}`, &after); status != http.StatusOK || after.Steward.Notebook.Text != "First.\nSmall." || after.Steward.Notebook.Version != 2 || *after.Steward.Notebook.Browser != "phone" {
			t.Errorf("%d %+v", status, after.Steward.Notebook)
		}
	}
	after = api.StewardPage{}
	if status := browser("POST", line(1), `{"changeId":"`+id()+`","add":false,"seen":0}`, &after); status != http.StatusOK || after.Steward.Notebook.Version != 2 || len(after.Lines) != 0 {
		t.Errorf("put away: %d %+v", status, after)
	}
	if status := browser("POST", line(1), `{"changeId":"`+id()+`","add":true,"seen":2}`, nil); status != http.StatusConflict {
		t.Errorf("decided twice: %d", status)
	}

	// The pages hear of each change.
	seen := 0
	all, err := f.db.EventsAfter(t.Context(), 0, nil, 1000)
	f.ok(err)
	for _, e := range all {
		if e.Event.Type == events.EventTypeStewardChanged {
			seen++
		}
	}
	if seen < 8 {
		t.Errorf("%d events tell of the steward", seen)
	}
	if status := browser("GET", "/v1/ideas/none", "", nil); status != http.StatusNotFound {
		t.Errorf("one that is not there: %d", status)
	}
	if !strings.HasPrefix(string(page.Looks[0].State), "done") {
		t.Errorf("the look is %+v", page.Looks[0])
	}
}
