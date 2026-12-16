package hub_test

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bketelsen/constellation/internal/hub"
	"github.com/bketelsen/constellation/internal/hub/auth"
)

const (
	local  = "localhost:8484"
	onTail = "constellation.example.ts.net"
)

// tailnet is the Hub's node: the user of a connection is its address.
type tailnet struct{ name string }

func (n tailnet) Name() string { return n.name }

func (n tailnet) User(_ context.Context, address string) (string, error) {
	if address == "unknown" {
		return "", errors.New("no such peer")
	}
	return address, nil
}

func withBrowsers(c *hub.Config) {
	c.Browsers = hub.Browsers{Local: []string{local, "127.0.0.1:8484"}, Tailnet: tailnet{onTail}, Users: []string{"ann@example.com"}}
}

// fromPage sends a request as a browser does, from the page of the Hub itself.
func (f *fixture) fromPage(method, path, body string, edit ...func(*http.Request)) *http.Response {
	f.t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Host = local
	r.Header.Set("Origin", "http://"+local)
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	r.Header.Set("Content-Type", "application/json")
	for _, e := range edit {
		e(r)
	}
	w := httptest.NewRecorder()
	f.hub.Handler().ServeHTTP(w, r)
	return w.Result()
}

func (f *fixture) code(name string) string {
	f.t.Helper()
	code, err := auth.NewPairing(context.Background(), f.db, name, f.clock.Now())
	f.ok(err)
	return code
}

// pair pairs a browser and returns its cookie.
func (f *fixture) pair(name string, edit ...func(*http.Request)) *http.Cookie {
	f.t.Helper()
	resp := f.fromPage(http.MethodPost, "/v1/session", `{"code":"`+f.code(name)+`"}`, edit...)
	if resp.StatusCode != http.StatusOK || len(resp.Cookies()) != 1 {
		f.t.Fatalf("status %d, cookies %v", resp.StatusCode, resp.Cookies())
	}
	return resp.Cookies()[0]
}

func with(c *http.Cookie) func(*http.Request) {
	return func(r *http.Request) { r.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value}) }
}

func viaTailnet(user string) func(*http.Request) {
	return func(r *http.Request) {
		r.Host, r.TLS, r.RemoteAddr = onTail, &tls.ConnectionState{}, user
		r.Header.Set("Origin", "https://"+onTail)
	}
}

// A browser is paired with a code that works once and for ten minutes. It can then read, and change
// deliveries, and nothing else.
func TestPairABrowser(t *testing.T) {
	f := start(t, hub.Limits{}, withBrowsers)
	code := f.code("phone")
	trade := func(code string) int {
		return f.fromPage(http.MethodPost, "/v1/session", `{"code":"`+code+`"}`).StatusCode
	}
	if got := trade(code[:len(code)-1] + "!"); got != http.StatusUnauthorized {
		t.Errorf("a wrong code: %d", got)
	}
	if got := trade(code); got != http.StatusOK {
		t.Fatalf("the code after a wrong one: %d", got)
	}
	if got := trade(code); got != http.StatusUnauthorized {
		t.Errorf("the code again: %d", got)
	}
	late := f.code("tablet")
	f.clock.Advance(auth.PairingTime)
	if got := trade(late); got != http.StatusUnauthorized {
		t.Errorf("a code after its time: %d", got)
	}

	cookie := f.pair("laptop")
	if cookie.Name != "constellation" || !cookie.HttpOnly || cookie.Secure || cookie.SameSite != http.SameSiteStrictMode || cookie.Path != "/" || cookie.Domain != "" {
		t.Errorf("the cookie is %+v", cookie)
	}
	for request, want := range map[string]int{
		"GET /v1/deliveries":              http.StatusOK,
		"GET /v1/deliveries/none":         http.StatusNotFound,
		"GET /v1/snapshot":                http.StatusUnauthorized,
		"GET /v1/tasks":                   http.StatusUnauthorized,
		"POST /v1/tasks":                  http.StatusUnauthorized,
		"POST /v1/tasks/x/cancel":         http.StatusUnauthorized,
		"POST /v1/projects":               http.StatusUnauthorized,
		"GET /v1/projects/web":            http.StatusUnauthorized,
		"POST /v1/deliveries/x/retry":     http.StatusBadRequest,
		"POST /v1/deliveries/x/cancel":    http.StatusBadRequest,
		"POST /v1/drain":                  http.StatusUnauthorized,
		"DELETE /v1/drain":                http.StatusUnauthorized,
		"GET /v1/runner":                  http.StatusUnauthorized,
		"POST /v1/runner/git-access":      http.StatusUnauthorized,
		"GET /v1/home":                    http.StatusOK,
		"GET /v1/drain":                   http.StatusUnauthorized,
		"GET /v1/deliveries?with=nothing": http.StatusOK,
	} {
		method, path, _ := strings.Cut(request, " ")
		if got := f.fromPage(method, path, "{}", with(cookie)).StatusCode; got != want {
			t.Errorf("%s: %d, want %d", request, got, want)
		}
	}

	// The session is no token for the API, and a client's token is no session.
	bearer := func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+cookie.Value) }
	if got := f.fromPage(http.MethodGet, "/v1/deliveries", "", bearer).StatusCode; got != http.StatusForbidden {
		t.Errorf("the session as a token: %d", got)
	}
	token := &http.Cookie{Name: cookie.Name, Value: f.client("cli")}
	if got := f.fromPage(http.MethodGet, "/v1/deliveries", "", with(token)).StatusCode; got != http.StatusUnauthorized {
		t.Errorf("a client's token as the session: %d", got)
	}
	if log := f.log.String(); strings.Contains(log, code) || strings.Contains(log, cookie.Value) {
		t.Error("a code or a session is in the log")
	}
}

// Where the request came from decides before the session does.
func TestTheDoorForBrowsers(t *testing.T) {
	f := start(t, hub.Limits{}, withBrowsers)
	here, there := f.pair("here"), f.pair("there", viaTailnet("Ann@example.com"))
	if there.Name != "__Host-constellation" || !there.Secure || !there.HttpOnly || there.SameSite != http.SameSiteStrictMode || there.Path != "/" || there.Domain != "" {
		t.Errorf("the cookie on the tailnet is %+v", there)
	}
	header := func(name, value string) func(*http.Request) {
		return func(r *http.Request) {
			r.Header.Del(name)
			if value != "" {
				r.Header.Set(name, value)
			}
		}
	}
	type edits = []func(*http.Request)
	for name, c := range map[string]struct {
		edits       edits
		read, trade int
	}{
		"here":                        {edits{with(here)}, 200, 200},
		"there":                       {edits{viaTailnet("ann@example.com"), with(there)}, 200, 200},
		"opened by hand":              {edits{with(here), header("Origin", ""), header("Sec-Fetch-Site", "none")}, 200, 403},
		"an old browser":              {edits{with(here), header("Sec-Fetch-Site", "")}, 200, 200},
		"another name":                {edits{with(here), func(r *http.Request) { r.Host = "evil.example:8484" }}, 403, 403},
		"another port":                {edits{with(here), header("Origin", "http://localhost:1234"), header("Sec-Fetch-Site", "same-site")}, 403, 403},
		"another port, no origin":     {edits{with(here), header("Origin", ""), header("Sec-Fetch-Site", "same-site")}, 403, 403},
		"another site":                {edits{with(here), header("Origin", "https://evil.example"), header("Sec-Fetch-Site", "cross-site")}, 403, 403},
		"a page without an origin":    {edits{with(here), header("Origin", "null")}, 403, 403},
		"another user":                {edits{viaTailnet("bob@example.com"), with(there)}, 403, 403},
		"nobody knows who":            {edits{viaTailnet("unknown"), with(there)}, 403, 403},
		"the tailnet's name, no TLS":  {edits{viaTailnet("ann@example.com"), with(there), func(r *http.Request) { r.TLS = nil }}, 403, 403},
		"loopback's cookie elsewhere": {edits{viaTailnet("ann@example.com"), with(here)}, 401, 200},
		"no session":                  {nil, 401, 200},
	} {
		if got := f.fromPage(http.MethodGet, "/v1/deliveries", "", c.edits...).StatusCode; got != c.read {
			t.Errorf("%s: a read gives %d, want %d", name, got, c.read)
		}
		if got := f.fromPage(http.MethodPost, "/v1/session", `{"code":"`+f.code("new")+`"}`, c.edits...).StatusCode; got != c.trade {
			t.Errorf("%s: a pairing gives %d, want %d", name, got, c.trade)
		}
	}
	form := header("Content-Type", "text/plain")
	if got := f.fromPage(http.MethodPost, "/v1/session", `{"code":"`+f.code("new")+`"}`, form).StatusCode; got != http.StatusUnsupportedMediaType {
		t.Errorf("a body that a form can send: %d", got)
	}

	// Before the node is on the tailnet, and without one, nothing comes in there.
	for _, b := range []hub.Browsers{{Tailnet: tailnet{}, Users: []string{"ann@example.com"}}, {}} {
		f.hub.Browsers = b
		noName := func(r *http.Request) { r.Host = "" }
		for _, e := range []edits{{with(here)}, {viaTailnet("ann@example.com"), with(there)}, {viaTailnet("ann@example.com"), with(there), noName}} {
			if got := f.fromPage(http.MethodGet, "/v1/deliveries", "", e...).StatusCode; got != http.StatusForbidden {
				t.Errorf("with %+v: %d", b, got)
			}
		}
	}
}

// Revoking a browser, or pairing another one with its name, ends its session, also one with an
// open stream.
func TestTheEndOfASession(t *testing.T) {
	f := start(t, hub.Limits{}, withBrowsers)
	f.hub.Browsers.Local = append(f.hub.Browsers.Local, strings.TrimPrefix(f.url, "http://"))
	status := func(c *http.Cookie) int {
		return f.fromPage(http.MethodGet, "/v1/deliveries", "", with(c)).StatusCode
	}
	first := f.pair("phone")
	second := f.pair("phone")
	if status(first) != http.StatusUnauthorized || status(second) != http.StatusOK {
		t.Errorf("after a second pairing: the first %d, the second %d", status(first), status(second))
	}

	ctx, cancel := context.WithTimeout(context.Background(), patience)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.url+"/v1/events", nil)
	f.ok(err)
	with(second)(req)
	resp, err := http.DefaultClient.Do(req)
	f.ok(err)
	defer resp.Body.Close() //nolint:errcheck // the test is over
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("the stream: %d", resp.StatusCode)
	}
	f.ok(f.db.Revoke(ctx, auth.Browser, "phone"))
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		for s := bufio.NewScanner(resp.Body); s.Scan(); {
		}
	}()
	for open := true; open; {
		f.clock.Advance(time.Minute) // until the stream looks again
		select {
		case <-ended:
			open = false
		case <-ctx.Done():
			t.Fatal("the stream goes on")
		default:
		}
	}
	if got := status(second); got != http.StatusUnauthorized {
		t.Errorf("after the end: %d", got)
	}
	if err := f.db.Revoke(ctx, auth.Browser, "phone"); err == nil {
		t.Error("it can be revoked twice")
	}
}
