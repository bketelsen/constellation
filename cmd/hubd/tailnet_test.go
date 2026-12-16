package main

import (
	"bytes"
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tailscale.com/envknob"
	"tailscale.com/net/netns"
	"tailscale.com/tailcfg"
	"tailscale.com/tstest/integration"
	"tailscale.com/tstest/integration/testcontrol"
	"tailscale.com/types/logger"
)

func TestTailnetFlags(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string, mode os.FileMode) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, mode); err != nil { // whatever the umask is
			t.Fatal(err)
		}
		return path
	}
	for name, c := range map[string]struct {
		args []string
		want string
	}{
		"another address beside it": {[]string{"-tailnet", "hub", "-listen", ":8484"}, "an address of this machine"},
		"a key without a name":      {[]string{"-tailnet-key", "x"}, "only for -tailnet"},
		"no such file":              {[]string{"-tailnet", "hub", "-tailnet-key", filepath.Join(dir, "none")}, "no such file"},
		"an empty key":              {[]string{"-tailnet", "hub", "-tailnet-key", write("empty", " \n", 0o600)}, "is empty"},
		"a key for everybody":       {[]string{"-tailnet", "hub", "-tailnet-key", write("open", "tskey-auth-open", 0o644)}, "chmod 600"},
	} {
		err := run(t.Context(), append([]string{"serve", "-db", filepath.Join(dir, "hub.db")}, c.args...), nil, os.Stderr)
		if err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), "tskey") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The Hub joins the tailnet with the key from the file, serves there beside loopback, and stops.
func TestServeOnTheTailnet(t *testing.T) {
	netns.SetEnabled(false)
	defer netns.SetEnabled(true)
	// A node would ask the router of this machine for a port.
	envknob.SetenvForTest(t, "TS_DISABLE_PORTMAPPER", "true")
	server := &testcontrol.Server{DERPMap: integration.RunDERPAndSTUN(t, logger.Discard, "127.0.0.1"), Logf: logger.Discard, RequireAuthKey: "tskey-auth-test",
		DNSConfig: &tailcfg.DNSConfig{Proxied: true, CertDomains: []string{"hub.example.ts.net"}}, MagicDNSDomain: "example.ts.net"}
	server.HTTPTestServer = httptest.NewUnstartedServer(server)
	server.HTTPTestServer.Start()
	defer server.HTTPTestServer.Close()
	t.Setenv("TS_CONTROL_URL", server.HTTPTestServer.URL)

	dir := t.TempDir()
	key := filepath.Join(dir, "key")
	if err := os.WriteFile(key, []byte("tskey-auth-test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	log := &logBuffer{wait: make(chan string, 1), line: "listening on the tailnet"}
	ended := make(chan error, 1)
	go func() {
		ended <- run(ctx, []string{"serve", "-db", filepath.Join(dir, "hub.db"), "-listen", "127.0.0.1:0", "-tailnet", "hub", "-tailnet-key", key}, nil, log)
	}()
	select {
	case address := <-log.wait:
		if address != "https://hub.example.ts.net" {
			t.Errorf("address %q", address)
		}
	case err := <-ended:
		t.Fatalf("it ended: %v", err)
	case <-time.After(time.Minute):
		t.Fatal("it is not on the tailnet")
	}
	var out bytes.Buffer
	if err := run(ctx, []string{"browser", "-db", filepath.Join(dir, "hub.db"), "phone"}, &out, log); err != nil || !strings.Contains(out.String(), "\nhttps://hub.example.ts.net/#pair=cst_pair_") {
		t.Errorf("the link for a browser: %v\n%s", err, &out)
	}
	if entries, err := os.ReadDir(filepath.Join(dir, "tailnet")); err != nil || len(entries) == 0 {
		t.Errorf("nothing is kept for the next start: %v", err)
	}
	stop()
	select {
	case err := <-ended:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(30 * time.Second):
		t.Error("serve does not stop")
	}
}
