package store

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/bketelsen/constellation/internal/hub/weaken"
	"github.com/bketelsen/constellation/internal/repourl"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/project"
	"github.com/bketelsen/constellation/pkg/wire"
)

//go:embed proposals.sql
var proposalsSQL string

var (
	// ErrNoProposal is returned for a proposal that the store does not have, also because
	// its client has replaced it.
	ErrNoProposal = errors.New("this change of a project does not wait any more: its client has replaced it or taken it back")
	// ErrOutdated is returned for a decision on a proposal whose project has got another version.
	ErrOutdated = errors.New("the project has got another version since this change was asked for, so it must be asked for again")
	// ErrDecided is returned for a second decision.
	ErrDecided = errors.New("this change was decided already")
)

// WaitsError says that a change of a project is stored and waits for the owner's approval.
type WaitsError struct{ Proposal api.ProjectProposal }

func (e *WaitsError) Error() string {
	return fmt.Sprintf("the change of project %s waits for the owner's approval: %s", e.Proposal.Project, e.Proposal.ID)
}

// Decider is who approves or rejects a change. Only these two can: a paired browser, and a
// command on the Hub's machine, which has the Hub's files.
type Decider struct {
	// browser is the id of the session, empty for the Hub's machine.
	browser, name string
}

// Machine decides with a command on the Hub's machine.
var Machine = Decider{name: "the Hub's machine"}

// PairedBrowser decides with the session of a browser, which must not have ended.
func PairedBrowser(session Token) Decider { return Decider{session.ID, session.Name} }

const proposalColumns = `p.id, p.project_id, p.base_version, p.spec, p.author, p.reason, p.created_at, p.outcome, p.decided_by, p.decided_at, p.version,
	coalesce(b.spec, ''), p.base_version = coalesce(c.version, 0)
	FROM project_proposals p LEFT JOIN project_versions b ON b.project_id = p.project_id AND b.version = p.base_version
	LEFT JOIN projects c ON c.id = p.project_id `

// proposalRow is a proposal with the specs before and after it.
type proposalRow struct {
	api.ProjectProposal
	raw, base          string // base is empty for a new project
	outcome, decidedBy sql.NullString
	decidedAt, version sql.NullInt64
	current            bool // the project still has the version that this changes
}

func (p proposalRow) open() bool { return !p.outcome.Valid && p.current }

func proposals(ctx context.Context, db querier, where string, args ...any) (all []proposalRow, err error) {
	rows, err := db.QueryContext(ctx, "SELECT "+proposalColumns+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // rows.Err reports a failed read
	for rows.Next() {
		var p proposalRow
		var created int64
		if err := rows.Scan(&p.ID, &p.Project, &p.BaseVersion, &p.raw, &p.Author, &p.Reason, &created, &p.outcome, &p.decidedBy, &p.decidedAt, &p.version, &p.base, &p.current); err != nil {
			return nil, err
		}
		p.CreatedAt = time.UnixMilli(created).UTC()
		all = append(all, p)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	for i := range all {
		p := &all[i]
		before, after, err := p.specs()
		if err == nil {
			p.Weakens, err = weakenings(ctx, db, before, after)
		}
		switch {
		case err != nil: // it must not hide the others, and it cannot be approved
			p.Weakens = []api.Weakening{{Field: "spec", Why: "this Hub cannot read it: " + err.Error()}}
		case len(p.Weakens) == 0:
			p.Weakens = []api.Weakening{{Field: "repo", Why: "another project had this repository, or a merge rule held there, when this was asked for"}}
		}
	}
	return all, nil
}

// weakenings is weaken.Weakens, also with the merge rule that holds where a project goes, and for a new
// project with whether another one has its repository.
// The gates and the rules that the owner has given that one would not count for the new one.
func weakenings(ctx context.Context, db querier, before *project.ProjectSpec, spec project.ProjectSpec) ([]api.Weakening, error) {
	found, err := weaken.Weakens(before, spec)
	if err != nil {
		return nil, err
	}
	if before == nil || before.Repo != spec.Repo || before.Branch != spec.Branch {
		// A rule stays when its last project goes, and then holds for who comes next (ADR-0025).
		rule, err := mergeRule(ctx, db, repourl.GitHub(spec.Repo), spec.Branch)
		if err != nil {
			return nil, err
		}
		if rule != nil {
			found = append(found, api.Weakening{Field: "branch", Why: fmt.Sprintf("a merge rule holds there: the Hub merges into %s up to %s without asking you", spec.Branch, rule.UpTo)})
		}
	}
	if before != nil {
		return found, nil
	}
	// Also one that this Hub cannot read, when what is stored still names its repository.
	rows, err := db.QueryContext(ctx, `SELECT p.id, CASE WHEN json_valid(v.spec) THEN v.spec ->> '$.repo' END
		FROM projects p JOIN project_versions v ON v.project_id = p.id AND v.version = p.version WHERE p.id <> ? ORDER BY p.id`, string(spec.Project))
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // rows.Err reports a failed read
	var others []string
	for rows.Next() {
		var id string
		var repo sql.NullString
		if err := rows.Scan(&id, &repo); err != nil {
			return nil, err
		}
		if repo.Valid && repourl.Same(repo.String, spec.Repo) {
			others = append(others, id)
		}
	}
	if len(others) > 0 {
		found = append(found, api.Weakening{Field: "repo", Why: "another project has this repository already, and its gates do not count for this one: " + strings.Join(others, ", ")})
	}
	return found, rows.Err()
}

func (p proposalRow) specs() (before *project.ProjectSpec, after project.ProjectSpec, err error) {
	if p.base != "" {
		before = new(project.ProjectSpec)
		if err := wire.Project.Decode([]byte(p.base), before); err != nil {
			return nil, after, err
		}
	}
	return before, after, wire.Project.Decode([]byte(p.raw), &after)
}

func proposal(ctx context.Context, db querier, id string) (proposalRow, error) {
	all, err := proposals(ctx, db, "WHERE p.id = ?", id)
	if err != nil || len(all) == 1 {
		return append(all, proposalRow{})[0], err
	}
	return proposalRow{}, ErrNoProposal
}

func waitingProposals(ctx context.Context, db querier) (out []api.ProjectProposal, err error) {
	all, err := proposals(ctx, db, "WHERE p.outcome IS NULL AND p.base_version = coalesce(c.version, 0) ORDER BY p.created_at, p.id")
	for _, p := range all {
		out = append(out, p.ProjectProposal)
	}
	return out, err
}

// WaitingProposals returns the changes of projects that the owner can approve, oldest first.
func (s *Store) WaitingProposals(ctx context.Context) ([]api.ProjectProposal, error) {
	return waitingProposals(ctx, s.read)
}

// Proposal returns a change of a project with all that it changes, and where it is.
func (s *Store) Proposal(ctx context.Context, id string) (api.ProjectProposalPage, error) {
	p, err := proposal(ctx, s.read, id)
	if err != nil {
		return api.ProjectProposalPage{}, err
	}
	page := api.ProjectProposalPage{At: s.clock.Now().UTC(), Proposal: p.ProjectProposal, State: api.ProjectProposalPageStateOutdated}
	switch {
	case p.outcome.Valid:
		page.State, page.DecidedBy = api.ProjectProposalPageState(p.outcome.String), &p.decidedBy.String
		page.DecidedAt = new(time.UnixMilli(p.decidedAt.Int64).UTC())
		if p.version.Valid {
			page.Version = new(int(p.version.Int64))
		}
	case p.open():
		page.State = api.ProjectProposalPageStateOpen
	}
	page.Diff, err = wholeDiff(optionalSpec(p.base), json.RawMessage(p.raw), p.BaseVersion, "what is asked for")
	return page, err
}

func optionalSpec(raw string) json.RawMessage {
	if raw == "" {
		return nil
	}
	return json.RawMessage(raw)
}

// propose stores a change that weakens a project, unless the same one of this client waits
// already. The one that the client asked for before is gone. raw is the spec, and current that of
// the project, empty for a new one.
func (s *Store) propose(ctx context.Context, tx *tx, p api.ProjectProposal, spec project.ProjectSpec, raw, current string) (api.ProjectProposal, error) {
	mine, err := proposals(ctx, tx, "WHERE p.project_id = ? AND p.author = ? AND p.outcome IS NULL", string(p.Project), p.Author)
	if err != nil {
		return p, err
	}
	for _, m := range mine {
		if m.open() && m.raw == raw {
			return m.ProjectProposal, nil
		}
	}
	// Another repository always needs an approval, so each change of it comes here.
	if err := repoMayChange(ctx, tx, current, spec); err != nil {
		return p, err
	}
	if err := withdraw(ctx, tx, string(p.Project), p.Author); err != nil {
		return p, err
	}
	now := s.clock.Now().UnixMilli()
	p.ID, p.CreatedAt = events.Ulid(ulid.Make().String()), time.UnixMilli(now).UTC()
	if _, err := tx.ExecContext(ctx, "INSERT INTO project_proposals (id, project_id, base_version, spec, author, reason, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)",
		string(p.ID), string(p.Project), p.BaseVersion, raw, p.Author, p.Reason, now); err != nil {
		return p, err
	}
	diff, err := wholeDiff(optionalSpec(current), json.RawMessage(raw), p.BaseVersion, "proposal")
	if err != nil {
		return p, err
	}
	_, err = s.append(ctx, tx, ProjectStream(string(p.Project)), events.EventTypeProjectProposed, events.ProjectProposed{
		ProjectID: string(p.Project), ProposalID: p.ID, BaseVersion: p.BaseVersion, Author: p.Author, Reason: reasonOf(p.Reason), Diff: cutDiff(diff), Kind: events.ProjectProposedKindWeaken,
	})
	return p, err
}

// withdraw removes the change of a project that a client has asked for and nobody has decided.
func withdraw(ctx context.Context, tx *tx, projectID, author string) error {
	_, err := tx.ExecContext(ctx, "DELETE FROM project_proposals WHERE project_id = ? AND author = ? AND outcome IS NULL", projectID, author)
	return err
}

// DecideProposal approves a change of a project, which then is its next version, or rejects it.
// The id stands for exactly what the owner has read: a proposal never changes, and it can be
// approved only while the project has the version that it was shown against. The same request
// again, by the id of the change, does nothing.
func (s *Store) DecideProposal(ctx context.Context, id string, approve bool, by Decider, changeID string) error {
	outcome, what := "rejected", "reject"
	if approve {
		outcome, what = "approved", "approve"
	}
	c := Change{ID: changeID, Request: what + " " + id}
	return s.tx(ctx, func(tx *tx) error {
		if by.browser != "" {
			var paired bool
			if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM browsers WHERE id = ? AND revoked_at IS NULL)", by.browser).Scan(&paired); err != nil {
				return err
			}
			if !paired {
				return ErrNoToken
			}
		}
		if _, done, err := s.changeMade(ctx, tx, c); err != nil || done {
			return err
		}
		p, err := proposal(ctx, tx, id)
		switch {
		case err != nil:
			return err
		case p.outcome.Valid:
			return fmt.Errorf("%w: %s by %s", ErrDecided, p.outcome.String, p.decidedBy.String)
		case !p.current:
			return ErrOutdated
		}
		var version sql.NullInt64
		if approve {
			_, spec, err := p.specs()
			if err != nil {
				return err
			}
			if err := repoMayChange(ctx, tx, p.base, spec); err != nil {
				return err
			}
			v := api.ProjectVersion{Version: p.BaseVersion + 1, Author: p.Author, Reason: p.Reason, Spec: spec}
			if _, err := s.saveVersion(ctx, tx, v, p.raw, optionalSpec(p.base)); err != nil {
				return err
			}
			version = sql.NullInt64{Int64: int64(v.Version), Valid: true}
		}
		if _, err := tx.ExecContext(ctx, "UPDATE project_proposals SET outcome = ?, decided_by = ?, decided_at = ?, version = ? WHERE id = ?",
			outcome, by.name, s.clock.Now().UnixMilli(), version, id); err != nil {
			return err
		}
		return s.keepChange(ctx, tx, c, id)
	})
}
