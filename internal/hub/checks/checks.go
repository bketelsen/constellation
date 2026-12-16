// Package checks says what can be said about a change without reading it as a person does:
// its risk level, its size and the form of its text (ADR-0018). It only computes, from what
// the Hub has read at GitHub.
package checks

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/bketelsen/constellation/internal/hub/delivery"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/runner"
)

// maxAdded is how many new lines a change can have before the coder is asked about it.
const maxAdded = 2000

// GitHub takes a title of 256 characters and a text of 65536, and the Hub adds to the text.
const maxTitle, maxText = 256, 50_000

// tooLarge is asked once for each delivery: the coder, or the owner, can have a reason.
const tooLarge = "The change is very large"

var (
	title = regexp.MustCompile(`^(feat|fix|docs|style|refactor|perf|test|build|ci|chore|revert)(\([^()\r\n]+\))?!?: \S[^\r\n]*$`)
	// closing is how a text closes an issue at the merge.
	closing = regexp.MustCompile(`(?i)\b(?:close[sd]?|fix(?:e[sd])?|resolve[sd]?):?\s+(?:https://github\.com/([\w.-]+/[\w.-]+)/issues/|([\w.-]+/[\w.-]+)?#)([0-9]+)\b`)
)

// Change looks at a change. asked has the titles of what the checks of this delivery found
// before.
func Change(d store.Delivery, diff delivery.Diff, asked []string) delivery.Checked {
	out := risk(d.Base, diff)
	find := func(title, format string, args ...any) {
		out.Findings = append(out.Findings, runner.Finding{Title: title, Detail: fmt.Sprintf(format, args...)})
	}

	added := 0
	for _, f := range diff.Files {
		added += f.Additions
	}
	if len(diff.Files) == 0 {
		find("The commits change nothing", "The branch has no difference to %s.", d.Base)
	}
	if added > maxAdded && !slices.Contains(asked, tooLarge) {
		files := slices.SortedFunc(slices.Values(diff.Files), func(a, b delivery.File) int { return b.Additions - a.Additions })
		var most []string
		for _, f := range files[:min(5, len(files))] {
			most = append(most, fmt.Sprintf("%s (%d)", f.Path, f.Additions))
		}
		find(tooLarge, "It adds %d lines in %d files, most of them in: %s. Take out what does not belong to the issue, such as build output or copies of other projects. "+
			"If all of it belongs there, say why in the text of the pull request. If the issue needs more than one pull request, return blocked and say how to split it.",
			added, len(diff.Files), strings.Join(most, ", "))
	}

	if !title.MatchString(d.PullTitle) {
		find("The title is no Conventional Commit", "It is %q. It must look like `fix(api): keep the order of the results`, with one of feat, fix, docs, style, refactor, perf, test, build, ci, chore and revert. "+
			"This needs no new commit: return the new title.", d.PullTitle)
	}
	if title, text := utf8.RuneCountInString(d.PullTitle), utf8.RuneCountInString(d.PullBody); title > maxTitle || text > maxText {
		find("The title or the text is too long", "They have %d and %d characters, and can have %d and %d. This needs no new commit: return shorter ones.", title, text, maxTitle, maxText)
	}
	for _, m := range closing.FindAllStringSubmatch(d.PullTitle+"\n"+d.PullBody, -1) {
		repo, number := m[1]+m[2], m[3]
		if n, _ := strconv.Atoi(number); n == d.Approval.Issue && (repo == "" || strings.EqualFold(repo, d.Approval.Repo)) {
			continue
		}
		find("The text closes another issue", "%q closes it at the merge, and only issue %d was approved. Name the other one without such a word. This needs no new commit: return the new text.", m[0], d.Approval.Issue)
	}
	return out
}

// risk finds the level: the strictest one of all changed paths, both names of a renamed
// file among them.
func risk(base string, diff delivery.Diff) (out delivery.Checked) {
	list := noList
	if diff.RiskPaths != nil {
		var err error
		if list, err = parseList(diff.RiskPaths); err != nil {
			// Nobody knows how strict it is, and somebody has to be able to repair the list.
			out.Level = "L1"
			out.Strict = runner.Findings{{Title: delivery.RiskPathsFile, Detail: fmt.Sprintf("the list on %s cannot be used: %s", base, err)}}
			return out
		}
	}
	out.Level = list.byDefault
	for i, f := range diff.Files {
		level, why := list.level(f.Path)
		if i == 0 || level < out.Level {
			out.Level = level
		}
		if level < "L3" {
			out.Strict = append(out.Strict, runner.Finding{Title: f.Path, Detail: level + ", " + why})
		}
	}
	return out
}
