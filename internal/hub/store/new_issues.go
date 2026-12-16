package store

import (
	"context"
	_ "embed"
	"errors"
	"time"
)

//go:embed new_issues.sql
var newIssuesSQL string

// NewIssue is an issue that the owner let the Hub open at GitHub.
type NewIssue struct {
	// Change is the request of the page, and Offer the card of the chief that it is from.
	Change                        Change
	Offer, Project, Repo, Browser string
	// At is when the Hub asked GitHub for it.
	At time.Time
	// Number is that of the issue, 0 while it is not known.
	Number int
	// Refused is why GitHub did not open it.
	Refused string
}

// Unknown says that nobody knows whether GitHub has opened the issue.
func (n NewIssue) Unknown() bool { return n.Number == 0 && n.Refused == "" }

// AskNewIssue notes that the Hub is about to ask GitHub for an issue.
func (s *Store) AskNewIssue(ctx context.Context, n NewIssue) error {
	if n.Change.ID == "" || n.Offer == "" {
		return errors.New("a new issue needs the id of the change and that of the offer")
	}
	return s.tx(ctx, func(tx *tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO new_issues (id, request, offer, project_id, repo, browser, at) VALUES (?, ?, ?, ?, ?, ?, ?)",
			n.Change.ID, n.Change.Request, n.Offer, n.Project, n.Repo, n.Browser, s.clock.Now().UnixMilli())
		return err
	})
}

// EndNewIssue notes what GitHub has done: the number of the issue, or why there is none. What is known stays.
func (s *Store) EndNewIssue(ctx context.Context, id string, number int, refused string) error {
	return s.tx(ctx, func(tx *tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE new_issues SET number = ?, refused = ? WHERE id = ? AND number = 0 AND refused = ''", number, refused, id)
		return err
	})
}

// NewIssues returns what was asked for a card of the chief, or with the id of a change, the oldest first.
func (s *Store) NewIssues(ctx context.Context, offer, id string) (all []NewIssue, err error) {
	rows, err := s.read.QueryContext(ctx, "SELECT id, request, offer, project_id, repo, browser, at, number, refused FROM new_issues WHERE offer = ? OR id = ? ORDER BY ord", offer, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // rows.Err reports a failed read
	for rows.Next() {
		var n NewIssue
		var at int64
		if err := rows.Scan(&n.Change.ID, &n.Change.Request, &n.Offer, &n.Project, &n.Repo, &n.Browser, &at, &n.Number, &n.Refused); err != nil {
			return nil, err
		}
		n.At = time.UnixMilli(at).UTC()
		all = append(all, n)
	}
	return all, rows.Err()
}
