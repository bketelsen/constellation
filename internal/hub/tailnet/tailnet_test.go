package tailnet

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"tailscale.com/envknob"
	"tailscale.com/net/netns"
	"tailscale.com/tailcfg"
	"tailscale.com/tsnet"
	"tailscale.com/tstest/integration"
	"tailscale.com/tstest/integration/testcontrol"
	"tailscale.com/types/logger"
)

// control starts a tailnet on loopback, with a server of Tailscale for tests. Nothing here
// reaches the internet.
func control(t *testing.T, edit func(*testcontrol.Server)) string {
	t.Helper()
	netns.SetEnabled(false)
	t.Cleanup(func() { netns.SetEnabled(true) })
	// A node would ask the router of this machine for a port.
	envknob.SetenvForTest(t, "TS_DISABLE_PORTMAPPER", "true")
	server := &testcontrol.Server{DERPMap: integration.RunDERPAndSTUN(t, logger.Discard, "127.0.0.1"), Logf: logger.Discard,
		DNSConfig: &tailcfg.DNSConfig{Proxied: true, CertDomains: []string{name}}, MagicDNSDomain: "example.ts.net"}
	if edit != nil {
		edit(server)
	}
	server.HTTPTestServer = httptest.NewUnstartedServer(server)
	server.HTTPTestServer.Start()
	t.Cleanup(server.HTTPTestServer.Close)
	t.Setenv("TS_CONTROL_URL", server.HTTPTestServer.URL)
	return server.HTTPTestServer.URL
}

const name = "constellation.example.ts.net"

// logs is what a node has logged; a test can wait for a text in it.
type logs struct {
	mu   sync.Mutex
	text strings.Builder
	more chan struct{}
}

func (l *logs) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	select {
	case l.more <- struct{}{}:
	default:
	}
	return l.text.Write(p)
}

func (l *logs) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.String()
}

func (l *logs) wait(t *testing.T, ctx context.Context, text string) {
	t.Helper()
	for !strings.Contains(l.String(), text) {
		select {
		case <-l.more:
		case <-ctx.Done():
			t.Fatalf("no %q in the log:\n%s", text, l.String())
		}
	}
}

func start(t *testing.T, key string) (*Node, *logs) {
	t.Helper()
	l := &logs{more: make(chan struct{}, 1)}
	dir := filepath.Join(t.TempDir(), "tailnet")
	n, err := Start(Config{Name: "constellation", Dir: dir, Key: key, Logger: slog.New(slog.NewTextHandler(l, nil))})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = n.Close() })
	if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("the directory with the private key: %v, %v", info.Mode(), err)
	}
	return n, l
}

func limit(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	t.Cleanup(cancel)
	return ctx
}

// Another machine of the tailnet reaches the Hub by its name, with TLS and HTTP/1.1.
func TestTheHubHasAnAddressOfItsOwn(t *testing.T) {
	control(t, func(s *testcontrol.Server) { s.RequireAuthKey = "tskey-auth-test" })
	ctx := limit(t)
	n, l := start(t, "tskey-auth-test")
	certificate, private, roots := selfSigned(t)
	n.certificate = func(context.Context, string) (cert, key []byte, err error) { return certificate, private, nil }
	srv := &http.Server{ReadHeaderTimeout: time.Minute, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, err := n.User(r.Context(), r.RemoteAddr)
		if err != nil {
			user = err.Error()
		}
		_, _ = io.WriteString(w, r.Host+" "+r.Proto+" "+user)
	})}
	if got := n.Name(); got != "" {
		t.Errorf("the name %q before the node is there", got)
	}
	ended := make(chan error, 1)
	go func() { ended <- n.Serve(ctx, srv) }()
	l.wait(t, ctx, "https://"+name)
	l.wait(t, ctx, "belongs to a user") // the key of this test has no tag

	phone := &tsnet.Server{Hostname: "phone", Dir: t.TempDir(), AuthKey: "tskey-auth-test", Logf: logger.Discard, UserLogf: logger.Discard}
	defer phone.Close() //nolint:errcheck // the test is over
	if _, err := phone.Up(ctx); err != nil {
		t.Fatal(err)
	}
	ask := func(host string, protocols ...string) (string, error) {
		client := http.Client{Transport: &http.Transport{ForceAttemptHTTP2: true,
			DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return phone.Dial(ctx, network, name+":443")
			},
			TLSClientConfig: &tls.Config{RootCAs: roots, NextProtos: protocols, Time: func() time.Time { return issued }}}}
		defer client.CloseIdleConnections()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+host+"/", nil)
		if err != nil {
			return "", err
		}
		resp, err := client.Do(req)
		if err != nil {
			return "", err
		}
		defer resp.Body.Close() //nolint:errcheck // it is read
		body, err := io.ReadAll(resp.Body)
		return string(body), err
	}
	status, err := phone.Up(ctx)
	if err != nil {
		t.Fatal(err)
	}
	owner := status.User[status.Self.UserID].LoginName
	if got, err := ask(name, "h2", "http/1.1"); err != nil || owner == "" || got != name+" HTTP/1.1 "+owner {
		t.Errorf("%q, %v, want the user %q", got, err, owner)
	}
	if got := n.Name(); got != name {
		t.Errorf("the name is %q", got)
	}
	if user, err := n.User(ctx, "100.64.9.9:1234"); err == nil {
		t.Errorf("an address that nobody has belongs to %q", user)
	}
	if got, err := ask("other.example.ts.net"); err == nil {
		t.Errorf("another name is served: %q", got)
	}

	if err := srv.Shutdown(ctx); err != nil {
		t.Error(err)
	}
	if err := <-ended; err != nil {
		t.Errorf("after the server has ended: %v", err)
	}
}

// Without a key the Hub says what to do. The link that would let anybody take the node is not
// in the log.
func TestNoPlaceOnTheTailnet(t *testing.T) {
	url := control(t, func(s *testcontrol.Server) { s.RequireAuth = true })
	ctx, cancel := context.WithCancel(limit(t))
	n, l := start(t, "")
	ended := make(chan error, 1)
	go func() { ended <- n.Serve(ctx, &http.Server{ReadHeaderTimeout: time.Minute}) }()
	l.wait(t, ctx, "-tailnet-key")
	cancel()
	if err := <-ended; err == nil {
		t.Error("it serves without a place on the tailnet")
	}
	if strings.Contains(l.String(), url) {
		t.Errorf("the link is in the log:\n%s", l)
	}
}

// A tailnet can want its administrator to approve each new machine.
func TestWaitsForApproval(t *testing.T) {
	control(t, func(s *testcontrol.Server) { s.RequireMachineAuth = true })
	ctx, cancel := context.WithCancel(limit(t))
	n, l := start(t, "")
	ended := make(chan error, 1)
	go func() { ended <- n.Serve(ctx, &http.Server{ReadHeaderTimeout: time.Minute}) }()
	l.wait(t, ctx, "approve it in the list of machines")
	cancel()
	if err := <-ended; err == nil {
		t.Error("it serves without the approval")
	}
}

// A node that does not end must not keep the Hub from ending.
func TestCloseDoesNotWaitForEver(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		defer close(release)
		n := &Node{limit: time.Second, leave: func() error { <-release; return nil }}
		if err := n.Close(); err == nil || !strings.Contains(err.Error(), "did not end") {
			t.Errorf("%v", err)
		}
		n = &Node{limit: time.Second, leave: func() error { return io.ErrUnexpectedEOF }}
		if err := n.Close(); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("%v", err)
		}
	})
}

// Tailscale can take minutes for a certificate. Who waits for one must not keep the Hub from
// ending either.
func TestACertificateEndsWithTheHub(t *testing.T) {
	asked := make(chan struct{})
	n := &Node{certificate: func(ctx context.Context, _ string) (cert, key []byte, err error) {
		close(asked)
		<-ctx.Done()
		return nil, nil, ctx.Err()
	}}
	ctx, stop := context.WithCancel(limit(t))
	ours, theirs := net.Pipe()
	defer theirs.Close() //nolint:errcheck // the test is over
	ended := make(chan error, 1)
	go func() { ended <- tls.Server(ours, n.tls(name)).HandshakeContext(ctx) }()
	go func() {
		_ = tls.Client(theirs, &tls.Config{ServerName: name, MinVersion: tls.VersionTLS12}).HandshakeContext(ctx)
	}()
	<-asked
	stop()
	if err := <-ended; !errors.Is(err, context.Canceled) {
		t.Errorf("%v", err)
	}
}

func TestATailnetWithoutCertificates(t *testing.T) {
	control(t, func(s *testcontrol.Server) { s.DNSConfig, s.MagicDNSDomain = nil, "" })
	n, _ := start(t, "")
	if err := n.Serve(limit(t), &http.Server{ReadHeaderTimeout: time.Minute}); err == nil || !strings.Contains(err.Error(), "turn on MagicDNS and HTTPS") {
		t.Errorf("%v", err)
	}
}

// Tailscale's library sends its logs to Tailscale, but not from a test. So this looks at what
// programs of their own connect to: the Hub's node, and after it one that nobody has told to
// keep its logs. When that one has tried to send them, the Hub's has had the time for it too.
func TestNoLogsGoToTailscale(t *testing.T) {
	control(t, nil)
	program := filepath.Join(t.TempDir(), "node")
	if out, err := exec.CommandContext(t.Context(), "go", "build", "-o", program, "./testdata/node").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	ctx := limit(t)
	// up returns what the program asks a proxy for, and a function that ends it.
	up := func(kind string) (<-chan string, func()) {
		proxy, asked := recorder(t)
		cmd := exec.CommandContext(ctx, program, t.TempDir(), kind)
		cmd.Env = append(os.Environ(), "HTTPS_PROXY="+proxy, "https_proxy="+proxy, "NO_PROXY=", "no_proxy=", "TS_DISABLE_PORTMAPPER=true", "TS_NO_LOGS_NO_SUPPORT=false",
			"TS_ASSUME_NETWORK_UP_FOR_TEST=1")
		said := &logs{more: make(chan struct{}, 1)}
		cmd.Stdout, cmd.Stderr = said, said
		stdin, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		said.wait(t, ctx, "up\n")
		return asked, func() {
			_ = stdin.Close()
			if err := cmd.Wait(); err != nil {
				t.Errorf("%s: %v\n%s", kind, err, said)
			}
		}
	}
	ours, end := up("hub")
	plain, endPlain := up("plain")
	select {
	case host := <-plain:
		if host != "log.tailscale.com:443" {
			t.Errorf("the plain node connects to %s", host)
		}
	case <-ctx.Done():
		t.Fatal("the plain node sends no logs, so this test sees nothing")
	}
	end()
	select {
	case host := <-ours:
		t.Errorf("the Hub's node connects to %s", host)
	default:
	}
	endPlain()
}

// recorder is a proxy that refuses all, and returns each address that it is asked for.
func recorder(t *testing.T) (url string, asked <-chan string) {
	t.Helper()
	hosts := make(chan string, 1000)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hosts <- r.Host
		http.Error(w, "refused", http.StatusForbidden)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, hosts
}

// issued is the time of the certificate, and of the one who checks it.
var issued = time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

func selfSigned(t *testing.T) (certificate, private []byte, roots *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name}, DNSNames: []string{name},
		NotBefore: issued, NotAfter: issued.Add(time.Hour), IsCA: true, BasicConstraintsValid: true}
	raw, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	secret, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certificate = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: raw})
	roots = x509.NewCertPool()
	roots.AppendCertsFromPEM(certificate)
	return certificate, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: secret}), roots
}

func TestLocal(t *testing.T) {
	for address, want := range map[string]bool{"127.0.0.1:8484": true, "[::1]:0": true, "localhost:80": true,
		":8484": false, "0.0.0.0:8484": false, "192.168.0.2:8484": false, "hub.example:80": false, "127.0.0.1": false} {
		if got := Local(address); got != want {
			t.Errorf("%s: %t", address, got)
		}
	}
}
