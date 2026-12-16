package hub_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bketelsen/constellation/internal/hub"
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
}

func (e *engine) Retry(_ context.Context, id, note string) (store.Delivery, error) {
	e.asked = append(e.asked, "retry "+id+" "+note)
	return store.Delivery{}, e.err
}

func (e *engine) Cancel(_ context.Context, id string) (store.Delivery, error) {
	e.asked = append(e.asked, "cancel "+id)
	if e.done != nil {
		e.done()
	}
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
	if got, want := strings.Join(e.asked, "; "), "retry "+d.ID+" Do it.; retry "+d.ID+" ; cancel "+d.ID; got != want || string(now.ID) != d.ID {
		t.Errorf("asked for %q, want %q", got, want)
	}

	m := f.register("box", 1, store.Trust{})
	e.asked = nil
	f.refuses(path+"/retry", map[string]badRequest{
		"no token":         {"", `{}`, 401, "token"},
		"a runner's token": {m.token, `{}`, 403, "cannot use this endpoint"},
		"no body":          {client, ``, 400, "invalid"},
		"another field":    {client, `{"by":"me"}`, 400, "by"},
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

// browse asks as a browser does that has a password for the Hub.
func (f *fixture) browse(method, path, password string) (*http.Response, string) {
	f.t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), method, f.url+path, http.NoBody)
	f.ok(err)
	if password != "" {
		req.SetBasicAuth("me", password)
	}
	resp, err := http.DefaultClient.Do(req)
	f.ok(err)
	defer resp.Body.Close() //nolint:errcheck // read to its end
	body, err := io.ReadAll(resp.Body)
	f.ok(err)
	return resp, string(body)
}

func TestPage(t *testing.T) {
	e := &engine{}
	f := start(t, hub.Limits{}, func(c *hub.Config) { c.Deliveries = e })
	client := f.client("phone")
	if _, page := f.browse("GET", "/", client); !strings.Contains(page, "No delivery is open") {
		t.Errorf("an empty page: %s", page)
	}
	d := f.admit(`<script>alert(1)</script>`, "a\u202eb <img src=x onerror=alert(2)>")
	f.clock.Advance(3 * time.Minute)
	resp, page := f.browse("GET", "/", client)
	for _, want := range []string{"Needs you", "(1) Constellation", "&lt;script&gt;alert(1)", `a\u202eb &lt;img`, "https://github.com/acme/web/issues/7", "https://github.com/acme/web/pull/9", "3 min ago", "hub delivery retry web#7", `hub delivery retry -note "…" web#7`} {
		if !strings.Contains(page, want) {
			t.Errorf("the page has no %q", want)
		}
	}
	if strings.Contains(page, "No delivery is open") || strings.Contains(page, "without <code>") || strings.Count(page, "<script>") != 1 || strings.Contains(page, client) {
		t.Errorf("the page has too much: %s", page)
	}
	// The browser runs the script and the style only when their hashes are right.
	policy := resp.Header.Get("Content-Security-Policy")
	for _, tag := range []string{"style", "script"} {
		text := regexp.MustCompile(`(?s)<` + tag + `>(.*?)</` + tag + `>`).FindStringSubmatch(page)[1]
		sum := sha256.Sum256([]byte(text))
		if !strings.Contains(policy, tag+"-src 'sha256-"+base64.StdEncoding.EncodeToString(sum[:])+"';") {
			t.Errorf("the policy does not allow the %s: %s", tag, policy)
		}
	}
	if !strings.HasPrefix(policy, "default-src 'none'") || resp.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("headers %v", resp.Header)
	}
	f.hub.Deliveries = nil
	if _, page := f.browse("GET", "/", client); !strings.Contains(page, "without <code>-deliveries") {
		t.Error("the page does not say that nothing moves")
	}

	f.hub.Deliveries = e
	runnerToken := f.register("box", 1, store.Trust{}).token
	for password, want := range map[string]int{"": 401, "wrong": 401, client + "x": 401, runnerToken: 403} {
		resp, text := f.browse("GET", "/", password)
		if resp.StatusCode != want || want == 401 && (!strings.HasPrefix(resp.Header.Get("WWW-Authenticate"), "Basic ") || !strings.Contains(text, "as the password")) {
			t.Errorf("status %d, want %d, %v, %s", resp.StatusCode, want, resp.Header, text)
		}
	}
	// A browser sends the password also when another site makes it ask, so it opens nothing else.
	for path, method := range map[string]string{"/v1/deliveries": "GET", "/v1/events": "GET", "/v1/deliveries/" + d.ID + "/cancel": "POST", "/v1/tasks": "POST"} {
		if resp, _ := f.browse(method, path, client); resp.StatusCode != 401 {
			t.Errorf("%s with a password: status %d", path, resp.StatusCode)
		}
	}
	if status, _ := f.request("GET", "/", client, ""); status != 401 || len(e.asked) != 0 {
		t.Errorf("status %d, asked for %q", status, e.asked)
	}
	if resp, _ := f.browse("GET", "/other", client); resp.StatusCode != 404 {
		t.Errorf("another path: status %d", resp.StatusCode)
	}
}

// TestNotesOfAPassedCommit shows the notes of the reviews and the steward at the current commit
// in the delivery and counts them for the page, and leaves out the notes about an older one.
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
			_, page := f.browse("GET", "/", client)
			if has := strings.Contains(page, "see <code>hub delivery show"); has != (len(tc.want) > 0) {
				t.Errorf("the page says it: %v, want %v", has, len(tc.want) > 0)
			}
			if len(tc.want) == 2 && !strings.Contains(page, "2 notes, see") {
				t.Errorf("the page does not count: %s", page)
			}
		})
	}
}
