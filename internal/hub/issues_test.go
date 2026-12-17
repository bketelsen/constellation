package hub_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/bketelsen/constellation/internal/hub"
	"github.com/bketelsen/constellation/internal/hub/auth"
	"github.com/bketelsen/constellation/internal/hub/delivery"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/api"
)

// desk stands in for the delivery desk.
type desk struct {
	err   error
	id    string
	asked []delivery.Start
	opens []delivery.NewIssue
	picks []delivery.Pick

	refined string   // the id of the refinement
	changes []string // of it
}

func (d *desk) Refine(_ context.Context, s delivery.Start) (string, error) {
	d.changes = append(d.changes, fmt.Sprintf("refine %+v", s))
	return d.refined, d.err
}

func (d *desk) Answer(_ context.Context, id string, rounds int, note, changeID string) error {
	d.changes = append(d.changes, fmt.Sprintf("answer %s %d %q %s", id, rounds, note, changeID))
	return d.err
}

func (d *desk) Update(_ context.Context, u delivery.Update) error {
	d.changes = append(d.changes, fmt.Sprintf("update %+v", u))
	return d.err
}

func (d *desk) End(_ context.Context, id, changeID string) error {
	d.changes = append(d.changes, "end "+id+" "+changeID)
	return d.err
}

func (d *desk) Open(_ context.Context, n delivery.NewIssue) (store.Delivery, error) {
	d.opens = append(d.opens, n)
	return store.Delivery{ID: d.id}, d.err
}

func (d *desk) Pick(_ context.Context, p delivery.Pick) (store.Delivery, error) {
	d.picks = append(d.picks, p)
	return store.Delivery{ID: d.id}, d.err
}

func (d *desk) Issues(context.Context) ([]delivery.ProjectIssues, error) {
	return []delivery.ProjectIssues{{Project: "web", Repo: "Acme/Web", Issues: []delivery.OpenIssue{{Number: 7, Title: "Title"}, {Number: 8, Title: "New"}}},
		{Project: "api", Repo: "acme/api", Err: errors.New("GitHub is down")}, {Project: "old", Err: errors.New("no spec")}}, d.err
}

func (d *desk) Issue(_ context.Context, _ string, number int) (string, delivery.OpenIssue, error) {
	return "acme/web", delivery.OpenIssue{Number: number, Title: "Title", Body: "Text", By: "bob", Level: "L2"}, d.err
}

func (d *desk) Start(_ context.Context, s delivery.Start) (store.Delivery, error) {
	d.asked = append(d.asked, s)
	return store.Delivery{ID: d.id}, d.err
}

// The words of the page reach the desk as they are, and each answer tells the page whether to ask again.
func TestABrowserOpensAnIssue(t *testing.T) {
	e := &desk{}
	f := start(t, hub.Limits{}, withBrowsers, func(c *hub.Config) { c.Issues, c.Deliveries = e, &engine{} })
	e.id = f.admit("Title", "why").ID
	phone, id := with(f.pair("phone")), string(newID())
	body := func(title, more string) string {
		return `{"offer":"` + id + `","repo":"acme/web","title":"` + title + `","text":" a\n<b> ","changeId":"` + id + `"` + more + `}`
	}
	ask := func(body string) int {
		t.Helper()
		return f.fromPage("POST", "/v1/issues/web", body, phone).StatusCode
	}
	for _, bad := range []string{body("", ""), body("  ", ""), body(`a\nb`, ""), body(strings.Repeat("a", 257), ""), body("a", `,"more":1`), `{"title":"a","text":"b"}`} {
		if got := ask(bad); got != 400 {
			t.Errorf("%s: status %d", bad, got)
		}
	}
	client := f.client("cli")
	if got := f.fromPage("POST", "/v1/issues/web", body("a", ""), func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+client); r.Header.Del("Origin") }).StatusCode; got != 403 {
		t.Errorf("a client token opens an issue: status %d", got)
	}
	if len(e.opens) != 0 {
		t.Fatalf("%+v", e.opens)
	}
	if got, want := ask(body("Close it", "")), (delivery.NewIssue{Project: "web", Repo: "acme/web", Title: "Close it", Body: " a\n<b> ", Offer: id, Browser: "phone", ChangeID: id}); got != 200 || len(e.opens) != 1 || e.opens[0] != want {
		t.Errorf("status %d, %+v", got, e.opens)
	}
	// With 409 and 502 the page stops, with 500 it asks again.
	for err, want := range map[error]int{delivery.ErrNewRepo: 409, delivery.ErrOpened: 409, delivery.ErrOpening: 409, delivery.ErrNobodyKnows: 409, delivery.ErrOnlyOpened: 409,
		store.ErrNoProject: 409, store.ErrOtherChange: 409, delivery.ErrUnsure: 500, errors.New("GitHub refuses the new issue"): 502} {
		if e.err = err; ask(body("Close it", "")) != want {
			t.Errorf("%v: not %d", err, want)
		}
	}
}

// What the chief starts is not what the owner has read, so the engine has to know it from what a browser starts.
func TestTheChiefStartsAnIssue(t *testing.T) {
	e, moved := &desk{}, &engine{}
	f := start(t, hub.Limits{}, func(c *hub.Config) { c.Issues, c.Deliveries = e, moved })
	e.id = f.admit("Title", "why").ID
	token, err := auth.NewChief(t.Context(), f.db, "chief")
	f.ok(err)
	id := string(newID())
	change := `,"changeId":"` + id + `"}`
	e.refined = f.refined().ID
	for path, body := range map[string]string{
		"/v1/deliveries/" + e.id + "/retry":        `{"changeId":"` + id + `"}`,
		"/v1/issues/web/7/start":                   `{"digest":"` + strings.Repeat("a", 64) + `"` + change,
		"/v1/issues/web":                           `{"offer":"` + id + `","repo":"acme/web","title":"a","text":"b"` + change,
		"/v1/refinements/" + e.refined + "/update": `{"title":"t","text":"a","start":true` + change,
	} {
		if status, answer := f.request(http.MethodPost, path, token, body); status != 200 {
			t.Errorf("%s: %d %s", path, status, answer)
		}
	}
	if want := []string{"retry by the chief " + e.id + " "}; !slices.Equal(moved.asked, want) {
		t.Errorf("%q", moved.asked)
	}
	if len(e.asked) != 1 || !e.asked[0].Chief || e.asked[0].Browser != "chief" || len(e.opens) != 1 || !e.opens[0].Chief || len(e.changes) != 1 || !strings.Contains(e.changes[0], "Chief:true") {
		t.Errorf("%+v\n%+v\n%+v", e.asked, e.opens, e.changes)
	}
}

func TestABrowserStartsAnIssue(t *testing.T) {
	e := &desk{}
	f := start(t, hub.Limits{}, withBrowsers, func(c *hub.Config) { c.Issues, c.Deliveries = e, &engine{} })
	d, phone := f.admit("Title", "why"), with(f.pair("phone"))
	e.id = d.ID
	get := func(path string, v any) int {
		t.Helper()
		resp := f.fromPage("GET", path, "", phone)
		if resp.StatusCode == http.StatusOK {
			f.ok(json.NewDecoder(resp.Body).Decode(v))
		}
		return resp.StatusCode
	}
	var list api.IssueList
	if got := get("/v1/issues", &list); got != 200 || len(list.Projects) != 3 {
		t.Fatalf("status %d, %+v", got, list)
	}
	if p := list.Projects[0]; p.Issues[0].Delivery == nil || string(p.Issues[0].Delivery.ID) != d.ID || p.Issues[1].Delivery != nil || p.Error != nil || *p.Repo != "Acme/Web" || *list.Projects[1].Error != "GitHub is down" ||
		list.Projects[2].Repo != nil || *list.Projects[2].Error != "no spec" {
		t.Errorf("%+v", list)
	}
	var issue api.Issue
	if got := get("/v1/issues/web/7", &issue); got != 200 || issue.Body != "Text" || issue.By != "bob" || *issue.Level != "L2" || string(issue.Delivery.ID) != d.ID ||
		string(issue.Digest) != (delivery.OpenIssue{Title: "Title", Body: "Text"}).Digest("acme/web") {
		t.Errorf("status %d, %+v", got, issue)
	}

	const id = "01JF8Z5Y0Q4M3V7K2N6P9R1T3W"
	digest := strings.Repeat("ab", 32)
	body := `{"digest":"` + digest + `","changeId":"` + id + `"}`
	// A client token can be that of an agent, so it approves nothing.
	client := f.client("cli")
	asToken := func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+client); r.Header.Del("Origin") }
	for path, method := range map[string]string{"/v1/issues": "GET", "/v1/issues/web/7": "GET", "/v1/issues/web/7/start": "POST"} {
		if got := f.fromPage(method, path, body, asToken).StatusCode; got != 403 {
			t.Errorf("%s with a client token: status %d", path, got)
		}
		if got := f.fromPage(method, path, body).StatusCode; got != 401 {
			t.Errorf("%s without a session: status %d", path, got)
		}
	}
	for path, text := range map[string]string{"/v1/issues/web/7/start": `{"digest":"` + digest + `"}`, "/v1/issues/web/x/start": body, "/v1/issues/web/0/start": body} {
		if got := f.fromPage("POST", path, text, phone).StatusCode; got != 400 && got != 404 {
			t.Errorf("%s with %s: status %d", path, text, got)
		}
	}
	if len(e.asked) != 0 {
		t.Errorf("a refused request started %+v", e.asked)
	}
	if got := f.fromPage("POST", "/v1/issues/web/7/start", body, phone).StatusCode; got != 200 ||
		len(e.asked) != 1 || e.asked[0] != (delivery.Start{Project: "web", Number: 7, Digest: digest, Browser: "phone", ChangeID: id}) {
		t.Errorf("status %d, started %+v", got, e.asked)
	}
	// 409 and 502 say that no request with this id has started anything.
	for err, want := range map[error][2]int{delivery.ErrIssueChanged: {502, 409}, delivery.ErrNoIssue: {404, 409}, store.ErrNoProject: {404, 409}, delivery.ErrUnsure: {502, 500}, errors.New("GitHub is down"): {502, 502}} {
		e.err = err
		if got := [2]int{get("/v1/issues/web/7", nil), f.fromPage("POST", "/v1/issues/web/7/start", body, phone).StatusCode}; got != want {
			t.Errorf("%v gives %v, want %v", err, got, want)
		}
	}
	f.hub.Issues = nil
	if got := get("/v1/issues", nil); got != 404 {
		t.Errorf("without deliveries: status %d", got)
	}
}
