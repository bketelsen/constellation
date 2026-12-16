package sandbox

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// newProxy starts a proxy whose names and connections the test makes: addrs are the
// addresses of every host, and each connection goes to the returned channel.
func newProxy(t *testing.T, allowed []string, addrs ...string) (p *Proxy, socket string, dialled chan net.Conn) {
	t.Helper()
	socket = filepath.Join(t.TempDir(), "s")
	p, err := Listen(socket, allowed, slog.New(slog.DiscardHandler))
	if err != nil {
		// Claude Code gives its commands a sandbox that forbids Unix sockets.
		if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) {
			if os.Getenv("SANDBOX_TESTS") == "required" {
				t.Fatal(err)
			}
			t.Skipf("this system does not let the test make a Unix socket: %v", err)
		}
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	dialled = make(chan net.Conn, 1)
	p.lookup = func(context.Context, string) (out []netip.Addr, err error) {
		for _, a := range addrs {
			out = append(out, netip.MustParseAddr(a))
		}
		return out, nil
	}
	p.dial = func(_ context.Context, address string) (net.Conn, error) {
		if address != "93.184.215.14:443" {
			return nil, fmt.Errorf("no route to %s", address)
		}
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return nil, err
		}
		defer ln.Close() //nolint:errcheck // one connection is enough
		near, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			return nil, err
		}
		far, err := ln.Accept()
		dialled <- far
		return near, err
	}
	return p, socket, dialled
}

// ask sends a request and returns the connection with the answer's status.
func ask(t *testing.T, socket, request string) (net.Conn, *bufio.Reader, string) {
	t.Helper()
	conn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if _, err := io.WriteString(conn, request); err != nil {
		t.Fatal(err)
	}
	r := bufio.NewReader(conn)
	resp, err := http.ReadResponse(r, &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatal(err)
	}
	return conn, r, resp.Status
}

func connect(target string) string {
	return "CONNECT " + target + " HTTP/1.1\r\nHost: " + target + "\r\n\r\n"
}

// A tunnel carries everything both ways, also what comes right behind the request and
// after one side has ended. It tries the addresses in turn.
func TestTunnel(t *testing.T) {
	p, socket, dialled := newProxy(t, []string{"good.example"}, "2606:2800:21f:cb07:6820:80da:af6b:8b2c", "93.184.215.14")
	near, r, status := ask(t, socket, connect("Good.example.:443")+"early ")
	if status != "200 OK" {
		t.Fatal(status)
	}
	far := <-dialled
	if _, err := io.WriteString(near, "late"); err != nil {
		t.Fatal(err)
	}
	if err := near.(*net.UnixConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(far); err != nil || string(got) != "early late" {
		t.Fatalf("%q, %v", got, err)
	}
	if _, err := io.WriteString(far, "answer"); err != nil {
		t.Fatal(err)
	}
	_ = far.Close()
	if got, err := io.ReadAll(r); err != nil || string(got) != "answer" {
		t.Errorf("%q, %v", got, err)
	}
	if denied := p.Denied(); len(denied) > 0 {
		t.Errorf("denied %q", denied)
	}
}

func TestWhatTheProxyRefuses(t *testing.T) {
	const good = "93.184.215.14"
	for name, tc := range map[string]struct {
		allowed []string
		request string
		addrs   []string
		want    string
	}{
		"another host":              {[]string{"good.example"}, connect("bad.example:443"), []string{good}, "403 Forbidden"},
		"a longer name":             {[]string{"good.example"}, connect("good.example.bad.example:443"), []string{good}, "403 Forbidden"},
		"a name that ends the same": {[]string{"good.example"}, connect("notgood.example:443"), []string{good}, "403 Forbidden"},
		"a name below":              {[]string{"good.example"}, connect("a.good.example:443"), []string{good}, "403 Forbidden"},
		"a wildcard's own name":     {[]string{"*.good.example"}, connect("good.example:443"), []string{good}, "403 Forbidden"},
		"another port":              {[]string{"good.example"}, connect("good.example:22"), []string{good}, "403 Forbidden"},
		"no port":                   {[]string{"good.example"}, connect("good.example"), []string{good}, "403 Forbidden"},
		"plain http":                {[]string{"good.example"}, "GET http://good.example/ HTTP/1.1\r\nHost: good.example\r\n\r\n", []string{good}, "403 Forbidden"},
		"an empty list":             {nil, connect("good.example:443"), []string{good}, "403 Forbidden"},
		"a private address":         {[]string{"good.example"}, connect("good.example:443"), []string{"10.0.0.1"}, "403 Forbidden"},
		"one private address":       {[]string{AnyHost}, connect("good.example:443"), []string{good, "127.0.0.1"}, "403 Forbidden"},
		"an address as name":        {[]string{AnyHost}, connect("169.254.169.254:443"), []string{"169.254.169.254"}, "403 Forbidden"},
		"no address":                {[]string{AnyHost}, connect("good.example:443"), nil, "502 Bad Gateway"},
	} {
		t.Run(name, func(t *testing.T) {
			p, socket, _ := newProxy(t, tc.allowed, tc.addrs...)
			if _, _, status := ask(t, socket, tc.request); status != tc.want {
				t.Errorf("%s, want %s", status, tc.want)
			}
			if got := len(p.Denied()) == 1; got != (tc.want == "403 Forbidden") {
				t.Errorf("denied %q", p.Denied())
			}
		})
	}
	for _, allowed := range []string{"*.good.example", AnyHost} {
		_, socket, _ := newProxy(t, []string{allowed}, good)
		if _, _, status := ask(t, socket, connect("a.good.example:443")); status != "200 OK" {
			t.Errorf("%s: %s", allowed, status)
		}
	}
}

func TestPublicAddresses(t *testing.T) {
	for _, s := range []string{"93.184.215.14", "8.8.8.8", "2606:4700::1111", "::ffff:8.8.8.8"} {
		if !public(netip.MustParseAddr(s)) {
			t.Errorf("%s is public", s)
		}
	}
	for _, s := range []string{"0.0.0.0", "10.1.2.3", "100.100.100.100", "127.0.0.1", "169.254.169.254", "172.16.0.1", "192.168.1.1", "198.18.0.1", "224.0.0.1",
		"255.255.255.255", "::", "::1", "::ffff:10.0.0.1", "::10.0.0.1", "64:ff9b::a00:1", "2002:a00:1::", "fd7a:115c:a1e0::1", "fe80::1%eth0", "ff02::1", "fec0::1"} {
		if public(netip.MustParseAddr(s)) {
			t.Errorf("%s is not public", s)
		}
	}
}

// The end of the proxy ends the connections that a program still has.
func TestCloseEndsTunnels(t *testing.T) {
	p, socket, dialled := newProxy(t, []string{AnyHost}, "93.184.215.14")
	near, r, status := ask(t, socket, connect("good.example:443"))
	if status != "200 OK" {
		t.Fatal(status)
	}
	far := <-dialled
	p.Close()
	for _, side := range []io.Reader{r, far} {
		if _, err := side.Read(make([]byte, 1)); err == nil {
			t.Error("a side still reads")
		}
	}
	if conn, err := net.Dial("unix", socket); err == nil {
		_ = conn.Close()
		t.Error("the proxy still takes connections")
	}
	if a, b := net.Pipe(); p.keep(a, b) {
		t.Error("a tunnel starts after the end")
	} else if _, err := a.Write(nil); !errors.Is(err, io.ErrClosedPipe) {
		t.Errorf("its connection stays open: %v", err)
	}
	_ = near.Close()
}

// One sandbox cannot use up the files of the runner.
func TestTooManyTunnels(t *testing.T) {
	p, socket, _ := newProxy(t, []string{AnyHost}, "93.184.215.14")
	for range maxTunnels {
		p.slots <- struct{}{}
	}
	if _, _, status := ask(t, socket, connect("good.example:443")); !strings.HasPrefix(status, "503") {
		t.Error(status)
	}
	for i := range 30 {
		ask(t, socket, connect(fmt.Sprintf("h%d.example:80", i)))
	}
	if denied := p.Denied(); len(denied) != 20 || !slices.Contains(denied, "h0.example:80") {
		t.Errorf("%d denied hosts are kept", len(denied))
	}
}
