package delivery

import (
	"context"

	"github.com/bketelsen/constellation/pkg/schema/runner"
)

// GitHub is what the engine reads and does on GitHub. Each call can be made
// again: the engine repeats it until it sees the effect, also after a restart.
type GitHub interface {
	// Private says whether a repository is private. An internal one of an enterprise is private too.
	Private(ctx context.Context, repo string) (bool, error)
	// Head returns the newest commit of a branch, or "" when there is no such branch.
	Head(ctx context.Context, repo, branch string) (string, error)
	// Pull returns the pull request with this number, also a closed one. With the number
	// 0 it returns the one of the branch, or nil when there is none yet.
	Pull(ctx context.Context, repo, branch string, number int) (*Pull, error)
	// OpenPull opens a draft. GitHub allows one open pull request for a branch, so
	// a second call for the same branch fails.
	OpenPull(ctx context.Context, repo string, p NewPull) (*Pull, error)
	// DescribePull changes the title and the text.
	DescribePull(ctx context.Context, repo string, number int, title, body string) error
	// ReopenPull opens a pull request again that was closed without a merge. It does nothing when it is open
	// already, and it fails with GitHub's reason when GitHub does not open it.
	ReopenPull(ctx context.Context, repo string, number int) error
	// OpenIssue returns an open issue, or ErrNoIssue.
	OpenIssue(ctx context.Context, repo string, number int) (OpenIssue, error)
	// EndDraft makes a draft an ordinary pull request. This can start more of CI.
	EndDraft(ctx context.Context, repo string, number int) error
	// ShowReady shows that this commit waits for the owner, with the label
	// ready-for-human. GitHub has no way to set a label
	// only for one commit. So this looks at the newest commit before and after, and
	// takes the label away and fails when it is another one.
	ShowReady(ctx context.Context, repo string, number int, commit string) error
	// HideReady takes the label away.
	HideReady(ctx context.Context, repo string, number int) error
	// CI returns what the checks say about the newest commit of a pull request. It is
	// pending when this commit is not the newest one.
	CI(ctx context.Context, repo string, number int, commit string) (CI, error)
	// Diff returns what a commit changes, seen from a base branch.
	Diff(ctx context.Context, repo, base, commit string) (Diff, error)
	// Merge merges a pull request. Right before, it looks whether this is still what was checked, and
	// whether GitHub would let it be merged and nobody asks for changes. With nothing left to do but
	// the request it calls ask, and an error of that ends it. It returns a Hindrance when GitHub does
	// not merge it. After any other error it can be merged all the same.
	Merge(ctx context.Context, repo string, m Merge, ask func() error) error
	// Candidate returns an open pull request as the owner has to see it before they merge it.
	Candidate(ctx context.Context, repo string, number int) (Candidate, error)
	// MergeTapped merges this commit of a pull request into this base, which the owner has asked for in this moment. It
	// does nothing when it was merged already. It returns a Hindrance when it is not merged. After any other error it
	// can be merged all the same.
	MergeTapped(ctx context.Context, repo string, number int, base, commit, title string) error
}

// Candidate is a pull request that the owner can merge with a tap.
type Candidate struct {
	Title, By  string
	State      PullState
	Base, Head string
	Files      int
	Additions  int
	Removed    int
	Checks     Checks
	// Level is the strictest risk level that a label asks for, or "". Look adds that of the paths.
	Level string
	// Hindrance is why GitHub or the Hub would not merge it now, or "".
	Hindrance string
}

// Merge is what was checked of a pull request, and how it is merged.
type Merge struct {
	Number, Issue           int
	Title, Body             string // of the pull request
	Commit                  string
	Base, BaseCommit        string // a branch, and the commit of it that the Diff was made with
	SquashTitle, SquashText string
	UpTo                    string // no label may ask for a stricter level
}

// Pull is a pull request as GitHub has it now.
type Pull struct {
	Number      int
	State       PullState
	Head, Base  string
	Title, Body string
	Draft       bool
	// Ready is set while it has the label ready-for-human.
	Ready bool
	// HiddenBy is who took that label away last, while it does not have it. An app ends
	// with [bot]. It is empty when nobody did.
	HiddenBy string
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
	// Tested is set when at least one check that ran by itself for this change ended in success. Without it,
	// each one was skipped, was neutral, was started by hand or comes from the base branch.
	Tested bool
	// Failed has one finding for each check that failed.
	Failed runner.Findings
}

// Diff is what a commit changes, seen from its base.
type Diff struct {
	Base    string // the commit of the base branch
	Files   []File
	Commits []Commit
	// RiskPaths is the file RiskPathsFile on the base branch, nil without one. It is not the
	// one of the commit, so no change can make itself less strict.
	RiskPaths []byte
}

// RiskPathsFile is where a repository says how strict each of its paths is.
const RiskPathsFile = ".github/risk-paths.json"

// Checked is what the checks say about a change.
type Checked struct {
	Level string // L1 to L4, L1 is the strictest
	// Strict has a note for each path that makes the change L1 or L2.
	Strict runner.Findings
	// Findings are what must change.
	Findings runner.Findings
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
