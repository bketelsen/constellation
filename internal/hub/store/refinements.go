package store

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/schema/runner"
)

//go:embed refinements.sql
var refinementsSQL string

// Errors of refinements.
var (
	ErrNoRefinement = errors.New("the Hub does not have this refinement")
	// ErrRefinementMoved is returned for a change of something else than what the owner saw.
	ErrRefinementMoved = errors.New("this has gone on or ended since you opened it: look at it again")
)

// Refinement is an issue that the owner refines with an agent.
type Refinement struct {
	ID, Project, Repo, Base string
	Issue                   int
	// Title and Body are those of the issue as the owner saw it, By is who wrote it, and Digest stands for it.
	Title, Body, By, Digest string
	// Keeps is what stays below the new text.
	Keeps   string
	Browser string
	// Open says that it goes on. Updated says that the issue has got NewTitle and NewBody from it. While it is
	// open, they are what an update was about to write, and GitHub knows whether it has. When it has ended with
	// them and is not updated, nobody knows.
	Open, Updated     bool
	NewTitle, NewBody string
	Rounds            []RefinementRound
}

// RefinementRound is what the owner said and the task that answers it.
type RefinementRound struct {
	Note string
	At   time.Time
	Task Task
	// Unreadable says that the Hub cannot read the task.
	Unreadable bool
}

// BeginRefinement stores a refinement with its first round. One that goes on for the same text stays, and is
// returned. One for an older text ends.
func (s *Store) BeginRefinement(ctx context.Context, r Refinement, t DeliveryTask, c Change) (id string, err error) {
	err = s.tx(ctx, func(tx *tx) error {
		var digest string
		err := tx.QueryRowContext(ctx, "SELECT id, digest FROM refinements WHERE repo = ? COLLATE NOCASE AND issue = ? AND state = 'open'", r.Repo, r.Issue).Scan(&id, &digest)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil {
			if digest == r.Digest {
				return s.keepChange(ctx, tx, c, id)
			}
			if err := s.endRefinement(ctx, tx, id, "UPDATE refinements SET state = 'ended' WHERE id = ? AND state = 'open'", id); err != nil {
				return err
			}
		}
		id = ulid.Make().String()
		if _, err := tx.ExecContext(ctx, `INSERT INTO refinements (id, project_id, repo, base, issue, title, body, author, digest, keeps, browser, created_at, state)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'open')`, id, r.Project, r.Repo, r.Base, r.Issue, r.Title, r.Body, r.By, r.Digest, r.Keeps, r.Browser, s.clock.Now().UnixMilli()); err != nil {
			return err
		}
		if err := s.addRound(ctx, tx, id, 1, "", t); err != nil {
			return err
		}
		return s.keepChange(ctx, tx, c, id)
	})
	return id, err
}

// AnswerRefinement adds a round to a refinement that has so many. It returns ErrRefinementMoved when it has
// more, has ended, or still works on the last one.
func (s *Store) AnswerRefinement(ctx context.Context, id string, rounds int, note string, t DeliveryTask, c Change) error {
	return s.tx(ctx, func(tx *tx) error {
		var ok bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM refinements r JOIN refinement_rounds n ON n.refinement_id = r.id JOIN tasks t ON t.id = n.task_id
			WHERE r.id = ?1 AND r.state = 'open' AND n.n = ?2 AND t.state IN ('done', 'failed', 'cancelled')
			AND NOT EXISTS (SELECT 1 FROM refinement_rounds WHERE refinement_id = ?1 AND n > ?2))`, id, rounds).Scan(&ok); err != nil {
			return err
		}
		if !ok {
			return ErrRefinementMoved
		}
		if err := s.addRound(ctx, tx, id, rounds+1, note, t); err != nil {
			return err
		}
		return s.keepChange(ctx, tx, c, id)
	})
}

func (s *Store) addRound(ctx context.Context, tx *tx, id string, n int, note string, t DeliveryTask) error {
	t.Step.DeliveryID, t.Step.Kind = events.Ulid(id), runner.StepKindRefine
	task, err := s.createTask(ctx, tx, t.Task, &t.Step, OwnerWaits)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO refinement_rounds (refinement_id, n, note, task_id, at) VALUES (?, ?, ?, ?, ?)", id, n, note, task, s.clock.Now().UnixMilli())
	return err
}

// WriteRefinement notes what an update is about to write to the issue, before GitHub is asked.
func (s *Store) WriteRefinement(ctx context.Context, id, title, body string) error {
	return s.tx(ctx, func(tx *tx) error {
		changed, err := update(ctx, tx, "UPDATE refinements SET new_title = ?, new_body = ? WHERE id = ? AND state = 'open'", title, body, id)
		if err == nil && !changed {
			return ErrRefinementMoved
		}
		return err
	})
}

// EndRefinement ends a refinement and the task that it has. With updated the issue has got the title and the
// body. Without it, it may have got them, and for sure not when they are empty. One that has ended stays as it is.
func (s *Store) EndRefinement(ctx context.Context, id string, updated bool, title, body string, c Change) error {
	state := "ended"
	if updated {
		state = "updated"
	}
	return s.tx(ctx, func(tx *tx) error {
		if err := s.endRefinement(ctx, tx, id, "UPDATE refinements SET state = ?, new_title = ?, new_body = ? WHERE id = ? AND state = 'open'", state, title, body, id); err != nil {
			return err
		}
		return s.keepChange(ctx, tx, c, id)
	})
}

func (s *Store) endRefinement(ctx context.Context, tx *tx, id, end string, args ...any) error {
	changed, err := update(ctx, tx, end, args...)
	if err != nil || !changed {
		return err
	}
	var task string
	if err := tx.QueryRowContext(ctx, "SELECT task_id FROM refinement_rounds WHERE refinement_id = ? ORDER BY n DESC LIMIT 1", id).Scan(&task); err != nil {
		return err
	}
	// Its runner hears of it with the next heartbeat.
	if _, _, err := s.cancel(ctx, tx, task); err != nil && !errors.Is(err, ErrFinished) {
		return err
	}
	return nil
}

// Refinement returns one with its rounds, or ErrNoRefinement.
func (s *Store) Refinement(ctx context.Context, id string) (Refinement, error) {
	return s.refinement(ctx, "WHERE id = ?", id)
}

// Refined returns what the refinements of this issue have put there, or wanted to, the newest first.
func (s *Store) Refined(ctx context.Context, repo string, issue int) (all []Refinement, err error) {
	rows, err := s.read.QueryContext(ctx, "SELECT id, keeps, new_body, state = 'updated' FROM refinements WHERE repo = ? COLLATE NOCASE AND issue = ? ORDER BY ord DESC", repo, issue)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // rows.Err reports a failed read
	for rows.Next() {
		var r Refinement
		if err := rows.Scan(&r.ID, &r.Keeps, &r.NewBody, &r.Updated); err != nil {
			return nil, err
		}
		all = append(all, r)
	}
	return all, rows.Err()
}

func (s *Store) refinement(ctx context.Context, where string, args ...any) (r Refinement, err error) {
	var state string
	err = s.read.QueryRowContext(ctx, `SELECT id, project_id, repo, base, issue, title, body, author, digest, keeps, browser, state, new_title, new_body FROM refinements `+where, args...).
		Scan(&r.ID, &r.Project, &r.Repo, &r.Base, &r.Issue, &r.Title, &r.Body, &r.By, &r.Digest, &r.Keeps, &r.Browser, &state, &r.NewTitle, &r.NewBody)
	if errors.Is(err, sql.ErrNoRows) {
		return r, ErrNoRefinement
	}
	if err != nil {
		return r, err
	}
	r.Open, r.Updated = state == "open", state == "updated"
	rows, err := s.read.QueryContext(ctx, "SELECT note, task_id, at FROM refinement_rounds WHERE refinement_id = ? ORDER BY n", r.ID)
	if err != nil {
		return r, err
	}
	defer rows.Close() //nolint:errcheck // rows.Err reports a failed read
	for rows.Next() {
		var n RefinementRound
		var at int64
		if err := rows.Scan(&n.Note, &n.Task.ID, &at); err != nil {
			return r, err
		}
		n.At = time.UnixMilli(at).UTC()
		r.Rounds = append(r.Rounds, n)
	}
	if err := rows.Err(); err != nil {
		return r, err
	}
	for i := range r.Rounds {
		n := &r.Rounds[i]
		task, err := s.Task(ctx, n.Task.ID)
		if n.Unreadable = errors.Is(err, ErrUnreadable); n.Unreadable {
			continue
		}
		if err != nil {
			return r, err
		}
		n.Task = task
	}
	return r, nil
}

// refinementLines returns the refinements that go on, oldest first. The result of a step has either questions or
// a draft.
func refinementLines(ctx context.Context, db querier) (all []api.RefinementLine, err error) {
	rows, err := db.QueryContext(ctx, `SELECT r.id, r.project_id, r.repo, r.issue, r.title, CASE
			WHEN t.state NOT IN ('done', 'failed', 'cancelled') THEN 'working'
			WHEN t.state <> 'done' OR NOT json_valid(t.result) THEN 'failed'
			WHEN t.result ->> '$.blocked' IS NOT NULL THEN 'asks'
			WHEN t.result ->> '$.title' IS NOT NULL THEN 'draft' ELSE 'failed' END
		FROM refinements r JOIN refinement_rounds n ON n.refinement_id = r.id JOIN tasks t ON t.id = n.task_id
		WHERE r.state = 'open' AND n.n = (SELECT max(n) FROM refinement_rounds WHERE refinement_id = r.id) ORDER BY r.ord`)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // rows.Err reports a failed read
	for rows.Next() {
		var l api.RefinementLine
		var id, name, state string
		if err := rows.Scan(&id, &name, &l.Repo, &l.Number, &l.Title, &state); err != nil {
			return nil, err
		}
		l.ID, l.Project, l.State = events.Ulid(id), project.Name(name), api.RefinementState(state)
		all = append(all, l)
	}
	return all, rows.Err()
}
