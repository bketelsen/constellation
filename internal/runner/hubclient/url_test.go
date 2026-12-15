package hubclient_test

import (
	"log/slog"
	"strings"
	"testing"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/runner/hubclient"
)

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
