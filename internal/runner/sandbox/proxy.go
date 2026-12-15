package sandbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"
)

// AnyHost in an allow list stands for every host with a public address. It is for a
// sandbox that has no agent and no sign-in.
const AnyHost = "*"

// maxTunnels is how many connections one sandbox has at a time. They use files of the
// runner's process.
const maxTunnels = 200

// Proxy lets one sandbox open connections to port 443 of the allowed hosts, and of no
// private address, whatever the name says. It does not look into them.
type Proxy struct {
	allowed []string
	logger  *slog.Logger
	server  *http.Server
	slots   chan struct{}
	lookup  func(ctx context.Context, host string) ([]netip.Addr, error)
	dial    func(ctx context.Context, address string) (net.Conn, error)

	mu     sync.Mutex
	closed bool
	open   map[net.Conn]struct{}
	denied []string
}

// Listen starts a proxy on a new socket. An allowed host is a name such as example.com,
// or *.example.com for all names below it.
func Listen(socket string, allowed []string, logger *slog.Logger) (*Proxy, error) {
	ln, err := net.Listen("unix", socket)
	if err != nil {
		return nil, fmt.Errorf("proxy: %w", err)
	}
	dialer := net.Dialer{Timeout: 10 * time.Second}
	p := &Proxy{allowed: allowed, logger: logger, slots: make(chan struct{}, maxTunnels), open: map[net.Conn]struct{}{},
		lookup: func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		},
		dial: func(ctx context.Context, address string) (net.Conn, error) {
			return dialer.DialContext(ctx, "tcp", address)
		}}
	p.server = &http.Server{Handler: p, ReadHeaderTimeout: 10 * time.Second, ErrorLog: slog.NewLogLogger(logger.Handler(), slog.LevelDebug)}
	go func() { _ = p.server.Serve(ln) }()
	return p, nil
}

// Close ends the proxy with all its connections.
func (p *Proxy) Close() {
	_ = p.server.Close()
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	for conn := range p.open {
		_ = conn.Close()
	}
}

// Denied returns the first hosts that the proxy has refused.
func (p *Proxy) Denied() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.denied)
}

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodConnect {
		p.deny(w, r.Host, "only https goes through this proxy")
		return
	}
	host, port, err := net.SplitHostPort(r.Host)
	if err != nil || port != "443" {
		p.deny(w, r.Host, "only port 443 is open")
		return
	}
	if host = strings.ToLower(strings.TrimSuffix(host, ".")); !p.allows(host) {
		p.deny(w, host, "this host is not on the task's list")
		return
	}
	select {
	case p.slots <- struct{}{}:
		defer func() { <-p.slots }()
	default:
		http.Error(w, "too many connections at once", http.StatusServiceUnavailable)
		return
	}
	far, err := p.connect(r.Context(), host)
	if errors.Is(err, errPrivate) {
		p.deny(w, host, err.Error())
		return
	}
	if err != nil {
		http.Error(w, "no connection: "+err.Error(), http.StatusBadGateway)
		return
	}
	near, buffered, err := http.NewResponseController(w).Hijack()
	if err != nil {
		_ = far.Close()
		return
	}
	if !p.keep(near, far) {
		return
	}
	defer p.forget(near, far)
	// What came right behind the request already belongs to the tunnel.
	early := make([]byte, buffered.Reader.Buffered())
	_, _ = buffered.Read(early)
	if _, err := near.Write([]byte("HTTP/1.1 200 OK\r\n\r\n")); err != nil {
		return
	}
	if _, err := far.Write(early); err != nil {
		return
	}
	join(near, far)
}

func (p *Proxy) allows(host string) bool {
	return slices.ContainsFunc(p.allowed, func(allowed string) bool {
		below, wild := strings.CutPrefix(allowed, "*")
		return allowed == AnyHost || host == allowed || wild && strings.HasSuffix(host, below)
	})
}

func (p *Proxy) deny(w http.ResponseWriter, host, why string) {
	http.Error(w, why, http.StatusForbidden)
	p.mu.Lock()
	defer p.mu.Unlock()
	if host = host[:min(len(host), 255)]; len(p.denied) < 20 && !slices.Contains(p.denied, host) {
		p.denied = append(p.denied, host)
		p.logger.Warn("a task asked for a host that it may not reach", "host", host, "reason", why)
	}
}

// keep remembers the connections of a tunnel, unless the proxy has ended.
func (p *Proxy) keep(conns ...net.Conn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, conn := range conns {
		if p.closed {
			_ = conn.Close()
		} else {
			p.open[conn] = struct{}{}
		}
	}
	return !p.closed
}

func (p *Proxy) forget(conns ...net.Conn) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, conn := range conns {
		_ = conn.Close()
		delete(p.open, conn)
	}
}

var errPrivate = errors.New("this host has a private address")

// connect looks the host up once and dials only what it has checked, so a name cannot
// get another address in between.
func (p *Proxy) connect(ctx context.Context, host string) (conn net.Conn, err error) {
	addrs, err := p.lookup(ctx, host)
	if err != nil {
		return nil, err
	}
	for _, addr := range addrs {
		if !public(addr) {
			return nil, errPrivate
		}
	}
	err = errors.New("the host has no address")
	for _, addr := range addrs {
		if conn, err = p.dial(ctx, net.JoinHostPort(addr.Unmap().String(), "443")); err == nil {
			return conn, nil
		}
	}
	return nil, err
}

// reserved has the networks that netip does not call private, from the registries of
// special addresses of IANA, with those that carry another address in them.
var reserved = func() (all []netip.Prefix) {
	for _, s := range []string{"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "198.18.0.0/15", "198.51.100.0/24",
		"203.0.113.0/24", "240.0.0.0/4", "::/96", "64:ff9b::/96", "64:ff9b:1::/48", "100::/64", "2001::/23", "2001:db8::/32", "2002::/16", "fec0::/10"} {
		all = append(all, netip.MustParsePrefix(s))
	}
	return all
}()

func public(addr netip.Addr) bool {
	addr = addr.Unmap().WithZone("")
	return addr.IsGlobalUnicast() && !addr.IsPrivate() && !slices.ContainsFunc(reserved, func(p netip.Prefix) bool { return p.Contains(addr) })
}
