package hub

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/bketelsen/constellation/internal/hub/auth"
	"github.com/bketelsen/constellation/internal/hub/logbuf"
	"github.com/bketelsen/constellation/internal/hub/store"
)

// defaultLogLines is how many of the newest lines GET /v1/logs starts with.
const defaultLogLines = 100

// serveLogs streams the lines that hubd logged, as server-sent events: the last
// ?last=N lines (100 by default, at most what the Hub keeps), oldest first, and
// then each new one; with ?follow=false it ends after the lines that are there now. The data of a message is the line as a JSON string and
// its id is the generation of the log and the number of the line; a client that sends it back as Last-Event-ID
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
	follow := true
	if q, ok := r.URL.Query()["follow"]; ok {
		if len(q) != 1 || q[0] != "true" && q[0] != "false" {
			http.Error(w, "follow must be true or false, once", http.StatusBadRequest)
			return
		}
		follow = q[0] == "true"
	}
	var pos int64
	resume := false
	gen := h.Logs.Generation()
	greeting := ": connected\n\n"
	if id := r.Header.Get("Last-Event-ID"); id != "" {
		g, num, ok := strings.Cut(id, "-")
		v, err := strconv.ParseInt(num, 10, 64)
		switch {
		case ok && g != gen && err == nil && v >= 0 && g != "":
			// The ids began again, because the Hub did: what the client has is not from this log.
			greeting = reset
		case !ok || err != nil || v < 0 || g != gen:
			http.Error(w, "Last-Event-ID is not the id of a line", http.StatusBadRequest)
			return
		default:
			pos, resume = v, true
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
			// A slow client can read for long: look again before each line.
			if err = auth.Active(ctx, h.Store, token.ID); err != nil {
				break
			}
			var raw []byte
			if raw, err = json.Marshal(l.Text); err != nil {
				break
			}
			if err = send(fmt.Sprintf("id: %s-%d\ndata: %s\n\n", gen, l.ID, raw)); err != nil {
				break
			}
			pos = l.ID
		}
		if err != nil {
			break
		}
		if !follow {
			return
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
