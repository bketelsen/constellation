package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/runner"
	"github.com/bketelsen/constellation/pkg/wire"
)

// Errors of ideas.
var (
	ErrNoIdea = errors.New("the Hub does not have this idea")
	// ErrIdeaMoved is returned for a change that does not fit where the idea is now.
	ErrIdeaMoved = errors.New("this idea has been changed since: look at it again")
	// ErrIdeaText is returned for another text of an idea that has an issue.
	ErrIdeaText = errors.New("this idea has an issue at GitHub, so its text is there")
)

// Idea is work that a steward suggests.
type Idea struct {
	ID, Steward, Project, Repo string
	// Look is the one that brought it, Head the commit that this has read, and Task its task.
	Look, Head, Task string
	// Title and Body are the issue that it would become. With an issue that the look has named, Title is the one that this had then, and
	// there is no Body.
	Title, Body string
	// Issue is the open issue that should be next, or the one that the Hub has opened for this idea.
	Issue int
	// Named says that the look has named an open issue.
	Named         bool
	Why           string
	Evidence      runner.EvidenceList
	Benefit, Size string
	Weakness      bool
	At            time.Time

	State api.IdeaState
	// Reason is why it was declined or is gone.
	Reason string
	// ChangedAt is when it got this state, zero for the first one. By is the token that gave it, "" for the Hub.
	ChangedAt time.Time
	By        string
	Delivery  string

	// AskedAt is when the Hub has asked GitHub for an issue of it without an answer until now, zero when it has not.
	AskedAt time.Time
}

const selectIdeas = `SELECT i.id, i.steward, i.project_id, i.repo, i.look_id, l.head, coalesce((SELECT task_id FROM look_tasks WHERE look_id = l.id ORDER BY n DESC LIMIT 1), ''),
	i.title, coalesce(i.body, ''), coalesce(i.issue, (SELECT number FROM new_issues WHERE offer = i.id AND number > 0 ORDER BY ord LIMIT 1), 0), i.issue IS NOT NULL,
	i.why, i.evidence, i.benefit, i.size, i.weakness, i.at, i.state, i.reason, coalesce(i.changed_at, 0), i.changed_by, coalesce(i.delivery_id, ''),
	coalesce((SELECT max(at) FROM new_issues WHERE offer = i.id AND number = 0 AND refused = ''), 0)
	FROM ideas i JOIN looks l ON l.id = i.look_id `

func ideas(ctx context.Context, q querier, where string, args ...any) (all []Idea, err error) {
	rows, err := q.QueryContext(ctx, selectIdeas+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // rows.Err reports a failed read
	for rows.Next() {
		var i Idea
		var evidence string
		var at, changed, asked int64
		if err := rows.Scan(&i.ID, &i.Steward, &i.Project, &i.Repo, &i.Look, &i.Head, &i.Task, &i.Title, &i.Body, &i.Issue, &i.Named, &i.Why, &evidence, &i.Benefit, &i.Size, &i.Weakness, &at,
			&i.State, &i.Reason, &changed, &i.By, &i.Delivery, &asked); err != nil {
			return nil, err
		}
		if err := wire.Runner.Decode([]byte(evidence), &i.Evidence); err != nil {
			return nil, fmt.Errorf("idea %s: %w", i.ID, err)
		}
		i.At = time.UnixMilli(at).UTC()
		if changed != 0 {
			i.ChangedAt = time.UnixMilli(changed).UTC()
		}
		if asked != 0 {
			i.AskedAt = time.UnixMilli(asked).UTC()
		}
		all = append(all, i)
	}
	return all, rows.Err()
}

// Idea returns one.
func (s *Store) Idea(ctx context.Context, id string) (Idea, error) {
	return idea(ctx, s.read, id)
}

func idea(ctx context.Context, q querier, id string) (Idea, error) {
	all, err := ideas(ctx, q, "WHERE i.id = ?", id)
	if err == nil && len(all) == 0 {
		err = ErrNoIdea
	}
	if err != nil {
		return Idea{}, err
	}
	return all[0], nil
}

// Ideas returns the open ones and the parked ones in the order of their worth, and so many of the others, the newest decision first.
func (s *Store) Ideas(ctx context.Context, most int) (open, parked, decided []Idea, err error) {
	all, err := ideas(ctx, s.read, "WHERE i.state IN ('open', 'parked') ORDER BY i.ord")
	if err != nil {
		return nil, nil, nil, err
	}
	slices.SortStableFunc(all, func(a, b Idea) int {
		rank := func(word string) int { return slices.Index([]string{"high", "medium", "low", "S", "M", "L"}, word) }
		return cmp.Or(cmp.Compare(rank(a.Benefit), rank(b.Benefit)), cmp.Compare(rank(a.Size), rank(b.Size)))
	})
	for _, i := range all {
		if i.State == api.IdeaStateOpen {
			open = append(open, i)
		} else {
			parked = append(parked, i)
		}
	}
	decided, err = ideas(ctx, s.read, "WHERE i.state NOT IN ('open', 'parked') ORDER BY i.changed_at DESC, i.ord DESC LIMIT ?", most)
	return open, parked, decided, err
}

// sameKind are the stewards for repositories of the same kind, public or private, as the one of parameter 2.
const sameKind = "(SELECT name FROM stewards WHERE private = (SELECT private FROM stewards WHERE name = ?2))"

// KnownIdeas returns what a look at this repository must not bring again, of the repository or of the steward: what is open or parked, what was
// declined not long ago, and what has an open delivery. An idea of a steward of the other kind stays out: the repository was private then, or public.
func (s *Store) KnownIdeas(ctx context.Context, repo, steward string) ([]Idea, error) {
	return s.knownIdeas(ctx, s.read, "(i.repo = ?1 COLLATE NOCASE OR i.steward = ?2) AND i.steward IN "+sameKind, repo, steward)
}

func (s *Store) knownIdeas(ctx context.Context, q querier, of string, args ...any) ([]Idea, error) {
	return ideas(ctx, q, "WHERE "+of+` AND (i.state IN ('open', 'parked') OR i.state = 'declined' AND i.changed_at > ?
		OR i.state = 'picked' AND EXISTS (SELECT 1 FROM deliveries WHERE id = i.delivery_id AND waits_for <> 'nothing')) ORDER BY i.ord`, append(args, s.clock.Now().Add(-ideaForgets).UnixMilli())...)
}

// openIdeas counts those of a steward, or with "" of all.
func openIdeas(ctx context.Context, q rowQuerier, steward string) (n int, err error) {
	err = q.QueryRowContext(ctx, "SELECT count(*) FROM ideas WHERE state = 'open' AND ?1 IN ('', steward)", steward).Scan(&n)
	return n, err
}

// OpenIdeas counts the open ideas of a steward.
func (s *Store) OpenIdeas(ctx context.Context, steward string) (int, error) {
	if steward == "" {
		return 0, ErrNoSteward
	}
	return openIdeas(ctx, s.read, steward)
}

// IdeaChange is what the owner or the chief changes of an idea.
type IdeaChange struct {
	State  api.IdeaState // "" leaves it
	Reason string        // of declined
	// Title and Body are nil when they stay.
	Title, Body *string
}

// from has the states that an idea can have before it gets another one.
var from = map[api.IdeaState][]api.IdeaState{
	api.IdeaStateOpen:     {api.IdeaStateParked, api.IdeaStateDeclined, api.IdeaStateGone},
	api.IdeaStateParked:   {api.IdeaStateOpen},
	api.IdeaStateDeclined: {api.IdeaStateOpen, api.IdeaStateParked},
}

// ChangeIdea parks, declines or opens an idea, or gives it another text.
func (s *Store) ChangeIdea(ctx context.Context, id string, to IdeaChange, by string, c Change) error {
	return s.tx(ctx, func(tx *tx) error {
		if _, done, err := s.changeMade(ctx, tx, c); err != nil || done {
			return err
		}
		i, err := idea(ctx, tx, id)
		if err != nil {
			return err
		}
		if to.Title != nil || to.Body != nil {
			if i.Issue != 0 || !i.AskedAt.IsZero() {
				return ErrIdeaText
			}
			if i.State != api.IdeaStateOpen && i.State != api.IdeaStateParked {
				return ErrIdeaMoved
			}
			if _, err := tx.ExecContext(ctx, "UPDATE ideas SET title = coalesce(?, title), body = coalesce(?, body) WHERE id = ?", to.Title, to.Body, id); err != nil {
				return err
			}
		}
		if to.State != "" && to.State != i.State {
			if !slices.Contains(from[to.State], i.State) {
				return ErrIdeaMoved
			}
			if to.State != api.IdeaStateDeclined {
				to.Reason = ""
			}
			if _, err := tx.ExecContext(ctx, "UPDATE ideas SET state = ?, reason = ?, changed_at = ?, changed_by = ? WHERE id = ?", string(to.State), to.Reason, s.clock.Now().UnixMilli(), by, id); err != nil {
				return err
			}
		}
		if err := s.stewardChanged(ctx, tx, i.Steward); err != nil {
			return err
		}
		return s.keepChange(ctx, tx, c, id)
	})
}

// pickIdeas marks the ideas that an approved issue is from: those that name it, and the one that the Hub has opened it for. So every way to
// start the issue picks them.
func (s *Store) pickIdeas(ctx context.Context, tx *tx, a Approval, delivery string) error {
	found, err := ideas(ctx, tx, `WHERE i.repo = ?1 COLLATE NOCASE AND i.state <> 'picked'
		AND (i.issue = ?2 OR i.id IN (SELECT offer FROM new_issues WHERE repo = ?1 COLLATE NOCASE AND number = ?2))`, a.Repo, a.Issue)
	if err != nil {
		return err
	}
	for _, i := range found {
		if _, err := tx.ExecContext(ctx, "UPDATE ideas SET state = 'picked', reason = '', changed_at = ?, changed_by = ?, delivery_id = ? WHERE id = ?", s.clock.Now().UnixMilli(), cmp.Or(a.Browser, a.By), delivery, i.ID); err != nil {
			return err
		}
		if err := s.stewardChanged(ctx, tx, i.Steward); err != nil {
			return err
		}
	}
	return nil
}

// PastDelivery is what the next look learns of a delivery.
type PastDelivery struct {
	Issue, Pull int
	Title       string
	State       string
	// Rounds is how often a coder has brought a commit.
	Rounds int
	// Asked has the titles of what the checks, CI and the reviews wanted to have changed, and Stopped why it needed the owner.
	Asked, Stopped []string
}

// PastDeliveries returns the newest deliveries of a repository for a look of this steward, newest first. One whose agents could read the notebook
// of a steward of the other kind stays out, because they can have written of it.
func (s *Store) PastDeliveries(ctx context.Context, repo, steward string, most int) (all []PastDelivery, err error) {
	list, err := deliveries(ctx, s.read, `WHERE repo = ?1 COLLATE NOCASE
		AND NOT EXISTS (SELECT 1 FROM steward_projects p WHERE p.project_id = deliveries.project_id AND p.steward NOT IN `+sameKind+`)
		AND NOT EXISTS (SELECT 1 FROM steward_left l WHERE l.project_id = deliveries.project_id AND l.last >= deliveries.ord AND l.steward NOT IN `+sameKind+`)
		ORDER BY ord DESC LIMIT ?3`, repo, steward, most)
	if err != nil {
		return nil, err
	}
	for _, d := range list {
		p := PastDelivery{Issue: d.Approval.Issue, Pull: d.Pull, Title: d.Approval.Title, State: string(d.State)}
		results, err := s.DeliveryResults(ctx, d.ID)
		if err != nil {
			return nil, err
		}
		for _, r := range results {
			if r.Kind == string(runner.StepKindCode) {
				p.Rounds++
			}
			for _, f := range r.Findings {
				if !r.Pass && !slices.Contains(p.Asked, f.Title) {
					p.Asked = append(p.Asked, f.Title)
				}
			}
		}
		if p.Stopped, err = s.stops(ctx, d.ID); err != nil {
			return nil, err
		}
		all = append(all, p)
	}
	return all, nil
}

func (s *Store) stops(ctx context.Context, id string) (all []string, err error) {
	rows, err := s.read.QueryContext(ctx, "SELECT data ->> '$.reason' FROM events WHERE stream = ? AND type = 'delivery.state' AND data ->> '$.state' = 'needs_owner' AND data ->> '$.reason' IS NOT NULL ORDER BY seq", DeliveryStream(id))
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // rows.Err reports a failed read
	for rows.Next() {
		var why string
		if err := rows.Scan(&why); err != nil {
			return nil, err
		}
		if !slices.Contains(all, why) {
			all = append(all, why)
		}
	}
	return all, rows.Err()
}
