package hubclient_test

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/runner/hubclient"
)

type wrappedTransport struct{ next http.RoundTripper }

func (w wrappedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return w.next.RoundTrip(r)
}

func TestNewRefusesPlaintextHubURL(t *testing.T) {
	for _, raw := range []string{"http://hub.example", "ws://hub.example"} {
		cfg := hubclient.Config{URL: raw, Token: "t", Hello: hello(string(newID()), 1),
			Executor: make(executor, 1), Clock: clock.NewFake(epoch), Logger: slog.New(slog.DiscardHandler)}
		c, err := hubclient.New(cfg)
		if err == nil || c != nil {
			t.Fatalf("New(%q) returned %v, %v; want a refusal", raw, c, err)
		}
		if !strings.Contains(err.Error(), "plaintext") || !strings.Contains(err.Error(), "loopback") {
			t.Errorf("New(%q) returned %q, want a clear plaintext error", raw, err)
		}
	}
	for _, raw := range []string{"http://127.0.0.1:8484", "ws://localhost:8484", "https://hub.example", "wss://hub.example"} {
		cfg := hubclient.Config{URL: raw, Token: "t", Hello: hello(string(newID()), 1),
			Executor: make(executor, 1), Clock: clock.NewFake(epoch), Logger: slog.New(slog.DiscardHandler)}
		if _, err := hubclient.New(cfg); err != nil {
			t.Errorf("New(%q) returned %v", raw, err)
		}
	}
}

func TestPlaintextLoopbackDoesNotUseProxy(t *testing.T) {
	for name, wrap := range map[string]func(*url.URL) http.RoundTripper{
		"plain transport": func(u *url.URL) http.RoundTripper {
			return &http.Transport{Proxy: http.ProxyURL(u)}
		},
		"wrapped transport": func(u *url.URL) http.RoundTripper {
			return wrappedTransport{next: &http.Transport{Proxy: http.ProxyURL(u)}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			proxyHit := make(chan *http.Request, 1)
			proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				proxyHit <- r
				http.Error(w, "proxy", http.StatusBadGateway)
			}))
			defer proxy.Close()
			proxyURL, err := url.Parse(proxy.URL)
			if err != nil {
				t.Fatal(err)
			}
			f := newFakeHub(t)
			cfg := hubclient.Config{URL: f.url, Token: "a-token", Hello: hello(string(newID()), 1),
				Clock: clock.NewFake(epoch), Logger: slog.New(slog.DiscardHandler),
				HTTPClient: &http.Client{Transport: wrap(proxyURL)}}
			client(t, cfg)
			f.welcome()
			select {
			case r := <-proxyHit:
				t.Fatalf("the proxy received %s with Authorization %q", r.URL, r.Header.Get("Authorization"))
			default:
			}
		})
	}
}

func TestPlaintextLoopbackWithWrappedDefaultTransport(t *testing.T) {
	old := http.DefaultTransport
	http.DefaultTransport = wrappedTransport{next: old}
	defer func() { http.DefaultTransport = old }()
	f := newFakeHub(t)
	cfg := hubclient.Config{URL: f.url, Token: "a-token", Hello: hello(string(newID()), 1),
		Clock: clock.NewFake(epoch), Logger: slog.New(slog.DiscardHandler)}
	client(t, cfg)
	f.welcome()
}
