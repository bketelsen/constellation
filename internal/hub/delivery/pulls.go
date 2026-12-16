package delivery

import (
	"cmp"
	"context"
	"errors"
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
	// Project is set only for a project that cannot be read, when nobody knows its repository.
	Project string
	// At is when GitHub was asked for them, zero when it has never answered.
	At    time.Time
	Pulls []OpenPull
	More  bool
	// Err is why the last try failed. The pull requests are those of the last answer then.
	Err error
}

// errNotYet is the reason for a repository that GitHub has not answered for yet, while it has for
// another one.
var errNotYet = errors.New("GitHub has not answered yet")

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
	// repos has the repository of each project that was read once, "" for one that is not at
	// GitHub. Only Run uses it.
	repos map[string]string
	mu    sync.Mutex
	last  []RepoPulls
}

// NewPullWatch makes a PullWatch. It knows nothing before Run.
func NewPullWatch(db *store.Store, gh OpenPulls, c clock.Clock, logger *slog.Logger) *PullWatch {
	return &PullWatch{Store: db, GitHub: gh, Clock: c, Logger: logger, wanted: make(chan struct{}, 1), repos: map[string]string{}}
}

// Latest returns what was read last, nil before the first answer, and asks for a new read.
func (w *PullWatch) Latest() []RepoPulls {
	select {
	case w.wanted <- struct{}{}:
	default: // it is asked for already
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.last // an answer makes a new list, and changes none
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
	projects, err := w.Store.Projects(ctx)
	if ctx.Err() != nil {
		return began
	}
	if err != nil {
		w.Logger.Error("the projects cannot be read", "error", err)
	}
	w.mu.Lock()
	before := w.last
	w.mu.Unlock()
	all := []RepoPulls{}
	// add gives a repository a place in the list, with what is known of it.
	add := func(repo string, err error) {
		same := func(r RepoPulls) bool { return r.Repo == repo }
		if repo == "" || slices.ContainsFunc(all, same) {
			return
		}
		known := RepoPulls{Repo: repo, Err: errNotYet}
		if i := slices.IndexFunc(before, same); i >= 0 {
			known = before[i]
		}
		known.Err = cmp.Or(err, known.Err)
		all = append(all, known)
	}
	for _, p := range projects {
		repo := repourl.GitHub(p.Spec.Repo)
		w.repos[string(p.Spec.Project)] = repo
		add(repo, nil)
	}
	readable := len(all)
	var unreadable store.UnreadableProjects
	if err != nil && !errors.As(err, &unreadable) { // nobody knows which projects there are
		for _, r := range before {
			r.Err = err
			all = append(all, r)
		}
	}
	for _, u := range unreadable {
		if repo, ok := w.repos[u.Project]; ok {
			add(repo, u.Err)
		} else {
			all = append(all, RepoPulls{Project: u.Project, Err: u.Err})
		}
	}
	began = w.Clock.Now() // before the question, so that nothing newer counts as older
	limited, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for i, r := range all[:readable] {
		wg.Go(func() {
			pulls, more, err := w.GitHub.OpenPulls(limited, r.Repo)
			switch {
			case err == nil:
				r = RepoPulls{Repo: r.Repo, At: began, Pulls: pulls, More: more}
			case ctx.Err() != nil:
				return // the Hub stops
			default:
				if r.Err == nil || errors.Is(r.Err, errNotYet) { // once, and not at each try
					w.Logger.Warn("the pull requests of a repository cannot be read", "repo", r.Repo, "error", err)
				}
				r.Err = err
			}
			// At once, because the others can take long.
			w.mu.Lock()
			defer w.mu.Unlock()
			all[i] = r
			w.last = slices.Clone(all)
		})
	}
	wg.Wait()
	if readable == 0 && ctx.Err() == nil && (err == nil || len(all) > 0) {
		w.mu.Lock()
		w.last = all
		w.mu.Unlock()
	}
	return began
}
