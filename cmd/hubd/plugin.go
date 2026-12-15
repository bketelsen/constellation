package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/bketelsen/constellation/internal/cleantext"
	"github.com/bketelsen/constellation/internal/hub/store"
	"github.com/bketelsen/constellation/internal/pluginhost"
)

// approve shows what the plugin in a directory wants. It stores the approval
// when digest names this very manifest, so what the user saw is what counts.
func approve(ctx context.Context, db *store.Store, dir, digest string, out io.Writer) error {
	p, err := pluginhost.Read(dir)
	if err != nil {
		return err
	}
	if digest != "" {
		if digest != p.Digest() {
			return fmt.Errorf("this is not the manifest %s; look at it again without -manifest", cleantext.Line(digest, 100))
		}
		if err := db.ApprovePlugin(ctx, store.Plugin{ID: string(p.Manifest.ID), Dir: p.Dir, Manifest: p.Raw}); err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "approved %s %s; it starts with the next hubd serve\n", p.Manifest.ID, p.Manifest.Version)
		return err
	}
	text := describe(p)
	if before, err := db.Plugin(ctx, string(p.Manifest.ID)); err == nil {
		text += row("replaces", "the approval of "+date(before.ApprovedAt)+" for "+before.Dir)
	} else if !errors.Is(err, store.ErrNoPlugin) {
		return err
	}
	_, err = fmt.Fprintf(out, `%s
A plugin runs as the Hub's user and is not sandboxed. The permissions limit what
it can ask the Hub for, not what it can do on this machine. Approve only a plugin
that you trust. The approval is for the manifest, not for the program's content.

Nothing is approved yet. To approve it, run the command again with
  -manifest %s
before the directory.
`, text, p.Digest())
	return err
}

func describe(p pluginhost.Package) string {
	m := p.Manifest
	var hub []string
	if m.Permissions != nil {
		hub = words(m.Permissions.Hub)
	}
	return row("plugin", string(m.ID)+" "+m.Version) + row("directory", p.Dir) + row("runs", m.Command) +
		row("provides", words(m.Provides)...) + row("gets the events", words(m.Subscribes)...) + row("may call the Hub for", hub...)
}

func row(name string, values ...string) string {
	if len(values) == 0 {
		values = []string{"nothing"}
	}
	return fmt.Sprintf("%-21s %s\n", name, cleantext.Line(strings.Join(values, ", "), 5000))
}

func words[T ~string](values []T) (out []string) {
	for _, v := range values {
		out = append(out, string(v))
	}
	return out
}

func date(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// plugins lists the approvals.
func plugins(ctx context.Context, db *store.Store, out io.Writer) error {
	approved, err := db.Plugins(ctx)
	if err != nil {
		return err
	}
	for _, p := range approved {
		if _, err := fmt.Fprintf(out, "%s\t%s\t%s\n", p.ID, date(p.ApprovedAt), cleantext.Line(p.Dir, 5000)); err != nil {
			return err
		}
	}
	return nil
}
