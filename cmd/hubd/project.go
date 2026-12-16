package main

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/bketelsen/constellation/internal/cleantext"
	"github.com/bketelsen/constellation/internal/hub/store"
)

// proposals prints each change of a project that waits for the owner, with all that it changes.
func proposals(ctx context.Context, db *store.Store, out io.Writer) error {
	waiting, err := db.WaitingProposals(ctx)
	if err != nil {
		return err
	}
	if len(waiting) == 0 {
		_, err := fmt.Fprintln(out, "no change of a project waits for an approval")
		return err
	}
	var text strings.Builder
	for _, p := range waiting {
		page, err := db.Proposal(ctx, string(p.ID))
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
		fmt.Fprintf(&text, "\n%s\nTo approve exactly this:  hubd project approve %s\nTo reject it:            hubd project reject %[2]s\n\n", cleantext.Clean(page.Diff), p.ID)
	}
	_, err = io.WriteString(out, text.String())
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
