package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/bketelsen/constellation/internal/cleantext"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/pkg/schema/api"
)

// proposals prints each change of a project that waits for the owner, with all that it changes, and
// the commands that decide on it in the same database.
func proposals(ctx context.Context, db *store.Store, path string, out io.Writer) error {
	waiting, err := db.WaitingProposals(ctx)
	if err != nil {
		return err
	}
	return show(ctx, db, path, waiting, out)
}

func show(ctx context.Context, db *store.Store, path string, waiting []api.ProjectProposal, out io.Writer) error {
	file := "'" + strings.ReplaceAll(path, "'", `'\''`) + "'" // for a shell
	var text strings.Builder
	for _, p := range waiting {
		page, err := db.Proposal(ctx, string(p.ID))
		if errors.Is(err, store.ErrNoProposal) || err == nil && page.State != api.ProjectProposalPageStateOpen {
			continue // replaced or decided since the list was read
		}
		if err != nil {
			return err
		}
		project := fmt.Sprintf("%s, version %d", p.Project, p.BaseVersion)
		if p.BaseVersion == 0 {
			project = string(p.Project) + ", a new project"
		}
		reason := p.Reason
		if reason == "" {
			reason = "no reason given"
		}
		text.WriteString(row("project", project) + row("asked for by", p.Author) + row("at", date(p.CreatedAt)))
		text.WriteString(fold(fmt.Sprintf("%-21s ", "their reason"), fmt.Sprintf("%-19s » ", ""), cleantext.Line(reason, 5000), textWidth-20))
		for _, w := range p.Weakens {
			text.WriteString(fold(fmt.Sprintf("%-21s ", "weakens"), fmt.Sprintf("%-19s » ", ""), w.Field+": "+w.Why, textWidth-20))
		}
		fmt.Fprintf(&text, "\n%s\nTo approve exactly this:  hubd project approve -db %s %s\nTo reject it:            hubd project reject -db %[2]s %[3]s\n\n", columns(page.Diff), file, p.ID)
	}
	if text.Len() == 0 {
		text.WriteString("no change of a project waits for an approval\n")
	}
	_, err := io.WriteString(out, text.String())
	return err
}

// decide approves or rejects a change of a project. Its id stands for what proposals has printed.
// textWidth is how much of a line is shown before it goes on in the next one. With the sign it has
// to fit the usual 80 columns: where the terminal breaks a line, the text of a client would begin
// at the left, where the signs are.
const textWidth = 72

// columns shows a difference with the signs in a column of their own. What goes on in the next line
// has the same sign once more, and » in place of |. A difference is ASCII, so it never has a ».
func columns(diff string) string {
	var out strings.Builder
	for i, line := range strings.Split(strings.TrimSuffix(diff, "\n"), "\n") {
		if i < 2 || strings.HasPrefix(line, "@@") { // the Hub's own
			out.WriteString(line + "\n")
			continue
		}
		out.WriteString(fold(line[:1]+" | ", line[:1]+" » ", blanks.ReplaceAllStringFunc(line[1:], counted), textWidth))
	}
	return out.String()
}

// blanks is what could push the rest of a line out of sight.
var blanks = regexp.MustCompile(`\t+| {17,}`)

func counted(run string) string {
	what := "space"
	if run[0] == '\t' {
		what = "tab"
	}
	if len(run) > 1 {
		what += "s"
	}
	return fmt.Sprintf("«%d %s»", len(run), what)
}

// fold breaks a text into lines of at most width columns. Each begins with first or next.
func fold(first, next, text string, width int) string {
	var out strings.Builder
	out.WriteString(first)
	used := 0
	for _, r := range text {
		wide := 1
		if r >= 0x1100 { // from here on a character can have two columns
			wide = 2
		}
		if used+wide > width {
			out.WriteString("\n" + next)
			used = 0
		}
		out.WriteRune(r)
		used += wide
	}
	return out.String() + "\n"
}

func decide(ctx context.Context, db *store.Store, id string, approve bool, out io.Writer) error {
	if err := db.DecideProposal(ctx, id, approve, store.Machine, ""); err != nil {
		return err
	}
	page, err := db.Proposal(ctx, id)
	if err != nil {
		return err
	}
	text := "rejected; " + string(page.Proposal.Project) + " stays as it is"
	if page.Version != nil {
		text = fmt.Sprintf("approved; %s is now version %d", page.Proposal.Project, *page.Version)
	}
	_, err = fmt.Fprintln(out, text)
	return err
}
