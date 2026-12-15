package pluginhost

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"sync"
	"time"

	"github.com/bketelsen/constellation/internal/cleantext"
	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/runnerproto"
	"github.com/bketelsen/constellation/pkg/schema/plugin"
	"github.com/bketelsen/constellation/pkg/wire"
)

// maxLine is the longest line the Hub reads from a plugin: a whole task, which
// is the largest thing that the protocol carries, and some room around it.
const maxLine = runnerproto.MaxMessageBytes + 64<<10

// maxText is the longest text of a plugin in a reason or a log line.
const maxText = 1000

// Codes of JSON-RPC 2.0 and of the plugin protocol.
const (
	codeInvalidParams    plugin.ErrorCode = -32602
	codeInternal         plugin.ErrorCode = -32603
	codePermissionDenied plugin.ErrorCode = -32003
)

// errTimeout says that the plugin did not answer in time.
var errTimeout = errors.New("no answer in time")

// conn is the JSON-RPC connection to one plugin process.
type conn struct {
	clock clock.Clock
	// serve answers a hub.call. The connection handles one at a time and reads
	// on after the answer is written, so a plugin cannot pile up calls.
	serve func(plugin.HubCallParams) (any, error)

	lines chan []byte   // to the writer, which holds at most one
	done  chan struct{} // closed when the connection ends

	mu   sync.Mutex
	err  error // why it ended
	last int64
	open map[string]chan plugin.Response // by request id
}

func connect(in io.Writer, out io.Reader, c clock.Clock, serve func(plugin.HubCallParams) (any, error)) *conn {
	p := &conn{clock: c, serve: serve, lines: make(chan []byte), done: make(chan struct{}), open: map[string]chan plugin.Response{}}
	go p.write(in)
	go func() { p.end(p.read(out)) }()
	return p
}

// end ends every open and later call with err. Only the first reason counts.
func (p *conn) end(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.err == nil {
		p.err = err
		close(p.done)
	}
}

// write is the only writer, so a plugin that does not read its stdin holds up
// this goroutine and nothing else.
func (p *conn) write(in io.Writer) {
	for {
		select {
		case line := <-p.lines:
			if _, err := in.Write(line); err != nil {
				p.end(errEnded) // or an answer could wait for this writer
				return
			}
		case <-p.done:
			return
		}
	}
}

// send hands a message to the writer.
func (p *conn) send(ctx context.Context, message any, late <-chan time.Time) error {
	line, err := json.Marshal(message)
	if err != nil {
		return err
	}
	select {
	case p.lines <- append(line, '\n'):
		return nil
	case <-late:
		return errTimeout
	case <-p.done:
		return p.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func message(method plugin.Method, id json.RawMessage, params any) (plugin.Message, error) {
	raw, err := json.Marshal(params)
	body := json.RawMessage(raw)
	return plugin.Message{Jsonrpc: "2.0", ID: id, Method: method, Params: &body}, err
}

// notify sends a notification, and waits until the plugin has read enough of
// the earlier ones.
func (p *conn) notify(ctx context.Context, method plugin.Method, params any) error {
	m, err := message(method, nil, params)
	if err != nil {
		return err
	}
	return p.send(ctx, m, nil)
}

// call sends a request and decodes its result into result.
func (p *conn) call(ctx context.Context, method plugin.Method, params, result any, timeout time.Duration) error {
	late := p.clock.At(p.clock.Now().Add(timeout))
	answer := make(chan plugin.Response, 1)
	p.mu.Lock()
	p.last++
	id := strconv.FormatInt(p.last, 10)
	p.open[id] = answer
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		delete(p.open, id)
	}()
	m, err := message(method, json.RawMessage(id), params)
	if err != nil {
		return err
	}
	if err := p.send(ctx, m, late); err != nil {
		return fmt.Errorf("%s: %w", method, err)
	}
	var response plugin.Response
	select {
	case response = <-answer:
	case <-p.done:
		select {
		case response = <-answer: // it came before the end
		default:
			return fmt.Errorf("%s: %w", method, p.err)
		}
	case <-late:
		return fmt.Errorf("%s: %w", method, errTimeout)
	case <-ctx.Done():
		return ctx.Err()
	}
	if response.Error != nil {
		return fmt.Errorf("%s: the plugin answered error %d: %s", method, response.Error.Code, cleantext.Line(response.Error.Message, maxText))
	}
	if err := wire.Plugin.Decode(response.Result, result); err != nil {
		return fmt.Errorf("%s: invalid answer: %w", method, err)
	}
	return nil
}

// read handles the plugin's lines until there are no more, or one is not in the
// protocol: after that nothing it sends can be trusted.
func (p *conn) read(out io.Reader) error {
	lines := bufio.NewScanner(out)
	lines.Buffer(nil, maxLine)
	for lines.Scan() {
		if err := p.receive(lines.Bytes()); err != nil {
			return fmt.Errorf("it broke the protocol: %w", err)
		}
	}
	if err := lines.Err(); err != nil {
		return fmt.Errorf("cannot read its output: %w", err)
	}
	return errEnded
}

// errEnded says that the plugin's output ended, which is how a connection sees
// that its process exited.
var errEnded = errors.New("it ended")

func (p *conn) receive(line []byte) error {
	var m plugin.Message
	callErr := wire.Plugin.Decode(line, &m)
	if callErr == nil {
		return p.answer(m)
	}
	var r plugin.Response
	if err := wire.Plugin.Decode(line, &r); err != nil {
		return fmt.Errorf("a line that is no message (%w) and no answer (%w)", callErr, err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if open := p.open[string(r.ID)]; open != nil {
		delete(p.open, string(r.ID))
		open <- r
		return nil
	}
	// The answer to a request that timed out can still come.
	if id, err := strconv.ParseInt(string(r.ID), 10, 64); err != nil || id < 1 || id > p.last {
		return fmt.Errorf("an answer to the unknown request %s", r.ID)
	}
	return nil
}

func (p *conn) answer(m plugin.Message) error {
	if m.Method != plugin.MethodHubCall {
		return fmt.Errorf("only the Hub sends %s", m.Method)
	}
	var params plugin.HubCallParams
	if err := wire.Plugin.Decode(*m.Params, &params); err != nil {
		return err
	}
	response := plugin.Response{Jsonrpc: "2.0", ID: m.ID}
	result, err := p.serve(params)
	if err == nil {
		response.Result, err = json.Marshal(result)
	}
	if refused := (callError{}); errors.As(err, &refused) {
		response.Error = &plugin.ErrorObject{Code: refused.code, Message: refused.message}
	} else if err != nil {
		response.Error = &plugin.ErrorObject{Code: codeInternal, Message: "the Hub failed"}
	}
	return p.send(context.Background(), response, nil)
}
