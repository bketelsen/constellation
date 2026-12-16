// Package mcp offers tools to an agent program in a sandbox, over the Model Context Protocol. The server is
// in the runner's process and listens on a Unix socket. In the sandbox there is only a pipe to it, see
// sandbox.Sandbox. It knows the few requests that a program needs for tools, and no others.
package mcp

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"sync"
)

const (
	// maxLine is the longest request, which has the arguments of a call.
	maxLine = 1 << 20
	// maxConns and maxCalls are how many a program has at a time, of connections, and of calls on one.
	maxConns = 4
	maxCalls = 8
	// version is for a program that does not say which one it speaks.
	version = "2025-06-18"
)

// Tool is what the program hears of a tool. Input is the JSON Schema of its arguments.
type Tool struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Input       any    `json:"inputSchema"`
}

// Call runs a tool. The text is for the model, also when the call has failed. It returns soon after ctx has ended.
type Call func(ctx context.Context, name string, args map[string]any) (text string, failed bool)

// Server offers tools on a socket.
type Server struct {
	tools []Tool
	call  Call
	ln    net.Listener
	end   context.CancelFunc
	conns sync.WaitGroup
}

// Listen starts a server on a new socket.
func Listen(socket string, tools []Tool, call Call) (*Server, error) {
	ln, err := net.Listen("unix", socket)
	if err != nil {
		return nil, fmt.Errorf("tools: %w", err)
	}
	ctx, end := context.WithCancel(context.Background())
	s := &Server{tools: tools, call: call, ln: ln, end: end}
	s.conns.Go(func() { s.accept(ctx) })
	return s, nil
}

// Close ends the server with all its calls, and returns when none runs any more.
func (s *Server) Close() {
	s.end()
	_ = s.ln.Close()
	s.conns.Wait()
}

func (s *Server) accept(ctx context.Context) {
	slots := make(chan struct{}, maxConns)
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}
		select {
		case slots <- struct{}{}:
			s.conns.Go(func() {
				defer func() { <-slots }()
				s.serve(ctx, conn)
			})
		default:
			_ = conn.Close()
		}
	}
}

type request struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params struct {
		ProtocolVersion string         `json:"protocolVersion"`
		Name            string         `json:"name"`
		Arguments       map[string]any `json:"arguments"`
	} `json:"params"`
}

type failure struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *failure        `json:"error,omitempty"`
}

// serve answers one connection until it or ctx ends.
func (s *Server) serve(ctx context.Context, conn net.Conn) {
	ctx, end := context.WithCancel(ctx)
	defer end()
	context.AfterFunc(ctx, func() { _ = conn.Close() })
	var calls sync.WaitGroup
	defer calls.Wait() // a side that asks nothing more still gets its answers
	var mu sync.Mutex
	answer := func(r response) {
		r.JSONRPC = "2.0"
		raw, err := json.Marshal(r)
		if err != nil {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		_, _ = conn.Write(append(raw, '\n'))
	}
	slots := make(chan struct{}, maxCalls)
	lines := bufio.NewScanner(conn)
	lines.Buffer(nil, maxLine)
	for lines.Scan() {
		var r request
		if err := json.Unmarshal(lines.Bytes(), &r); err != nil {
			answer(response{ID: json.RawMessage("null"), Error: &failure{-32700, "this is no request"}})
			continue
		}
		if len(r.ID) == 0 {
			continue // a notification, which wants no answer
		}
		switch r.Method {
		case "initialize":
			answer(response{ID: r.ID, Result: map[string]any{"protocolVersion": cmp.Or(r.Params.ProtocolVersion, version),
				"capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": map[string]any{"name": "constellation", "version": "1"}}})
		case "ping":
			answer(response{ID: r.ID, Result: map[string]any{}})
		case "tools/list":
			answer(response{ID: r.ID, Result: map[string]any{"tools": s.tools}})
		case "tools/call":
			select {
			case slots <- struct{}{}:
			case <-ctx.Done():
				return
			}
			calls.Go(func() {
				defer func() { <-slots }()
				text, failed := s.call(ctx, r.Params.Name, r.Params.Arguments)
				answer(response{ID: r.ID, Result: map[string]any{"content": []map[string]string{{"type": "text", "text": text}}, "isError": failed}})
			})
		default:
			answer(response{ID: r.ID, Error: &failure{-32601, "there is no such method"}})
		}
	}
}
