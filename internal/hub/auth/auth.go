// Package auth issues and checks the Hub's bearer tokens. A client token opens
// the API, a runner token opens the runner connection, and neither does the
// other's job. An updater token opens only the drain and the list of connected runners, which a client's does too. A chief's
// token opens what Hub.Handler names for it. The Hub stores only a hash, and no error here holds a token.
package auth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/project"
)

// The kinds of token.
const (
	Client = "client"
	Runner = "runner"
	// Updater is the kind of a token for the drain alone (docs/design/updater.md).
	Updater = store.KindUpdater
	// Chief is the kind of the token of the chief's service (docs/design/chief-session.md).
	Chief = store.KindChief
)

var (
	// ErrUnauthenticated is returned for a missing, malformed, wrong or revoked token.
	ErrUnauthenticated = errors.New("missing, wrong or revoked token")
	// ErrWrongKind is returned for a good token on an endpoint of another kind.
	ErrWrongKind = errors.New("this kind of token cannot use this endpoint")
)

// A token is cst_<kind>_<id>_<secret>. The id finds the row; only the hash of
// the whole token decides. The secret has 256 random bits, so a plain SHA-256
// is enough: there is nothing to guess that a slow hash would protect.
const prefix = "cst_"

// NewClient issues a client token. This is the only time anyone sees it.
func NewClient(ctx context.Context, db *store.Store, name string) (token string, err error) {
	_, token, err = issue(ctx, db, Client, name, nil)
	return token, err
}

// NewUpdater issues a token for the drain alone. This is the only time anyone sees it.
func NewUpdater(ctx context.Context, db *store.Store, name string) (token string, err error) {
	_, token, err = issue(ctx, db, Updater, name, nil)
	return token, err
}

// NewChief issues the token of the chief's service. This is the only time anyone sees it.
func NewChief(ctx context.Context, db *store.Store, name string) (token string, err error) {
	_, token, err = issue(ctx, db, Chief, name, nil)
	return token, err
}

// NewRunner registers a runner with its trust and issues its token. The runner
// needs both the id and the token.
func NewRunner(ctx context.Context, db *store.Store, name string, trust store.Trust) (id, token string, err error) {
	if trust.Isolation != project.RunnerIsolationSandbox && trust.Isolation != project.RunnerIsolationHost {
		return "", "", fmt.Errorf("isolation must be sandbox or host, not %q", trust.Isolation)
	}
	if trust.MaxSlots < 0 {
		return "", "", errors.New("max slots must not be negative")
	}
	return issue(ctx, db, Runner, name, &trust)
}

func issue(ctx context.Context, db *store.Store, kind, name string, trust *store.Trust) (id, token string, err error) {
	if name == "" {
		return "", "", errors.New("a token needs a name")
	}
	id, token = secret(kind)
	if err := db.AddToken(ctx, store.Token{ID: id, Kind: kind, Name: name, Hash: hash(token)}, trust); err != nil {
		return "", "", err
	}
	return id, token, nil
}

func hash(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

// Check finds the token in a request's Authorization header and returns its
// row when it is good, of a wanted kind and not revoked.
func Check(ctx context.Context, db *store.Store, r *http.Request, kinds ...string) (store.Token, error) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return store.Token{}, ErrUnauthenticated
	}
	return check(ctx, db, token, kinds...)
}

func check(ctx context.Context, db *store.Store, token string, kinds ...string) (store.Token, error) {
	parts := strings.SplitN(token, "_", 4)
	if len(parts) != 4 {
		return store.Token{}, ErrUnauthenticated
	}
	row, err := db.Token(ctx, parts[2])
	if err != nil && !errors.Is(err, store.ErrNoToken) {
		return store.Token{}, err
	}
	// An unknown id has no hash, which never equals one.
	if subtle.ConstantTimeCompare(row.Hash, hash(token)) != 1 || row.Revoked {
		return store.Token{}, ErrUnauthenticated
	}
	if !slices.Contains(kinds, row.Kind) {
		return store.Token{}, ErrWrongKind
	}
	return row, nil
}

// Active returns ErrUnauthenticated once a token is revoked. A long connection
// asks again and again, because another process can revoke a token.
func Active(ctx context.Context, db *store.Store, id string) error {
	row, err := db.Token(ctx, id)
	if err == nil && row.Revoked || errors.Is(err, store.ErrNoToken) {
		err = ErrUnauthenticated
	}
	return err
}
