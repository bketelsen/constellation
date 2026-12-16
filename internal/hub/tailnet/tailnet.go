// Package tailnet gives the Hub an address of its own on the owner's tailnet, as a node inside
// the Hub's process (ADR-0021). It is the only package that imports tailscale.com. It follows
// the package of the same name in lodge.
package tailnet

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"tailscale.com/client/local"
	"tailscale.com/ipn"
	"tailscale.com/logtail"
	"tailscale.com/tsnet"
)

// Config says how the Hub joins the tailnet.
type Config struct {
	Name string // of the node, such as constellation
	// Dir keeps what the node is, with its private key. Start makes it for this user only.
	Dir string
	// Key is an auth key of the tailnet. Only a node that has no place there yet needs it.
	Key    string
	Logger *slog.Logger
	// Joined is called with the node's full name when it is on the tailnet. It can be nil.
	Joined func(name string)
}

// Node is the Hub's own node.
type Node struct {
	srv    *tsnet.Server
	client *local.Client
	log    *slog.Logger
	// leave ends the node. limit is how long Close waits for it.
	leave func() error
	limit time.Duration
	// certificate is Tailscale's for the name of the node, with its key; a test has its own.
	certificate func(ctx context.Context, name string) (cert, key []byte, err error)
	missing     sync.Once
	joined      func(name string)
	name        atomic.Pointer[string]
}

// Name is the node's full name on the tailnet, empty until it is there.
func (n *Node) Name() string {
	if name := n.name.Load(); name != nil {
		return *name
	}
	return ""
}

// User is the user of the tailnet whose device a connection comes from. A device with a tag
// belongs to no user.
func (n *Node) User(ctx context.Context, remoteAddr string) (string, error) {
	who, err := n.client.WhoIs(ctx, remoteAddr)
	if err != nil {
		return "", err
	}
	if who.Node == nil || who.Node.IsTagged() || who.UserProfile == nil || who.UserProfile.LoginName == "" {
		return "", errors.New("the device belongs to no user")
	}
	return who.UserProfile.LoginName, nil
}

// Start starts the node and does not wait until it has joined the tailnet.
func Start(cfg Config) (*Node, error) {
	logtail.Disable() // before the node starts: it would send its logs to Tailscale
	if err := os.MkdirAll(cfg.Dir, 0o700); err != nil {
		return nil, err
	}
	if err := os.Chmod(cfg.Dir, 0o700); err != nil { //nolint:gosec // a directory needs the x
		return nil, err
	}
	n := &Node{log: cfg.Logger, joined: cfg.Joined, limit: 2 * time.Second}
	n.srv = &tsnet.Server{Hostname: cfg.Name, Dir: cfg.Dir, AuthKey: cfg.Key,
		Logf:     func(format string, args ...any) { n.log.Debug("tailnet", "message", fmt.Sprintf(format, args...)) },
		UserLogf: n.say}
	n.leave = n.srv.Close
	if err := n.srv.Start(); err != nil {
		return nil, fmt.Errorf("tailnet: %w", err)
	}
	var err error
	if n.client, err = n.srv.LocalClient(); err != nil {
		return nil, errors.Join(fmt.Errorf("tailnet: %w", err), n.Close())
	}
	n.certificate = n.client.CertPair
	return n, nil
}

// say logs what the node has to say to a person, without its link to sign in: whoever opens
// that link first owns the node.
func (n *Node) say(format string, args ...any) {
	text := fmt.Sprintf(format, args...)
	if strings.Contains(text, "://") {
		n.missing.Do(func() {
			n.log.Error("the Hub has no place on the tailnet yet: start it once with a key in the file of -tailnet-key")
		})
		return
	}
	n.log.Info("tailnet", "message", text)
}

// Serve waits until the node is on the tailnet, and then serves there with TLS on port 443
// until the server shuts down. An error says that the Hub cannot be reached there.
func (n *Node) Serve(ctx context.Context, srv *http.Server) error {
	waiting, joined := context.WithCancel(ctx)
	go n.approval(waiting)
	status, err := n.srv.Up(ctx)
	joined()
	if err != nil {
		return fmt.Errorf("tailnet: %w", err)
	}
	names := n.srv.CertDomains()
	if len(names) == 0 {
		return errors.New("tailnet: this tailnet gives out no HTTPS certificates: turn on MagicDNS and HTTPS in its DNS settings")
	}
	if status.Self.Tags == nil || status.Self.Tags.Len() == 0 {
		n.log.Warn("the Hub's node on the tailnet belongs to a user, so its key can expire: make the key for -tailnet-key with a tag")
	}
	ln, err := n.srv.Listen("tcp", ":443")
	if err != nil {
		return fmt.Errorf("tailnet: %w", err)
	}
	n.name.Store(&names[0])
	if n.joined != nil {
		n.joined(names[0])
	}
	n.log.Info("listening on the tailnet", "address", "https://"+names[0])
	if err := srv.Serve(tls.NewListener(ln, n.tls(names[0]))); !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("tailnet: %w", err)
	}
	return nil
}

// approval logs when the tailnet wants its administrator to approve the node, until ctx ends.
func (n *Node) approval(ctx context.Context) {
	watcher, err := n.client.WatchIPNBus(ctx, ipn.NotifyInitialState)
	if err != nil {
		return // Up has the same error
	}
	defer watcher.Close() //nolint:errcheck // it was only read
	for {
		change, err := watcher.Next()
		if err != nil {
			return
		}
		if change.State != nil && *change.State == ipn.NeedsMachineAuth {
			n.log.Error("the Hub's node waits for approval: approve it in the list of machines of the tailnet")
		}
	}
}

// tls has the certificate for the node's own name only, and speaks HTTP/1.1 only.
func (n *Node) tls(name string) *tls.Config {
	return &tls.Config{MinVersion: tls.VersionTLS12, NextProtos: []string{"http/1.1"},
		GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			if !strings.EqualFold(hello.ServerName, name) {
				return nil, fmt.Errorf("no certificate for %q", hello.ServerName)
			}
			// It ends with the Hub, which Tailscale's own GetCertificate does not do.
			ctx, cancel := context.WithTimeout(hello.Context(), time.Minute)
			defer cancel()
			cert, key, err := n.certificate(ctx, name)
			if err != nil {
				return nil, err
			}
			pair, err := tls.X509KeyPair(cert, key)
			return &pair, err
		}}
}

// Close takes the node off the tailnet. It keeps its place there for the next start. It does
// not wait for long, because a certificate that cannot be renewed can hold the node up, and the
// next Hub cannot start before this one has ended.
func (n *Node) Close() error {
	left := make(chan error, 1)
	go func() { left <- n.leave() }()
	late := time.NewTimer(n.limit)
	defer late.Stop()
	select {
	case err := <-left:
		return err
	case <-late.C:
		return fmt.Errorf("tailnet: the node did not end in %s", n.limit)
	}
}

// Local says whether an address to listen on is on this machine only.
func Local(address string) bool {
	host, _, err := net.SplitHostPort(address)
	ip := net.ParseIP(host)
	return err == nil && (host == "localhost" || ip != nil && ip.IsLoopback())
}
