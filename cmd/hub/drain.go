package main

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/bketelsen/constellation/internal/client"
	"github.com/bketelsen/constellation/pkg/schema/api"
)

// maxDrain is the longest drain, as the Hub allows it.
const maxDrain = 24 * time.Hour

// drain is one of the commands for the drain: start, end and show. given says that -for was used.
func drain(ctx context.Context, c *client.Client, command, reason string, length time.Duration, given bool, out io.Writer) error {
	var d api.Drain
	var err error
	switch command {
	case "start":
		if reason == "" {
			return wrong("the reason must not be empty")
		}
		if given && (length < time.Millisecond || length > maxDrain) {
			return wrong("-for must be from 1ms to 24h")
		}
		d, err = c.StartDrain(ctx, reason, length)
	case "end":
		d, err = c.EndDrain(ctx)
	default: // show
		d, err = c.Drain(ctx)
	}
	if err != nil {
		return err
	}
	return write(out, drainText(d))
}

// drainText says whether a drain is on and how many tasks still run.
func drainText(d api.Drain) string {
	running := fmt.Sprintf("%d tasks run", d.Running)
	if d.Running == 1 {
		running = "1 task runs"
	}
	if !d.On || d.Since == nil || d.Until == nil || d.Reason == nil {
		return "no drain; " + running + "\n"
	}
	const layout = "2006-01-02 15:04:05 UTC"
	return fmt.Sprintf("draining since %s until %s: %s\n%s\n", d.Since.UTC().Format(layout), d.Until.UTC().Format(layout), line(*d.Reason), running)
}
