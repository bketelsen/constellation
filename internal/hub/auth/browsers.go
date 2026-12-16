package auth

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/bketelsen/constellation/internal/hub/store"
)

// Browser is the kind of a paired browser's session. It is in a cookie and never in an
// Authorization header, and it opens only what the web app needs.
const Browser = store.KindBrowser

// PairingTime is how long a code for a browser works.
const PairingTime = 10 * time.Minute

// NewPairing makes a code that a browser can trade once for a session with that name. This is
// the only time anyone sees it.
func NewPairing(ctx context.Context, db *store.Store, name string, now time.Time) (code string, err error) {
	if name == "" {
		return "", errors.New("a browser needs a name")
	}
	id, code := secret("pair")
	return code, db.AddPairing(ctx, id, name, hash(code), now.Add(PairingTime))
}

// Pair trades a code for a session. This is the only time anyone sees the session.
func Pair(ctx context.Context, db *store.Store, code string) (name, session string, err error) {
	parts := strings.SplitN(code, "_", 4)
	if len(parts) != 4 {
		return "", "", ErrUnauthenticated
	}
	id, session := secret(Browser)
	name, err = db.Pair(ctx, parts[2], hash(code), store.Token{ID: id, Hash: hash(session)})
	if errors.Is(err, store.ErrNoToken) {
		err = ErrUnauthenticated
	}
	if err != nil {
		return "", "", err
	}
	return name, session, nil
}

// CheckSession finds the session in a cookie of the request. Only a request that came in the
// right way may get here, see the Hub's door.
func CheckSession(ctx context.Context, db *store.Store, r *http.Request, cookie string) (store.Token, error) {
	c, err := r.Cookie(cookie)
	if err != nil {
		return store.Token{}, ErrUnauthenticated
	}
	return check(ctx, db, c.Value, Browser)
}

// secret makes an id, and a token with it and 256 random bits.
func secret(kind string) (id, token string) {
	random := make([]byte, 32)
	rand.Read(random) //nolint:errcheck // never fails, it ends the program instead
	id = ulid.Make().String()
	return id, prefix + kind + "_" + id + "_" + base64.RawURLEncoding.EncodeToString(random)
}
