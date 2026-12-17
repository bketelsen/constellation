package store

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"strings"
	"time"
)

//go:embed stewards.sql
var stewardsSQL string

// MaxStewards is how many there can be, so that a chief that was misled cannot fill the page.
const MaxStewards = 50

var (
	// ErrNoSteward is returned for a name that no steward has.
	ErrNoSteward = errors.New("there is no such steward")
	// ErrStewardKind is returned when the repositories of a steward are not all public, or not all private.
	ErrStewardKind = errors.New("a steward is for public repositories or for private ones, and stays so")
	// ErrStewardTaken is returned for a project that another steward has.
	ErrStewardTaken = errors.New("another steward has this project")
	// ErrManyStewards is returned when there are too many.
	ErrManyStewards = fmt.Errorf("there are %d stewards already", MaxStewards)
	// ErrNotebookMoved is returned for a text that was made from an older version of the notebook.
	ErrNotebookMoved = errors.New("the notebook has been changed since: look at it again")
)

// Steward looks after a group of projects (ADR-0037).
type Steward struct {
	Name string
	// Private says which kind all its repositories are of.
	Private  bool
	Projects []string
	Notebook Notebook
	// Ideas is how many of its ideas are open.
	Ideas int
}

// Notebook is one version of what a steward knows. Version 0 is the empty one that nobody wrote.
type Notebook struct {
	Version int64
	Text    string
	Browser string
	At      time.Time
}

// Stewards returns all, by name.
func (s *Store) Stewards(ctx context.Context) ([]Steward, error) {
	return stewards(ctx, s.read, "ORDER BY s.name")
}

// Steward returns one.
func (s *Store) Steward(ctx context.Context, name string) (Steward, error) {
	return steward(ctx, s.read, "WHERE s.name = ?", name)
}

// StewardOf returns the one that has a project, or ErrNoSteward.
func (s *Store) StewardOf(ctx context.Context, project string) (Steward, error) {
	return steward(ctx, s.read, "WHERE s.name = (SELECT steward FROM steward_projects WHERE project_id = ?)", project)
}

func steward(ctx context.Context, q querier, where, arg string) (Steward, error) {
	all, err := stewards(ctx, q, where, arg)
	if err != nil || len(all) == 1 {
		return append(all, Steward{})[0], err
	}
	return Steward{}, ErrNoSteward
}

func stewards(ctx context.Context, q querier, where string, args ...any) (all []Steward, err error) {
	rows, err := q.QueryContext(ctx, `SELECT s.name, s.private, coalesce((SELECT group_concat(project_id, ' ' ORDER BY project_id) FROM steward_projects WHERE steward = s.name), ''),
		coalesce(n.version, 0), coalesce(n.text, ''), coalesce(n.browser, ''), n.at, (SELECT count(*) FROM ideas WHERE steward = s.name AND state = 'open')
		FROM stewards s LEFT JOIN notebooks n ON n.steward = s.name AND n.version = (SELECT max(version) FROM notebooks WHERE steward = s.name) `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // rows.Err reports a failed read
	for rows.Next() {
		var s Steward
		var projects string
		var at sql.NullInt64
		if err := rows.Scan(&s.Name, &s.Private, &projects, &s.Notebook.Version, &s.Notebook.Text, &s.Notebook.Browser, &at, &s.Ideas); err != nil {
			return nil, err
		}
		s.Projects = strings.Fields(projects) // a name of a project has no space
		if at.Valid {
			s.Notebook.At = time.UnixMilli(at.Int64).UTC()
		}
		all = append(all, s)
	}
	return all, rows.Err()
}

// SaveSteward makes a steward if there is none with this name, and lets projects of its kind join or leave it. The others stay, so two
// changes at the same time do not undo each other. The same request again, by the id of the change, does nothing.
func (s *Store) SaveSteward(ctx context.Context, name string, private bool, join, leave []string, author string, c Change) error {
	return s.tx(ctx, func(tx *tx) error {
		if _, done, err := s.changeMade(ctx, tx, c); err != nil || done {
			return err
		}
		old, err := steward(ctx, tx, "WHERE s.name = ?", name)
		switch {
		case errors.Is(err, ErrNoSteward):
			var n int
			if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM stewards").Scan(&n); err != nil {
				return err
			}
			if n >= MaxStewards {
				return ErrManyStewards
			}
			if _, err := tx.ExecContext(ctx, "INSERT INTO stewards (name, private, author, created_at) VALUES (?, ?, ?, ?)", name, private, author, s.clock.Now().UnixMilli()); err != nil {
				return err
			}
		case err != nil:
			return err
		case old.Private != private && len(join) > 0:
			return ErrStewardKind
		}
		for _, p := range leave {
			if _, err := tx.ExecContext(ctx, "DELETE FROM steward_projects WHERE project_id = ? AND steward = ?", p, name); err != nil {
				return err
			}
		}
		for _, p := range join {
			res, err := tx.ExecContext(ctx, "INSERT INTO steward_projects (project_id, steward) VALUES (?, ?) ON CONFLICT (project_id) DO UPDATE SET steward = steward WHERE steward = excluded.steward", p, name)
			if err != nil {
				return err
			}
			if n, err := res.RowsAffected(); err != nil {
				return err
			} else if n == 0 {
				return fmt.Errorf("%w: %s", ErrStewardTaken, p)
			}
		}
		return s.keepChange(ctx, tx, c, name)
	})
}

// NotebookText is a text as a notebook keeps it. Each line ends with \n only, and the last one with nothing, so that a difference shows
// all that gets saved.
func NotebookText(text string) string {
	return strings.TrimRight(strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(text), "\n")
}

// SaveNotebook gives a steward another text, made from the version seen. The same request again, by the id of the change, does nothing.
func (s *Store) SaveNotebook(ctx context.Context, name, text string, seen int64, browser string, c Change) error {
	return s.tx(ctx, func(tx *tx) error {
		if _, done, err := s.changeMade(ctx, tx, c); err != nil || done {
			return err
		}
		if err := s.saveNotebook(ctx, tx, name, text, seen, browser); err != nil {
			return err
		}
		return s.keepChange(ctx, tx, c, name)
	})
}

func (s *Store) saveNotebook(ctx context.Context, tx *tx, name, text string, seen int64, browser string) error {
	old, err := steward(ctx, tx, "WHERE s.name = ?", name)
	if err != nil {
		return err
	}
	if old.Notebook.Version != seen {
		return ErrNotebookMoved
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO notebooks (steward, version, text, browser, at) VALUES (?, ?, ?, ?, ?)", name, seen+1, NotebookText(text), browser, s.clock.Now().UnixMilli())
	return err
}

// Notebooks returns the newest versions of a notebook, newest first.
func (s *Store) Notebooks(ctx context.Context, name string, most int) (all []Notebook, err error) {
	rows, err := s.read.QueryContext(ctx, "SELECT version, text, browser, at FROM notebooks WHERE steward = ? ORDER BY version DESC LIMIT ?", name, most)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // rows.Err reports a failed read
	for rows.Next() {
		var n Notebook
		var at int64
		if err := rows.Scan(&n.Version, &n.Text, &n.Browser, &at); err != nil {
			return nil, err
		}
		n.At = time.UnixMilli(at).UTC()
		all = append(all, n)
	}
	return all, rows.Err()
}

// NotebookDiff is the difference of two texts of a notebook, in the form of a ProjectProposalPage. It is never cut: the owner sees all
// that the tap saves, and the texts are short.
func NotebookDiff(old, text string) string {
	lines := func(text string) []string {
		if text == "" {
			return nil
		}
		return strings.Split(text, "\n")
	}
	return "--- now\n+++ then\n" + unified(lines(old), lines(text))
}
