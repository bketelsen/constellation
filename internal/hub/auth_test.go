package hub_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"

	"github.com/coder/websocket"

	"github.com/bketelsen/constellation/internal/hub"
	"github.com/bketelsen/constellation/internal/hub/auth"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/internal/runnerproto"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/runner"
)

func (f *fixture) client(name string) string {
	f.t.Helper()
	token, err := auth.NewClient(context.Background(), f.db, name)
	f.ok(err)
	return token
}

// status asks both endpoints with a token and returns their HTTP statuses, 101
// for an open runner connection.
func (f *fixture) status(header string) (runnerStatus, clientStatus int) {
	f.t.Helper()
	ask := func(path string, more map[string]string) int {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.url+path, nil)
		f.ok(err)
		if header != "" {
			req.Header.Set("Authorization", header)
		}
		for k, v := range more {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		f.ok(err)
		defer resp.Body.Close() //nolint:errcheck // nothing more to read
		if got := resp.Header.Get("WWW-Authenticate"); (got == "Bearer") != (resp.StatusCode == http.StatusUnauthorized) {
			f.t.Errorf("%s: status %d with WWW-Authenticate %q", path, resp.StatusCode, got)
		}
		return resp.StatusCode
	}
	return ask(runnerproto.Path, map[string]string{"Connection": "Upgrade", "Upgrade": "websocket", "Sec-WebSocket-Version": "13",
		"Sec-WebSocket-Key": "dGhlIHNhbXBsZSBub25jZQ==", "Sec-WebSocket-Protocol": runnerproto.SubprotocolV1}), ask("/v1/events", nil)
}

func TestTokens(t *testing.T) {
	ctx := context.Background()
	f := start(t, hub.Limits{})
	client := f.client("laptop")
	m := f.register("a", 1, store.Trust{})
	revoked, revokedRunner := f.client("old"), f.register("old", 1, store.Trust{})
	f.ok(f.db.Revoke(ctx, auth.Client, "old"))
	f.ok(f.db.Revoke(ctx, auth.Runner, "old"))

	for _, tc := range []struct {
		name, header   string
		runner, client int
	}{
		{"client token", "Bearer " + client, 403, 200},
		{"runner token", "Bearer " + m.token, 101, 403},
		{"missing", "", 401, 401},
		{"wrong", "Bearer " + client[:len(client)-1] + "!", 401, 401},
		{"revoked client token", "Bearer " + revoked, 401, 401},
		{"revoked runner token", "Bearer " + revokedRunner.token, 401, 401},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if r, c := f.status(tc.header); r != tc.runner || c != tc.client {
				t.Errorf("runner endpoint %d, client endpoint %d, want %d and %d", r, c, tc.runner, tc.client)
			}
		})
	}

	// Neither the log nor the database file holds a token or its secret part.
	f.stop()
	stored := readDatabase(t, f.path)
	for _, token := range []string{client, m.token, revoked, revokedRunner.token} {
		secret := strings.SplitN(token, "_", 4)[3]
		if strings.Contains(f.log.String(), secret) || strings.Contains(stored, secret) {
			t.Errorf("a token of kind %s was logged or stored", strings.Split(token, "_")[1])
		}
	}
	if !strings.Contains(f.log.String(), "request refused") {
		t.Error("refusals are not logged")
	}
}

func TestRevokingATokenEndsItsConnections(t *testing.T) {
	ctx := context.Background()
	f := start(t, hub.Limits{})
	m := f.connected("a", 1)
	task := f.create(spec("acme", "web"))
	lease := m.accept(task).LeaseID
	stream := f.listen(f.client("laptop"), "", "stream=none")
	stream.expectComment(": connected")
	f.ok(f.db.Revoke(ctx, auth.Runner, "a"))
	f.ok(f.db.Revoke(ctx, auth.Client, "laptop"))

	m.send(runner.TaskDone{LeaseID: lease, Status: runner.TaskDoneStatusDone, Summary: "x", Artifacts: []string{}})
	m.expectClosed("revoked token")
	if got := f.task(task); got.Summary != "" {
		t.Errorf("a revoked runner finished the task: %+v", got)
	}
	f.create(spec("acme", "web")) // any event wakes the stream
	stream.expectEnd()
}

func TestHello(t *testing.T) {
	// with sends a hello that has one more field.
	with := func(field, value string) func(*fixture, *machine) {
		return func(f *fixture, m *machine) {
			raw, err := runnerproto.Encode(m.hello())
			f.ok(err)
			var msg map[string]any
			f.ok(json.Unmarshal(raw, &msg))
			var claim any
			f.ok(json.Unmarshal([]byte(value), &claim))
			msg["data"].(map[string]any)[field] = claim
			raw, err = json.Marshal(msg)
			f.ok(err)
			f.ok(m.ws.Write(context.Background(), websocket.MessageText, raw))
		}
	}
	for name, tc := range map[string]struct {
		send func(*fixture, *machine)
		text string
	}{
		"claims isolation":  {with("isolation", `"sandbox"`), "additional properties 'isolation' not allowed"},
		"claims trust":      {with("trust", `{"isolation":"sandbox"}`), "additional properties 'trust' not allowed"},
		"claims owners":     {with("owners", `["acme"]`), "additional properties 'owners' not allowed"},
		"claims an allow":   {with("allowList", `{"owners":["acme"]}`), "additional properties 'allowList' not allowed"},
		"another runner id": {func(_ *fixture, m *machine) { h := m.hello(); h.RunnerID = newID(); m.send(h) }, "another runner id"},
		"two runner ids": {func(f *fixture, m *machine) { // a parser that keeps the last one would accept it
			raw, err := runnerproto.Encode(m.hello())
			f.ok(err)
			twice := strings.Replace(string(raw), `"runnerId":`, `"runnerId":"`+string(newID())+`","runnerId":`, 1)
			f.ok(m.ws.Write(context.Background(), websocket.MessageText, []byte(twice)))
		}, "duplicate object key"},
		"not a hello": {func(_ *fixture, m *machine) { m.send(runner.Heartbeat{Leases: []events.Ulid{}}) }, "must be hello"},
		"not JSON": {func(f *fixture, m *machine) {
			f.ok(m.ws.Write(context.Background(), websocket.MessageText, []byte("hi")))
		}, "invalid character"},
		"a second hello too": {func(_ *fixture, m *machine) { m.send(m.hello()); expect[runner.Welcome](m); m.send(m.hello()) }, "does not take"},
	} {
		t.Run(name, func(t *testing.T) {
			f := start(t, hub.Limits{})
			m := f.register("a", 1, store.Trust{})
			ws, _, err := f.dial(m.token)
			f.ok(err)
			defer ws.CloseNow() //nolint:errcheck // the Hub closed it
			m.ws = ws
			tc.send(f, m)
			if _, err := m.read(); websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
				t.Errorf("connection ended with %v, want a policy violation", err)
			}
			f.stop()
			if !strings.Contains(f.log.String(), tc.text) {
				t.Errorf("the log has no %q:\n%s", tc.text, f.log)
			}
		})
	}
}

type slowListener struct {
	net.Listener
	release chan struct{}
}

func (l slowListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	return slowConn{c, l.release}, err
}

// slowConn sends the welcome, but that write does not return until release.
type slowConn struct {
	net.Conn
	release chan struct{}
}

func (c slowConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	if bytes.Contains(p, []byte(`"type":"welcome"`)) {
		<-c.release
	}
	return n, err
}

// The Hub refuses a runner while its last write is not over. The runner must
// learn the reason, or it would connect again.
func TestRefusalArrivesDuringAWrite(t *testing.T) {
	f := start(t, hub.Limits{})
	srv := httptest.NewUnstartedServer(f.hub.Handler())
	release := make(chan struct{})
	srv.Listener = slowListener{srv.Listener, release}
	srv.Start()
	defer srv.Close()
	f.url = srv.URL
	m := f.connected("a", 1)
	m.send(m.hello()) // a second one
	for !strings.Contains(f.log.String(), "runner disconnected") {
		runtime.Gosched()
	}
	close(release)
	m.expectClosed("does not take")
}

func TestHubWantsTheSubprotocol(t *testing.T) {
	f := start(t, hub.Limits{})
	m := f.register("a", 1, store.Trust{})
	for _, protocols := range [][]string{nil, {"constellation.runner.v3"}} {
		_, resp, err := websocket.Dial(context.Background(), f.url+runnerproto.Path, &websocket.DialOptions{
			Subprotocols: protocols, HTTPHeader: http.Header{"Authorization": {"Bearer " + m.token}}})
		if err == nil || resp == nil || resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%v: %v, %v", protocols, resp, err)
		}
	}
	for _, tc := range []struct {
		protocols []string
		want      string
	}{
		{[]string{runnerproto.SubprotocolV1}, runnerproto.SubprotocolV1},
		{runnerproto.Subprotocols, runnerproto.SubprotocolV2},
	} {
		ws, _, err := websocket.Dial(context.Background(), f.url+runnerproto.Path, &websocket.DialOptions{
			Subprotocols: tc.protocols, HTTPHeader: http.Header{"Authorization": {"Bearer " + m.token}}})
		if err != nil {
			t.Errorf("%v: %v", tc.protocols, err)
			continue
		}
		if got := ws.Subprotocol(); got != tc.want {
			t.Errorf("%v negotiated %q, want %q", tc.protocols, got, tc.want)
		}
		_ = ws.CloseNow()
	}
}
