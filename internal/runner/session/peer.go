package session

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"sync"

	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/sidecar"
	"github.com/bketelsen/constellation/pkg/wire"
)

// maxLine bounds one message from the sidecar. The largest is a tool call that
// writes a file.
const maxLine = 16 << 20

// Error codes that callers handle, from ErrorCode in the schema.
const (
	CodePromptBusy = sidecar.ErrorCode(-32001)

	codeUnknownMethod = sidecar.ErrorCode(-32601)
	codeFailed        = sidecar.ErrorCode(-32000)
)

// Error is the sidecar's answer to a request that failed.
type Error struct {
	Code    sidecar.ErrorCode
	Message string
}

func (e *Error) Error() string { return fmt.Sprintf("sidecar error %d: %s", e.Code, e.Message) }

// handlers receive what the sidecar sends. gate runs in its own goroutine, so
// that a slow verdict holds up nothing else; the others run in order.
type handlers struct {
	gate      func(sidecar.ToolBeforeParams) (sidecar.Verdict, error)
	event     func(events.Body) error
	toolAfter func(sidecar.ToolAfterParams)
}

// peer is the runner's end of the JSON-RPC connection.
type peer struct {
	handlers handlers

	writing sync.Mutex
	w       io.Writer

	mu      sync.Mutex
	lastID  int64
	open    map[int64]chan sidecar.Response
	failure error         // why the connection ended
	failed  chan struct{} // closed when failure is set
}

func newPeer(w io.Writer, h handlers) *peer {
	return &peer{handlers: h, w: w, open: map[int64]chan sidecar.Response{}, failed: make(chan struct{})}
}

// fail ends every open and later call with err. Only the first reason counts.
func (p *peer) fail(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.failure == nil {
		p.failure = err
		close(p.failed)
	}
}

// call sends a request and decodes its result into result.
func (p *peer) call(method sidecar.Method, params, result any) error {
	return p.callContext(context.Background(), method, params, result)
}

// callContext is call, ending with ctx.
func (p *peer) callContext(ctx context.Context, method sidecar.Method, params, result any) error {
	answer := make(chan sidecar.Response, 1)
	p.mu.Lock()
	p.lastID++
	id := p.lastID
	p.open[id] = answer
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		delete(p.open, id)
	}()

	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	body := json.RawMessage(raw)
	// Write in the background, so that a sidecar which does not read its stdin
	// cannot hold up the deadline or the end of the connection. A failed write
	// is followed by the end of the connection, where run gives the reason.
	go func() {
		_ = p.sendContext(ctx, sidecar.Message{Jsonrpc: "2.0", ID: json.RawMessage(strconv.FormatInt(id, 10)), Method: method, Params: &body})
	}()

	var resp sidecar.Response
	select {
	case resp = <-answer:
	case <-p.failed:
		select {
		case resp = <-answer: // it came before the end
		default:
			return p.failure
		}
	case <-ctx.Done():
		if cause := context.Cause(ctx); cause != nil {
			return cause
		}
		return ctx.Err()
	}
	if resp.Error != nil {
		return &Error{Code: resp.Error.Code, Message: resp.Error.Message}
	}
	return wire.Sidecar.Decode(resp.Result, result)
}

func (p *peer) send(message any) error {
	return p.sendContext(context.Background(), message)
}

// sendContext writes one message unless ctx ended before it got the write lock.
func (p *peer) sendContext(ctx context.Context, message any) error {
	line, err := json.Marshal(message)
	if err != nil {
		return err
	}
	p.writing.Lock()
	defer p.writing.Unlock()
	if err := context.Cause(ctx); err != nil {
		return err
	}
	_, err = p.w.Write(append(line, '\n'))
	return err
}

// notRecorded means that Config.OnEvent did not take an event.
type notRecorded struct {
	event events.EventType
	err   error
}

func (e notRecorded) Error() string { return fmt.Sprintf("%s was not recorded: %v", e.event, e.err) }
func (e notRecorded) Unwrap() error { return e.err }

// read handles messages until r ends. It returns an error when the sidecar
// breaks the protocol, because after that nothing it sends can be trusted, and
// when an event was not recorded.
func (p *peer) read(r io.Reader) error {
	lines := bufio.NewScanner(r)
	lines.Buffer(nil, maxLine)
	for lines.Scan() {
		err := p.receive(lines.Bytes())
		if errors.As(err, new(notRecorded)) {
			return err
		}
		if err != nil {
			return fmt.Errorf("the sidecar broke the protocol: %w", err)
		}
	}
	if err := lines.Err(); err != nil {
		return fmt.Errorf("read from the sidecar: %w", err)
	}
	return nil
}

func (p *peer) receive(line []byte) error {
	var message sidecar.Message
	messageErr := wire.Sidecar.Decode(line, &message)
	if messageErr == nil {
		return p.serve(message)
	}
	var response sidecar.Response
	responseErr := wire.Sidecar.Decode(line, &response)
	if responseErr == nil {
		return p.answer(response)
	}
	return errors.Join(messageErr, responseErr)
}

func (p *peer) answer(response sidecar.Response) error {
	id, err := strconv.ParseInt(string(response.ID), 10, 64)
	p.mu.Lock()
	open := p.open[id]
	delete(p.open, id)
	p.mu.Unlock()
	if err != nil || open == nil {
		if response.Error != nil {
			return fmt.Errorf("error %d for request %s: %s", response.Error.Code, response.ID, response.Error.Message)
		}
		return fmt.Errorf("answer to unknown request %s", response.ID)
	}
	open <- response
	return nil
}

func (p *peer) serve(message sidecar.Message) error {
	if message.ID != nil {
		if message.Method != sidecar.MethodToolBefore {
			_ = p.send(refusal(message.ID, codeUnknownMethod, fmt.Sprintf("the runner does not serve %s", message.Method)))
			return nil
		}
		var call sidecar.ToolBeforeParams
		if err := wire.Sidecar.Decode(*message.Params, &call); err != nil {
			return err
		}
		go p.decide(message.ID, call)
		return nil
	}
	switch message.Method {
	case sidecar.MethodEvent:
		// The contract has no id, seq or stream here, so Decode refuses an
		// event that carries one.
		var body events.Body
		if err := wire.Sidecar.Decode(*message.Params, &body); err != nil {
			return err
		}
		if !SidecarMayEmit(body.Type) {
			return fmt.Errorf("the sidecar may not emit %s", body.Type)
		}
		return p.handlers.event(body)
	case sidecar.MethodToolAfter:
		var call sidecar.ToolAfterParams
		if err := wire.Sidecar.Decode(*message.Params, &call); err != nil {
			return err
		}
		p.handlers.toolAfter(call)
		return nil
	case sidecar.MethodPiEvent: // debugging only
		return nil
	}
	return fmt.Errorf("%s without an id", message.Method)
}

// decide answers a tool.before request. The sidecar blocks the call on any
// answer but a valid verdict that lets it run.
func (p *peer) decide(id json.RawMessage, call sidecar.ToolBeforeParams) {
	verdict, err := p.handlers.gate(call)
	var result json.RawMessage
	if err == nil {
		result, err = json.Marshal(verdict)
	}
	if err != nil {
		_ = p.send(refusal(id, codeFailed, "tool gate: "+err.Error()))
		return
	}
	_ = p.send(sidecar.Response{Jsonrpc: "2.0", ID: id, Result: result})
}

func refusal(id json.RawMessage, code sidecar.ErrorCode, message string) sidecar.Response {
	return sidecar.Response{Jsonrpc: "2.0", ID: id, Error: &sidecar.ErrorObject{Code: code, Message: message}}
}
