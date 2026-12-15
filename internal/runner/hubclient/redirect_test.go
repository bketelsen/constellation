package hubclient_test

import (
	"crypto/rand"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/runner/hubclient"
)

// lines is a log that a test reads line by line.
type lines chan string

func (l lines) Write(p []byte) (int, error) {
	l <- string(p)
	return len(p), nil
}

// The server that the Hub's URL redirects to gets no request at all.
func TestTokenFollowsNoRedirect(t *testing.T) {
	follow := func(*http.Request, []*http.Request) error { return nil }
	for name, tc := range map[string]struct {
		host   string // of the second server; the first one has 127.0.0.1
		tls    bool
		caller func(*http.Request, []*http.Request) error // CheckRedirect
	}{
		"TLS to plain HTTP on the same host":                   {"127.0.0.1", true, nil},
		"TLS to plain HTTP, and the caller's client allows it": {"127.0.0.1", true, follow},
		"another host": {"localhost", true, nil},
		"another host, and the caller's allows it": {"localhost", true, follow},
		"the same host, without a caller's client": {"127.0.0.1", false, nil},
	} {
		t.Run(name, func(t *testing.T) {
			reached := make(chan string, 1)
			second := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				reached <- r.Header.Get("Authorization")
			}))
			defer second.Close()
			to := strings.Replace(second.URL, "127.0.0.1", tc.host, 1)
			first := httptest.NewUnstartedServer(http.RedirectHandler(to, http.StatusTemporaryRedirect))
			defer first.Close()
			cfg := hubclient.Config{Token: rand.Text(), Hello: hello(string(newID()), 1), Clock: clock.NewFake(epoch)}
			if tc.tls {
				first.StartTLS()
				cfg.HTTPClient = first.Client()
				cfg.HTTPClient.CheckRedirect = tc.caller
			} else {
				first.Start()
			}
			log := make(lines, 1)
			cfg.URL, cfg.Logger = first.URL, slog.New(slog.NewTextHandler(log, nil))
			client(t, cfg)

			// The client logs why it has no connection, after the whole dial.
			line := get(t, log, "log line")
			select {
			case header := <-reached:
				t.Errorf("the second server got a request, with the token: %t", strings.Contains(header, cfg.Token))
			default:
			}
			if !strings.Contains(line, "redirect (307), which is not followed") || strings.Contains(line, cfg.Token) {
				t.Errorf("the log says %q", line)
			}
		})
	}
}
