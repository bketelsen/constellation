package delivery

import (
	"fmt"
	"strings"

	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/runner"
)

var jobs = map[runner.StepKind]string{
	runner.StepKindPlan: `You are the steward of this repository. Plan how to make the change below. Read the code and the
repository's instructions first. Change nothing. Return a short plan: which files, which tests prove it, and what
must not change.`,
	runner.StepKindCode: `You are the coder. Make the change below in this checkout, on the current branch. Follow the
repository's instructions. Run its checks and commit your work. Do not push. Return the commit, and a title and a text
for the pull request.`,
	runner.StepKindReview: `You are the reviewer. Another model wrote the commits on this branch for the issue below. Read the
difference to the base branch and look for what is wrong. Change nothing. Return the commit that you read, a verdict,
and a finding for each thing that must change. Ask for a change only when you can say what goes wrong without it.`,
	runner.StepKindAccept: `You are the steward of this repository. The commits on this branch have passed their review. Check
that they do what the issue below asks for, and nothing else. Change nothing. Return the commit that you read, a
verdict, and a finding for each thing that must change.`,
}

// prompt is what an agent reads for a step: the job, the issue as it was approved,
// and what is already known.
func prompt(d store.Delivery, kind runner.StepKind) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n\nIf only the owner can decide how to go on, return what they must decide as blocked.\n", jobs[kind])
	fmt.Fprintf(&b, "\n# Issue %d: %s\n\n%s\n", d.Approval.Issue, d.Approval.Title, d.Approval.Body)
	if d.Plan != "" {
		fmt.Fprintf(&b, "\n# The steward's plan\n\n%s\n", d.Plan)
	}
	if len(d.Findings) > 0 {
		b.WriteString("\n# Settle each of these\n")
		for _, f := range d.Findings {
			fmt.Fprintf(&b, "\n## %s\n\n", f.Title)
			if f.Path != nil {
				b.WriteString(*f.Path)
				if f.Line != nil {
					fmt.Fprintf(&b, ":%d", *f.Line)
				}
				b.WriteString("\n\n")
			}
			b.WriteString(f.Detail + "\n")
		}
	}
	return b.String()
}

// pullBody is the text of the pull request: what the coder wrote, and the line
// that closes the issue with the merge.
func pullBody(d store.Delivery) string {
	return fmt.Sprintf("%s\n\nFixes #%d\n", strings.TrimSpace(d.PullBody), d.Approval.Issue)
}
