package hub_test

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/bketelsen/constellation/internal/hub"
	"github.com/bketelsen/constellation/internal/hub/push"
	"github.com/bketelsen/constellation/pkg/schema/api"
)

// service is a push service that answers with its status and counts.
type service struct{ status, asked int }

func (s *service) RoundTrip(r *http.Request) (*http.Response, error) {
	s.asked++
	return &http.Response{StatusCode: s.status, Body: http.NoBody, Request: r}, nil
}

func TestABrowserTurnsNotificationsOn(t *testing.T) {
	f := start(t, hub.Limits{}, withBrowsers)
	phone, laptop := with(f.pair("phone")), with(f.pair("laptop"))
	if got := f.fromPage("GET", "/v1/push", "", phone).StatusCode; got != 404 {
		t.Errorf("a Hub without notifications: %d", got)
	}
	apple := &service{status: 201}
	var err error
	f.hub.Push, err = push.New(context.Background(), f.db, f.clock, slog.New(slog.DiscardHandler), apple)
	f.ok(err)
	endpoint := func(who func(*http.Request)) string {
		t.Helper()
		var state api.PushState
		resp := f.fromPage("GET", "/v1/push", "", who)
		f.ok(json.NewDecoder(resp.Body).Decode(&state))
		if resp.StatusCode != 200 || state.Key != f.hub.Push.Key() {
			t.Errorf("status %d, %+v", resp.StatusCode, state)
		}
		return strings.Join(state.Endpoints, " ")
	}
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	f.ok(err)
	public, secret := base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes()), base64.RawURLEncoding.EncodeToString(make([]byte, 16))
	body := func(at, public string) string {
		return fmt.Sprintf(`{"endpoint":%q,"publicKey":%q,"auth":%q}`, at, public, secret)
	}
	const good = "https://web.push.apple.com/x"
	for name, c := range map[string]struct {
		body   string
		status int
		answer int
	}{
		"no body":        {``, 400, 201},
		"another host":   {body("https://10.0.0.1/x", public), 400, 201},
		"a wrong key":    {body(good, "AAAA"), 400, 201},
		"half a letter":  {body(good, "A"), 400, 201},
		"the service no": {body(good, public), 502, 403},
		"it has ended":   {body(good, public), 502, 410},
	} {
		apple.status = c.answer
		if got := f.fromPage("POST", "/v1/push", c.body, phone).StatusCode; got != c.status {
			t.Errorf("%s: %d, want %d", name, got, c.status)
		}
	}
	if got := endpoint(phone); got != "" || apple.asked != 2 {
		t.Errorf("after refusals: %q, %d requests", got, apple.asked)
	}
	apple.status = 201
	if got := f.fromPage("POST", "/v1/push", body(good, public), phone).StatusCode; got != 204 {
		t.Errorf("on: %d", got)
	}
	if got := [2]string{endpoint(phone), endpoint(laptop)}; got != [2]string{good, ""} {
		t.Errorf("on at %q", got)
	}

	// The service has taken it, and the Hub cannot store it.
	raw, err := sql.Open("sqlite", f.path)
	f.ok(err)
	defer raw.Close() //nolint:errcheck // the test ends
	_, err = raw.ExecContext(t.Context(), "CREATE TRIGGER no BEFORE INSERT ON push_subscriptions BEGIN SELECT RAISE(ABORT, 'no'); END")
	f.ok(err)
	if got := f.fromPage("POST", "/v1/push", body(good+"1", public), laptop).StatusCode; got != 500 || endpoint(laptop) != "" {
		t.Errorf("not stored: %d", got)
	}
	_, err = raw.ExecContext(t.Context(), "DROP TRIGGER no")
	f.ok(err)

	// Only a browser can, and only for itself.
	client := func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+f.client("cli")) }
	if got := f.fromPage("DELETE", "/v1/push", "", client).StatusCode; got != 403 {
		t.Errorf("a client token: %d", got)
	}
	end := `{"endpoint":"` + good + `"}`
	if got := f.fromPage("DELETE", "/v1/push", end, laptop).StatusCode; got != 204 || endpoint(phone) != good {
		t.Errorf("off by another browser: %d", got)
	}
	// An app that was installed from the browser has the same session.
	if got := f.fromPage("POST", "/v1/push", body(good+"2", public), phone).StatusCode; got != 204 || endpoint(phone) != good+" "+good+"2" {
		t.Errorf("on in the app: %d, %s", got, endpoint(phone))
	}
	if got := f.fromPage("DELETE", "/v1/push", end, phone).StatusCode; got != 204 || endpoint(phone) != good+"2" {
		t.Errorf("off: %d, %s", got, endpoint(phone))
	}
}
