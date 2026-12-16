package hub

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/bketelsen/constellation/internal/hub/auth"
	"github.com/bketelsen/constellation/internal/hub/logbuf"
	"github.com/bketelsen/constellation/internal/hub/store"
)

// defaultLogLines is how many of the newest lines GET /v1/logs starts with.
const defaultLogLines = 100

// serveLogs streams the lines that hubd logged, as server-sent events: the last
// ?last=N lines (100 by default, at most what the Hub keeps), oldest first, and
// then each new one. The data of a message is the line as a JSON string and
// its id is the id of the line; a client that sends it back as Last-Event-ID
// gets the lines after it, so it can stop and go on without a gap. It answers
// 404 for a Hub that does not keep its log.
func (h *Hub) serveLogs(w http.ResponseWriter, r *http.Request, token store.Token) {
	if h.Logs == nil {
		http.Error(w, "this Hub does not keep its log", http.StatusNotFound)
		return
	}
	ctx := r.Context()
	n := defaultLogLines
	if q, ok := r.URL.Query()["last"]; ok {
		v, err := strconv.Atoi(q[len(q)-1])
		if err != nil || len(q) != 1 || v < 0 || v > logbuf.Capacity {
			http.Error(w, fmt.Sprintf("last must be a number from 0 to %d, once", logbuf.Capacity), http.StatusBadRequest)
			return
		}
		n = v
	}
	var pos int64
	resume := false
	if id := r.Header.Get("Last-Event-ID"); id != "" {
		v, err := strconv.ParseInt(id, 10, 64)
		if err != nil || v < 0 {
			http.Error(w, "Last-Event-ID is not the id of a line", http.StatusBadRequest)
			return
		}
		pos, resume = v, true
	}
	greeting := ": connected\n\n"
	if newest := h.Logs.Last(1); resume && len(newest) > 0 && pos > newest[0].ID {
		// The ids began again, because the Hub did: what the client has is not from this log.
		pos, resume, greeting = 0, false, reset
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
	for err == nil {
		if err = auth.Active(ctx, h.Store, token.ID); err != nil {
			break
		}
		changed := h.Logs.Changed() // before the read, so nothing is missed
		var lines []logbuf.Line
		if resume {
			lines = h.Logs.After(pos)
		} else {
			lines = h.Logs.Last(n)
			resume = true
		}
		for _, l := range lines {
			var raw []byte
			if raw, err = json.Marshal(l.Text); err != nil {
				break
			}
			if err = send(fmt.Sprintf("id: %d\ndata: %s\n\n", l.ID, raw)); err != nil {
				break
			}
			pos = l.ID
		}
		if err != nil {
			break
		}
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
		h.Logger.Warn("log stream ended", "client", token.Name, "error", err)
	}
}
