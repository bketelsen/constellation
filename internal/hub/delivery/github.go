package delivery

import (
	"context"

	"github.com/bketelsen/constellation/pkg/schema/runner"
)

// GitHub is what the engine reads and does on GitHub. Each call can be made
// again: the engine repeats it until it sees the effect, also after a restart.
type GitHub interface {
	// Pull returns the pull request of a branch, also a closed one, or nil.
	Pull(ctx context.Context, repo, branch string) (*Pull, error)
	// OpenPull opens a draft. GitHub allows one open pull request for a branch, so
	// a second call for the same branch fails.
	OpenPull(ctx context.Context, repo string, p NewPull) (*Pull, error)
	// DescribePull changes the title and the text.
	DescribePull(ctx context.Context, repo string, number int, title, body string) error
	// ShowReady says whether the pull request waits for the owner: then it is no
	// draft and has the label ready-for-human.
	ShowReady(ctx context.Context, repo string, number int, ready bool) error
	// CI returns what the checks say about a commit.
	CI(ctx context.Context, repo, commit string) (CI, error)
	// Diff returns what a commit changes, seen from a base branch.
	Diff(ctx context.Context, repo, base, commit string) (Diff, error)
}

// Pull is a pull request as GitHub has it now.
type Pull struct {
	Number      int
	State       PullState
	Head        string
	Title, Body string
	// Ready is set while it has the label ready-for-human.
	Ready bool
}

// PullState is where a pull request is.
type PullState string

// The states of a pull request.
const (
	PullOpen   PullState = "open"
	PullMerged PullState = "merged"
	PullClosed PullState = "closed" // without a merge
)

// NewPull is a draft to open.
type NewPull struct {
	Branch, Base string
	Title, Body  string
}

// CI is the state of the checks of one commit.
type CI struct {
	// Pending is set until every check has ended, also while none has started.
	Pending bool
	// Failed has one finding for each check that failed.
	Failed runner.Findings
}

// Diff is what a commit changes, seen from its base.
type Diff struct {
	Files   []File
	Commits []Commit
}

// File is one changed path. A renamed file is also in the list with its old path.
type File struct {
	Path               string
	Additions, Removed int
}

// Commit is one commit of the diff, oldest first.
type Commit struct {
	SHA, Message string
}
