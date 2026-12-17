package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/bketelsen/constellation/internal/cleantext"
	"github.com/bketelsen/constellation/internal/client"
	"github.com/bketelsen/constellation/pkg/schema/api"
	"github.com/bketelsen/constellation/pkg/schema/events"
	"github.com/bketelsen/constellation/pkg/schema/runner"
)

// delivery is one of the commands for deliveries. name is the user's word for one.
func delivery(ctx context.Context, c *client.Client, command, name, note string, out io.Writer) error {
	if tokens.MatchString(note) {
		return errors.New("the note has a token of the Hub in it, and it would go to an agent")
	}
	if command == "reopen" && strings.TrimSpace(note) == "" {
		return wrong("a delivery is taken up again with a note: use -note NOTE, or -note - to read it from the standard input")
	}
	if command == "list" {
		list, err := c.Deliveries(ctx)
		if err != nil {
			return err
		}
		return printDeliveries(out, list)
	}
	id, err := findDelivery(ctx, c, name)
	if err != nil {
		return err
	}
	var d api.DeliverySummary
	switch command {
	case "show":
		whole, err := c.Delivery(ctx, id)
		if err != nil {
			return err
		}
		return printDelivery(out, whole)
	case "retry":
		d, err = c.RetryDelivery(ctx, id, note)
	case "reopen":
		d, err = c.ReopenDelivery(ctx, id, strings.TrimSpace(note))
	default: // cancel
		d, err = c.CancelDelivery(ctx, id)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("the Hub did not answer in time, so see with hub delivery show %s whether it was done", id)
	}
	if err != nil {
		return err
	}
	return write(out, fmt.Sprintf("%s: %s\n", issue(d), next(d)))
}

// write prints a text without a token, which a text of an issue or an agent can have.
func write(out io.Writer, text string) error {
	_, err := io.WriteString(out, redact(text))
	return err
}

var (
	deliveryID    = regexp.MustCompile(`^[0-7][0-9A-HJKMNP-TV-Z]{25}$`)
	deliveryIssue = regexp.MustCompile(`^([^#\s]+)#([1-9][0-9]{0,15})$`)
)

// findDelivery returns the id for an id, PROJECT#ISSUE or OWNER/REPO#ISSUE. An issue stands
// for its open delivery, or else for the last one that has ended.
func findDelivery(ctx context.Context, c *client.Client, name string) (string, error) {
	if id := strings.ToUpper(name); deliveryID.MatchString(id) {
		return id, nil
	}
	parts := deliveryIssue.FindStringSubmatch(name)
	if parts == nil {
		return "", wrong("DELIVERY is an id, PROJECT#ISSUE or OWNER/REPO#ISSUE")
	}
	number, err := strconv.Atoi(parts[2])
	if err != nil {
		return "", wrong(err.Error())
	}
	list, err := c.Deliveries(ctx)
	if err != nil {
		return "", err
	}
	for _, d := range list { // open ones first, then the newest end first
		if d.Issue == number && (string(d.Project) == parts[1] || strings.EqualFold(d.Repo, parts[1])) {
			return string(d.ID), nil
		}
	}
	return "", fmt.Errorf("no delivery for %s is open or among the last ones that ended; an older one needs its id", name)
}

// line makes a text from the Hub one line that is safe to print.
func line(text string) string { return cleantext.Line(text, 2000) }

func issue(d api.DeliverySummary) string { return line(fmt.Sprintf("%s#%d", d.Repo, d.Issue)) }

// next says where a delivery is and what comes next.
func next(d api.DeliverySummary) string {
	text := string(d.Status.State)
	if d.Status.Reason != nil {
		mark := ", next: "
		if d.Status.State == events.DeliveryStateStateNeedsOwner {
			mark = ": "
		}
		text += mark + line(*d.Status.Reason)
	}
	return text
}

func taskLine(t api.DeliveryTask) string {
	text := fmt.Sprintf("%s %s", t.ID, t.State)
	if t.Model != "" {
		text += " with " + line(t.Model)
	}
	if t.Reason != nil {
		text += ": " + line(*t.Reason)
	}
	return text
}

// runLine is the line of one task of a delivery: step, round, state, model, time and tokens.
func runLine(t api.DeliveryTaskRun) string {
	took := "not started"
	switch {
	case t.StartedAt != nil && t.EndedAt != nil:
		took = t.EndedAt.Sub(*t.StartedAt).Round(time.Second).String()
	case t.StartedAt != nil:
		took = "since " + stamp(*t.StartedAt)
	}
	model := t.Model
	if model == "" {
		model = "no model"
	}
	tokens := fmt.Sprintf("%d tokens", t.Tokens.Total)
	if !t.TokensComplete {
		tokens = "at least " + tokens
	}
	return fmt.Sprintf("  %s  round %d  %s  %s  %s  %s", t.Step, t.Round, t.State, line(model), took, tokens)
}

func stamp(at time.Time) string { return at.UTC().Format("2006-01-02 15:04 UTC") }

func printDeliveries(out io.Writer, list []api.DeliverySummary) error {
	if len(list) == 0 {
		return write(out, "no deliveries\n")
	}
	var text strings.Builder
	for _, d := range list {
		fmt.Fprintf(&text, "%s  %s\n  %s\n", issue(d), line(d.Title), next(d))
		if d.Task != nil {
			fmt.Fprintf(&text, "  task %s\n", taskLine(*d.Task))
		}
		fmt.Fprintf(&text, "  %s, changed %s%s\n", d.ID, stamp(d.UpdatedAt), pull(d))
	}
	return write(out, text.String())
}

func pull(d api.DeliverySummary) string {
	if d.Status.Pull == nil {
		return ""
	}
	return line(fmt.Sprintf(", https://github.com/%s/pull/%d", d.Repo, *d.Status.Pull))
}

// printDelivery prints all about a delivery. Each line of a text that somebody else wrote has
// a mark at its start, so it cannot look like one of the Hub.
func printDelivery(out io.Writer, d api.Delivery) error {
	var text strings.Builder
	field := func(name, value string) { fmt.Fprintf(&text, "%-10s%s\n", name+":", value) }
	s := d.Summary
	field("issue", issue(s)+"  "+line(s.Title))
	field("id", string(s.ID))
	field("state", next(s))
	if s.Task != nil {
		field("task", taskLine(*s.Task))
	}
	if s.Status.Until != nil {
		field("limit", stamp(*s.Status.Until))
	}
	field("changed", stamp(s.UpdatedAt))
	field("approved", stamp(s.CreatedAt)+" by "+line(d.ApprovedBy))
	field("round", strconv.Itoa(s.Status.Round))
	if s.Status.Level != nil {
		field("level", string(*s.Status.Level))
	}
	field("branch", line(d.Branch)+" for "+line(d.Base))
	if s.Status.Head != nil {
		field("commit", *s.Status.Head)
	}
	if p := pull(s); p != "" {
		field("pull", strings.TrimPrefix(p, ", "))
	}
	quote := func(title string, body *string) {
		if body != nil && strings.TrimSpace(*body) != "" {
			fmt.Fprintf(&text, "\n%s:\n%s", title, quoted("| ", *body))
		}
	}
	quote("Issue", &d.Body)
	quote("Plan", d.Plan)
	quote("Title of the pull request", d.PullTitle)
	quote("Text of the pull request", d.PullBody)
	if len(d.Findings) > 0 {
		fmt.Fprintf(&text, "\nOpen findings:\n%s", findings(d.Findings))
	}
	if len(d.Notes) > 0 {
		fmt.Fprintf(&text, "\nNotes:\n%s", findings(d.Notes))
	}
	if len(d.Merges) > 0 {
		text.WriteString("\nMerging by rule:\n")
	}
	for _, m := range d.Merges {
		said := "not merged by the Hub"
		if s := d.Summary.Status; s.State == events.DeliveryStateStateVerifying && s.Head != nil && *s.Head == string(m.Head) {
			said = "the Hub is about to merge it"
		}
		if m.AskedAt != nil {
			said = "the Hub asked GitHub to merge it, " + stamp(*m.AskedAt)
		}
		if m.Refused != nil {
			if m.AskedAt == nil {
				said = "not merged by the Hub"
			}
			said += ". It is the owner's: " + line(*m.Refused)
		}
		fmt.Fprintf(&text, "- %.12s: %s\n  the rule: up to %s, turned on %s in the browser %s\n", m.Head, said, m.Rule.UpTo, stamp(m.Rule.At), line(m.Rule.Browser))
	}
	if len(d.Tasks) > 0 {
		text.WriteString("\nTasks:\n")
		for _, t := range d.Tasks {
			text.WriteString(runLine(t) + "\n")
		}
	}
	if len(d.Results) > 0 {
		text.WriteString("\nEvidence:\n")
	}
	for _, r := range d.Results {
		verdict := "changes"
		if r.Passed {
			verdict = "pass"
		}
		fmt.Fprintf(&text, "%s  %s: %s", stamp(r.At), r.Kind, verdict)
		if r.Head != nil {
			fmt.Fprintf(&text, " at %.12s", *r.Head)
		}
		if r.Model != nil {
			text.WriteString(" by " + line(*r.Model))
		}
		if r.TaskID != nil {
			fmt.Fprintf(&text, ", task %s", *r.TaskID)
		}
		text.WriteString("\n" + findings(r.Findings))
	}
	return write(out, text.String())
}

func findings(list []runner.Finding) string {
	var text strings.Builder
	for _, f := range list {
		place := ""
		if f.Path != nil {
			place = " (" + *f.Path
			if f.Line != nil {
				place += ":" + strconv.Itoa(*f.Line)
			}
			place += ")"
		}
		text.WriteString("- " + line(f.Title+place) + "\n")
		if strings.TrimSpace(f.Detail) != "" {
			text.WriteString(quoted("  | ", f.Detail))
		}
	}
	return text.String()
}

func quoted(mark, body string) string {
	var text strings.Builder
	for part := range strings.Lines(strings.Trim(cleantext.Clean(body), "\n")) {
		text.WriteString(mark + strings.TrimRight(part, "\n") + "\n")
	}
	return text.String()
}
