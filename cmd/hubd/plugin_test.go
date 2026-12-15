package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// asPlugin makes the test binary a plugin that does what the Hub asks.
func asPlugin() {
	for lines := bufio.NewScanner(os.Stdin); lines.Scan(); {
		var m struct {
			ID     json.RawMessage
			Method string
		}
		if json.Unmarshal(lines.Bytes(), &m) != nil {
			os.Exit(1)
		}
		result := map[string]string{"initialize": `{"protocolVersion":1,"id":"guard","version":"1.0.0"}`, "register": `{"subscriptions":["task.state"],"hooks":[]}`}[m.Method]
		if result == "" {
			result = "{}"
		}
		if _, err := fmt.Printf(`{"jsonrpc":"2.0","id":%s,"result":%s}`+"\n", m.ID, result); err != nil || m.Method == "shutdown" {
			return
		}
	}
}

const manifest = `id: guard
version: 1.0.0
protocolVersion: 1
command: guard as-plugin
provides: [subscriber]
subscribes: [task.state]
permissions: {hub: [tasks.read]}
`

// The user sees what a plugin wants, and only the manifest that they saw can be
// approved. Then the Hub starts the plugin, and stops it when it stops.
func TestPluginApproval(t *testing.T) {
	dir, db := t.TempDir(), filepath.Join(t.TempDir(), "hub.db")
	self, err := os.Executable()
	if err == nil {
		err = os.Symlink(self, filepath.Join(dir, "guard"))
	}
	if err != nil {
		t.Fatal(err)
	}
	install := func(text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	hubd := func(args ...string) (string, error) {
		var out bytes.Buffer
		err := run(context.Background(), append([]string{"plugin", args[0], "-db", db}, args[1:]...), &out, io.Discard)
		return out.String(), err
	}
	install(strings.Replace(manifest, "guard as", `"guard \e[2J as`, 1))
	if out, err := hubd("approve", dir); err == nil || strings.Contains(out+err.Error(), "\x1b") {
		t.Errorf("a broken manifest: %q, %v", out, err)
	}
	install(strings.Replace(manifest, "guard as-plugin", `"guard \e[2Jhidden"`, 1))
	if out, err := hubd("approve", dir); err != nil || strings.Contains(out, "\x1b") || !strings.Contains(out, "hidden") {
		t.Errorf("a command with a control character: %q, %v", out, err)
	}
	install(manifest)
	shown, err := hubd("approve", dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"guard 1.0.0", dir, "guard as-plugin", "subscriber", "task.state", "tasks.read", "not sandboxed", "Nothing is approved yet"} {
		if !strings.Contains(shown, want) {
			t.Errorf("approve does not show %q:\n%s", want, shown)
		}
	}
	digest := regexp.MustCompile(`-manifest ([0-9a-f]{64})`).FindStringSubmatch(shown)
	if digest == nil {
		t.Fatalf("no digest in:\n%s", shown)
	}
	install(manifest + "# changed after the user saw it\n")
	if _, err := hubd("approve", "-manifest", digest[1], dir); err == nil || !strings.Contains(err.Error(), "look at it again") {
		t.Errorf("another manifest: %v", err)
	}
	if out, err := hubd("list"); err != nil || out != "" {
		t.Errorf("approved without the right digest: %q, %v", out, err)
	}
	install(manifest)
	if _, err := hubd("approve", "-manifest", digest[1], dir); err != nil {
		t.Fatal(err)
	}
	if out, err := hubd("list"); err != nil || !strings.HasPrefix(out, "guard\t") || !strings.Contains(out, dir) {
		t.Errorf("list: %q, %v", out, err)
	}
	if out, err := hubd("approve", dir); err != nil || !strings.Contains(out, "replaces") {
		t.Errorf("the second approval: %q, %v", out, err)
	}

	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	log := &logBuffer{wait: make(chan string, 1), ready: make(chan struct{}, 1)}
	ended := make(chan error, 1)
	go func() {
		ended <- run(ctx, []string{"serve", "-db", db, "-listen", "127.0.0.1:0"}, nil, log)
	}()
	late := time.After(60 * time.Second) // only bounds a hang
	select {
	case <-log.ready:
	case err := <-ended:
		t.Fatal(err)
	case <-late:
		t.Fatal("the plugin is not ready")
	}
	stop()
	select {
	case err := <-ended:
		if err != nil {
			t.Error(err)
		}
	case <-late:
		t.Fatal("serve does not stop")
	}

	if _, err := hubd("remove", "guard"); err != nil {
		t.Error(err)
	}
	if _, err := hubd("remove", "guard"); err == nil {
		t.Error("removed twice")
	}
	if out, _ := hubd("list"); out != "" {
		t.Errorf("after remove: %q", out)
	}
}
