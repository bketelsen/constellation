package huburl

import (
	"net/http"
	"testing"
	"time"
)

func TestClientNeverLeaksTheToken(t *testing.T) {
	proxied := &http.Transport{Proxy: http.ProxyFromEnvironment}
	caller := &http.Client{Transport: proxied, Timeout: time.Minute}
	for raw, direct := range map[string]bool{
		"http://127.0.0.1:8484": true, "ws://localhost:8484": true, "HTTP://[::1]": true,
		"https://hub.example": false, "wss://127.0.0.1": false,
	} {
		u, err := Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		for _, given := range []*http.Client{nil, caller} {
			c := Client(u, given)
			if err := c.CheckRedirect(nil, nil); err != http.ErrUseLastResponse {
				t.Errorf("%s: a redirect is followed: %v", raw, err)
			}
			if !direct {
				if given != nil && c.Transport != proxied {
					t.Errorf("%s: the caller's transport is not used", raw)
				}
				continue
			}
			tr, ok := c.Transport.(*http.Transport)
			if !ok || tr == proxied || tr.Proxy != nil || tr.DialContext == nil || tr.MaxIdleConns != 100 || tr.IdleConnTimeout != 90*time.Second {
				t.Errorf("%s: transport is %+v, want a direct one with the default limits", raw, c.Transport)
			}
		}
	}
	if caller.CheckRedirect != nil {
		t.Error("the caller's client changed")
	}
	if d := loopbackDialer(); d.Timeout != 30*time.Second || d.KeepAlive != 30*time.Second {
		t.Errorf("the dialer has %v and %v, want 30s", d.Timeout, d.KeepAlive)
	}
}
