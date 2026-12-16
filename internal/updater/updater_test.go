package updater

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bketelsen/constellation/internal/clock"
)

const (
	oldVersion = "v1.0.0"
	newVersion = "v1.1.0"
)

var start = time.Date(2026, 12, 16, 4, 0, 0, 0, time.UTC)

// world is a machine with systemd, a Hub, GitHub and a clock, all of them made up. Only the
// files are real, below a folder of the test. Each thing that the updater does is a step, and
// the updater can be killed before each.
type world struct {
	t    *testing.T
	role Role
	disk *Disk

	now  time.Time
	step int
	// The steps before which the updater is killed, or gets a signal to stop.
	killAt, stopAt int
	stop           context.CancelFunc
	log            []string

	active    bool
	startedAt time.Time
	// goesDown says that the signal to stop comes because the machine goes down. From then on
	// no service starts.
	goesDown, cannotStart bool
	// busyUntil is when the running tasks end.
	busyUntil time.Time
	// events are what the Hub has accepted, which it must never lose.
	events []string
	// For the runner, the Hub is on another machine and keeps its drain there.
	drainReason string
	drainUntil  time.Time

	release Release
	broken  string // what is wrong with the release's program
	newRule bool   // the release changes the firewall
	refuse  error
}

func newWorld(t *testing.T, role Role) *world {
	w := &world{t: t, role: role, now: start, release: Release{newVersion, start.Add(-48 * time.Hour)}}
	w.disk = &Disk{Root: t.TempDir(), before: w.does, noSync: true}
	for _, f := range w.list() {
		w.put(f.Target, oldVersion+" "+f.Source)
	}
	w.put(versionFile, oldVersion+"\n")
	if role == HubRole {
		w.put(database, "schema 0\n")
	}
	if err := os.MkdirAll(w.disk.path(Dir), 0o700); err != nil {
		t.Fatal(err)
	}
	w.boot()
	return w
}

// list is the real list of the files that a release has.
func (w *world) list() []File {
	raw, err := os.ReadFile("../../deploy/" + string(w.role) + "/files")
	if err != nil {
		w.t.Fatal(err)
	}
	files, err := parseFiles(raw)
	if err != nil {
		w.t.Fatal(err)
	}
	return files
}

func (w *world) put(name, content string) {
	w.t.Helper()
	path := w.disk.path(name)
	if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte(content), 0o600)); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) get(name string) string {
	raw, err := os.ReadFile(w.disk.path(name))
	if err != nil && !os.IsNotExist(err) {
		w.t.Fatal(err)
	}
	return string(raw)
}

type killed struct{}

func (w *world) does(what string) {
	w.step++
	w.log = append(w.log, fmt.Sprintf("%d %s", w.step, what))
	if w.step == w.killAt {
		panic(killed{})
	}
	if w.step == w.stopAt {
		w.stop()
		w.cannotStart = w.goesDown
	}
}

func (w *world) updater() *Updater {
	return &Updater{Role: w.role, Name: "here", Disk: w.disk, Services: (*services)(w), Hub: (*hubFake)(w), Releases: (*releases)(w),
		Clock: (*jumps)(w), Log: slog.New(slog.DiscardHandler), Wait: 3 * time.Hour}
}

// run starts the updater, which is killed at the step killAt of this run when that is not 0.
func (w *world) run(killAt int) (err error, dead bool) { //nolint:revive // the error is the usual result
	w.step, w.killAt = 0, killAt
	w.log = append(w.log, "--- start of the updater")
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	w.stop = stop
	defer func() {
		w.killAt, w.stopAt = 0, 0
		if r := recover(); r != nil {
			if _, dead = r.(killed); !dead {
				panic(r)
			}
		}
	}()
	return w.updater().Run(ctx), false
}

// boot starts the service as systemd does when the machine starts.
func (w *world) boot() {
	program := w.get(w.list()[0].Target)
	version, _, _ := strings.Cut(program, " ")
	if w.cannotStart {
		w.active = false
		return
	}
	w.active, w.startedAt = !strings.HasSuffix(program, ends), w.now
	if w.role == HubRole {
		// The database has a line for each event, and the number of its schema. The changes
		// beside it say which state of it they belong to.
		base, changes := w.get(database), w.get(database+"-wal")
		if changes != "" {
			of, rest, _ := strings.Cut(changes, "\n")
			if want := fmt.Sprintf("after %d bytes", len(base)); of != want {
				w.t.Errorf("the database is broken: its changes are %q, and it is %q", of, want)
			}
			base += rest
		}
		var schema, mine int
		_, _ = fmt.Sscanf(base, "schema %d", &schema)
		if version != oldVersion {
			mine = 1
		}
		if schema > mine {
			w.active = false // "database version 1 is newer than this program's 0"
			return
		}
		base = strings.Replace(base, fmt.Sprintf("schema %d\n", schema), fmt.Sprintf("schema %d\n", mine), 1)
		w.put(database, base)
		event := "something of a version that does not work"
		if program == version+" hubd" {
			event = fmt.Sprintf("event %d", len(w.events))
			w.events = append(w.events, event)
		}
		w.put(database+"-wal", fmt.Sprintf("after %d bytes\n%s\n", len(base), event))
	}
}

// What can be wrong with a version, after it has changed the database.
const (
	ends  = "ends at once"
	falls = "falls over again and again"
)

// up says whether the service runs at this moment.
func (w *world) up() bool {
	if strings.HasSuffix(w.get(w.list()[0].Target), falls) && w.now.Sub(w.startedAt)%(time.Minute) > 20*time.Second {
		return false
	}
	return w.active
}

func (w *world) drains() bool { return w.now.Before(w.drainUntil) }

func (w *world) running() int {
	if w.now.Before(w.busyUntil) {
		return 2
	}
	return 0
}

type services world

func (s *services) Stop(_ context.Context, unit string) error {
	w := (*world)(s)
	w.does("stop " + unit)
	if w.active && w.running() > 0 {
		w.t.Error("the service stops while tasks run")
	}
	w.active = false
	return nil
}

func (s *services) Start(ctx context.Context, unit string) error {
	w := (*world)(s)
	w.does("start " + unit)
	if ctx.Err() != nil {
		w.t.Error("the start got the signal to stop")
	}
	if w.cannotStart {
		return errors.New("the machine goes down")
	}
	if !w.active {
		w.boot()
	}
	return nil
}

func (s *services) Active(context.Context, string) (bool, error) { return (*world)(s).up(), nil }

func (s *services) Reload(context.Context) error {
	(*world)(s).does("reload")
	return nil
}

type hubFake world

func (h *hubFake) up() error {
	if h.role == HubRole && !(*world)(h).up() {
		return errors.New("connection refused")
	}
	return nil
}

func (h *hubFake) Runners(context.Context) (int, error) {
	if h.role == RunnerRole && (*world)(h).up() {
		return 2, h.up()
	}
	return 1, h.up()
}

func (h *hubFake) Drain(context.Context) (Drain, error) {
	w := (*world)(h)
	d := Drain{On: w.drains(), Running: new(w.running())}
	if d.On {
		d.Reason = w.drainReason
	}
	return d, h.up()
}

func (h *hubFake) StartDrain(_ context.Context, reason string, length time.Duration) error {
	w := (*world)(h)
	w.does("start the drain")
	if err := h.up(); err != nil {
		return err
	}
	w.drainReason, w.drainUntil = reason, w.now.Add(length)
	return nil
}

func (h *hubFake) EndDrain(context.Context) error {
	w := (*world)(h)
	w.does("end the drain")
	if err := h.up(); err != nil {
		return err
	}
	w.drainUntil = time.Time{}
	return nil
}

type releases world

func (r *releases) Latest(context.Context) (Release, error) { return r.release, nil }

func (r *releases) Fetch(_ context.Context, release Release, dir string) error {
	w := (*world)(r)
	w.does("download")
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	if w.refuse != nil {
		return w.refuse
	}
	list, err := os.ReadFile("../../deploy/" + string(w.role) + "/files")
	if err != nil {
		return err
	}
	for i, f := range w.list() {
		content := release.Version + " " + f.Source
		if f.Hand && !w.newRule {
			content = oldVersion + " " + f.Source
		}
		if i == 0 && w.broken != "" {
			content += " " + w.broken
		}
		if f.Source == "VERSION" {
			content = release.Version + "\n"
		}
		w.put(filepath.Join(staging, f.Source), content)
		if i == 2 {
			w.does("download the rest")
		}
	}
	w.put(filepath.Join(staging, "deploy", string(w.role), "files"), string(list))
	return nil
}

// jumps is a clock that goes to the end of each wait at once.
type jumps world

func (j *jumps) Now() time.Time { return j.now }

func (j *jumps) At(t time.Time) <-chan time.Time {
	if t.After(j.now) {
		j.now = t
	}
	done := make(chan time.Time, 1)
	done <- j.now
	return done
}

var _ clock.Clock = (*jumps)(nil)

// works fails the test unless the machine runs this version, with nothing lost or left over.
func (w *world) works(version string) {
	w.t.Helper()
	if !w.active {
		w.t.Error("the service does not run")
	}
	if w.drains() {
		w.t.Errorf("the Hub still drains: %s", w.drainReason)
	}
	for _, f := range w.list() {
		want := version
		if f.Hand {
			want = oldVersion
		}
		if got := w.get(f.Target); !strings.HasPrefix(got, want) {
			w.t.Errorf("%s is %q, want %s", f.Target, got, want)
		}
	}
	data := w.get(database) + w.get(database+"-wal")
	for _, event := range w.events {
		if !strings.Contains(data, event+"\n") {
			w.t.Errorf("%s is lost", event)
		}
	}
	for _, name := range []string{stateFile, staging} {
		if _, err := os.Stat(w.disk.path(name)); !os.IsNotExist(err) {
			w.t.Errorf("%s is left over: %v", name, err)
		}
	}
	if w.t.Failed() {
		w.t.Logf("what was done:\n%s", strings.Join(w.log, "\n"))
		w.t.FailNow()
	}
}

func TestUpdate(t *testing.T) {
	for _, role := range []Role{HubRole, RunnerRole} {
		t.Run(string(role), func(t *testing.T) {
			w := newWorld(t, role)
			w.busyUntil = start.Add(2 * time.Hour)
			if err, _ := w.run(0); err != nil {
				t.Fatal(err)
			}
			w.works(newVersion)
			if w.now.Before(w.busyUntil) {
				t.Error("the update did not wait for the tasks")
			}
			steps := len(w.log)
			if err, _ := w.run(0); err != nil || len(w.log) > steps+2 {
				t.Errorf("a second run does something: %v, %q", err, w.log[steps:])
			}
		})
	}
}

func TestUpdateOfABrokenVersion(t *testing.T) {
	for _, role := range []Role{HubRole, RunnerRole} {
		for _, broken := range []string{ends, falls} {
			t.Run(string(role)+" "+broken, func(t *testing.T) {
				w := newWorld(t, role)
				w.broken = broken
				if err, _ := w.run(0); err == nil || !strings.Contains(err.Error(), "does not work here") {
					t.Errorf("the error is %v", err)
				}
				w.works(oldVersion)
				steps := len(w.log)
				if err, _ := w.run(0); err != nil || len(w.log) > steps+2 {
					t.Errorf("the version is tried again: %v, %q", err, w.log[steps:])
				}
				w.broken, w.release.Version = "", "v1.1.1"
				if err, _ := w.run(0); err != nil {
					t.Fatal(err)
				}
				w.works("v1.1.1")
			})
		}
	}
}

// Whenever the updater is killed, its next starts leave a machine that works, with the new
// version or, when that one is broken, with the old one. Between them, nothing happens, or the
// machine starts again, or it was off for so long that the drain is over and tasks run.
func TestKilledAtEachStep(t *testing.T) {
	between := map[string]func(*world){
		"restart": func(*world) {},
		"reboot":  func(w *world) { w.active = false; w.boot() },
		"long off": func(w *world) {
			w.active = false
			w.now = w.now.Add(10 * time.Hour)
			w.boot()
			if w.active && !w.drains() {
				w.busyUntil = w.now.Add(time.Hour)
			}
		},
	}
	for _, role := range []Role{HubRole, RunnerRole} {
		for _, broken := range []string{"", ends} {
			for name, pause := range between {
				t.Run(fmt.Sprintf("%s, %s, %s", role, name, broken), func(t *testing.T) {
					t.Parallel()
					version := newVersion
					if broken != "" {
						version = oldVersion
					}
					for first := 1; ; first++ {
						if !killedTwice(t, role, broken, pause, version, first) {
							if first < 30 {
								t.Errorf("the update has only %d steps", first)
							}
							return
						}
					}
				})
			}
		}
	}
}

// killedTwice kills the updater at the step first, and then also the one after it, at every fifth
// of its steps. It returns false when an update has fewer steps.
func killedTwice(t *testing.T, role Role, broken string, pause func(*world), version string, first int) bool {
	for second := 0; ; second += 5 {
		w := newWorld(t, role)
		w.broken = broken
		if _, dead := w.run(first); !dead {
			return false
		}
		w.log = append(w.log, "--- killed")
		pause(w)
		if second > 0 {
			if _, dead := w.run(second - first%5); !dead {
				return true
			}
			w.log = append(w.log, "--- killed")
			pause(w)
		}
		for range 3 { // one ends the old update, the next one makes a new one
			if _, dead := w.run(0); dead {
				t.Fatal("killed at step 0")
			}
		}
		w.works(version)
	}
}

// A signal to stop, as when the machine goes down, leaves a service that can start, and says
// nothing bad about the version.
func TestStoppedAtEachStep(t *testing.T) {
	for _, goesDown := range []bool{false, true} {
		for step := 1; ; step++ {
			w := newWorld(t, HubRole)
			w.stopAt, w.goesDown = step, goesDown
			_, _ = w.run(0)
			if w.step < step {
				break
			}
			if !goesDown && !w.active {
				t.Fatalf("stopped at %q, the service does not run", w.log[step])
			}
			w.cannotStart = false
			if !w.active {
				w.boot()
			}
			for range 2 {
				if err, _ := w.run(0); err != nil {
					t.Fatalf("stopped at step %d: %v", step, err)
				}
			}
			w.works(newVersion)
		}
	}
}

func TestNoUpdate(t *testing.T) {
	for name, tc := range map[string]struct {
		world func(*world)
		age   time.Duration
		err   string
		drain string // what the Hub drains for at the end
	}{
		"not attested":          {world: func(w *world) { w.refuse = errors.New("no attestation") }, err: "no attestation"},
		"an older release":      {world: func(w *world) { w.release.Version = "v0.9.9" }},
		"too new":               {world: func(*world) {}, age: 72 * time.Hour},
		"no release here":       {world: func(w *world) { w.put(versionFile, "local") }, err: "no release"},
		"another firewall":      {world: func(w *world) { w.newRule = true }, err: "installed by hand"},
		"tasks that never end":  {world: func(w *world) { w.busyUntil = start.Add(1000 * time.Hour) }},
		"a drain of the owner":  {world: func(w *world) { w.drainReason, w.drainUntil = "my work", start.Add(1000*time.Hour) }, drain: "my work"},
		"a disk without a list": {world: func(w *world) { w.put(stateFile, "{") }, err: "state.json"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, RunnerRole)
			tc.world(w)
			before := w.get(versionFile)
			u := w.updater()
			u.Age = tc.age
			err := u.Run(context.Background())
			if (tc.err == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), tc.err) {
				t.Errorf("the error is %v, want %q", err, tc.err)
			}
			if !w.active || w.get(versionFile) != before || !strings.HasPrefix(w.get("/usr/local/bin/runner"), oldVersion) {
				t.Error("something has changed")
			}
			if slices.ContainsFunc(w.log, func(s string) bool { return strings.Contains(s, " stop ") }) {
				t.Errorf("the service was stopped: %q", w.log)
			}
			if got := map[bool]string{true: w.drainReason}[w.drains()]; got != tc.drain {
				t.Errorf("the Hub drains for %q, want %q", got, tc.drain)
			}
		})
	}
}

// The drain of another updater ends soon, so this one waits for its turn.
func TestDrainOfAnotherUpdater(t *testing.T) {
	w := newWorld(t, RunnerRole)
	w.drainReason, w.drainUntil = "updater there: update to v1.1.0", start.Add(time.Hour)
	if err, _ := w.run(0); err != nil {
		t.Fatal(err)
	}
	w.works(newVersion)
	if w.now.Before(start.Add(time.Hour)) {
		t.Error("it did not wait for the other one")
	}
}

// Who ends the drain by hand wants work to go on.
func TestDrainEndedByTheOwner(t *testing.T) {
	w := newWorld(t, RunnerRole)
	w.busyUntil = start.Add(2 * time.Hour)
	u := w.updater()
	u.Clock = byHand{(*jumps)(w), w}
	if err := u.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if w.drains() {
		t.Error("the Hub drains again")
	}
	w.works(oldVersion)
}

// byHand is a clock with an owner who ends the drain after an hour.
type byHand struct {
	clock.Clock
	w *world
}

func (e byHand) At(t time.Time) <-chan time.Time {
	if t.After(start.Add(time.Hour)) && t.Before(start.Add(time.Hour+time.Minute)) {
		e.w.drainUntil = time.Time{}
	}
	return e.Clock.At(t)
}
