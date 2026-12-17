package store

import (
	"context"
	"database/sql"
	"time"

	"github.com/bketelsen/constellation/pkg/schema/api"
)

// Home is all that the home page of the web app shows from the database, from one moment.
type Home struct {
	At         time.Time
	Deliveries []api.DeliverySummary // in the order of DeliverySummaries
	Drain      Drain
	Draining   bool
	Running    int                   // the tasks that hold a lease
	Proposals  []api.ProjectProposal // as WaitingProposals
	// Refinements are those that go on, oldest first.
	Refinements []api.RefinementLine
	Taps        []Tap       // as WaitingTaps
	Ideas       int         // how many are open
	ChiefOrder  *ChiefOrder // the newest one, if the old order can come back
}

// Home reads the open deliveries, up to ended of those that have ended, whether the Hub drains, and
// the changes of projects that wait for the owner.
func (s *Store) Home(ctx context.Context, ended int) (h Home, err error) {
	tx, err := s.read.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return h, err
	}
	defer tx.Rollback() //nolint:errcheck // a read has nothing to undo
	// One time for all of it. A change that is stored after the first read is not in the answer.
	h.At = s.clock.Now().UTC()
	if h.Deliveries, err = openAndEnded(ctx, tx, ended); err != nil {
		return h, err
	}
	if h.Drain, h.Draining, err = drain(ctx, tx, h.At); err != nil {
		return h, err
	}
	if h.Proposals, err = waitingProposals(ctx, tx); err != nil {
		return h, err
	}
	if h.Refinements, err = refinementLines(ctx, tx); err != nil {
		return h, err
	}
	if h.Taps, err = taps(ctx, tx, waitingTaps); err != nil {
		return h, err
	}
	if h.Ideas, err = openIdeas(ctx, tx, ""); err != nil {
		return h, err
	}
	orders, err := chiefOrders(ctx, tx, h.At.UnixMilli(), "WHERE o.at > ?", h.At.Add(-Day).UnixMilli())
	if err != nil {
		return h, err
	}
	if len(orders) > 0 && orders[0].Undo {
		h.ChiefOrder = &orders[0]
	}
	h.Running, err = running(ctx, tx)
	return h, err
}
