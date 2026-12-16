package store

import (
	"cmp"
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/sidecar"
)

//go:embed chief.sql
var chiefSQL string

//go:embed refs.sql
var refsSQL string

//go:embed calls.sql
var callsSQL string

const (
	// ChiefPatience is how long a question waits for a runner, and a run for the next word of it.
	ChiefPatience = time.Minute
	// ChiefRunTime is the most that one run takes.
	ChiefRunTime = 3 * time.Minute
	// chiefRuns is how often a question is given to a runner. After that the owner asks again.
	chiefRuns = 2
	// ChiefDays is how long a turn is kept.
	ChiefDays = 90
)

// Errors of a question for the chief.
var (
	ErrChiefBusy  = errors.New("the chief still answers another question: wait for it, or stop it")
	ErrChiefTime  = errors.New("the time of this question is more than a day from the Hub's: look whether the chief has it, and ask anew")
	ErrChiefOther = errors.New("the id of this question was used for another one")
	ErrNoTurn     = errors.New("the Hub does not have this question")
)

// ChiefTurn is a question for the chief and its answer.
type ChiefTurn struct {
	ID, Browser, Question string
	At                    time.Time
	Fresh                 bool
	State                 api.ChiefTurnState
	Reason, Answer, Model string
	RunnerID, RunID       string
	// Until is when a waiting turn fails, or a running one counts as lost, if nothing comes.
	Until                 time.Time
	Retry, First, Ended   time.Time // zero when there is none
	Input, Output         int
	CacheRead, CacheWrite int
	// Refs are those of the newest run, and Calls how often it has used a tool.
	Refs  ChiefRefs
	Calls int
}

// Open says whether the turn goes on.
func (t ChiefTurn) Open() bool {
	return t.State == api.ChiefTurnStateWaiting || t.State == api.ChiefTurnStateRunning
}

const chiefColumns = `id, browser, question, at, fresh, state, reason, answer, model, runner_id, run_id,
	CASE WHEN state = 'running' THEN min(until, run_until) ELSE until END, retry_at, first_at, ended_at, input, output, cache_read, cache_write, refs, calls`

func scanChief(scan func(...any) error) (t ChiefTurn, err error) {
	var at, until, retry, first, ended int64
	var refs string
	err = scan(&t.ID, &t.Browser, &t.Question, &at, &t.Fresh, &t.State, &t.Reason, &t.Answer, &t.Model, &t.RunnerID, &t.RunID,
		&until, &retry, &first, &ended, &t.Input, &t.Output, &t.CacheRead, &t.CacheWrite, &refs, &t.Calls)
	for to, from := range map[*time.Time]int64{&t.At: at, &t.Until: until, &t.Retry: retry, &t.First: first, &t.Ended: ended} {
		if from != 0 {
			*to = time.UnixMilli(from).UTC()
		}
	}
	if err == nil {
		err = t.Refs.parse(refs)
	}
	return t, err
}

func chiefTurn(ctx context.Context, tx *tx, id string) (ChiefTurn, error) {
	t, err := scanChief(tx.QueryRowContext(ctx, "SELECT "+chiefColumns+" FROM chief_turns WHERE id = ?", id).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNoTurn
	}
	return t, err
}

// chief runs f on the turns as they are now. No timer ends a wait that is over: whoever looks next
// does, with the times that the turn has, so it makes no difference when that is.
func (s *Store) chief(ctx context.Context, f func(tx *tx, now int64) error) error {
	return s.tx(ctx, func(tx *tx) error {
		now := s.clock.Now().UnixMilli()
		for _, q := range []string{
			`UPDATE chief_turns SET state = 'failed', reason = 'The answer took longer than 3 minutes.', ended_at = run_until
				WHERE state = 'running' AND run_until <= ?1 AND run_until <= until`,
			`UPDATE chief_turns SET state = 'failed', reason = 'The runner was lost twice.', ended_at = until
				WHERE state = 'running' AND until <= ?1 AND runs >= ?2`,
			`UPDATE chief_turns SET state = 'waiting', runner_id = '', run_id = '', answer = '', first_at = 0, until = until + ?3
				WHERE state = 'running' AND until <= ?1`,
			`UPDATE chief_turns SET state = 'failed', reason = CASE runs WHEN 0 THEN 'No runner for the chief took the question.' ELSE 'The runner was lost, and no other one took the question.' END, ended_at = until
				WHERE state = 'waiting' AND until <= ?1`,
		} {
			if _, err := tx.ExecContext(ctx, q, now, chiefRuns, ChiefPatience.Milliseconds()); err != nil {
				return err
			}
		}
		return f(tx, now)
	})
}

// AskChief stores a question. The same one again finds its turn. While the plan of Claude Code is
// used up, it fails at once.
func (s *Store) AskChief(ctx context.Context, id, browser, question string, fresh bool) (t ChiefTurn, err error) {
	made, err := ulid.ParseStrict(id)
	if err != nil {
		return t, err
	}
	err = s.chief(ctx, func(tx *tx, now int64) error {
		t, err = chiefTurn(ctx, tx, id)
		switch {
		case err == nil && (t.Question != question || t.Fresh != fresh):
			return ErrChiefOther
		case !errors.Is(err, ErrNoTurn):
			return err
		case time.UnixMilli(now).Sub(made.Timestamp()).Abs() > changeAge:
			return ErrChiefTime
		}
		var open bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM chief_turns WHERE state IN ('waiting', 'running'))").Scan(&open); err != nil {
			return err
		}
		if open {
			return ErrChiefBusy
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO chief_turns (id, at, browser, question, fresh, state, until) VALUES (?, ?, ?, ?, ?, 'waiting', ?)`,
			id, now, browser, question, fresh, now+ChiefPatience.Milliseconds()); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE chief_turns SET state = 'failed', reason = ?2, ended_at = at, retry_at = p.until
			FROM provider_pauses p WHERE id = ?1 AND p.provider = ?3 AND p.until > ?4`, id, limitReason, string(sidecar.ModelKindClaude), now); err != nil {
			return err
		}
		t, err = chiefTurn(ctx, tx, id)
		return err
	})
	return t, err
}

const limitReason = "The plan of Claude Code has reached its limit."

// ChiefTurns returns the last turns, the newest first.
func (s *Store) ChiefTurns(ctx context.Context, n int) (all []ChiefTurn, err error) {
	err = s.chief(ctx, func(tx *tx, _ int64) error {
		rows, err := tx.QueryContext(ctx, "SELECT "+chiefColumns+" FROM chief_turns ORDER BY ord DESC LIMIT ?", n)
		if err != nil {
			return err
		}
		defer rows.Close() //nolint:errcheck // rows.Err reports a failed read
		for rows.Next() {
			t, err := scanChief(rows.Scan)
			if err != nil {
				return err
			}
			all = append(all, t)
		}
		return rows.Err()
	})
	return all, err
}

// TakeChief gives a turn to a runner, as a new run of it. That is one that waits, or one that this
// runner has: it asks for the next one only when it does not know of it any more. It returns
// false when there is none such, and ErrNoToken when the runner's token was revoked, which can be
// while its request waited for the question.
func (s *Store) TakeChief(ctx context.Context, id, runnerID, model string, refs ChiefRefs) (t ChiefTurn, ok bool, err error) {
	err = s.chief(ctx, func(tx *tx, now int64) error {
		if valid, err := validToken(ctx, tx, runnerID); err != nil || !valid {
			return cmp.Or(err, ErrNoToken)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE chief_turns SET state = 'failed', reason = 'The runner was lost twice.', ended_at = ?
			WHERE id = ? AND state = 'running' AND runner_id = ? AND runs >= ?`, now, id, runnerID, chiefRuns); err != nil {
			return err
		}
		if ok, err = update(ctx, tx, `UPDATE chief_turns SET state = 'running', runner_id = ?1, run_id = ?2, runs = runs + 1, model = ?3, answer = '', first_at = 0, until = ?4, run_until = ?5, refs = ?7, calls = 0
			WHERE id = ?6 AND (state = 'waiting' OR state = 'running' AND runner_id = ?1)`,
			runnerID, ulid.Make().String(), model, now+ChiefPatience.Milliseconds(), now+ChiefRunTime.Milliseconds(), id, refs.format()); err != nil || !ok {
			return err
		}
		t, err = chiefTurn(ctx, tx, id)
		return err
	})
	return t, ok, err
}

// ChiefCall notes that a run uses a tool. try is 0 when the run has had its most calls. The same id again is the
// same call, whose answer the runner did not get: it does not count again.
// goOn is as in SayChief.
func (s *Store) ChiefCall(ctx context.Context, runnerID, runID string, id, most int) (try int, goOn bool, err error) {
	err = s.chief(ctx, func(tx *tx, _ int64) error {
		t, found, err := chiefRun(ctx, tx, runnerID, runID)
		if err != nil || !found {
			return err
		}
		given, again := t.Refs.Calls[id]
		if !again {
			t.Calls++
		}
		if again || t.Calls <= most {
			try = given.Try + 1
			t.Refs.give(id, ChiefGiven{Try: try})
		}
		goOn, err = update(ctx, tx, "UPDATE chief_turns SET calls = ?, refs = ? WHERE id = ?", t.Calls, t.Refs.format(), t.ID)
		return err
	})
	return try, goOn, err
}

// GiveChief notes the references of what a call returns, and what it has prepared. They count when the runner says that it has got them, in
// SayChief or EndChief. It returns false when the run is over, or when the runner has
// sent the call again: then nobody gets this answer.
func (s *Store) GiveChief(ctx context.Context, runnerID, runID string, id, try int, refs []string, offer *ChiefOffer) (ok bool, err error) {
	err = s.chief(ctx, func(tx *tx, _ int64) error {
		t, found, err := chiefRun(ctx, tx, runnerID, runID)
		if err != nil || !found || t.Refs.Calls[id].Try != try {
			return err
		}
		t.Refs.give(id, ChiefGiven{Try: try, Refs: refs, Offer: offer})
		ok, err = update(ctx, tx, "UPDATE chief_turns SET refs = ? WHERE id = ?", t.Refs.format(), t.ID)
		return err
	})
	return ok, err
}

// chiefRun returns the turn of a run that goes on, of a runner whose token is valid.
func chiefRun(ctx context.Context, tx *tx, runnerID, runID string) (t ChiefTurn, found bool, err error) {
	if valid, err := validToken(ctx, tx, runnerID); err != nil || !valid {
		return t, false, err
	}
	t, err = scanChief(tx.QueryRowContext(ctx, "SELECT "+chiefColumns+" FROM chief_turns WHERE state = 'running' AND runner_id = ? AND run_id = ?", runnerID, runID).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return t, false, nil
	}
	return t, err == nil, err
}

// Named returns the deliveries with these ids, and all changes of projects that wait for the owner, as
// they are now and from one moment. An id that the Hub does not have is left out.
func (s *Store) Named(ctx context.Context, ids []string) (deliveries []api.DeliverySummary, changes []api.ProjectProposal, err error) {
	tx, err := s.read.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback() //nolint:errcheck // a read has nothing to undo
	if deliveries, err = summaries(ctx, tx, "WHERE d.id IN (SELECT value FROM json_each(?)) ORDER BY d.ord", formatList(ids)); err != nil {
		return nil, nil, err
	}
	changes, err = waitingProposals(ctx, tx)
	return deliveries, changes, err
}

// validToken says whether a token is there and was not revoked. The requests of a runner look at their
// token when they begin, and one can be open for long.
func validToken(ctx context.Context, tx *tx, id string) (valid bool, err error) {
	err = tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM tokens WHERE id = ? AND revoked_at IS NULL)", id).Scan(&valid)
	return valid, err
}

// SayChief stores what a run has written so far, and says whether the run goes on. It does
// not when the runner's token was revoked. read are the calls of tools whose results it has got.
func (s *Store) SayChief(ctx context.Context, runnerID, runID, text string, read []int) (goOn bool, err error) {
	err = s.chief(ctx, func(tx *tx, now int64) error {
		t, found, err := chiefRun(ctx, tx, runnerID, runID)
		if err != nil || !found {
			return err
		}
		t.Refs.Got = read
		goOn, err = update(ctx, tx, `UPDATE chief_turns SET answer = ?1, until = ?2, first_at = CASE WHEN first_at = 0 AND ?1 <> '' THEN ?3 ELSE first_at END, refs = ?5
			WHERE id = ?4`, text, now+ChiefPatience.Milliseconds(), now, t.ID, t.Refs.format())
		return err
	})
	return goOn, err
}

// ChiefEnd is how a run ended.
type ChiefEnd struct {
	Text string
	// Reason is why it failed, "" when it has not.
	Reason string
	// Limited is for how long the plan is used up, 0 when it is not.
	Limited time.Duration
	Usage   events.Usage
	// Read are the calls of tools whose results the runner has got.
	Read []int
}

// EndChief ends a turn with the result of its run. It returns false when the run was over before,
// or the runner's token was revoked.
// At a limit no task of Claude Code starts for a while either.
func (s *Store) EndChief(ctx context.Context, runnerID, runID string, e ChiefEnd) (t ChiefTurn, ok bool, err error) {
	err = s.chief(ctx, func(tx *tx, now int64) error {
		run, found, err := chiefRun(ctx, tx, runnerID, runID)
		if err != nil || !found {
			return err
		}
		run.Refs.Got = e.Read
		state, reason, retry := api.ChiefTurnStateDone, e.Reason, int64(0)
		if reason != "" || e.Limited > 0 {
			state = api.ChiefTurnStateFailed
		}
		if e.Limited > 0 {
			reason = limitReason
			if retry, err = s.pauseProvider(ctx, tx, string(sidecar.ModelKindClaude), e.Limited); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE chief_turns SET state = ?1, reason = ?2, retry_at = ?3, answer = ?4, ended_at = ?5, first_at = CASE WHEN first_at = 0 AND ?4 <> '' THEN ?5 ELSE first_at END,
			input = ?6, output = ?7, cache_read = ?8, cache_write = ?9, refs = ?11 WHERE id = ?10`,
			string(state), reason, retry, e.Text, now, e.Usage.Input, e.Usage.Output, e.Usage.CacheRead, e.Usage.CacheWrite, run.ID, run.Refs.format()); err != nil {
			return err
		}
		ok = true
		t, err = chiefTurn(ctx, tx, run.ID)
		return err
	})
	return t, ok, err
}

// StopChief ends a turn, if it goes on.
func (s *Store) StopChief(ctx context.Context, id string) (t ChiefTurn, stopped bool, err error) {
	err = s.chief(ctx, func(tx *tx, now int64) error {
		if stopped, err = update(ctx, tx, "UPDATE chief_turns SET state = 'stopped', ended_at = ? WHERE id = ? AND state IN ('waiting', 'running')", now, id); err != nil {
			return err
		}
		t, err = chiefTurn(ctx, tx, id)
		return err
	})
	return t, stopped, err
}

// ExtendChief gives an open turn new time, because no runner could reach the Hub while it was down.
func (s *Store) ExtendChief(ctx context.Context) error {
	return s.tx(ctx, func(tx *tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE chief_turns SET until = ?1, run_until = max(run_until, ?1) WHERE state IN ('waiting', 'running')", s.clock.Now().Add(ChiefPatience).UnixMilli())
		return err
	})
}

// MayRunChief says whether a runner was registered for the chief.
func (s *Store) MayRunChief(ctx context.Context, runnerID string) (may bool, err error) {
	err = s.read.QueryRowContext(ctx, "SELECT chief FROM runners WHERE id = ?", runnerID).Scan(&may)
	return may, err
}

// NextChiefDay returns when the next day of the conversation is due, the zero time before the first one.
func (s *Store) NextChiefDay(ctx context.Context) (due time.Time, err error) {
	var last int64
	err = s.read.QueryRowContext(ctx, "SELECT at FROM chief_day").Scan(&last)
	if errors.Is(err, sql.ErrNoRows) {
		return due, nil
	}
	return time.UnixMilli(last).Add(Day), err
}

// ChiefDay begins a day, and deletes the turns that have ended ChiefDays whole days before. The first
// day can begin right after a turn, so that many have passed only when one more begins.
func (s *Store) ChiefDay(ctx context.Context) (deleted int64, err error) {
	err = s.chief(ctx, func(tx *tx, now int64) error {
		if _, err := tx.ExecContext(ctx, "INSERT INTO chief_day (id, at) VALUES (1, ?) ON CONFLICT (id) DO UPDATE SET at = excluded.at", now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE chief_turns SET days = days + 1 WHERE state NOT IN ('waiting', 'running')"); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, "DELETE FROM chief_turns WHERE days > ?", ChiefDays)
		if err == nil {
			deleted, err = res.RowsAffected()
		}
		return err
	})
	return deleted, err
}
