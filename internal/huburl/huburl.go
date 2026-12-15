// Package huburl says how the runner and the command-line client may reach the
// Hub. A token travels in a header with the connection, so plaintext is allowed
// only to a loopback host, and neither a proxy nor a redirect gets the token.
package huburl

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

// Parse checks a Hub base URL. Only https and wss are accepted for a
// non-loopback host; http and ws are accepted only when the host is loopback.
func Parse(raw string) (*url.URL, error) {
	if raw == "" {
		return nil, fmt.Errorf("hub URL is required")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("hub URL is not valid: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	host := u.Hostname()
	if host == "" {
		return nil, fmt.Errorf("hub URL %q needs a host", raw)
	}
	switch scheme {
	case "https", "wss":
		return u, nil
	case "http", "ws":
		if !isLoopback(host) {
			return nil, fmt.Errorf("plaintext %s URL for non-loopback host %q is refused: use https or wss, or a loopback host", scheme, host)
		}
		return u, nil
	default:
		return nil, fmt.Errorf("hub URL scheme %q is not supported: use https or wss, or http/ws for a loopback host", u.Scheme)
	}
}

func isLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.IsLoopback()
}

// Client returns an HTTP client for the Hub at u, which Parse has returned. It
// keeps the caller's client, which may be nil, but for two things:
//
//   - It follows no redirect, because one could take the token to another server
//     or out of TLS.
//   - Plaintext to loopback goes over a direct transport of its own, because a
//     proxy from the environment or from the caller must not see the token.
func Client(u *url.URL, caller *http.Client) *http.Client {
	var client http.Client
	if caller != nil {
		client = *caller
	}
	if scheme := strings.ToLower(u.Scheme); scheme == "http" || scheme == "ws" {
		client.Transport = loopbackTransport()
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &client
}

// loopbackDialer and loopbackTransport keep the limits of the default transport.
func loopbackDialer() *net.Dialer {
	return &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
}

func loopbackTransport() *http.Transport {
	return &http.Transport{DialContext: loopbackDialer().DialContext, MaxIdleConns: 100, IdleConnTimeout: 90 * time.Second}
}

// TokenID returns the id in a token of this kind, client or runner. Only the Hub
// can tell whether the token is valid.
func TokenID(token, kind string) (id string, ok bool) {
	// cst_<kind>_<id>_<secret>
	parts := strings.SplitN(token, "_", 4)
	if len(parts) != 4 || parts[0] != "cst" || parts[1] != kind {
		return "", false
	}
	return parts[2], true
}
