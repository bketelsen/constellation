package hub

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/bketelsen/constellation/internal/hub/auth"
	"github.com/bketelsen/constellation/internal/hub/store"
)

const (
	// keepalive is the time between comments on a quiet stream, so a proxy does
	// not close it.
	keepalive = 15 * time.Second
	batch     = 256
	// sendTimeout is how long a client may take to read a batch.
	sendTimeout = 30 * time.Second
	// reset tells a client to forget what it has. The log comes from its first event.
	reset = "id:\nevent: reset\ndata: {}\n\n"
)

// serveEvents streams the log: what is in it and then what comes. With
// ?stream=... (repeatable) it sends only those streams. The id of each message
// is the event's id. A client that sends it back as Last-Event-ID gets exactly
// what follows; one that sends none starts at the first event. For an id that
// the log does not have, the Hub says "reset" and starts at the first event. It
// does the same, also in the middle of a stream, when something that the client
// should have got next was removed from the log (ADR-0026).
// A name KIND/* matches each stream that starts with KIND/. ?from=end starts
// after the newest event that the log has now; Last-Event-ID wins over it. With
// from=end, or a filter that matches nothing yet, ": connected" comes at once;
// otherwise the first comment comes only after everything that was in the log, so
// a client that has seen no event by then knows that there is none.
func (h *Hub) serveEvents(w http.ResponseWriter, r *http.Request, token store.Token) {
	ctx := r.Context()
	var pos int64
	// The newest removal that this client began after. One that comes back can have
	// missed any of them.
	var known int64
	var greeting string
	streams := r.URL.Query()["stream"]
	for _, name := range streams {
		if err := checkStream(name); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	from := r.URL.Query()["from"]
	if len(from) > 1 || (len(from) == 1 && from[0] != "end") {
		http.Error(w, `from must be "end", once`, http.StatusBadRequest)
		return
	}
	connected := false // whether to say at once that the client is connected
	if id := r.Header.Get("Last-Event-ID"); id != "" {
		p, ok, err := h.Store.Position(ctx, id)
		if err != nil {
			h.Logger.Error("event stream", "client", token.Name, "error", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if pos = p; !ok {
			greeting = reset
		}
	} else if len(from) == 1 {
		// The place is fixed before the comment: an event written after the
		// client saw it is above pos and so is sent.
		p, err := h.Store.LastPos(ctx)
		if err != nil {
			h.Logger.Error("event stream", "client", token.Name, "error", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		pos, connected = p, true
		greeting = ": connected\n\n"
	}
	first := len(streams) > 0 && !connected
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	out := http.NewResponseController(w)
	send := func(text string) error {
		if err := out.SetWriteDeadline(time.Now().Add(sendTimeout)); err != nil {
			return err
		}
		if _, err := w.Write([]byte(text)); err != nil {
			return err
		}
		return out.Flush()
	}
	err := send(greeting)
	for err == nil {
		if err = auth.Active(ctx, h.Store, token.ID); err != nil {
			break
		}
		changed := h.Store.Changed() // before the read, so nothing is missed
		if pos == 0 {
			if known, err = h.Store.LastRemoval(ctx); err != nil { // the client has nothing yet
				break
			}
		}
		var entries []store.Entry
		if entries, err = h.Store.EventsAfter(ctx, pos, streams, batch); err != nil {
			break
		}
		// After the read: if something was missing in it, this says so. A client that has nothing yet
		// has nothing to forget.
		gone := false
		if pos > 0 {
			if gone, err = h.Store.RemovedAfter(ctx, pos, streams, known); err != nil {
				break
			}
		}
		if gone {
			pos, first = 0, len(streams) > 0
			err = send(reset)
			continue
		}
		for _, e := range entries {
			// Again for each event: a slow client can take long over a batch.
			if err = auth.Active(ctx, h.Store, token.ID); err != nil {
				break
			}
			var raw []byte
			if raw, err = json.Marshal(e.Event); err != nil {
				break
			}
			if err = send(fmt.Sprintf("id: %s\ndata: %s\n\n", e.Event.ID, raw)); err != nil {
				break
			}
			pos = e.Pos
		}
		if err != nil || len(entries) == batch {
			first = false
			continue
		}
		if first && len(entries) == 0 {
			// A filter that matches nothing yet: say that the stream is open.
			err = send(": connected\n\n")
		}
		first = false
		if err != nil {
			break
		}
		// Wait on the same changed channel across keepalives, so an idle
		// stream does not rescan the log just to send a keepalive.
		next := h.Clock.Now().Add(keepalive)
	wait:
		for {
			select {
			case <-ctx.Done():
				err = ctx.Err()
				break wait
			case <-changed:
				break wait
			case <-h.Clock.At(next):
				if err = auth.Active(ctx, h.Store, token.ID); err != nil {
					break wait
				}
				if err = send(": keepalive\n\n"); err != nil {
					break wait
				}
				next = h.Clock.Now().Add(keepalive)
			}
		}
	}
	if ctx.Err() == nil {
		h.Logger.Warn("event stream ended", "client", token.Name, "error", err)
	}
}

// checkStream refuses a ?stream= that can never match. "*" is special only as
// the last character after a "/" that follows at least one character.
func checkStream(name string) error {
	kind, wild := strings.CutSuffix(name, "/*")
	if !wild {
		kind = name
	}
	if strings.Contains(kind, "*") || (wild && kind == "") {
		return fmt.Errorf("stream %q: * is only allowed as the last character, after KIND/ with a KIND of at least one character", name)
	}
	if wild && strings.Contains(kind, "/") {
		return fmt.Errorf("stream %q: KIND in KIND/* must not contain a /", name)
	}
	return nil
}
