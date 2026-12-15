package main

import (
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strings"
	"unicode"

	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/wire"
)

// tokens finds the Hub's tokens in a text.
var tokens = regexp.MustCompile(`cst_[a-z]+_[0-9A-Za-z]+_[0-9A-Za-z_-]+`)

// redact hides tokens, such as one that was given as an argument by mistake.
func redact(text string) string { return tokens.ReplaceAllString(text, "cst_…") }

// clean makes a text from the Hub or an agent safe for the terminal. Only
// newlines and tabs stay: other control characters could move the cursor, change
// the window title or the clipboard, and invisible format characters could show
// text in another order than it has. They become escapes such as \u001b, which
// mean the same in a double-quoted YAML string.
func clean(text string) string {
	var out strings.Builder
	for _, r := range strings.ReplaceAll(text, "\r\n", "\n") { // an invalid byte becomes U+FFFD
		switch {
		case r == '\r':
			r = '\n' // a progress line
		case r == '\n' || r == '\t' || r == '\u200c' || r == '\u200d': // joiners, as in emoji
		case unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp, unicode.Noncharacter_Code_Point):
			if r > 0xffff {
				_, _ = fmt.Fprintf(&out, `\U%08x`, r)
			} else {
				_, _ = fmt.Fprintf(&out, `\u%04x`, r)
			}
			continue
		}
		out.WriteRune(r)
	}
	return out.String()
}

// The start of each line says where it is from. Only the Hub's own lines start
// with a bracket, so no agent can write one.
const (
	message = "| " // the agent's answer
	call    = "$ " // a tool call
	output  = "> " // what the tool printed
	result  = "= " // how the call ended
)

// printer shows the events of a task.
type printer struct {
	out     io.Writer
	err     error
	open    string            // what the unfinished line is from, or "" at the start of one
	message string            // id of the message whose text came in parts
	outputs map[string]string // what each running call has printed so far
}

func newPrinter(out io.Writer) *printer { return &printer{out: out, outputs: map[string]string{}} }

// text prints a piece of text and leaves its last line open for more from the
// same message or call, which id names.
func (p *printer) text(mark, id, text string) {
	if text == "" {
		return
	}
	if p.open != mark+id {
		p.end()
	}
	for line := range strings.Lines(clean(text)) {
		if p.open == "" {
			p.print(mark)
			p.open = mark + id
		}
		p.print(line)
		if strings.HasSuffix(line, "\n") {
			p.open = ""
		}
	}
}

// output prints what is new in the output of a call. Each event has the output
// from its start on, cut off when it is long, so one that does not go on from
// the last has nothing to add.
func (p *printer) output(call, whole string) {
	if rest, more := strings.CutPrefix(whole, p.outputs[call]); more {
		p.text(output, call, rest)
		p.outputs[call] = whole
	}
}

// end finishes an open line.
func (p *printer) end() {
	if p.open != "" {
		p.print("\n")
		p.open = ""
	}
}

func (p *printer) print(text string) {
	if p.err == nil {
		_, p.err = io.WriteString(p.out, text)
	}
}

// show prints one event. It leaves out the model's thinking and the events that
// repeat what another one says.
func (p *printer) show(event events.Event) error {
	var err error
	switch event.Type {
	case events.EventTypeTaskState:
		var change events.TaskStateChange
		if err = decode(event, &change); err == nil {
			p.end()
			line := "[" + string(change.State) + "]"
			if change.Reason != nil {
				// The reason can have the runner's words.
				line += " " + strings.ReplaceAll(clean(*change.Reason), "\n", " ")
			}
			p.print(line + "\n")
		}
	case events.EventTypeTextDelta:
		var part events.Delta
		if err = decode(event, &part); err == nil {
			p.text(message, part.MessageID, part.Delta)
			p.message = part.MessageID
		}
	case events.EventTypeMessageCompleted:
		var whole events.MessageCompleted
		if err = decode(event, &whole); err == nil {
			if p.message != whole.MessageID {
				p.text(message, whole.MessageID, whole.Text)
			}
			p.end()
		}
	case events.EventTypeToolStarted:
		var started events.ToolStarted
		if err = decode(event, &started); err == nil {
			var args []byte
			if args, err = json.Marshal(started.Args); err == nil {
				p.text(call, started.CallID, started.Name+" "+string(args))
				p.end()
			}
		}
	case events.EventTypeToolOutput:
		var part events.ToolOutput
		if err = decode(event, &part); err == nil {
			p.output(part.CallID, part.Chunk)
		}
	case events.EventTypeToolFinished:
		var finished events.ToolFinished
		if err = decode(event, &finished); err == nil {
			p.output(finished.CallID, finished.Summary) // the start of the output
			delete(p.outputs, finished.CallID)
			p.text(result, finished.CallID, fmt.Sprintf("%s after %d ms\n", finished.Status, finished.DurationMs))
		}
	}
	if err != nil {
		return err
	}
	return p.err
}

func decode(event events.Event, v any) error { return wire.Events.Decode(event.Data, v) }
