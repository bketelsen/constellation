package delivery_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bketelsen/constellation/internal/hub/delivery"
)

// pile plays the open pull requests at GitHub. A read waits for an answer.
type pile struct {
	asked   chan string
	answers chan error
	reads   atomic.Int64
}

func (p *pile) OpenPulls(_ context.Context, repo string) ([]delivery.OpenPull, bool, error) {
	p.asked <- repo
	if err := <-p.answers; err != nil {
		return nil, false, err
	}
	return []delivery.OpenPull{{Number: int(p.reads.Add(1))}}, false, nil
}

func (p *pile) read(t *testing.T, err error) {
	t.Helper()
	select {
	case repo := <-p.asked:
		if repo != "acme/web" {
			t.Errorf("asked for %s", repo)
		}
	case <-time.After(patience):
		t.Fatal("nobody asks GitHub")
	}
	p.answers <- err
}

const patience = 10 * time.Second // only for a test that fails

func (w *world) watch(t *testing.T) (*pile, *delivery.PullWatch) {
	gh := &pile{asked: make(chan string), answers: make(chan error)}
	watch := delivery.NewPullWatch(w.db, gh, w.clock, slog.New(slog.DiscardHandler))
	run, stop := context.WithCancel(ctx)
	ended := make(chan struct{})
	go func() { defer close(ended); watch.Run(run) }()
	t.Cleanup(func() { stop(); <-ended })
	return gh, watch
}

// The page gets what was read last, and its question leads to a new read, at most one in a minute.
func TestThePullRequestsOfAllProjects(t *testing.T) {
	w := newWorld(t)
	w.project("same", "git@github.com:Acme/Web.git")
	w.project("local", "file:///srv/repo")
	began := w.clock.Now()
	gh, watch := w.watch(t)
	if all := watch.Latest(); all != nil {
		t.Errorf("before the first read: %+v", all)
	}
	shown := func(want string) {
		t.Helper()
		var got string
		for deadline := time.Now().Add(patience); got != want; {
			if time.Now().After(deadline) {
				t.Fatalf("the page gets %q, want %q", got, want)
			}
			if all := watch.Latest(); len(all) == 1 {
				got = fmt.Sprintf("%s %d", all[0].At.Sub(began), all[0].Pulls[0].Number)
				if all[0].Err != nil {
					got += " " + all[0].Err.Error()
				}
			}
		}
	}
	gh.read(t, nil)
	shown("0s 1")
	w.clock.Advance(time.Minute)
	gh.read(t, errors.New("down"))
	shown("0s 1 down") // the old ones stay, with their time
	w.clock.Advance(time.Minute)
	gh.read(t, nil)
	shown("2m0s 2")
	w.clock.Advance(59 * time.Second)
	w.clock.Advance(time.Second)
	gh.read(t, nil)
	shown("3m0s 3")
}

// A project that cannot be read keeps no other one from being read, and its list stays.
func TestPullRequestsBesideAnUnreadableProject(t *testing.T) {
	w := newWorld(t)
	w.project("api", "https://github.com/acme/api.git")
	gh, watch := w.watch(t)
	read := func() (repos []string) {
		t.Helper()
		select {
		case repo := <-gh.asked:
			gh.answers <- nil
			return []string{repo}
		case <-time.After(patience):
			t.Fatal("nobody asks GitHub")
		}
		return nil
	}
	if got := append(read(), read()...); !slices.Contains(got, "acme/api") || !slices.Contains(got, "acme/web") {
		t.Fatalf("asked for %q", got)
	}
	for deadline := time.Now().Add(patience); len(watch.Latest()) != 2; {
		if time.Now().After(deadline) {
			t.Fatal("no list")
		}
	}
	w.broken("api", fromNewerHub)
	w.clock.Advance(time.Minute)
	if got := read(); got[0] != "acme/web" {
		t.Fatalf("asked for %q", got)
	}
	for deadline := time.Now().Add(patience); ; {
		all := watch.Latest()
		i := slices.IndexFunc(all, func(r delivery.RepoPulls) bool { return r.Repo == "acme/api" })
		if len(all) == 2 && all[i].Err != nil && len(all[i].Pulls) == 1 && all[1-i].Err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%+v", all)
		}
	}
}

// crowd answers for each repository but a slow one.
type crowd struct{ slow string }

func (c crowd) OpenPulls(ctx context.Context, repo string) ([]delivery.OpenPull, bool, error) {
	if repo == c.slow {
		<-ctx.Done()
		return nil, false, ctx.Err()
	}
	return []delivery.OpenPull{{Number: 1}}, false, nil
}

// The page shows what GitHub has answered, and why the rest is not there, from the first answer on.
func TestPullRequestsBesideASlowRepository(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.project("old", "https://github.com/acme/old.git")
		w.project("slow", "https://github.com/acme/slow.git")
		w.broken("old", noSpec)
		watch := delivery.NewPullWatch(w.db, crowd{"acme/slow"}, w.clock, slog.New(slog.DiscardHandler))
		run, stop := context.WithCancel(ctx)
		defer stop()
		go watch.Run(run)
		for _, reason := range []string{"GitHub has not answered yet", context.DeadlineExceeded.Error()} {
			synctest.Wait()
			all := watch.Latest()
			if len(all) != 3 || all[0].Repo != "acme/slow" || !all[0].At.IsZero() || all[0].Err == nil || all[0].Err.Error() != reason ||
				all[1].Repo != "acme/web" || len(all[1].Pulls) != 1 || all[1].Err != nil || all[2].Project != "old" || all[2].Repo != "" || all[2].Err == nil {
				t.Errorf("%+v", all)
			}
			time.Sleep(time.Minute) // by the clock of synctest
		}
	})
}

// The last repository at GitHub goes away while another project cannot be read.
func TestPullRequestsOfAProjectThatLeavesGitHub(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.project("local", "file:///srv/repo")
		w.broken("local", fromNewerHub)
		watch := delivery.NewPullWatch(w.db, crowd{}, w.clock, slog.New(slog.DiscardHandler))
		run, stop := context.WithCancel(ctx)
		defer stop()
		go watch.Run(run)
		synctest.Wait()
		if all := watch.Latest(); len(all) != 1 || all[0].Repo != "acme/web" {
			t.Fatalf("%+v", all)
		}
		w.project("web", "file:///srv/web")
		synctest.Wait()
		w.clock.Advance(time.Minute)
		synctest.Wait()
		if all := watch.Latest(); all == nil || len(all) != 0 {
			t.Errorf("%+v", all)
		}
	})
}

// When nobody asks, the list is still read now and then, so that a page that opens has no old one.
func TestPullRequestsThatNobodyAsksFor(t *testing.T) {
	w := newWorld(t)
	gh, _ := w.watch(t)
	gh.read(t, nil)
	w.clock.Advance(10 * time.Minute)
	gh.read(t, nil)
}
