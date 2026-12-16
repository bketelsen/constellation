package main

import (
	"context"
	"errors"
	"fmt"
	"io"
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
		text.WriteString(row("project", project) + row("asked for by", p.Author) + row("at", date(p.CreatedAt)) + row("reason", reason))
		for _, w := range p.Weakens {
			fmt.Fprintf(&text, "%-21s %s\n", "weakens", strings.ReplaceAll(cleantext.Clean(w.Field+": "+w.Why), "\n", " ")) // not cut
		}
		fmt.Fprintf(&text, "\n%s\nTo approve exactly this:  hubd project approve -db %s %s\nTo reject it:            hubd project reject -db %[2]s %[3]s\n\n", cleantext.Clean(page.Diff), file, p.ID)
	}
	if text.Len() == 0 {
		text.WriteString("no change of a project waits for an approval\n")
	}
	_, err := io.WriteString(out, text.String())
	return err
}

// decide approves or rejects a change of a project. Its id stands for what proposals has printed.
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
