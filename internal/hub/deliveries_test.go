package hub_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bketelsen/constellation/internal/hub"
	"github.com/bketelsen/constellation/internal/hub/auth"
	"github.com/bketelsen/constellation/internal/hub/delivery"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/runner"
	"github.com/bketelsen/constellation/pkg/wire"
)

// engine stands in for the delivery engine.
type engine struct {
	err   error
	done  func() // after a cancel
	asked []string
	ids   []string
	ended error // how the context of the last cancel ended, if it has
}

func (e *engine) Retry(_ context.Context, id, note, changeID string) (store.Delivery, error) {
	e.ids = append(e.ids, changeID)
	e.asked = append(e.asked, "retry "+id+" "+note)
	return store.Delivery{}, e.err
}

func (e *engine) RetryShown(_ context.Context, id, note, changeID string, shown time.Time) (store.Delivery, error) {
	e.ids = append(e.ids, changeID)
	e.asked = append(e.asked, "retry "+id+" as of "+shown.Format(time.RFC3339)+" "+note)
	return store.Delivery{}, e.err
}

func (e *engine) RetryByClient(_ context.Context, id, note, changeID string) (store.Delivery, error) {
	e.ids = append(e.ids, changeID)
	e.asked = append(e.asked, "retry by client "+id+" "+note)
	return store.Delivery{}, e.err
}

func (e *engine) RetryByChief(_ context.Context, id, note, changeID string) (store.Delivery, error) {
	e.ids = append(e.ids, changeID)
	e.asked = append(e.asked, "retry by the chief "+id+" "+note)
	return store.Delivery{}, e.err
}

func (e *engine) Reopen(_ context.Context, id, note, changeID string) (store.Delivery, error) {
	e.ids = append(e.ids, changeID)
	e.asked = append(e.asked, "reopen "+id+" "+note)
	return store.Delivery{}, e.err
}

func (e *engine) ReopenByClient(_ context.Context, id, note, changeID string) (store.Delivery, error) {
	e.ids = append(e.ids, changeID)
	e.asked = append(e.asked, "reopen by client "+id+" "+note)
	return store.Delivery{}, e.err
}

func (e *engine) ReopenByChief(_ context.Context, id, note, changeID string) (store.Delivery, error) {
	e.ids = append(e.ids, changeID)
	e.asked = append(e.asked, "reopen by the chief "+id+" "+note)
	return store.Delivery{}, e.err
}

func (e *engine) Cancel(ctx context.Context, id, changeID string) (store.Delivery, error) {
	e.ids = append(e.ids, changeID)
	e.asked = append(e.asked, "cancel "+id)
	if e.done != nil {
		e.done()
	}
	e.ended = ctx.Err()
	return store.Delivery{}, e.err
}

func (e *engine) First(_ context.Context, id, changeID string) (store.Delivery, error) {
	e.ids = append(e.ids, changeID)
	e.asked = append(e.asked, "first "+id)
	return store.Delivery{}, e.err
}

// admit stores a delivery that needs the owner, with evidence.
func (f *fixture) admit(title, reason string) store.Delivery {
	f.t.Helper()
	p := spec("acme", "web").Project
	p.Repo = "https://github.com/acme/web.git"
	f.apply(p)
	d, _, err := f.db.Admit(context.Background(), store.Approval{Key: title, By: "ann", Project: "web", Repo: "acme/web", Issue: 7, Title: title, Body: "The text"}, f.clock.Now().Add(time.Hour))
	f.ok(err)
	d.State, d.WaitsFor, d.Until, d.Resume = events.DeliveryStateStateNeedsOwner, events.DeliveryStateWaitsForOwner, time.Time{}, events.DeliveryStateStateCoding
	d.Reason, d.Head, d.Pull, d.Plan = reason, strings.Repeat("a", 40), 9, "The plan"
	d.Findings = runner.Findings{{Title: "Open", Detail: "x"}}
	d, err = f.db.SaveDelivery(context.Background(), store.DeliveryChange{Delivery: d, Results: []store.DeliveryResult{
		{Kind: "plan", Pass: true}, {Kind: "ci", Head: d.Head, Findings: runner.Findings{{Title: "Red", Detail: "log"}}}}})
	f.ok(err)
	return d
}

func TestDeliveries(t *testing.T) {
	e := &engine{}
	f := start(t, hub.Limits{}, func(c *hub.Config) { c.Deliveries = e })
	client := f.client("laptop")
	d := f.admit("Title", "why")
	get := func(method, path, body string, v any) {
		t.Helper()
		status, answer := f.request(method, path, client, body)
		if status != http.StatusOK {
			t.Fatalf("%s: status %d: %s", path, status, answer)
		}
		f.ok(wire.API.Decode([]byte(answer), v))
	}
	var list api.DeliveryList
	get("GET", "/v1/deliveries", "", &list)
	if len(list.Deliveries) != 1 || string(list.Deliveries[0].ID) != d.ID || *list.Deliveries[0].Status.Reason != "why" {
		t.Errorf("%+v", list)
	}
	path := "/v1/deliveries/" + d.ID
	var whole api.Delivery
	get("GET", path, "", &whole)
	if whole.Body != "The text" || whole.ApprovedBy != "ann" || *whole.Plan != "The plan" || whole.PullTitle != nil || whole.Branch != delivery.Branch(d) || whole.Findings[0].Title != "Open" ||
		len(whole.Results) != 2 || whole.Results[0].Head != nil || !whole.Results[0].Passed || string(*whole.Results[1].Head) != d.Head || whole.Results[1].Findings[0].Detail != "log" {
		t.Errorf("%+v", whole)
	}

	var now api.DeliverySummary
	get("POST", path+"/retry", `{"note":" Do it. "}`, &now)
	get("POST", path+"/retry", `{}`, &now)
	get("POST", path+"/cancel", "", &now)
	get("POST", path+"/first", "", &now)
	if got, want := strings.Join(e.asked, "; "), "retry by client "+d.ID+" Do it.; retry by client "+d.ID+" ; cancel "+d.ID+"; first "+d.ID; got != want || string(now.ID) != d.ID {
		t.Errorf("asked for %q, want %q", got, want)
	}

	m := f.register("box", 1, store.Trust{})
	e.asked = nil
	f.refuses(path+"/retry", map[string]badRequest{
		"no token":         {"", `{}`, 401, "token"},
		"a runner's token": {m.token, `{}`, 403, "cannot use this endpoint"},
		"no body":          {client, ``, 400, "invalid"},
		"another field":    {client, `{"by":"me"}`, 400, "by"},
		"a shown time":     {client, `{"updatedAt":"2026-12-16T12:00:00Z"}`, 400, "only a browser"},
	})
	f.refuses(path+"/cancel", map[string]badRequest{"no token": {"", "", 401, "token"}, "a runner's token": {m.token, "", 403, "cannot use this endpoint"}})
	for _, p := range []string{"/v1/deliveries", path} {
		for token, want := range map[string]int{"": 401, m.token: 403} {
			if status, _ := f.request("GET", p, token, ""); status != want {
				t.Errorf("%s: status %d, want %d", p, status, want)
			}
		}
	}
	if len(e.asked) != 0 {
		t.Errorf("a refused request asked for %q", e.asked)
	}
	if status, _ := f.request("GET", "/v1/deliveries/x", client, ""); status != 404 {
		t.Errorf("an unknown delivery: status %d", status)
	}
	for _, tc := range []struct {
		err    error
		status int
		text   string
	}{
		{delivery.ErrNotWaiting, 409, "does not wait"}, {delivery.ErrNoNote, 409, "what must change"}, {delivery.ErrEnded, 409, "ended"}, {store.ErrStale, 409, "changed"},
		{errors.New("GitHub is down"), 502, "GitHub is down"},
	} {
		e.err = tc.err
		f.refuses(path+"/retry", map[string]badRequest{tc.text: {client, `{}`, tc.status, tc.text}})
	}
	e.err = store.ErrNoDelivery
	f.refuses("/v1/deliveries/x/cancel", map[string]badRequest{"unknown": {client, "", 404, "does not have"}})

	f.hub.Deliveries = nil
	f.refuses(path+"/cancel", map[string]badRequest{"no engine": {client, "", 404, "without -deliveries"}})
}

// A change that is stored is told as one, also when the request ends at that moment, such as
// with the Hub.
func TestADoneChangeIsNoError(t *testing.T) {
	e := &engine{}
	f := start(t, hub.Limits{}, func(c *hub.Config) { c.Deliveries = e })
	d := f.admit("Title", "why")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e.done = cancel
	req := httptest.NewRequestWithContext(ctx, "POST", "/v1/deliveries/"+d.ID+"/cancel", http.NoBody)
	req.Header.Set("Authorization", "Bearer "+f.client("laptop"))
	answer := httptest.NewRecorder()
	f.hub.Handler().ServeHTTP(answer, req)
	if answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), d.ID) {
		t.Errorf("status %d: %s", answer.Code, answer.Body)
	}
}

// TestNotesOfAPassedCommit shows the notes of the reviews and the steward at the current commit
// in the delivery and counts them for the page, and leaves out the notes about an older one.
// A paired browser can retry and cancel, with an id. Such a change goes on without its connection.
func TestABrowserChangesADelivery(t *testing.T) {
	e := &engine{}
	f := start(t, hub.Limits{}, withBrowsers, func(c *hub.Config) { c.Deliveries = e })
	d, phone := f.admit("Title", "why"), with(f.pair("phone"))
	const id = "01JF8Z5Y0Q4M3V7K2N6P9R1T3W"
	path := "/v1/deliveries/" + d.ID
	form := func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }
	elsewhere := func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") }
	for name, c := range map[string]struct {
		path, body string
		edits      []func(*http.Request)
		want       int
	}{
		"no id":             {"/retry", `{"note":"x"}`, []func(*http.Request){phone}, 400},
		"no id to move":     {"/first", `{}`, []func(*http.Request){phone}, 400},
		"no id to cancel":   {"/cancel", `{}`, []func(*http.Request){phone}, 400},
		"no body":           {"/cancel", ``, []func(*http.Request){phone}, 400},
		"no session":        {"/retry", `{"changeId":"` + id + `"}`, nil, 401},
		"from another page": {"/cancel", `{"changeId":"` + id + `"}`, []func(*http.Request){phone, elsewhere}, 403},
		"from a form":       {"/cancel", `{"changeId":"` + id + `"}`, []func(*http.Request){phone, form}, 415},
	} {
		if got := f.fromPage("POST", path+c.path, c.body, c.edits...).StatusCode; got != c.want {
			t.Errorf("%s: status %d, want %d", name, got, c.want)
		}
	}
	if len(e.asked) != 0 {
		t.Errorf("a refused request asked for %q", e.asked)
	}
	if got := f.fromPage("POST", path+"/retry", `{"note":"Do it.","changeId":"`+id+`"}`, phone).StatusCode; got != 200 {
		t.Errorf("retry: status %d", got)
	}
	shown := `{"note":"Do it.","changeId":"` + id + `","updatedAt":"2026-12-16T12:00:00Z"}`
	if got := f.fromPage("POST", path+"/retry", shown, phone).StatusCode; got != 200 || !strings.HasSuffix(e.asked[1], " as of 2026-12-16T12:00:00Z Do it.") {
		t.Errorf("retry of what was shown: status %d, %q", got, e.asked)
	}
	e.err = delivery.ErrMovedOn
	if got := f.fromPage("POST", path+"/retry", shown, phone).StatusCode; got != 409 {
		t.Errorf("retry of what has changed: status %d", got)
	}
	e.err = nil
	unknown := func(r *http.Request) { r.ContentLength = -1 }
	if got := f.fromPage("POST", path+"/cancel", "", unknown, phone).StatusCode; got != 400 {
		t.Errorf("a browser's cancel without a body: status %d", got)
	}
	asToken := func(r *http.Request) {
		r.Header.Set("Authorization", "Bearer "+f.client("cli"))
		r.Header.Del("Origin")
	}
	if got := f.fromPage("POST", path+"/cancel", "", unknown, asToken).StatusCode; got != 200 {
		t.Errorf("a cancel with no body and no length: status %d", got)
	}
	e.asked, e.ids = e.asked[:1], e.ids[:1]
	gone, cancel := context.WithCancel(context.Background())
	defer cancel()
	e.done = cancel
	leaves := func(r *http.Request) { *r = *r.WithContext(gone) }
	if got := f.fromPage("POST", path+"/cancel", `{"changeId":"`+id+`"}`, phone, leaves).StatusCode; got != 200 || gone.Err() == nil || e.ended != nil {
		t.Errorf("cancel: status %d, the change ended with %v", got, e.ended)
	}
	if got := strings.Join(e.asked, "; "); got != "retry "+d.ID+" Do it.; cancel "+d.ID || !slices.Equal(e.ids, []string{id, id}) {
		t.Errorf("asked for %q with %q", got, e.ids)
	}
	// Only a 5xx other than 502 leaves open whether it was done.
	for err, want := range map[error]int{store.ErrChangeTime: 409, store.ErrOtherChange: 409, delivery.ErrUnsure: 500, errors.New("GitHub is down"): 502} {
		e.err = err
		if got := f.fromPage("POST", path+"/cancel", `{"changeId":"`+id+`"}`, phone).StatusCode; got != want {
			t.Errorf("%v gives %d, want %d", err, got, want)
		}
	}
}

func TestNotesOfAPassedCommit(t *testing.T) {
	older, head := strings.Repeat("b", 40), strings.Repeat("a", 40)
	note := func(title string) runner.Findings { return runner.Findings{{Title: title, Detail: "small"}} }
	for name, tc := range map[string]struct {
		results []store.DeliveryResult
		want    []string
	}{
		"none": {results: []store.DeliveryResult{{Kind: "review", Head: head, Pass: true}}},
		"review and steward": {results: []store.DeliveryResult{
			{Kind: "review", Head: older, Pass: true, Findings: note("Old")},
			{Kind: "review", Head: head, Pass: true, Findings: note("From review")},
			{Kind: "accept", Head: head, Pass: true, Findings: note("From steward")},
			{Kind: "checks", Head: head, Pass: true, Findings: note("Gate")},
			{Kind: "review", Head: head, Pass: false, Findings: note("Change")}}, want: []string{"From review", "From steward"}},
		"only an older commit": {results: []store.DeliveryResult{{Kind: "review", Head: older, Pass: true, Findings: note("Old")}}},
	} {
		t.Run(name, func(t *testing.T) {
			// Each case has its own Hub, since the evidence stays.
			e := &engine{}
			f := start(t, hub.Limits{}, func(c *hub.Config) { c.Deliveries = e })
			client := f.client("phone")
			d := f.admit(name, "why")
			d.State, d.WaitsFor, d.Reason = events.DeliveryStateStateReady, events.DeliveryStateWaitsForOwner, "ready"
			_, err := f.db.SaveDelivery(context.Background(), store.DeliveryChange{Delivery: d, Results: tc.results})
			f.ok(err)
			status, answer := f.request("GET", "/v1/deliveries/"+d.ID, client, "")
			if status != http.StatusOK {
				t.Fatalf("status %d: %s", status, answer)
			}
			var whole api.Delivery
			f.ok(wire.API.Decode([]byte(answer), &whole))
			var got []string
			for _, n := range whole.Notes {
				got = append(got, n.Title)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("notes %v, want %v", got, tc.want)
			}
			if (len(tc.want) == 0) != (whole.Summary.Notes == nil) || len(tc.want) > 0 && *whole.Summary.Notes != len(tc.want) {
				t.Errorf("summary notes %v, want %d", whole.Summary.Notes, len(tc.want))
			}
		})
	}
}

// A cancelled or closed delivery is taken up again by a browser, a client token and the chief, each in its own way.
func TestAnEndedDeliveryIsReopened(t *testing.T) {
	e := &engine{}
	f := start(t, hub.Limits{}, withBrowsers, func(c *hub.Config) { c.Deliveries = e })
	d, phone, client := f.admit("Title", "why"), with(f.pair("phone")), f.client("laptop")
	chief, err := auth.NewChief(t.Context(), f.db, "chief")
	f.ok(err)
	const id = "01JF8Z5Y0Q4M3V7K2N6P9R1T3W"
	path := "/v1/deliveries/" + d.ID + "/reopen"
	if status, _ := f.request("POST", path, client, `{"note":" Use the other one. ","changeId":"`+id+`"}`); status != 200 {
		t.Errorf("a client token: status %d", status)
	}
	if status, _ := f.request("POST", path, chief, `{"note":"Again."}`); status != 200 {
		t.Errorf("the chief: status %d", status)
	}
	if got := f.fromPage("POST", path, `{"note":"From the page.","changeId":"`+id+`"}`, phone).StatusCode; got != 200 {
		t.Errorf("a browser: status %d", got)
	}
	want := "reopen by client " + d.ID + " Use the other one.; reopen by the chief " + d.ID + " Again.; reopen " + d.ID + " From the page."
	if got := strings.Join(e.asked, "; "); got != want {
		t.Errorf("asked for %q, want %q", got, want)
	}
	m := f.register("box", 1, store.Trust{})
	e.asked = nil
	f.refuses(path, map[string]badRequest{
		"no token":         {"", `{"note":"x"}`, 401, "token"},
		"a runner's token": {m.token, `{"note":"x"}`, 403, "cannot use this endpoint"},
		"no note":          {client, `{}`, 400, "note"},
		"an empty note":    {client, `{"note":""}`, 400, "note"},
		"another field":    {client, `{"note":"x","by":"me"}`, 400, "by"},
	})
	if got := f.fromPage("POST", path, `{"note":"x"}`, phone).StatusCode; got != 400 {
		t.Errorf("a browser without an id: status %d", got)
	}
	if status, _ := f.request("POST", path, client, `{"note":"  "}`); status != 409 && status != 200 {
		t.Errorf("a note of spaces: status %d", status)
	}
	e.asked = nil
	for _, tc := range []struct {
		err    error
		status int
	}{
		{delivery.ErrNotEnded, 409}, {delivery.ErrNoReopenNote, 409}, {delivery.ErrPullMerged, 409}, {delivery.ErrIssueClosed, 409}, {delivery.ErrProjectChanged, 409},
		{delivery.ErrBranchGone, 409}, {store.ErrOtherOpen, 409}, {store.ErrStale, 409}, {errors.New("GitHub does not open it again: 422"), 502},
	} {
		e.err = tc.err
		f.refuses(path, map[string]badRequest{tc.err.Error(): {client, `{"note":"x"}`, tc.status, tc.err.Error()}})
	}
}
