package hub_test

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bketelsen/constellation/internal/hub"
	"github.com/bketelsen/constellation/internal/hub/auth"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/wire"
)

const conversation = "0193d1f2-0000-4000-8000-000000000001"

// startChat is a Hub with the chief's service, which the test plays.
func startChat(t *testing.T, service http.HandlerFunc) *fixture {
	socket := filepath.Join(t.TempDir(), "s")
	if service != nil {
		ln, err := (&net.ListenConfig{}).Listen(context.Background(), "unix", socket)
		if err != nil {
			t.Fatal(err)
		}
		s := &httptest.Server{Listener: ln, Config: &http.Server{Handler: service}} //nolint:gosec // only this test asks it
		s.Start()
		t.Cleanup(s.Close)
	}
	return start(t, hub.Limits{}, func(c *hub.Config) { withBrowsers(c); c.Chat = socket })
}

func text(t *testing.T, resp *http.Response) string {
	t.Helper()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestTheChatGoesToTheService(t *testing.T) {
	var got []string
	f := startChat(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got = append(got, r.Method+" "+r.URL.Path+" "+string(body))
		if len(r.Cookies()) > 0 || r.Header.Get("Origin") != "" {
			t.Error("the service gets the session of the browser")
		}
		_, _ = io.WriteString(w, `{"conversations":[{"id":"`+conversation+`","title":"<b>Hi</b>","at":"2026-12-16T12:00:00Z"}],"model":"opus","works":"`+conversation+`"}`)
	})
	phone := with(f.pair("phone"))
	resp := f.fromPage(http.MethodGet, "/v1/chat", "", phone)
	var c api.Chat
	f.ok(wire.API.Decode([]byte(text(t, resp)), &c))
	if resp.Header.Get("Content-Type") != "application/json" || c.State.Model != "opus" || *c.State.Works != conversation || c.State.Conversations[0].Title != "<b>Hi</b>" {
		t.Errorf("%v, %+v", resp.Header, c)
	}
	for path, body := range map[string]string{"/v1/chat/" + conversation + "/messages": `{"id":"a","text":"Go"}`, "/v1/chat/" + conversation + "/stop": `{}`, "/v1/chat/model": `{"model":"sonnet"}`, "/v1/chat/..%2Fx/stop": `{"x":1}`} {
		got = nil
		if resp := f.fromPage(http.MethodPost, path, body, phone); resp.StatusCode != http.StatusOK || strings.TrimSpace(text(t, resp)) != "{}" {
			t.Errorf("%s: %d", path, resp.StatusCode)
		}
		want := strings.Replace(strings.TrimPrefix(path, "/v1/chat/"), conversation, "conversations/"+conversation, 1)
		if want == "..%2Fx/stop" {
			want = "conversations/../x/stop" // one name, which the service does not know
		}
		if len(got) != 1 || got[0] != "POST /"+want+" "+body {
			t.Errorf("%s: %q", path, got)
		}
	}
	// Only a paired browser gets there, and only from the page of the Hub.
	got = nil
	token, err := auth.NewClient(context.Background(), f.db, "cli")
	f.ok(err)
	for status, edit := range map[int][]func(*http.Request){
		401: {}, 403: {func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token) }}, 415: {phone, func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }},
	} {
		if resp := f.fromPage(http.MethodPost, "/v1/chat/"+conversation+"/messages", `{"id":"a","text":"Go"}`, edit...); resp.StatusCode != status || len(got) > 0 {
			t.Errorf("%d instead of %d, and the service got %q", resp.StatusCode, status, got)
		}
	}
}

// The session can do what it wants with the service, so nothing of it becomes a page of the Hub.
func TestWhatTheServiceSaysIsOnlyText(t *testing.T) {
	status, body := 0, ""
	f := startChat(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Set-Cookie", "a=b")
		w.Header().Set("Location", "https://example.com")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	})
	phone := with(f.pair("phone"))
	for _, c := range []struct {
		status int
		body   string
		get    int
		post   int
	}{
		{200, "<script>", 502, 200}, {200, `{"conversations":[],"model":"opus","more":1}`, 502, 200}, {400, "no", 400, 400}, {404, "no", 404, 404}, {409, "no", 409, 409},
		{401, "no", 500, 500}, {403, "no", 500, 500}, {302, "no", 500, 500}, {500, "", 500, 500},
	} {
		status, body = c.status, c.body
		for _, resp := range []struct {
			*http.Response
			want int
		}{{f.fromPage(http.MethodGet, "/v1/chat", "", phone), c.get}, {f.fromPage(http.MethodPost, "/v1/chat/model", "{}", phone), c.post}, {f.fromPage(http.MethodGet, "/v1/chat/"+conversation+"/events", "", phone), c.post}} {
			kind := resp.Header.Get("Content-Type")
			if resp.StatusCode != resp.want || strings.Contains(kind, "html") || len(resp.Cookies()) > 0 || resp.Header.Get("Location") != "" {
				t.Errorf("%d %q: %d, %v", c.status, c.body, resp.StatusCode, resp.Header)
			}
		}
	}
}

// With 502 the service has not got the request, and with 500 nobody knows.
func TestTheServiceIsAway(t *testing.T) {
	f := startChat(t, nil)
	phone := with(f.pair("phone"))
	for _, r := range [][2]string{{http.MethodGet, "/v1/chat"}, {http.MethodPost, "/v1/chat/model"}, {http.MethodGet, "/v1/chat/" + conversation + "/events"}} {
		if resp := f.fromPage(r[0], r[1], "{}", phone); resp.StatusCode != http.StatusBadGateway || !strings.Contains(text(t, resp), "does not answer") {
			t.Errorf("%v: %d", r, resp.StatusCode)
		}
	}
	f = startChat(t, func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) })
	if resp := f.fromPage(http.MethodPost, "/v1/chat/model", "{}", with(f.pair("phone"))); resp.StatusCode != http.StatusInternalServerError {
		t.Errorf("cut off: %d", resp.StatusCode)
	}
	f = start(t, hub.Limits{}, withBrowsers)
	if resp := f.fromPage(http.MethodGet, "/v1/chat", "", with(f.pair("phone"))); resp.StatusCode != http.StatusNotFound {
		t.Errorf("without one: %d", resp.StatusCode)
	}
}

func TestTheEventsOfAChat(t *testing.T) {
	more, after := make(chan string), ""
	f := startChat(t, func(w http.ResponseWriter, r *http.Request) {
		after = r.Header.Get("Last-Event-ID")
		for part := range more {
			_, _ = io.WriteString(w, part)
			_ = http.NewResponseController(w).Flush()
		}
	})
	defer close(more)
	phone := f.pair("phone")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Host = local
		f.hub.Handler().ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	r, err := http.NewRequestWithContext(context.Background(), http.MethodGet, server.URL+"/v1/chat/"+conversation+"/events", nil)
	f.ok(err)
	with(phone)(r)
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	r.Header.Set("Last-Event-ID", "7")
	go func() { more <- "id: 8\ndata: {}\n\n" }()
	resp, err := http.DefaultClient.Do(r)
	f.ok(err)
	defer resp.Body.Close() //nolint:errcheck // the test ends
	lines := bufio.NewReader(resp.Body)
	line, err := lines.ReadString('\n')
	if err != nil || line != "id: 8\n" || resp.Header.Get("Content-Type") != "text/event-stream" || after != "7" {
		t.Fatalf("%q, %v, %v, after %q", line, err, resp.Header, after)
	}
	// The owner puts the browser out, and it gets nothing more.
	f.ok(f.db.Revoke(context.Background(), "browser", "phone"))
	more <- "id: 9\ndata: secret\n\n"
	if rest, _ := io.ReadAll(lines); strings.Contains(string(rest), "secret") {
		t.Errorf("after the end of its session: %q", rest)
	}
}
