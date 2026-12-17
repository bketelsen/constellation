package hub

import (
	"context"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/bketelsen/constellation/internal/hub/auth"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/wire"
)

// Browsers says in which ways a browser may come to the Hub (ADR-0022). The zero value lets
// none in.
type Browsers struct {
	// Local has the names of the address on loopback, with the port, such as localhost:8484.
	Local []string
	// Tailnet is the Hub's own node, nil without one.
	Tailnet Tailnet
	// Users are the owner's users on the tailnet.
	Users []string
}

// Tailnet is what the Hub has to know of its own node.
type Tailnet interface {
	// Name is the full name of the node, empty until it is on the tailnet.
	Name() string
	// User is the user whose device a connection comes from.
	User(ctx context.Context, remoteAddr string) (string, error)
}

// The cookies with the session. The prefix makes a browser keep it for this host only, and send
// it only with TLS. There is no TLS on loopback.
const (
	tailnetCookie = "__Host-constellation"
	localCookie   = "constellation"
	// sessionAge is as long as browsers keep a cookie.
	sessionAge = 400 * 24 * time.Hour
)

// errDoor is why a browser may not come in, in words for its user.
type errDoor string

func (e errDoor) Error() string { return string(e) }

// way finds the address of the web app that a request came to, with the origin of its pages and
// the cookie that has the session there.
func (h *Hub) way(r *http.Request) (origin, cookie string, err error) {
	host := strings.ToLower(r.Host)
	switch b := h.Browsers; {
	case r.TLS == nil && slices.Contains(b.Local, host):
		return "http://" + host, localCookie, nil
	case r.TLS != nil && b.Tailnet != nil && b.Tailnet.Name() != "" && host == strings.ToLower(b.Tailnet.Name()):
		return "https://" + host, tailnetCookie, nil
	}
	return "", "", errDoor("the web app is not at this address: hubd browser NAME on the Hub's machine prints the right one")
}

// door checks the way a browser's request came: the address, the page that sent it, and on the
// tailnet the user. It returns the cookie that has the session there.
func (h *Hub) door(r *http.Request) (cookie string, err error) {
	origin, cookie, err := h.way(r)
	if err != nil {
		return "", err
	}
	// A browser names the page that sent the request. SameSite alone would let in a page of
	// another port of this machine.
	reads := r.Method == http.MethodGet || r.Method == http.MethodHead
	from, site := r.Header.Get("Origin"), r.Header.Get("Sec-Fetch-Site")
	if from != origin && (from != "" || !reads) || site != "" && site != "same-origin" && (site != "none" || !reads) {
		return "", errDoor("this request is from another page")
	}
	if cookie != tailnetCookie {
		return cookie, nil
	}
	user, err := h.Browsers.Tailnet.User(r.Context(), r.RemoteAddr)
	if err != nil {
		h.Logger.Warn("the tailnet does not say who this is", "remote", r.RemoteAddr, "error", err)
		return "", errDoor("the tailnet does not say whose device this is")
	}
	if !slices.ContainsFunc(h.Browsers.Users, func(u string) bool { return strings.EqualFold(u, user) }) {
		return "", errDoor(fmt.Sprintf("the tailnet user %s is not one of the owner's in the Hub's settings", user))
	}
	return cookie, nil
}

// guardOwner lets a client token in, or a paired browser, for what both may do.
func (h *Hub) guardOwner(next func(http.ResponseWriter, *http.Request, store.Token), also ...string) http.HandlerFunc {
	client := h.guard(auth.Client, next, also...)
	return func(w http.ResponseWriter, r *http.Request) {
		_, local := r.Cookie(localCookie)
		_, tailnet := r.Cookie(tailnetCookie)
		if r.Header.Get("Authorization") != "" || local != nil && tailnet != nil {
			client(w, r)
			return
		}
		cookie, err := h.door(r)
		var token store.Token
		if err == nil {
			token, err = auth.CheckSession(r.Context(), h.Store, r, cookie)
		}
		if err != nil {
			h.refuse(w, r, err)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead && !isJSON(w, r) {
			return
		}
		next(w, r, token)
	}
}

// guardBrowser lets only a paired browser in, and the kinds of token in also.
func (h *Hub) guardBrowser(next func(http.ResponseWriter, *http.Request, store.Token), also ...string) http.HandlerFunc {
	return h.guardOwner(func(w http.ResponseWriter, r *http.Request, token store.Token) {
		if token.Kind != auth.Browser && !slices.Contains(also, token.Kind) {
			http.Error(w, "only a paired browser can use this endpoint", http.StatusForbidden)
			return
		}
		next(w, r, token)
	}, also...)
}

// isJSON refuses a body that a form of another page could send.
func isJSON(w http.ResponseWriter, r *http.Request) bool {
	if kind, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || kind != "application/json" {
		http.Error(w, "the body must be application/json", http.StatusUnsupportedMediaType)
		return false
	}
	return true
}

// servePair trades the code of hubd browser for a session, which the browser gets as a cookie.
func (h *Hub) servePair(w http.ResponseWriter, r *http.Request) {
	cookie, err := h.door(r)
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	if !isJSON(w, r) {
		return
	}
	var body api.NewSession
	if !readBody(w, r, wire.API, 4<<10, &body) {
		return
	}
	name, session, err := auth.Pair(r.Context(), h.Store, body.Code)
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	h.Logger.Info("browser paired", "browser", name)
	http.SetCookie(w, &http.Cookie{Name: cookie, Value: session, Path: "/", MaxAge: int(sessionAge.Seconds()),
		HttpOnly: true, Secure: cookie == tailnetCookie, SameSite: http.SameSiteStrictMode})
	h.writeJSON(w, http.StatusOK, store.Token{Name: name}, api.Session{Name: name})
}

// refuse answers a browser that may not come in.
func (h *Hub) refuse(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.As(err, new(errDoor)):
		http.Error(w, err.Error(), http.StatusForbidden)
	case errors.Is(err, auth.ErrUnauthenticated), errors.Is(err, auth.ErrWrongKind):
		http.Error(w, "this browser is not paired, or its link was used already or is too old: run hubd browser NAME on the Hub's machine", http.StatusUnauthorized)
	default:
		http.Error(w, "internal error", http.StatusInternalServerError)
	}
	h.Logger.Warn("browser refused", "path", r.URL.Path, "remote", r.RemoteAddr, "error", err)
}
