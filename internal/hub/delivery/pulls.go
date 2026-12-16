package delivery

import (
	"cmp"
	"context"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/internal/repourl"
)

// Review says whose turn a pull request is, by the reviews that it has.
type Review string

// The reviews of a pull request.
const (
	ReviewNeeded   Review = "needed"
	ReviewChanges  Review = "changes" // somebody asked for changes
	ReviewApproved Review = "approved"
)

// Checks is what the checks of a pull request's newest commit say together.
type Checks string

// The outcomes of checks. A commit without checks has "".
const (
	ChecksPassed  Checks = "passed"
	ChecksFailed  Checks = "failed"
	ChecksRunning Checks = "running"
)

// OpenPull is an open pull request, whoever made it.
type OpenPull struct {
	Number    int
	Title, By string
	// Branch is the branch of the repository that it comes from, "" for one of a fork.
	Branch    string
	CreatedAt time.Time
	Draft     bool
	Review    Review
	Checks    Checks
}

// OpenPulls is what PullWatch reads at GitHub.
type OpenPulls interface {
	// OpenPulls returns the newest open pull requests of a repository, and whether there are more.
	OpenPulls(ctx context.Context, repo string) (pulls []OpenPull, more bool, err error)
}

// RepoPulls are the open pull requests of one repository.
type RepoPulls struct {
	Repo string
	// At is when GitHub was asked for them, zero when it has never answered.
	At    time.Time
	Pulls []OpenPull
	More  bool
	// Err is why the last try failed. The pull requests are those of the last answer then.
	Err error
}

// PullWatch knows the open pull requests of all projects' repositories. The home page shows them,
// and must not wait for GitHub: so it gets what was read last, and its request leads to a new read.
type PullWatch struct {
	Store  *store.Store
	GitHub OpenPulls
	Clock  clock.Clock
	Logger *slog.Logger
	// Every is the time between two reads when nobody asks, 10 min by default. Least is the
	// time between two reads when somebody does, 1 min by default.
	Every, Least time.Duration

	wanted chan struct{}
	mu     sync.Mutex
	last   []RepoPulls
}

// NewPullWatch makes a PullWatch. It knows nothing before Run.
func NewPullWatch(db *store.Store, gh OpenPulls, c clock.Clock, logger *slog.Logger) *PullWatch {
	return &PullWatch{Store: db, GitHub: gh, Clock: c, Logger: logger, wanted: make(chan struct{}, 1)}
}

// Latest returns what was read last, nil before the first read, and asks for a new read.
func (w *PullWatch) Latest() []RepoPulls {
	select {
	case w.wanted <- struct{}{}:
	default: // it is asked for already
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.last // a read makes a new list, and changes none
}

// Run reads until ctx ends.
func (w *PullWatch) Run(ctx context.Context) {
	for {
		select {
		case <-w.wanted: // this read is for everybody who has asked until now
		default:
		}
		began := w.read(ctx)
		select {
		case <-ctx.Done():
			return
		case <-w.Clock.At(began.Add(cmp.Or(w.Every, 10*time.Minute))):
		case <-w.wanted:
			select {
			case <-ctx.Done():
				return
			case <-w.Clock.At(began.Add(cmp.Or(w.Least, time.Minute))):
			}
		}
	}
}

// read reads once, and returns when it began to ask GitHub.
func (w *PullWatch) read(ctx context.Context) (began time.Time) {
	began = w.Clock.Now()
	projects, unreadable := w.Store.Projects(ctx) // the others are there when one cannot be read
	if ctx.Err() != nil {
		return began
	}
	if unreadable != nil {
		w.Logger.Error("the projects cannot be read", "error", unreadable)
	}
	w.mu.Lock()
	before := w.last
	w.mu.Unlock()
	all := []RepoPulls{}
	for _, p := range projects {
		repo := repourl.GitHub(p.Spec.Repo)
		same := func(r RepoPulls) bool { return r.Repo == repo }
		if repo == "" || slices.ContainsFunc(all, same) {
			continue
		}
		known := RepoPulls{Repo: repo}
		if i := slices.IndexFunc(before, same); i >= 0 {
			known = before[i]
		}
		all = append(all, known)
	}
	readable := len(all)
	if unreadable != nil {
		for _, r := range before {
			if !slices.ContainsFunc(all, func(o RepoPulls) bool { return o.Repo == r.Repo }) {
				r.Err = unreadable // its project can be the one
				all = append(all, r)
			}
		}
	}
	began = w.Clock.Now() // before the question, so that nothing newer counts as older
	limited, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for i := range readable {
		r := &all[i]
		wg.Go(func() {
			pulls, more, err := w.GitHub.OpenPulls(limited, r.Repo)
			switch {
			case err == nil:
				*r = RepoPulls{Repo: r.Repo, At: began, Pulls: pulls, More: more}
			case ctx.Err() == nil:
				if r.Err == nil { // once, and not at each try
					w.Logger.Warn("the pull requests of a repository cannot be read", "repo", r.Repo, "error", err)
				}
				r.Err = err
			}
		})
	}
	wg.Wait()
	if ctx.Err() == nil && (unreadable == nil || len(all) > 0) {
		w.mu.Lock()
		w.last = all
		w.mu.Unlock()
	}
	return began
}
