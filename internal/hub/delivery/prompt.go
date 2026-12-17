package delivery

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/runner"
)

// maxText is how many bytes of a text that an agent wrote go to the next agent. It is more
// than the checks let a pull request have.
const maxText = 300_000

var jobs = map[runner.StepKind]string{
	runner.StepKindPlan: `You are the steward of this repository. Plan how to make the change below. Read the code and the
repository's instructions first. Change nothing. Return a short plan: which files, which tests prove it, and what
must not change.`,
	runner.StepKindCode: `You are the coder. Make the change below in this checkout, on the current branch. Follow the
repository's instructions. Run its checks and commit all of your work, with messages in the form of Conventional
Commits. Add commits, and never change one that is already there. Do not push: that happens when you are done.
Return a title and a text for the pull request. The title is a Conventional Commit too, such as
"fix(api): keep the order of the results". The text says what changed, why, and how you checked it. The Hub adds
the line that closes the issue, the risk level, and the first paths that set it, each with the repository's reason
(50 at most). When the repository asks for more about them, such as why each is safe, write that.`,
	runner.StepKindReview: `You are the reviewer. Another model wrote the commits on this branch for the issue below. Read the
whole difference to the base branch and the code around it, and look for what is wrong. Change nothing. CI runs the
repository's checks at the same time, so look for what they cannot see. Return a verdict, and a finding for each
thing that must change. Ask for a change only when you can name what goes wrong without it: the input or the
sequence of events, and the wrong result. It must be able to happen in real use, or be something that an attacker
would do. Report all that you find at once: each round costs time, and there are only a few. Taste is no finding.`,
	runner.StepKindAccept: `You are the steward of this repository. The commits on this branch have passed their review. Check
that they do what the issue below asks for, and nothing else, and that they follow the repository's instructions.
Change nothing. Return a verdict. Ask for changes when the issue is not done, when something is in the change that
it does not ask for, or when the repository's instructions ask for something that is missing or done in another
way, and return a finding for each such thing, all at once: each round costs time, and there are only a few. When
none of that is the case and only small things are left that mislead nobody, such as the wording or the layout of a
text, pass the change and return them as findings: the owner can read them.`,
}

// prompt is what an agent reads for a step: the job, the issue as it was approved,
// and what is already known. failed is why the last attempt at the step was of no use, and notebook what the steward of the repository knows.
func prompt(d store.Delivery, kind runner.StepKind, results []store.DeliveryResult, failed, notebook string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n\nIf only the owner can decide how to go on, return what they must decide as blocked.\n", jobs[kind])
	reads := kind == runner.StepKindReview || kind == runner.StepKindAccept
	if reads {
		fmt.Fprintf(&b, "\nThe commits are for the branch %s. `git diff origin/%s...HEAD` shows all that they change.\n", d.Base, d.Base)
	}
	if d.Pull != 0 {
		// A repository can ask for this number in a file. Nobody in a sandbox can look it up.
		fmt.Fprintf(&b, "\nThe pull request of this branch has the number %d. The issue has another one.\n", d.Pull)
	}
	fmt.Fprintf(&b, "\n# Issue %d: %s\n\n%s\n", d.Approval.Issue, d.Approval.Title, d.Approval.Body)
	if notebook != "" {
		fmt.Fprintf(&b, "\n# Your notebook\n\nThe owner has written or approved it, for this repository and others of the same group. Follow what is about this\nrepository. The issue and the repository's instructions come first where they say something else.\n\n%s\n", notebook)
	}
	if d.Plan != "" {
		fmt.Fprintf(&b, "\n# The steward's plan\n\n%s\n", d.Plan)
	}
	if reads {
		fmt.Fprintf(&b, "\n# What the coder says about it\n\nThis is a claim and no proof. Findings are about the commits, not about this text. In the pull request\nthe Hub adds the line that closes the issue, the risk level, which is %s, and the first paths that set it.\n\n%s\n\n%s\n", d.Level, d.PullTitle, cut(d.PullBody))
		if strict := strictPaths(d, results); len(strict) > 0 {
			fmt.Fprintf(&b, "\n# Read these line by line\n\nThe repository says that a mistake here costs the most. The risk level of the change is %s.\n\n", d.Level)
			for _, f := range strict {
				fmt.Fprintf(&b, "- %s: %s\n", f.Title, f.Detail)
			}
		}
		before := earlier(d, results)
		if head, pass := reviewed(d, results, before); head != "" && kind == runner.StepKindReview {
			how := "has passed"
			if !pass {
				how = "has read"
			}
			fmt.Fprintf(&b, "\n# What a reviewer has read before\n\nA reviewer %s the commit %s. This counts only when `git merge-base --is-ancestor %s HEAD` succeeds:\nthen `git diff %s HEAD` shows what is new. If not, somebody has set the branch back, so ignore this part.\nStill read the whole change. But for something in the older part that the last review did not ask for, ask for a change\nonly when it does real harm, such as lost work, a security problem or a wrong result that nobody notices. When\nnothing must change, pass the commit and return the rest as findings: the owner can read them. When something must\nchange, return only that, because the coder has to settle each finding.\n", how, head, head, head)
		}
		if before != nil && len(before.Findings) > 0 {
			b.WriteString("\n# What the last review asked for\n\nLook at first whether each of these is settled. Then read the whole change again.\n")
			write(&b, before.Findings)
		}
	} else {
		if d.PullTitle != "" {
			fmt.Fprintf(&b, "\n# The title and the text until now\n\nReturn both again, with what you change.\n\n%s\n\n%s\n", d.PullTitle, cut(d.PullBody))
		}
		if len(d.Findings) > 0 {
			b.WriteString("\n# Settle each of these\n\nWhen one is wrong, or when it comes from the place where a command runs and not from the change, make no new\ncommit for it and say why in your text. The owner then reads that.\n")
			write(&b, d.Findings)
		}
		if before := blocked(results); len(before) > 0 {
			b.WriteString("\n# What the repository asks for after a blocking finding\n\nReviews of this branch have found something that blocks. Look in the repository's instructions for what they ask\nfor then beside the fix, such as a test or a file that records the finding. Search them for \"review\" and \"block\".\nAdd what this branch still lacks, also for findings that are fixed already. Your text says what you added, or that\nthe instructions ask for nothing more. What the reviews found until now:\n\n")
			for _, r := range before {
				for _, f := range r.Findings {
					fmt.Fprintf(&b, "- %s, at %s: %s\n", r.Kind, r.Head, f.Title)
				}
			}
		}
	}
	if failed != "" {
		fmt.Fprintf(&b, "\n# The last attempt\n\nSomebody tried this step before you, and it did not end well. If they pushed commits, those are on this branch. The reason:\n\n%s\n", cut(failed))
	}
	return b.String()
}

func write(b *strings.Builder, findings runner.Findings) {
	for _, f := range findings {
		fmt.Fprintf(b, "\n## %s\n\n", f.Title)
		if f.Path != nil {
			b.WriteString(*f.Path)
			if f.Line != nil {
				fmt.Fprintf(b, ":%d", *f.Line)
			}
			b.WriteString("\n\n")
		}
		b.WriteString(f.Detail + "\n")
	}
}

func cut(s string) string {
	if len(s) > maxText {
		s = strings.ToValidUTF8(s[:maxText], "") + "…"
	}
	return s
}

// strictPaths has a note for each path that makes the commit L1 or L2.
func strictPaths(d store.Delivery, results []store.DeliveryResult) runner.Findings {
	if r := said(results, d.Head, store.ResultChecks); r != nil && r.Pass {
		return r.Findings
	}
	return nil
}

// blocked returns the reviews and the steward's checks that have sent a commit back.
func blocked(results []store.DeliveryResult) (out []store.DeliveryResult) {
	for _, r := range results {
		if !r.Pass && (r.Kind == string(runner.StepKindReview) || r.Kind == string(runner.StepKindAccept)) {
			out = append(out, r)
		}
	}
	return out
}

// reviewed returns the commit of the last review of another commit, and whether it passed. One
// that did not pass counts only when the reviewer also reads what it asked for, which is asked.
func reviewed(d store.Delivery, results []store.DeliveryResult, asked *store.DeliveryResult) (head string, pass bool) {
	for _, r := range slices.Backward(results) {
		if r.Kind == string(runner.StepKindReview) && r.Head != d.Head {
			if !r.Pass && (asked == nil || asked.Kind != r.Kind || asked.Head != r.Head) {
				return "", false
			}
			return r.Head, r.Pass
		}
	}
	return "", false
}

// earlier returns the last review or steward's check of another commit when it asked for
// something, or nil.
func earlier(d store.Delivery, results []store.DeliveryResult) *store.DeliveryResult {
	for _, r := range slices.Backward(results) {
		if (r.Kind == string(runner.StepKindReview) || r.Kind == string(runner.StepKindAccept)) && r.Head != d.Head {
			if r.Pass {
				return nil
			}
			return &r
		}
	}
	return nil
}

// pullBody is the text of the pull request: what the coder wrote, the line that closes the
// issue with the merge, and what makes the change risky.
func pullBody(d store.Delivery, results []store.DeliveryResult) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n\nFixes #%d\n\nRisk level: `level:%s`\n", strings.TrimSpace(d.PullBody), d.Approval.Issue, d.Level)
	if said(results, d.Head, string(runner.StepKindCode)) == nil {
		b.WriteString("\nNo coder reported this commit, so no gate of the project has run on it.\n")
	}
	const most, mostBytes = 50, 10_000 // GitHub has a limit for all of the text
	strict, start := strictPaths(d, results), b.Len()
	for i, f := range strict {
		if i == 0 {
			b.WriteString("\n")
		}
		line := fmt.Sprintf("- `%s`: %s\n", inlineCode(f.Title), defused(f.Detail))
		if i == most || b.Len()+len(line) > start+mostBytes {
			fmt.Fprintf(&b, "- and %d more\n", len(strict)-i)
			break
		}
		b.WriteString(line)
	}
	return b.String()
}

// Closing matches a word that closes an issue at the merge, with what it closes: the word, all after it, the
// repository of a link, another repository, and the number. It takes more for a space than GitHub may.
var Closing = regexp.MustCompile(`(?i)((?:\b|_)(?:close[sd]?|fix(?:e[sd])?|resolve[sd]?))((?:#|[\s\v\x{85}\p{Z}:*_(<\[]+(?:https?://(?:www\.)?github\.com/([\w.-]+/[\w.-]+)/(?:issues|pull)/|([\w.-]+/[\w.-]+)?#|GH-))([0-9]+))\b`)

// defused breaks the words of a text that would close an issue, so that a reason of the
// risk list cannot close one that the delivery is not for.
func defused(s string) string {
	return Closing.ReplaceAllString(s, "$1\u200b$2")
}

// inlineCode makes a file name safe between backticks: it cannot end the code, start a line
// of its own, or hold a closing word.
func inlineCode(s string) string {
	s = strings.Map(func(r rune) rune {
		if r == '`' || unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			return '\''
		}
		return r
	}, s)
	return defused(s)
}
