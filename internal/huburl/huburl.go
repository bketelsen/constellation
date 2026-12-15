// Package huburl parses the Hub's base URL for clients. A token travels in a
// header with the connection, so plaintext is allowed only to a loopback host.
package huburl

import (
	"fmt"
	"net/netip"
	"net/url"
	"strings"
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
