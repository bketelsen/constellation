package main

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"flag"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/internal/huburl"
)

func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == "as-plugin" {
		asPlugin()
		os.Exit(0)
	}
	if os.Getenv("HUBD_TEST_HELPER") == "1" {
		db := os.Getenv("HUBD_TEST_DB")
		if err := run(context.Background(), []string{"token", "runner", "-db", db, "-isolation", "sandbox", "box"}, os.Stdout, os.Stderr); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

type logBuffer struct {
	mu    sync.Mutex
	text  strings.Builder
	wait  chan string   // gets the address
	line  string        // the message with the address, "listening" if not set
	ready chan struct{} // if set, gets a value for each plugin that is ready
}

var listening = regexp.MustCompile(`msg="?([a-z ]+)"? address=(\S+)`)

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if m := listening.FindSubmatch(p); m != nil && string(m[1]) == cmp.Or(b.line, "listening") {
		b.wait <- string(m[2])
	}
	if b.ready != nil && bytes.Contains(p, []byte(`msg="plugin ready"`)) {
		b.ready <- struct{}{}
	}
	return b.text.Write(p)
}

// The bootstrap of a new Hub: issue tokens, serve, use one, revoke it from
// another process, stop.
func TestTokensAndServe(t *testing.T) {
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	dir := t.TempDir()
	db, limits := filepath.Join(dir, "hub.db"), filepath.Join(dir, "limits.json")
	if err := os.WriteFile(limits, []byte(`{"global": 2}`), 0o600); err != nil {
		t.Fatal(err)
	}
	hubd := func(args ...string) string {
		t.Helper()
		var out bytes.Buffer
		if err := run(ctx, args, &out, os.Stderr); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	client := strings.TrimSpace(hubd("token", "client", "-db", db, "laptop"))
	lines := strings.Split(hubd("token", "runner", "-db", db, "-isolation", "sandbox", "-owners", "acme,other", "box"), "\n")
	if len(lines) != 3 || !strings.Contains(lines[1], lines[0]) {
		t.Error("token runner does not print the id and then the token")
	}

	log := &logBuffer{wait: make(chan string, 1)}
	ended := make(chan error, 1)
	go func() {
		ended <- run(ctx, []string{"serve", "-db", db, "-listen", "127.0.0.1:0", "-limits", limits}, nil, log)
	}()
	var address string
	select {
	case address = <-log.wait:
	case err := <-ended:
		t.Fatal(err)
	}
	status := func() int {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+address+"/v1/events", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+client)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode // the stream stays open until the Hub stops
	}
	if got := status(); got != http.StatusOK {
		t.Errorf("status %d with a good token", got)
	}
	hubd("token", "revoke", "-db", db, "client", "laptop")
	if got := status(); got != http.StatusUnauthorized {
		t.Errorf("status %d with a revoked token", got)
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

func TestRunnerTokenOutput(t *testing.T) {
	db := filepath.Join(t.TempDir(), "hub.db")
	var out, notes bytes.Buffer
	if err := run(context.Background(), []string{"token", "runner", "-db", db, "-isolation", "sandbox", "box"}, &out, &notes); err != nil {
		t.Fatal(err)
	}
	if notes.Len() != 0 {
		t.Errorf("stderr %q, want empty", notes.String())
	}
	if lines := strings.Split(out.String(), "\n"); len(lines) != 3 || lines[0] == "" || lines[1] == "" || lines[2] != "" {
		t.Errorf("stdout %q, want the id, the token and a newline", out.String())
	}
}

// Only a runner that was registered for it runs the chief, which sees text of every project.
func TestRunnerTokenForTheChief(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hub.db")
	for name, more := range map[string][]string{"plain": nil, "trusted": {"-chief"}} {
		var out bytes.Buffer
		if err := run(t.Context(), append(append([]string{"token", "runner", "-db", path, "-isolation", "sandbox"}, more...), name), &out, io.Discard); err != nil {
			t.Fatal(err)
		}
		db, err := store.Open(t.Context(), path, clock.Real{})
		if err != nil {
			t.Fatal(err)
		}
		id, _, _ := strings.Cut(out.String(), "\n")
		may, err := db.MayRunChief(t.Context(), id)
		if err := errors.Join(err, db.Close()); err != nil || may != (more != nil) {
			t.Errorf("%s: %t, %v", name, may, err)
		}
	}
}

func TestRunnerTokenHelpMentionsTrust(t *testing.T) {
	var out, notes bytes.Buffer
	err := run(context.Background(), []string{"token", "runner", "-h"}, &out, &notes)
	if !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("help error %v, want flag.ErrHelp", err)
	}
	help := notes.String()
	for _, want := range []string{"stored on the Hub at registration", "runner labels are not trust"} {
		if !strings.Contains(help, want) {
			t.Errorf("help %q does not say %q", help, want)
		}
	}
}

func TestRunnerTokenWorksWithClosedStderr(t *testing.T) {
	db := filepath.Join(t.TempDir(), "hub.db")
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "HUBD_TEST_HELPER=1", "HUBD_TEST_DB="+db)
	cmd.Stderr = w
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Start(); err != nil {
		if cerr := w.Close(); cerr != nil {
			t.Errorf("close stderr pipe: %v", cerr)
		}
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("command with closed stderr pipe: %v; stdout %q", err, out.String())
	}
	if lines := strings.Split(out.String(), "\n"); len(lines) != 3 || lines[0] == "" || lines[1] == "" || lines[2] != "" {
		t.Errorf("stdout %q, want the id, the token and a newline", out.String())
	}
}

// A wrong number would remove for good what the owner wants to keep.
func TestKeepDays(t *testing.T) {
	for text, want := range map[string]int{"0": 0, "7": 7, "90": 90, "030": 30} {
		if got, err := keepDays(text); err != nil || got != want {
			t.Errorf("%q: %d, %v, want %d", text, got, err, want)
		}
	}
	for _, text := range []string{"", "6", "1", "-30", "0x20", "90d", "1e3", "99999999999999999999"} {
		if got, err := keepDays(text); err == nil {
			t.Errorf("%q: %d, want an error", text, got)
		}
	}
}

// The token for the updater is of its own kind, and is revoked by that kind and its name.
func TestUpdaterTokenCommand(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hub.db")
	hubd := func(args ...string) (string, error) {
		var out strings.Builder
		err := run(t.Context(), append(args[:2:2], append([]string{"-db", path}, args[2:]...)...), &out, io.Discard)
		return out.String(), err
	}
	var tokens []string
	for _, args := range [][]string{{"token", "updater", "box"}, {"token", "client", "box"}, {"token", "revoke", "updater", "box"}, {"token", "updater", "box"}} {
		out, err := hubd(args...)
		if err != nil {
			t.Fatalf("%q: %v", args, err)
		}
		tokens = append(tokens, out)
	}
	if _, err := hubd("token", "updater", "box"); err == nil {
		t.Error("two updaters have one name")
	}
	db, err := store.Open(t.Context(), path, clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck // the test is over
	for i, want := range map[int]store.Token{0: {Kind: "updater", Revoked: true}, 1: {Kind: "client"}, 3: {Kind: "updater"}} {
		id, ok := huburl.TokenID(strings.TrimSpace(tokens[i]), want.Kind)
		got, err := db.Token(t.Context(), id)
		if !ok || err != nil || got.Kind != want.Kind || got.Name != "box" || got.Revoked != want.Revoked {
			t.Errorf("token %d is %s %q, revoked %v, %v", i, got.Kind, got.Name, got.Revoked, err)
		}
	}
}

func TestChiefTokenCommand(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hub.db")
	var out strings.Builder
	if err := run(t.Context(), []string{"token", "chief", "-db", path, "chief"}, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	if _, ok := huburl.TokenID(strings.TrimSpace(out.String()), "chief"); !ok {
		t.Error("it printed no token of the chief")
	}
	for _, want := range []bool{true, false} {
		if err := run(t.Context(), []string{"token", "revoke", "-db", path, "chief", "chief"}, io.Discard, io.Discard); (err == nil) != want {
			t.Errorf("revoke: %v", err)
		}
	}
}

func TestWrongCommands(t *testing.T) {
	db := filepath.Join(t.TempDir(), "hub.db")
	for _, args := range [][]string{nil, {"token"}, {"run"}, {"token", "client", "-db", db}, {"token", "updater", "-db", db}, {"serve", "-db", db, "x"},
		{"token", "runner", "-db", db, "box"}, {"token", "runner", "-db", db, "-isolation", "vm", "box"}, {"token", "revoke", "-db", db, "client", "nobody"},
		{"serve", "-db", db, "-keep-transcripts", "6"}} {
		if err := run(context.Background(), args, nil, &strings.Builder{}); err == nil {
			t.Errorf("%q: no error", args)
		}
	}
}
