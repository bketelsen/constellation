package hub

import (
	"encoding/json"
	"fmt"
	"net/http"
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
)

// serveEvents streams the log: what is in it and then what comes. With
// ?stream=... (repeatable) it sends only those streams. The id of each message
// is the event's id. A client that sends it back as Last-Event-ID gets exactly
// what follows; one that sends none starts at the first event. For an id that
// the log does not have, the Hub says "reset" and starts at the first event.
// The first comment comes only after everything that was in the log, so a client
// that has seen no event by then knows that there is none.
func (h *Hub) serveEvents(w http.ResponseWriter, r *http.Request, token store.Token) {
	ctx := r.Context()
	var pos int64
	var greeting string
	if id := r.Header.Get("Last-Event-ID"); id != "" {
		p, ok, err := h.Store.Position(ctx, id)
		if err != nil {
			h.Logger.Error("event stream", "client", token.Name, "error", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if pos = p; !ok {
			greeting = "id:\nevent: reset\ndata: {}\n\n"
		}
	}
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
	streams := r.URL.Query()["stream"]
	for err == nil {
		if err = auth.Active(ctx, h.Store, token.ID); err != nil {
			break
		}
		changed := h.Store.Changed() // before the read, so nothing is missed
		var entries []store.Entry
		if entries, err = h.Store.EventsAfter(ctx, pos, streams, batch); err != nil {
			break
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
			continue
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
