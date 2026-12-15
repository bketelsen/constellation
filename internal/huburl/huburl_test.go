package huburl_test

import (
	"strings"
	"testing"

	"github.com/bketelsen/constellation/internal/huburl"
)

func TestParseSchemes(t *testing.T) {
	for _, tc := range []struct {
		url     string
		wantErr string
	}{
		{"https://hub.example", ""},
		{"wss://hub.example", ""},
		{"https://127.0.0.1:8484", ""},
		{"wss://localhost:8484", ""},
		{"http://127.0.0.1:8484", ""},
		{"http://localhost:8484", ""},
		{"http://LOCALHOST:8484", ""},
		{"http://[::1]:8484", ""},
		{"ws://127.0.0.1:8484", ""},
		{"ws://localhost:8484", ""},
		{"ws://[::1]:8484", ""},
		{"http://hub.example", "plaintext http URL for non-loopback host \"hub.example\" is refused"},
		{"ws://hub.example", "plaintext ws URL for non-loopback host \"hub.example\" is refused"},
		{"http://127.0.0.1.evil.example", "plaintext http URL for non-loopback host \"127.0.0.1.evil.example\" is refused"},
		{"http://192.0.2.1:8484", "plaintext http URL for non-loopback host \"192.0.2.1\" is refused"},
		{"ws://[2001:db8::1]:8484", "plaintext ws URL for non-loopback host \"2001:db8::1\" is refused"},
		{"ftp://hub.example", "scheme \"ftp\" is not supported"},
		{"http:///no-host", `needs a host`},
		{"", "hub URL is required"},
	} {
		t.Run(tc.url, func(t *testing.T) {
			u, err := huburl.Parse(tc.url)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("Parse(%q) returned %v", tc.url, err)
				}
				if u == nil || u.Hostname() == "" {
					t.Fatalf("Parse(%q) returned %v", tc.url, u)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Parse(%q) returned %v, want error containing %q", tc.url, err, tc.wantErr)
			}
			if (strings.Contains(tc.wantErr, "refused") || strings.Contains(tc.wantErr, "not supported")) &&
				!strings.Contains(err.Error(), "loopback") {
				t.Errorf("error %q does not explain the loopback rule", err)
			}
		})
	}
}
