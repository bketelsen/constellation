package store

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"

	"github.com/bketelsen/constellation/pkg/schema/api"
)

//go:embed push.sql
var pushSQL string

// PushSubscription is where a browser gets its notifications.
type PushSubscription struct {
	BrowserID, Name string
	Endpoint        string
	PublicKey, Auth []byte
	// Pos is the place in the log up to which the browser knows what waits for the owner.
	Pos int64
}

// PushKey returns the Hub's private key for push services. The first call stores the one that
// it gets.
func (s *Store) PushKey(ctx context.Context, fresh []byte) (key []byte, err error) {
	err = s.tx(ctx, func(tx *tx) error {
		if _, err := tx.ExecContext(ctx, "INSERT INTO push_key (id, key) VALUES (1, ?) ON CONFLICT DO NOTHING", fresh); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, "SELECT key FROM push_key").Scan(&key)
	})
	return key, err
}

// Subscribe stores where a browser gets its notifications, in place of what it had. What waits
// now is known to its user. ErrNoToken says that the browser's session has ended.
func (s *Store) Subscribe(ctx context.Context, p PushSubscription) error {
	return s.tx(ctx, func(tx *tx) error {
		// The same browser can have been paired by another name before.
		if _, err := tx.ExecContext(ctx, `DELETE FROM push_subscriptions WHERE browser_id = ?1 OR endpoint = ?2
			OR browser_id IN (SELECT id FROM browsers WHERE revoked_at IS NOT NULL)`, p.BrowserID, p.Endpoint); err != nil {
			return err
		}
		ok, err := update(ctx, tx, `INSERT INTO push_subscriptions (browser_id, endpoint, public_key, auth, pos)
			SELECT id, ?2, ?3, ?4, (SELECT coalesce(max(pos), 0) FROM events) FROM browsers WHERE id = ?1 AND revoked_at IS NULL`,
			p.BrowserID, p.Endpoint, p.PublicKey, p.Auth)
		if err == nil && !ok {
			err = ErrNoToken
		}
		return err
	})
}

// Unsubscribe forgets where a browser gets its notifications, if it is still this endpoint. An
// empty one stands for any.
func (s *Store) Unsubscribe(ctx context.Context, browserID, endpoint string) error {
	return s.tx(ctx, func(tx *tx) error {
		_, err := tx.ExecContext(ctx, "DELETE FROM push_subscriptions WHERE browser_id = ?1 AND (?2 = '' OR endpoint = ?2)", browserID, endpoint)
		return err
	})
}

// PushEndpoint returns where a browser gets its notifications, or "".
func (s *Store) PushEndpoint(ctx context.Context, browserID string) (endpoint string, err error) {
	err = s.read.QueryRowContext(ctx, "SELECT endpoint FROM push_subscriptions WHERE browser_id = ?", browserID).Scan(&endpoint)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return endpoint, err
}

// Notified says that a browser knows what waits for the owner up to a place in the log.
func (s *Store) Notified(ctx context.Context, p PushSubscription, pos int64) error {
	return s.tx(ctx, func(tx *tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE push_subscriptions SET pos = ? WHERE browser_id = ? AND endpoint = ?", pos, p.BrowserID, p.Endpoint)
		return err
	})
}

// ForOwner is a delivery that waits for the owner.
type ForOwner struct {
	api.DeliverySummary
	// Since is the place in the log where it came into its state.
	Since int64
}

// Notices is all that the notifications need, from one moment.
type Notices struct {
	Pos           int64 // the end of the log
	Waiting       []ForOwner
	Subscriptions []PushSubscription // of browsers with a session
}

// Notices reads what waits for the owner, and which browsers want to know.
func (s *Store) Notices(ctx context.Context) (n Notices, err error) {
	tx, err := s.read.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return n, err
	}
	defer tx.Rollback() //nolint:errcheck // a read has nothing to undo
	if err := tx.QueryRowContext(ctx, "SELECT coalesce(max(pos), 0) FROM events").Scan(&n.Pos); err != nil {
		return n, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT p.browser_id, b.name, p.endpoint, p.public_key, p.auth, p.pos
		FROM push_subscriptions p JOIN browsers b ON b.id = p.browser_id WHERE b.revoked_at IS NULL ORDER BY b.name`)
	if err != nil {
		return n, err
	}
	defer rows.Close() //nolint:errcheck // rows.Err reports a failed read
	for rows.Next() {
		var p PushSubscription
		if err := rows.Scan(&p.BrowserID, &p.Name, &p.Endpoint, &p.PublicKey, &p.Auth, &p.Pos); err != nil {
			return n, err
		}
		n.Subscriptions = append(n.Subscriptions, p)
	}
	if err := rows.Err(); err != nil || len(n.Subscriptions) == 0 {
		return n, err
	}
	waiting, err := summaries(ctx, tx, "WHERE d.waits_for = 'owner' ORDER BY d.place, d.ord")
	if err != nil {
		return n, err
	}
	for _, d := range waiting {
		w := ForOwner{DeliverySummary: d}
		// A delivery that waits can have more events in the same state, such as for its label.
		if err := tx.QueryRowContext(ctx, `SELECT coalesce(min(pos), 0) FROM events WHERE stream = ?1 AND seq > (
			SELECT coalesce(max(seq), 0) FROM events WHERE stream = ?1 AND type = 'delivery.state' AND data ->> '$.state' <> ?2)`,
			DeliveryStream(string(d.ID)), string(d.Status.State)).Scan(&w.Since); err != nil {
			return n, err
		}
		n.Waiting = append(n.Waiting, w)
	}
	return n, nil
}
