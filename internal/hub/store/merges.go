package store

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"time"
)

//go:embed merges.sql
var mergesSQL string

// ErrNoRule is returned when the merge rule that a commit was taken up by does not hold any more.
var ErrNoRule = errors.New("the merge rule was changed or turned off")

// MergeRule lets the Hub merge into a branch of a repository (ADR-0025).
type MergeRule struct {
	ID         int64
	Repo, Base string
	// UpTo is the strictest risk level that it merges, L3 or L4.
	UpTo string
	// Browser is the paired browser that turned it on.
	Browser string
	At      time.Time
}

// MergeTry is what a rule did about one commit of a delivery.
type MergeTry struct {
	Head string
	Rule MergeRule
	At   time.Time
	// AskedAt is when the Hub first asked GitHub for the merge, zero when it never has.
	AskedAt time.Time
	// Refused is why the commit is the owner's to merge after all.
	Refused string
}

const ruleFields = "r.ord, r.repo, r.base, r.up_to, r.browser, r.at"

// MergeRules returns the rules that hold now.
func (s *Store) MergeRules(ctx context.Context) (all []MergeRule, err error) {
	rows, err := s.read.QueryContext(ctx, "SELECT "+ruleFields+" FROM merge_rules r WHERE ended_at IS NULL ORDER BY repo COLLATE NOCASE, base")
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // rows.Err reports a failed read
	for rows.Next() {
		var r MergeRule
		var at int64
		if err := rows.Scan(&r.ID, &r.Repo, &r.Base, &r.UpTo, &r.Browser, &at); err != nil {
			return nil, err
		}
		r.At = time.UnixMilli(at).UTC()
		all = append(all, r)
	}
	return all, rows.Err()
}

// MergeRule returns the rule that holds for a branch of a repository, or nil.
func (s *Store) MergeRule(ctx context.Context, repo, base string) (*MergeRule, error) {
	return mergeRule(ctx, s.read, repo, base)
}

func mergeRule(ctx context.Context, db querier, repo, base string) (*MergeRule, error) {
	r := MergeRule{}
	var at int64
	err := db.QueryRowContext(ctx, "SELECT "+ruleFields+" FROM merge_rules r WHERE repo = ? COLLATE NOCASE AND base = ? AND ended_at IS NULL", repo, base).
		Scan(&r.ID, &r.Repo, &r.Base, &r.UpTo, &r.Browser, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	r.At = time.UnixMilli(at).UTC()
	return &r, err
}

// MergeRuleChanges returns how often the rule for a branch of a repository was turned on or off.
func (s *Store) MergeRuleChanges(ctx context.Context, repo, base string) (n int64, err error) {
	return n, s.read.QueryRowContext(ctx, "SELECT count(*) + count(ended_at) FROM merge_rules WHERE repo = ? COLLATE NOCASE AND base = ?", repo, base).Scan(&n)
}

// SetMergeRule ends the rule for the branch of the repository in r, and makes r the new one unless
// its UpTo is empty.
func (s *Store) SetMergeRule(ctx context.Context, r MergeRule, c Change) error {
	return s.tx(ctx, func(tx *tx) error {
		if err := s.keepChange(ctx, tx, c, ""); err != nil {
			return err
		}
		now := s.clock.Now().UnixMilli()
		ended, err := tx.ExecContext(ctx, "UPDATE merge_rules SET ended_by = ?, ended_at = ? WHERE repo = ? COLLATE NOCASE AND base = ? AND ended_at IS NULL", r.Browser, now, r.Repo, r.Base)
		if err != nil {
			return err
		}
		if r.UpTo == "" {
			// Off counts also when nothing was on, so that a request from before it turns nothing on.
			if n, err := ended.RowsAffected(); err != nil || n > 0 {
				return err
			}
			_, err = tx.ExecContext(ctx, "INSERT INTO merge_rules (repo, base, up_to, browser, at, ended_by, ended_at) VALUES (?, ?, '', ?, ?, ?, ?)", r.Repo, r.Base, r.Browser, now, r.Browser, now)
			return err
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO merge_rules (repo, base, up_to, browser, at) VALUES (?, ?, ?, ?, ?)", r.Repo, r.Base, r.UpTo, r.Browser, now)
		return err
	})
}

// MergeTries returns what rules did about the commits of a delivery, oldest first.
func (s *Store) MergeTries(ctx context.Context, deliveryID string) ([]MergeTry, error) {
	return mergeTries(ctx, s.read, deliveryID)
}

func mergeTries(ctx context.Context, db querier, deliveryID string) (all []MergeTry, err error) {
	rows, err := db.QueryContext(ctx, "SELECT "+ruleFields+", t.head, t.at, coalesce(t.asked_at, 0), t.refused FROM merge_tries t JOIN merge_rules r ON r.ord = t.rule WHERE t.delivery_id = ? ORDER BY t.at, t.rowid", deliveryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // rows.Err reports a failed read
	for rows.Next() {
		var t MergeTry
		var set, at, asked int64
		if err := rows.Scan(&t.Rule.ID, &t.Rule.Repo, &t.Rule.Base, &t.Rule.UpTo, &t.Rule.Browser, &set, &t.Head, &at, &asked, &t.Refused); err != nil {
			return nil, err
		}
		t.Rule.At, t.At = time.UnixMilli(set).UTC(), time.UnixMilli(at).UTC()
		if asked > 0 {
			t.AskedAt = time.UnixMilli(asked).UTC()
		}
		all = append(all, t)
	}
	return all, rows.Err()
}

// keepTry stores that a rule has taken up the head of a delivery, or why it is the owner's.
func (s *Store) keepTry(ctx context.Context, tx *tx, deliveryID string, t MergeTry) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO merge_tries (delivery_id, head, rule, at, refused) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (delivery_id, head) DO UPDATE SET refused = excluded.refused`, deliveryID, t.Head, t.Rule.ID, s.clock.Now().UnixMilli(), clip(t.Refused))
	return err
}

// AskMerge stores that the Hub is about to ask GitHub for a merge. It returns ErrNoRule when the
// rule that took the commit up does not hold any more.
func (s *Store) AskMerge(ctx context.Context, deliveryID, head string) error {
	return s.tx(ctx, func(tx *tx) error {
		ok, err := update(ctx, tx, `UPDATE merge_tries SET asked_at = coalesce(asked_at, ?) WHERE delivery_id = ? AND head = ? AND refused = ''
			AND rule IN (SELECT ord FROM merge_rules WHERE ended_at IS NULL)`, s.clock.Now().UnixMilli(), deliveryID, head)
		if err == nil && !ok {
			err = ErrNoRule
		}
		return err
	})
}
