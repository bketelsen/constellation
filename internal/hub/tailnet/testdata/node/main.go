// Command node is on a tailnet until its standard input ends, as the Hub's node or, with plain,
// as one that nobody has told to keep its logs. A test looks at what it connects to.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"time"

	"tailscale.com/net/netns"
	"tailscale.com/tsnet"

	"github.com/bketelsen/constellation/internal/hub/tailnet"
)

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	netns.SetEnabled(false)
	if err := join(ctx, os.Args[1], os.Args[2] == "plain"); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1) //nolint:gocritic // the context ends with the process
	}
}

func join(ctx context.Context, dir string, plain bool) error {
	up := func() error {
		fmt.Println("up")
		_, err := io.Copy(io.Discard, os.Stdin)
		return err
	}
	if plain {
		srv := &tsnet.Server{Hostname: "plain", Dir: dir}
		_, err := srv.Up(ctx)
		if err == nil {
			err = up()
		}
		return errors.Join(err, srv.Close())
	}
	n, err := tailnet.Start(tailnet.Config{Name: "constellation", Dir: dir, Logger: slog.New(slog.NewTextHandler(os.Stderr, nil))})
	if err != nil {
		return err
	}
	srv := &http.Server{ReadHeaderTimeout: time.Second}
	err = srv.Close() // so Serve returns as soon as the node is up
	if err == nil {
		err = n.Serve(ctx, srv)
	}
	if err == nil {
		err = up()
	}
	return errors.Join(err, n.Close())
}
