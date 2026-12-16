package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

var pairLink = regexp.MustCompile(`(?m)^(http://localhost:[0-9]+)/#pair=(\S+)$`)

// The way of a browser on the Hub's machine: a link, a session, its end.
func TestPairABrowserWithTheHub(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "hub.db")
	command := func(args ...string) (string, error) {
		var out bytes.Buffer
		err := run(t.Context(), args, &out, &out)
		return out.String(), err
	}
	if out, err := command("browser", "-db", db, "phone"); err == nil || !strings.Contains(err.Error(), "hubd serve") {
		t.Errorf("before the Hub has run: %v, %s", err, out)
	}

	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	log := &logBuffer{wait: make(chan string, 1)}
	ended := make(chan error, 1)
	go func() { ended <- run(ctx, []string{"serve", "-db", db, "-listen", "127.0.0.1:0"}, nil, log) }()
	select {
	case <-log.wait:
	case err := <-ended:
		t.Fatalf("it ended: %v", err)
	}
	out, err := command("browser", "-db", db, "phone")
	link := pairLink.FindStringSubmatch(out)
	if err != nil || link == nil {
		t.Fatalf("%v, %s", err, out)
	}
	page, code := link[1], link[2]

	client := http.Client{Timeout: time.Minute}
	ask := func(method, path, body string, cookies ...*http.Cookie) *http.Response {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, page+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Origin", page)
		req.Header.Set("Content-Type", "application/json")
		for _, c := range cookies {
			req.AddCookie(c)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = resp.Body.Close() })
		return resp
	}
	paired := ask(http.MethodPost, "/v1/session", `{"code":"`+code+`"}`)
	var session struct{ Name string }
	if err := json.NewDecoder(paired.Body).Decode(&session); err != nil || paired.StatusCode != http.StatusOK || session.Name != "phone" {
		t.Fatalf("%d, %v, %+v", paired.StatusCode, err, session)
	}
	if got := ask(http.MethodGet, "/v1/deliveries", "", paired.Cookies()...).StatusCode; got != http.StatusOK {
		t.Errorf("with the session: %d", got)
	}
	if out, err := command("token", "revoke", "-db", db, "browser", "phone"); err != nil {
		t.Errorf("%v, %s", err, out)
	}
	if got := ask(http.MethodGet, "/v1/deliveries", "", paired.Cookies()...).StatusCode; got != http.StatusUnauthorized {
		t.Errorf("after its end: %d", got)
	}
	stop()
	if err := <-ended; err != nil {
		t.Error(err)
	}
}

func TestLocalHosts(t *testing.T) {
	all := []string{"localhost:80", "127.0.0.1:80", "[::1]:80"}
	for address, want := range map[string][]string{"127.0.0.1": all, "::1": all, "0.0.0.0": all, "192.0.2.1": nil} {
		if got := localHosts(&net.TCPAddr{IP: net.ParseIP(address), Port: 80}); !slices.Equal(got, want) {
			t.Errorf("%s: %v", address, got)
		}
	}
}
