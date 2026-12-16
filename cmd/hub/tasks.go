package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/bketelsen/constellation/internal/client"
	"github.com/bketelsen/constellation/pkg/schema/api"
)

// now is the time that the age of a task counts to; a test replaces it.
var now = time.Now

// task is one of the commands for the tasks that are not new.
func task(ctx context.Context, c *client.Client, command, id string, out io.Writer) error {
	if command == "list" {
		list, err := c.Tasks(ctx)
		if err != nil {
			return err
		}
		return printTasks(out, list, now())
	}
	t, err := c.CancelTask(ctx, id)
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("the Hub did not answer in time, so see with hub task list whether it was done")
	}
	if err != nil {
		return err
	}
	return write(out, fmt.Sprintf("%s: %s\n", t.ID, taskState(t)))
}

// taskState says the state of a task, and that a runner is stopping one that is not over.
func taskState(t api.TaskSummary) string {
	text := string(t.State)
	if t.Cancelling {
		text += ", cancelling"
	}
	return text
}

func printTasks(out io.Writer, list []api.TaskSummary, at time.Time) error {
	if len(list) == 0 {
		return write(out, "no tasks that have not ended\n")
	}
	var text strings.Builder
	for _, t := range list {
		fmt.Fprintf(&text, "%s  %s  %s  %s\n", t.ID, taskState(t), line(string(t.Project)), age(at.Sub(t.CreatedAt)))
		if t.Reason != nil {
			fmt.Fprintf(&text, "  %s\n", line(*t.Reason))
		}
	}
	return write(out, text.String())
}

// age says how long ago something was.
func age(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%d min ago", int(d/time.Minute))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d h ago", int(d/time.Hour))
	}
	return fmt.Sprintf("%d days ago", int(d/(24*time.Hour)))
}
