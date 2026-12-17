package hub_test

import (
	"context"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bketelsen/constellation/internal/hub"
	"github.com/bketelsen/constellation/internal/hub/auth"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/runner"
	"github.com/bketelsen/constellation/pkg/wire"
)

// drain calls the drain endpoint with a client token and decodes the answer.
func (f *fixture) drain(method, token, body string, want int) api.Drain {
	f.t.Helper()
	status, answer := f.request(method, "/v1/drain", token, body)
	if status != want {
		f.t.Fatalf("%s /v1/drain: status %d, want %d: %s", method, status, want, answer)
	}
	var d api.Drain
	if want == http.StatusOK {
		f.ok(wire.API.Decode([]byte(answer), &d))
	}
	return d
}

func drainReason(until time.Time) string {
	return "the Hub drains, no task starts until " + until.UTC().Format("2006-01-02 15:04 UTC")
}

// While a drain is on no task is leased, a task that runs goes on to its end, and a new task waits with
// a reason that says so. The end of the drain by hand starts the waiting tasks.
func TestNoLeaseDuringADrain(t *testing.T) {
	f := start(t, hub.Limits{})
	client := f.client("laptop")
	m := f.connected("a", 4)
	running := f.create(spec("acme", "web"))
	lease := m.accept(running).LeaseID

	d := f.drain(http.MethodPost, client, `{"reason":"update the runner","durationMs":1800000}`, http.StatusOK)
	until := f.clock.Now().Add(30 * time.Minute)
	if !d.On || d.Running != 1 || *d.Reason != "update the runner" || !d.Until.Equal(until) || !d.Since.Equal(f.clock.Now()) {
		t.Errorf("the drain is %+v", d)
	}
	waiting := f.create(spec("acme", "api"))
	f.untilState(waiting, events.TaskStateQueued, drainReason(until))
	m.quiet() // no offer

	// The running task reports, and ends, and its slot is free; the waiting task still waits.
	f.pass(beat, map[*machine][]events.Ulid{m: {lease}})
	m.finish(lease, "done during the drain")
	if got := f.task(running); got.State != events.TaskStateDone || got.Summary != "done during the drain" {
		t.Errorf("the running task is %+v", got)
	}
	if d := f.drain(http.MethodGet, client, "", http.StatusOK); !d.On || d.Running != 0 {
		t.Errorf("the drain is %+v", d)
	}
	later := f.create(spec("acme", "docs")) // still accepted
	f.untilState(later, events.TaskStateQueued, drainReason(until))
	m.quiet()

	if d := f.drain(http.MethodDelete, client, "", http.StatusOK); d.On || d.Reason != nil || d.Until != nil {
		t.Errorf("after the end by hand: %+v", d)
	}
	m.accept(waiting)
	m.accept(later)
	if d := f.drain(http.MethodGet, client, "", http.StatusOK); d.On || d.Running != 2 {
		t.Errorf("the drain is %+v", d)
	}
	f.drain(http.MethodDelete, client, "", http.StatusOK) // without a drain it changes nothing
}

// A drain ends by itself at its time, and the waiting tasks start without another event.
func TestADrainEndsByTime(t *testing.T) {
	f := start(t, hub.Limits{})
	client := f.client("laptop")
	m := f.connected("a", 4)
	f.drain(http.MethodPost, client, `{"reason":"short","durationMs":60000}`, http.StatusOK)
	waiting := f.create(spec("acme", "web"))
	f.untilState(waiting, events.TaskStateQueued, drainReason(f.clock.Now().Add(time.Minute)))
	m.quiet()

	f.pass(time.Minute-beat, map[*machine][]events.Ulid{m: nil})
	if got := f.task(waiting); got.State != events.TaskStateQueued {
		t.Fatalf("a second early the task is %+v", got)
	}
	f.clock.Advance(beat)
	m.accept(waiting)
	if d := f.drain(http.MethodGet, client, "", http.StatusOK); d.On || d.Running != 1 {
		t.Errorf("after its time the drain is %+v", d)
	}
}

// The drain is stored: a Hub that starts again is still draining, and a drain that ended while it
// was down is over.
func TestADrainSurvivesARestart(t *testing.T) {
	f := start(t, hub.Limits{})
	client := f.client("laptop")
	m := f.connected("a", 4)
	f.drain(http.MethodPost, client, `{"reason":"restart","durationMs":3600000}`, http.StatusOK)
	until := f.clock.Now().Add(time.Hour)
	waiting := f.create(spec("acme", "web"))
	f.untilState(waiting, events.TaskStateQueued, drainReason(until))

	f.stop()
	m.expectClosed("")
	f.clock.Advance(20 * time.Minute)
	f.boot()
	d := f.drain(http.MethodGet, client, "", http.StatusOK)
	if !d.On || *d.Reason != "restart" || !d.Until.Equal(until) {
		t.Fatalf("after the restart: %+v", d)
	}
	m.connect()
	m.quiet() // the waiting task is not offered
	if got := f.task(waiting); got.State != events.TaskStateQueued || got.Reason != drainReason(until) {
		t.Errorf("after the restart the task is %+v", got)
	}

	f.stop()
	f.clock.Advance(time.Hour)
	f.boot()
	if d := f.drain(http.MethodGet, client, "", http.StatusOK); d.On {
		t.Errorf("a drain whose time passed while the Hub was down: %+v", d)
	}
	m.connect()
	m.accept(waiting)
}

// A second start replaces the first; without a length it is one hour, and more than 24 hours is refused.
func TestStartingADrain(t *testing.T) {
	f := start(t, hub.Limits{})
	client := f.client("laptop")
	if d := f.drain(http.MethodGet, client, "", http.StatusOK); d.On || d.Running != 0 {
		t.Errorf("no drain: %+v", d)
	}
	d := f.drain(http.MethodPost, client, `{"reason":"first"}`, http.StatusOK)
	if !d.Until.Equal(f.clock.Now().Add(time.Hour)) {
		t.Errorf("the default is %+v", d)
	}
	f.clock.Advance(time.Minute)
	d = f.drain(http.MethodPost, client, `{"reason":"second","durationMs":86400000}`, http.StatusOK)
	if *d.Reason != "second" || !d.Until.Equal(f.clock.Now().Add(24*time.Hour)) || !d.Since.Equal(f.clock.Now()) {
		t.Errorf("the replacement is %+v", d)
	}
	for _, body := range []string{`{"reason":"x","durationMs":86400001}`, `{"reason":"x","durationMs":0}`, `{"reason":""}`, `{}`, `{"reason":"x","for":1}`} {
		f.drain(http.MethodPost, client, body, http.StatusBadRequest)
	}
	if got := f.drain(http.MethodGet, client, "", http.StatusOK); *got.Reason != "second" {
		t.Errorf("a refused start changed the drain: %+v", got)
	}
	if got, ok, err := f.db.Drain(t.Context()); err != nil || !ok || got.Reason != "second" {
		t.Errorf("stored %+v %v %v", got, ok, err)
	}
}

// The Hub's updater asks which version the runners have.
func TestConnectedRunners(t *testing.T) {
	f := start(t, hub.Limits{})
	client := f.client("laptop")
	list := func() []api.ConnectedRunner {
		t.Helper()
		status, answer := f.request(http.MethodGet, "/v1/runners", client, "")
		var l api.RunnerList
		f.ok(wire.API.Decode([]byte(answer), &l))
		if status != http.StatusOK {
			t.Errorf("status %d", status)
		}
		return l.Runners
	}
	if got := list(); len(got) != 0 {
		t.Errorf("without a runner: %+v", got)
	}
	b, a := f.connected("b", 1), f.connected("a", 1)
	if got := list(); len(got) != 2 || got[0].Name != "a" || got[1].Name != "b" || got[0].Version != a.hello().Version {
		t.Errorf("%+v", got)
	}
	f.ok(f.db.Revoke(t.Context(), auth.Runner, "b"))
	b.send(runner.Heartbeat{Leases: []events.Ulid{}}) // the Hub looks at the token with each message
	b.expectClosed("revoked token")
	if got := list(); len(got) != 1 || got[0].Name != "a" {
		t.Errorf("after the end of a connection: %+v", got)
	}
}

// An updater's token opens the drain and the list of connected runners, and no other endpoint, also not one that is added later.
func TestWhatAnUpdaterTokenOpens(t *testing.T) {
	f := start(t, hub.Limits{})
	client := f.client("box")
	token, err := auth.NewUpdater(t.Context(), f.db, "box") // a client can have the same name
	f.ok(err)
	drain := []string{"DELETE /v1/drain", "GET /v1/drain", "GET /v1/runners", "POST /v1/drain"}
	// These look at no token: the files of the web app, and the code that pairs a browser.
	open := []string{"GET /app/{file}", "GET /{$}", "POST /v1/session"}
	// Unlike request, it does not read what is open: an event stream has no end.
	ask := func(method, path, token string) (int, string) {
		req, err := http.NewRequestWithContext(t.Context(), method, f.url+path, strings.NewReader(`{"reason":"update"}`))
		f.ok(err)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		f.ok(err)
		defer resp.Body.Close() //nolint:errcheck // the status is what counts
		if resp.StatusCode == http.StatusOK {
			return resp.StatusCode, ""
		}
		answer, err := io.ReadAll(resp.Body)
		f.ok(err)
		return resp.StatusCode, string(answer)
	}
	var opened, public []string
	for _, pattern := range f.hub.Patterns() {
		method, path, ok := strings.Cut(pattern, " ")
		if !ok {
			t.Errorf("%s takes each method, and this test asks with one", pattern)
			continue
		}
		path = strings.NewReplacer("{$}", "", "{", "", "}", "").Replace(path)
		status, answer := ask(method, path, token)
		bare, without := ask(method, path, "")
		switch {
		case status == http.StatusOK:
			opened = append(opened, pattern)
			if got, _ := ask(method, path, client); got != http.StatusOK {
				t.Errorf("%s: a client's token gets %d", pattern, got)
			}
		case status == bare && answer == without:
			public = append(public, pattern)
		case status != http.StatusForbidden || answer != auth.ErrWrongKind.Error()+"\n":
			t.Errorf("%s: %d %q, want the answer for the wrong kind of token", pattern, status, answer)
		}
	}
	slices.Sort(opened)
	slices.Sort(public)
	if !slices.Equal(opened, drain) || !slices.Equal(public, open) {
		t.Errorf("it opens %q and gets the answer of no token from %q", opened, public)
	}
	if log := f.log.String(); !strings.Contains(log, `msg="drain started" client=box reason=update`) || !strings.Contains(log, `msg="drain ended" client=box`) {
		t.Errorf("the log does not name who drained:\n%s", log)
	}

	f.ok(f.db.Revoke(t.Context(), auth.Updater, "box"))
	unknown := strings.Replace(token, strings.Split(token, "_")[2], string(newID()), 1)
	for name, bad := range map[string]string{"revoked": token, "unknown": unknown} {
		for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodDelete} {
			if status, _ := f.request(method, "/v1/drain", bad, `{"reason":"x"}`); status != http.StatusUnauthorized {
				t.Errorf("%s /v1/drain with a token that is %s: %d", method, name, status)
			}
		}
	}
	f.drain(http.MethodGet, client, "", http.StatusOK) // the client of that name is not revoked
}

// The chief's token operates the Hub. It opens nothing that only a tap of the owner may do, also not through an endpoint that is added later.
func TestWhatTheChiefsTokenOpens(t *testing.T) {
	f := start(t, hub.Limits{})
	token, err := auth.NewChief(t.Context(), f.db, "chief")
	f.ok(err)
	want := []string{
		"DELETE /v1/drain", "GET /v1/deliveries", "GET /v1/deliveries/{delivery}", "GET /v1/drain", "GET /v1/events", "GET /v1/git/{owner}/{repo}/info/refs", "GET /v1/home", "GET /v1/ideas", "GET /v1/ideas/{idea}", "GET /v1/issues",
		"GET /v1/issues/{project}/{issue}", "GET /v1/logs", "GET /v1/merge-rules", "GET /v1/project-proposals/{proposal}", "GET /v1/projects/{project}", "GET /v1/refinements/{refinement}", "GET /v1/runners", "GET /v1/stewards", "GET /v1/stewards/{steward}", "GET /v1/taps", "GET /v1/taps/{tap}",
		"POST /v1/deliveries/{delivery}/cancel", "POST /v1/deliveries/{delivery}/first", "POST /v1/deliveries/{delivery}/reopen", "POST /v1/deliveries/{delivery}/retry", "POST /v1/drain",
		"POST /v1/git/{owner}/{repo}/git-receive-pack", "POST /v1/github/{owner}/{repo}/access", "POST /v1/ideas/{idea}", "POST /v1/ideas/{idea}/pick",
		"POST /v1/issues/{project}", "POST /v1/issues/{project}/{issue}/refine", "POST /v1/issues/{project}/{issue}/start", "POST /v1/projects",
		"POST /v1/refinements/{refinement}/answer", "POST /v1/refinements/{refinement}/end", "POST /v1/refinements/{refinement}/update", "POST /v1/stewards/{steward}", "POST /v1/stewards/{steward}/look", "POST /v1/taps",
	}
	public := []string{"GET /app/{file}", "GET /{$}", "POST /v1/session"} // these look at no token
	ask := func(pattern, token string) int {
		method, path, _ := strings.Cut(pattern, " ")
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel() // an event stream has no end
		req, err := http.NewRequestWithContext(ctx, method, f.url+strings.NewReplacer("{$}", "", "{", "", "}", "").Replace(path), strings.NewReader(`{}`))
		f.ok(err)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		f.ok(err)
		f.ok(resp.Body.Close())
		return resp.StatusCode
	}
	var opened []string
	for _, pattern := range f.hub.Patterns() {
		if status := ask(pattern, token); !slices.Contains(public, pattern) && status != http.StatusForbidden {
			if status == http.StatusUnauthorized {
				t.Errorf("%s does not know the token", pattern)
			}
			opened = append(opened, pattern)
		}
	}
	slices.Sort(opened)
	if !slices.Equal(opened, want) {
		t.Errorf("it opens\n%q, want\n%q", opened, want)
	}
	f.ok(f.db.Revoke(t.Context(), auth.Chief, "chief"))
	for _, pattern := range want {
		if status := ask(pattern, token); status != http.StatusUnauthorized {
			t.Errorf("%s with a token that was ended: %d", pattern, status)
		}
	}
}

// A runner's token does not open the drain.
func TestDrainIsNotForRunners(t *testing.T) {
	f := start(t, hub.Limits{})
	client := f.client("laptop")
	m := f.register("a", 1, store.Trust{})
	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodDelete} {
		f.drain(method, m.token, `{"reason":"x"}`, http.StatusForbidden)
		f.drain(method, "", `{"reason":"x"}`, http.StatusUnauthorized)
	}
	if d := f.drain(http.MethodGet, client, "", http.StatusOK); d.On {
		t.Errorf("a refused request started a drain: %+v", d)
	}
}
