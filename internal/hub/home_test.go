package hub_test

import (
	"net/http"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/bketelsen/constellation/internal/hub"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/wire"
)

// The home page gets all that it shows in one answer.
func TestHome(t *testing.T) {
	f := start(t, hub.Limits{})
	client := f.client("laptop")
	home := func() (h api.Home) {
		t.Helper()
		status, answer := f.request(http.MethodGet, "/v1/home", client, "")
		if status != http.StatusOK {
			t.Fatalf("status %d: %s", status, answer)
		}
		f.ok(wire.API.Decode([]byte(answer), &h))
		return h
	}
	if h := home(); !h.At.Equal(f.clock.Now()) || len(h.Deliveries) != 0 || h.MovesDeliveries || h.Runners != 0 || h.Drain.On || h.Drain.Running != 0 {
		t.Errorf("at the start: %+v", h)
	}

	f.hub.Deliveries = &engine{}
	d := f.admit("Title", "why")
	m := f.connected("a", 1)
	m.accept(f.create(spec("acme", "other")))
	f.drain(http.MethodPost, client, `{"reason":"update"}`, http.StatusOK)
	f.clock.Advance(time.Second)
	if h := home(); !h.At.Equal(f.clock.Now()) || len(h.Deliveries) != 1 || string(h.Deliveries[0].ID) != d.ID || !h.MovesDeliveries || h.Runners != 1 ||
		!h.Drain.On || *h.Drain.Reason != "update" || h.Drain.Running != 1 {
		t.Errorf("with work: %+v", h)
	}
	_ = m.ws.CloseNow()
	// A dropped connection writes nothing to the log, so f.until would not wake for it: wait on the
	// condition itself, with no sleep.
	for deadline := time.After(30 * time.Second); home().Runners != 0; runtime.Gosched() {
		select {
		case <-deadline:
			t.Fatal("still not: no runner")
		default:
		}
	}
}

// The files of the app need no session, and only the addresses of the app have them.
func TestThePage(t *testing.T) {
	f := start(t, hub.Limits{}, withBrowsers)
	asPage := func(r *http.Request) { // such as from a link in another page
		r.Header.Del("Origin")
		r.Header.Set("Sec-Fetch-Site", "cross-site")
	}
	for _, way := range []func(*http.Request){asPage, func(r *http.Request) { viaTailnet("bob@example.com")(r); asPage(r) }} {
		resp := f.fromPage(http.MethodGet, "/", "", way)
		// Without make web there is no app, and the Hub says so.
		if built := resp.StatusCode == http.StatusOK; !built && resp.StatusCode != http.StatusNotFound {
			t.Errorf("the page: %d", resp.StatusCode)
		}
		if policy := resp.Header.Get("Content-Security-Policy"); !strings.HasPrefix(policy, "default-src 'none'; script-src 'self';") {
			t.Errorf("the policy is %q", policy)
		}
	}
	elsewhere := func(r *http.Request) { r.Host = "evil.example" }
	for _, path := range []string{"/", "/app/app.js"} {
		if got := f.fromPage(http.MethodGet, path, "", elsewhere).StatusCode; got != http.StatusForbidden {
			t.Errorf("%s at another address: %d", path, got)
		}
	}
	for _, path := range []string{"/app/.gitignore", "/app/", "/other"} {
		if got := f.fromPage(http.MethodGet, path, "").StatusCode; got != http.StatusNotFound {
			t.Errorf("%s: %d", path, got)
		}
	}
}
