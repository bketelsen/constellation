package hub

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/bketelsen/constellation/internal/hub/auth"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/wire"
)

// The chief's service has a session with a shell in it, so the Hub trusts nothing that comes from there: a browser
// gets the types that the Hub sets, only the statuses that the page knows, and no header of the service
// (docs/design/chief-session.md).

const (
	noChat    = "this Hub has no service of the chief: hubd serve was started without -chief-socket"
	chatAway  = "the chief's service does not answer"
	chatLimit = 1 << 20
	// chatPatience is how long the service may take to begin an answer.
	chatPatience = 10 * time.Second
	// chatQuiet is how long a stream may be without a word. The service sends a comment each 15 seconds.
	chatQuiet = 45 * time.Second
)

func (h *Hub) guardChat(next func(http.ResponseWriter, *http.Request, store.Token)) http.HandlerFunc {
	return h.guardBrowser(func(w http.ResponseWriter, r *http.Request, token store.Token) {
		if h.Chat == "" {
			http.Error(w, noChat, http.StatusNotFound)
			return
		}
		next(w, r, token)
	})
}

// errNotSent says that the service did not get the request.
var errNotSent = errors.New("not sent")

// askChat asks the service. The caller closes the body, which ends with ctx.
func (h *Hub) askChat(ctx context.Context, method, path string, body []byte, after string) (*http.Response, error) {
	transport := &http.Transport{
		DisableKeepAlives:     true,
		ResponseHeaderTimeout: chatPatience,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			c, err := (&net.Dialer{Timeout: chatPatience}).DialContext(ctx, "unix", h.Chat)
			if err != nil {
				return nil, errors.Join(errNotSent, err)
			}
			return c, nil
		},
	}
	r, err := http.NewRequestWithContext(ctx, method, "http://chief"+path, bytes.NewReader(body))
	if err != nil {
		return nil, errors.Join(errNotSent, err)
	}
	if after != "" {
		r.Header.Set("Last-Event-ID", after)
	}
	return transport.RoundTrip(r)
}

// chatRefused passes on what the service says when it does not do something.
func chatRefused(w http.ResponseWriter, resp *http.Response) {
	status := resp.StatusCode
	if status != http.StatusBadRequest && status != http.StatusNotFound && status != http.StatusConflict {
		status = http.StatusInternalServerError // others mean something else to the page, such as that it is not paired
	}
	text, err := io.ReadAll(io.LimitReader(resp.Body, 1000))
	if err != nil || len(text) == 0 {
		text = []byte(chatAway)
	}
	http.Error(w, strings.ToValidUTF8(string(text), "?"), status)
}

func (h *Hub) serveChat(w http.ResponseWriter, r *http.Request, token store.Token) {
	ctx, cancel := context.WithTimeout(r.Context(), chatPatience)
	defer cancel()
	resp, err := h.askChat(ctx, http.MethodGet, "/state", nil, "")
	if err != nil {
		h.chatFailed(w, token, http.StatusBadGateway, err)
		return
	}
	defer resp.Body.Close() //nolint:errcheck // it was only read
	if resp.StatusCode != http.StatusOK {
		chatRefused(w, resp)
		return
	}
	out := api.Chat{At: h.Clock.Now().UTC(), App: h.app.Version()}
	waiting, err := h.Store.WaitingTaps(ctx)
	if err == nil {
		out.Proposals, err = h.Store.WaitingProposals(ctx)
	}
	if err != nil {
		h.failed(w, token, "chat", err)
		return
	}
	out.Taps = tapsOf(waiting)
	raw, err := io.ReadAll(io.LimitReader(resp.Body, chatLimit))
	if err == nil {
		err = wire.API.Decode(raw, &out.State)
	}
	if err != nil {
		h.chatFailed(w, token, http.StatusBadGateway, err)
		return
	}
	h.writeJSON(w, http.StatusOK, token, out)
}

// serveToChat passes a request of the owner on. With 500 nobody knows whether the service has got it, so the page
// sends the same again.
func (h *Hub) serveToChat(w http.ResponseWriter, r *http.Request, token store.Token) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, chatLimit))
	if err != nil {
		http.Error(w, "the request is too long or was cut off", http.StatusBadRequest)
		return
	}
	path := "/model"
	if id := r.PathValue("conversation"); id != "" {
		path = "/conversations/" + url.PathEscape(id) + r.URL.Path[strings.LastIndexByte(r.URL.Path, '/'):]
	}
	ctx, cancel := context.WithTimeout(r.Context(), chatPatience)
	defer cancel()
	resp, err := h.askChat(ctx, http.MethodPost, path, body, "")
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, errNotSent) {
			status = http.StatusBadGateway
		}
		h.chatFailed(w, token, status, err)
		return
	}
	defer resp.Body.Close() //nolint:errcheck // the status says all
	if resp.StatusCode != http.StatusOK {
		chatRefused(w, resp)
		return
	}
	h.writeJSON(w, http.StatusOK, token, struct{}{})
}

// serveChatEvents passes the events of a conversation on, as long as the browser is let in.
func (h *Hub) serveChatEvents(w http.ResponseWriter, r *http.Request, token store.Token) {
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	resp, err := h.askChat(ctx, http.MethodGet, "/conversations/"+url.PathEscape(r.PathValue("conversation"))+"/events", nil, r.Header.Get("Last-Event-ID"))
	if err != nil {
		h.chatFailed(w, token, http.StatusBadGateway, err)
		return
	}
	defer resp.Body.Close() //nolint:errcheck // it was only read
	if resp.StatusCode != http.StatusOK {
		chatRefused(w, resp)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	out := http.NewResponseController(w)
	quiet := time.AfterFunc(chatQuiet, cancel)
	defer quiet.Stop()
	part := make([]byte, 32<<10)
	for {
		n, err := resp.Body.Read(part)
		if n > 0 {
			quiet.Reset(chatQuiet)
			// For each part, and at least with each comment: a browser that the owner has put out gets nothing more.
			if auth.Active(ctx, h.Store, token.ID) != nil || out.SetWriteDeadline(time.Now().Add(sendTimeout)) != nil {
				return
			}
			if _, err := w.Write(part[:n]); err != nil || out.Flush() != nil {
				return
			}
		}
		if err != nil {
			return // the page comes back for the rest
		}
	}
}

func (h *Hub) chatFailed(w http.ResponseWriter, token store.Token, status int, err error) {
	h.Logger.Warn("the chief's service", "client", token.Name, "error", err)
	http.Error(w, chatAway, status)
}
