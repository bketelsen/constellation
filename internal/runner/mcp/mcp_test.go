package mcp_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/bketelsen/constellation/internal/runner/mcp"
)

func connect(t *testing.T, call mcp.Call) (*mcp.Server, net.Conn, *bufio.Reader) {
	t.Helper()
	socket := filepath.Join(t.TempDir(), "s")
	s, err := mcp.Listen(socket, []mcp.Tool{{Name: "issue", Description: "One.", Input: map[string]any{"type": "object"}}}, call)
	// Claude Code gives its commands a sandbox that forbids Unix sockets.
	if (errors.Is(err, unix.EPERM) || errors.Is(err, unix.EACCES)) && os.Getenv("SANDBOX_TESTS") != "required" {
		t.Skipf("this system does not let the test make a Unix socket: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	conn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return s, conn, bufio.NewReader(conn)
}

func TestProtocol(t *testing.T) {
	_, conn, answers := connect(t, func(_ context.Context, name string, args map[string]any) (string, bool) {
		return fmt.Sprint(name, args), name != "issue"
	})
	for _, tc := range []struct{ ask, want string }{
		{`{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"x"}}}`,
			`{"jsonrpc":"2.0","id":0,"result":{"capabilities":{"tools":{}},"protocolVersion":"2025-11-25","serverInfo":{"name":"constellation","version":"1"}}}`},
		{`{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n" + `{"jsonrpc":"2.0","id":"a","method":"tools/list"}`,
			`{"jsonrpc":"2.0","id":"a","result":{"tools":[{"name":"issue","description":"One.","inputSchema":{"type":"object"}}]}}`},
		{`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"issue","arguments":{"n":7}}}`,
			`{"jsonrpc":"2.0","id":2,"result":{"content":[{"type":"text","text":"issuemap[n:7]"}],"isError":false}}`},
		{`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"merge"}}`,
			`{"jsonrpc":"2.0","id":3,"result":{"content":[{"type":"text","text":"mergemap[]"}],"isError":true}}`},
		{`{"jsonrpc":"2.0","id":4,"method":"resources/list"}`, `{"jsonrpc":"2.0","id":4,"error":{"code":-32601,"message":"there is no such method"}}`},
		{`{"id":5,"method":"ping"}`, `{"jsonrpc":"2.0","id":5,"result":{}}`},
		{`{`, `{"jsonrpc":"2.0","id":null,"error":{"code":-32700,"message":"this is no request"}}`},
	} {
		if _, err := fmt.Fprintln(conn, tc.ask); err != nil {
			t.Fatal(err)
		}
		line, err := answers.ReadString('\n')
		var got, want any
		if err != nil || json.Unmarshal([]byte(line), &got) != nil || json.Unmarshal([]byte(tc.want), &want) != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %s, %v, want %s", tc.ask, line, err, tc.want)
		}
	}
}

// Calls run beside each other, and a side that has asked its last question still gets the answers.
func TestCallsAtOnce(t *testing.T) {
	var both sync.WaitGroup
	both.Add(2)
	_, conn, answers := connect(t, func(context.Context, string, map[string]any) (string, bool) {
		both.Done()
		both.Wait() // each waits for the other one
		return "ok", false
	})
	const call = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"issue"}}` + "\n"
	if _, err := conn.Write([]byte(call + call)); err != nil {
		t.Fatal(err)
	}
	if err := conn.(*net.UnixConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if line, err := answers.ReadString('\n'); err != nil || !strings.Contains(line, `"ok"`) {
			t.Errorf("%q, %v", line, err)
		}
	}
	if _, err := answers.ReadByte(); err == nil {
		t.Error("the connection stays open")
	}
}

// The end of the server ends each call.
func TestClose(t *testing.T) {
	began, ended := make(chan struct{}), make(chan struct{})
	s, conn, _ := connect(t, func(ctx context.Context, _ string, _ map[string]any) (string, bool) {
		close(began)
		<-ctx.Done()
		close(ended)
		return "", true
	})
	if _, err := fmt.Fprintln(conn, `{"id":1,"method":"tools/call","params":{"name":"issue"}}`); err != nil {
		t.Fatal(err)
	}
	<-began
	s.Close()
	select {
	case <-ended:
	default:
		t.Error("the call goes on")
	}
}
