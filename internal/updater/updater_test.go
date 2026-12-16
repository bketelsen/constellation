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
	"github.com/bketelsen/constellation/internal/systemd"
)

const (
	oldVersion = "v1.0.0"
	newVersion = "v1.1.0"
)

// added is a file that the old version did not have.
const added = "deploy/updater/constellation-updater.timer"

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
	// The steps before which the updater is killed or gets a signal to stop, and the one that fails.
	killAt, stopAt, failAt int
	failed                 string // what the step was
	// meanwhile is what somebody else does at each step.
	meanwhile func(what string)
	stop      context.CancelFunc
	log       []string

	active    bool
	startedAt time.Time
	// goesDown says that the signal to stop comes because the machine goes down. From then on
	// no service starts.
	goesDown, cannotStart bool
	// busyUntil is when the running tasks end.
	busyUntil time.Time
	// events are what the Hub has accepted, which it must never lose.
	events []string
	// newRan says that the new Hub has changed the database.
	newRan bool
	// For the runner, the Hub is on another machine and keeps its drain there.
	drainReason string
	drainUntil  time.Time

	release Release
	broken  string // what is wrong with the release's program
	newRule bool   // the release changes the firewall
	refuse  error
	// full is a file for which the disk has no room.
	full string
	// runners are those that are connected to the Hub, and silent says that it does not tell.
	runners []ConnectedRunner
	silent  error
}

func newWorld(t *testing.T, role Role) *world {
	w := &world{t: t, role: role, now: start, release: Release{newVersion, start.Add(-48 * time.Hour)}}
	w.disk = &Disk{Root: t.TempDir(), before: w.does, noSync: true}
	for _, f := range w.list() {
		if f.Source != added {
			w.put(f.Target, oldVersion+" "+f.Source)
		}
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

func (w *world) does(what string) error {
	if w.meanwhile != nil {
		w.meanwhile(what)
	}
	w.step++
	w.log = append(w.log, fmt.Sprintf("%d %s", w.step, what))
	if w.step == w.killAt {
		panic(killed{})
	}
	if w.step == w.stopAt {
		w.stop()
		w.cannotStart = w.goesDown
	}
	if w.full != "" && what == "write "+w.full {
		return errors.New("no space left on device")
	}
	if w.step == w.failAt {
		w.failed = what
		return errors.New("it fails once")
	}
	return nil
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
		w.killAt, w.stopAt, w.failAt = 0, 0, 0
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
	if w.cannotStart || program == "" {
		w.active = false
		return
	}
	if version == newVersion {
		w.newRan = true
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
		event := tried
		// While the Hub drains for the update, a version that does not work accepts nothing that counts.
		if program == version+" hubd" || strings.HasSuffix(program, refuses) && !w.drains() {
			event = fmt.Sprintf("event %d", len(w.events))
			w.events = append(w.events, event)
		}
		w.put(database+"-wal", fmt.Sprintf("after %d bytes\n%s\n", len(base), event))
	}
}

// What can be wrong with a version, after it has changed the database.
const (
	ends    = "ends at once"
	falls   = "falls over again and again"
	refuses = "answers 401 to everything"     // the Hub, which works on
	alone   = "gets no connection to the Hub" // the runner

	// tried is what such a Hub writes while it drains.
	tried = "something of a version that does not work"
)

func (w *world) has(broken string) bool { return strings.HasSuffix(w.get(w.list()[0].Target), broken) }

// up says whether the service runs at this moment.
func (w *world) up() bool {
	if w.has(falls) && w.now.Sub(w.startedAt)%(time.Minute) > 20*time.Second {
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
	if err := w.does("stop " + unit); err != nil {
		return err
	}
	if w.active && w.running() > 0 {
		w.t.Error("the service stops while tasks run")
	}
	w.active = false
	return nil
}

func (s *services) Start(ctx context.Context, unit string) error {
	w := (*world)(s)
	if err := w.does("start " + unit); err != nil {
		return err
	}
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

func (s *services) Status(context.Context, string) (active bool, text string, err error) {
	w := (*world)(s)
	if w.role == RunnerRole && w.up() && !w.has(alone) {
		text = systemd.Connected
	}
	return w.up(), text, nil
}

func (s *services) Reload(context.Context) error {
	return (*world)(s).does("reload")
}

type hubFake world

func (h *hubFake) up() error {
	if h.role == HubRole && !(*world)(h).up() {
		return errors.New("connection refused")
	}
	if h.role == HubRole && (*world)(h).has(refuses) {
		return errors.New("the Hub answers 401")
	}
	return nil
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
	if err := errors.Join(w.does("start the drain"), h.up()); err != nil {
		return err
	}
	w.drainReason, w.drainUntil = reason, w.now.Add(length)
	return nil
}

func (h *hubFake) EndDrain(context.Context) error {
	w := (*world)(h)
	if err := errors.Join(w.does("end the drain"), h.up()); err != nil {
		return err
	}
	w.drainUntil = time.Time{}
	return nil
}

func (h *hubFake) Runners(context.Context) ([]ConnectedRunner, error) { return h.runners, h.silent }

type releases world

func (r *releases) Latest(context.Context) (Release, error) { return r.release, nil }

func (r *releases) Fetch(_ context.Context, release Release, dir string) error {
	w := (*world)(r)
	if err := errors.Join(w.does("download"), os.Mkdir(dir, 0o700)); err != nil {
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
			if err := w.does("download the rest"); err != nil {
				return err
			}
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
		if f.Source == added && version == oldVersion {
			if _, err := os.Stat(w.disk.path(f.Target)); !os.IsNotExist(err) {
				w.t.Errorf("%s is left over: %v", f.Target, err)
			}
			continue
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
	if w.role == HubRole && version == oldVersion && w.newRan && !strings.Contains(w.aside(), tried+"\n") {
		w.t.Error("the database of the new version is lost")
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

// aside is what is in the databases that new versions left behind, each with its changes.
func (w *world) aside() string {
	w.t.Helper()
	names, err := filepath.Glob(w.disk.path(database + ".of-*"))
	if err != nil {
		w.t.Fatal(err)
	}
	all := ""
	for _, name := range names {
		if strings.HasSuffix(name, "-wal") {
			continue
		}
		name, _ = strings.CutPrefix(name, w.disk.Root)
		base, changes := w.get(name), w.get(name+"-wal")
		if of, _, _ := strings.Cut(changes, "\n"); changes != "" && of != fmt.Sprintf("after %d bytes", len(base)) {
			w.t.Errorf("%s has changes of another database", name)
		}
		all += base + changes
	}
	return all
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

var brokenAs = map[Role][]string{HubRole: {ends, falls, refuses}, RunnerRole: {ends, falls, alone}}

func TestUpdateOfABrokenVersion(t *testing.T) {
	for _, role := range []Role{HubRole, RunnerRole} {
		for _, broken := range brokenAs[role] {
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

// What can happen after an updater was killed: nothing, the machine starts again, or it was off for
// so long that the drain is over and tasks run.
var pauses = map[string]func(*world){
	"restart": func(*world) {},
	"reboot":  func(w *world) { w.active = false; w.boot() },
	"long off": func(w *world) {
		w.active = false
		w.now = w.now.Add(10 * time.Hour)
		w.boot()
		if !w.drains() && (w.active || w.role == RunnerRole) { // other machines have runners too
			w.busyUntil = w.now.Add(time.Hour)
		}
	},
}

// Whenever the updater is killed, its next starts leave a machine that works, with the new
// version or, when that one is broken, with the old one. Only a Hub that may have new work
// stays with a broken one.
func TestKilledAtEachStep(t *testing.T) {
	for _, role := range []Role{HubRole, RunnerRole} {
		for _, broken := range []string{"", ends, map[Role]string{HubRole: refuses, RunnerRole: alone}[role]} {
			for name, pause := range pauses {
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
		var err error
		for range 3 { // one ends the old update, the next one makes a new one
			if err, _ = w.run(0); err != nil && strings.Contains(err.Error(), "you decide") {
				break
			}
		}
		if err != nil && strings.Contains(err.Error(), "you decide") {
			w.waits()
		} else {
			w.works(version)
		}
	}
}

// waits fails the test unless the new version is in place with all that the Hub has written, and
// the updater has not stopped it since the drain was over.
func (w *world) waits() {
	w.t.Helper()
	data := w.get(database) + w.get(database+"-wal")
	for _, event := range w.events {
		if !strings.Contains(data, event+"\n") {
			w.t.Errorf("%s is lost", event)
		}
	}
	last := 0
	for i, line := range w.log {
		if strings.Contains(line, "start of the updater") {
			last = i
		}
	}
	if slices.ContainsFunc(w.log[last:], func(s string) bool { return strings.Contains(s, " stop ") }) {
		w.t.Error("the service was stopped")
	}
	if w.drains() || w.role != HubRole || !strings.HasPrefix(w.get("/usr/local/bin/hubd"), newVersion) || w.get(stateFile) == "" {
		w.t.Errorf("the updater gives up as %s with %q, drain %v, state %q", w.role, w.get("/usr/local/bin/hubd"), w.drains(), w.get(stateFile))
	}
	if w.t.Failed() {
		w.t.Logf("what was done:\n%s", strings.Join(w.log, "\n"))
		w.t.FailNow()
	}
}

// byHandNow puts a version in place as the owner does, without its install script.
func (w *world) byHandNow(version string) {
	for _, f := range w.list() {
		w.put(f.Target, version+" "+f.Source)
	}
	w.put(versionFile, version+"\n")
	w.active = false
	w.boot()
}

// What the owner installs after an update that did not end is not the updater's to replace.
func TestVersionByHandAfterACutOffUpdate(t *testing.T) {
	const byHand = "v1.2.0"
	for name, broken := range map[string]string{"stopped during the check": "", "full disk on the way back": ends} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, HubRole)
			w.broken = broken
			back := false
			w.disk.before = func(what string) error {
				if err := w.does(what); err != nil {
					return err
				}
				back = back || strings.HasPrefix(what, "remove /usr/local/bin/hubd")
				if back && strings.HasPrefix(what, "write ") {
					return errors.New("no space left on device")
				}
				return nil
			}
			u := w.updater()
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			if broken == "" {
				w.stop = func() {}
				u.Clock = stops{(*jumps)(w), func() bool { return strings.HasPrefix(w.get("/usr/local/bin/hubd"), newVersion) }, stop}
			}
			err := u.Run(ctx)
			if err == nil || w.get(stateFile) == "" {
				t.Fatalf("the update is not cut off: %v", err)
			}
			if want := "The way back to v1.0.0 is not finished, and constellation-hub.service is stopped"; broken != "" && !strings.Contains(err.Error(), want) {
				t.Errorf("the owner sees only %q", err)
			}
			w.disk.before = w.does
			w.byHandNow(byHand)
			for range 2 {
				if err, _ := w.run(0); err != nil {
					t.Fatal(err)
				}
			}
			for _, f := range w.list() {
				if got := w.get(f.Target); !strings.HasPrefix(got, byHand) {
					t.Errorf("%s is %q", f.Target, got)
				}
			}
			data := w.get(database) + w.get(database+"-wal")
			for _, event := range w.events {
				if !strings.Contains(data, event+"\n") {
					t.Errorf("%s is lost", event)
				}
			}
			if !w.active || w.drains() || w.get(stateFile) != "" {
				t.Errorf("runs %v, drains %v, state %q", w.active, w.drains(), w.get(stateFile))
			}
		})
	}
}

// The old version is complete, and only the note about the new one does not fit on the disk.
func TestNoRoomToRefuse(t *testing.T) {
	for _, role := range []Role{HubRole, RunnerRole} {
		w := newWorld(t, role)
		w.broken = ends
		w.disk.before = func(what string) error {
			if what == "write "+refusedFile {
				return errors.New("no space left on device")
			}
			return w.does(what)
		}
		for range 2 {
			if err, _ := w.run(0); err == nil || !strings.Contains(err.Error(), "v1.0.0 is back") || !strings.Contains(err.Error(), "no space left") {
				t.Errorf("the error is %v", err)
			}
			if !w.active || w.drains() || !strings.HasPrefix(w.get(w.list()[0].Target), oldVersion) {
				t.Errorf("runs %v, drains %v, %q", w.active, w.drains(), w.get(w.list()[0].Target))
			}
		}
		if n := strings.Count(strings.Join(w.log, "\n"), " download\n"); n != 1 {
			t.Errorf("the release is installed %d times", n)
		}
		w.disk.before = w.does
		if err, _ := w.run(0); err == nil || !strings.HasPrefix(w.get(refusedFile), newVersion) {
			t.Errorf("the release is not refused: %v", err)
		}
		w.works(oldVersion)
		steps := len(w.log)
		if err, _ := w.run(0); err != nil || len(w.log) > steps+2 {
			t.Errorf("the release is tried again: %v, %q", err, w.log[steps:])
		}
	}
}

// stops is a clock that stops the updater in the first wait for which when is true.
type stops struct {
	clock.Clock
	when func() bool
	stop func()
}

func (s stops) At(t time.Time) <-chan time.Time {
	if s.when() {
		s.stop()
	}
	return s.Clock.At(t)
}

// The machine was off in the middle of the update, and then the Hub worked for a day without
// answering the updater. Nothing may take its database away.
func TestNoWayBackAfterTheDrain(t *testing.T) {
	w := newWorld(t, HubRole)
	w.broken = refuses
	kill := 0
	for kill = 1; !w.newRan; kill++ {
		w = newWorld(t, HubRole)
		w.broken = refuses
		if _, dead := w.run(kill); !dead {
			t.Fatal("never killed while the new version runs")
		}
	}
	pauses["long off"](w)
	if len(w.events) < 2 {
		t.Fatal("the Hub has no new work")
	}
	for range 2 {
		err, _ := w.run(0)
		if err == nil || !strings.Contains(err.Error(), "you decide") || !strings.Contains(err.Error(), "401") {
			t.Errorf("the error is %v", err)
		}
		w.waits()
	}
	// The design document tells the owner to take the old database from here.
	if old := w.get(filepath.Join(copies, "0-hub.db")) + w.get(filepath.Join(copies, "1-hub.db-wal")); !strings.Contains(old, "event 0\n") {
		t.Errorf("the copy of the database is %q", old)
	}
	// The trouble was not the version's.
	w.put("/usr/local/bin/hubd", newVersion+" hubd")
	w.put(filepath.Join(staging, "hubd"), newVersion+" hubd")
	if err, _ := w.run(0); err != nil {
		t.Fatal(err)
	}
	w.works(newVersion)
}

// Two updaters on one machine would undo each other's steps.
func TestOneUpdaterAtATime(t *testing.T) {
	w := newWorld(t, HubRole)
	tries := 0
	var second func(string)
	second = func(string) {
		w.meanwhile = nil // there is no third one
		defer func() { w.meanwhile = second }()
		tries++
		u := w.updater()
		u.Disk = &Disk{Root: w.disk.Root, noSync: true, before: func(what string) error {
			t.Errorf("the second updater does %q", what)
			return errors.New("it must not")
		}}
		if err := u.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "another updater runs") {
			t.Errorf("the second updater says %v", err)
		}
	}
	w.meanwhile = second
	if err, _ := w.run(0); err != nil || tries < 30 {
		t.Errorf("%d tries, %v", tries, err)
	}
	w.meanwhile = nil
	w.works(newVersion)
	if err, _ := w.run(0); err != nil {
		t.Errorf("the lock stays: %v", err)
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

// When something fails once, such as a write to a full disk, and the updater is then killed
// too, the next starts make the update or leave the old version. Nothing is lost.
func TestFailureAtEachStep(t *testing.T) {
	for _, role := range []Role{HubRole, RunnerRole} {
		for name, pause := range pauses {
			t.Run(string(role)+", "+name, func(t *testing.T) {
				t.Parallel()
				for fail := 1; failsThenKilled(t, role, pause, fail); fail++ {
				}
			})
		}
	}
}

// On a disk that is full for the new files, the old version goes on.
func TestFullDisk(t *testing.T) {
	for _, full := range []string{"/usr/local/bin/hub", "/usr/local/bin/hubd", "/etc/systemd/system/constellation-hub.service"} {
		w := newWorld(t, HubRole)
		w.full = full
		if err, _ := w.run(0); err == nil || !strings.Contains(err.Error(), "no space left") {
			t.Errorf("the error is %v", err)
		}
		w.works(oldVersion)
		if w.get(refusedFile) != "" {
			t.Errorf("the version is refused: %s", w.get(refusedFile))
		}
	}
}

// The machine was off in the middle, the new version has work since, and systemd does not answer
// once. That says nothing against the new version.
func TestFailureAfterAKill(t *testing.T) {
	for kill := 1; ; kill++ {
		for fail := 1; ; fail++ {
			w := newWorld(t, HubRole)
			if _, dead := w.run(kill); !dead {
				return
			}
			pauses["long off"](w)
			runsNew := strings.HasPrefix(w.get("/usr/local/bin/hubd"), newVersion)
			w.log = append(w.log, "--- killed")
			w.failAt = fail
			_, _ = w.run(0)
			failed := w.step >= fail
			for range 3 {
				_, _ = w.run(0)
			}
			w.works(newVersion)
			if !failed || !runsNew {
				break
			}
		}
	}
}

// failsThenKilled kills the updater at every second step after the one that fails, and at
// last not at all. It returns false when an update has fewer steps.
func failsThenKilled(t *testing.T, role Role, pause func(*world), fail int) bool {
	for kill := fail + 1; ; kill += 2 {
		w := newWorld(t, role)
		w.failAt = fail
		_, dead := w.run(kill)
		if w.step < fail {
			return false
		}
		w.log = append(w.log, fmt.Sprintf("--- %d failed, killed: %v", fail, dead))
		pause(w)
		for range 3 {
			_, _ = w.run(0)
			w.now = w.now.Add(holdTime) // a try in vain is not repeated at once
		}
		if strings.HasPrefix(w.get(refusedFile), newVersion) {
			if strings.Contains(w.failed, " /usr/local/") {
				t.Errorf("the version is refused for %q", w.failed)
			}
			w.works(oldVersion)
		} else {
			w.works(newVersion)
		}
		if !dead {
			return true
		}
	}
}

// Somebody makes a token while the updater copies the database, and SQLite moves the changes
// into it. The copy must have them.
func TestCopyOfABusyDatabase(t *testing.T) {
	w := newWorld(t, HubRole)
	w.broken = ends
	once := false
	w.meanwhile = func(what string) {
		if !once && strings.HasPrefix(what, "write ") && strings.HasSuffix(what, "hub.db-wal") && strings.Contains(what, copies) {
			once = true
			_, changes, _ := strings.Cut(w.get(database+"-wal"), "\n")
			w.events = append(w.events, "a token")
			w.put(database, w.get(database)+changes+"a token\n")
			if err := os.Remove(w.disk.path(database + "-wal")); err != nil {
				t.Error(err)
			}
		}
	}
	_, _ = w.run(0)
	if !once {
		t.Fatal("nothing wrote to the database")
	}
	w.works(oldVersion)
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
		"it is tried later":     {world: func(w *world) { w.put(laterFile, newVersion+" 2026-12-16T07:00:00Z\n") }},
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

// The Hub takes a release when all runners that are connected have it, and else when it is old enough.
func TestTheHubComesAfterItsRunners(t *testing.T) {
	is := func(versions ...string) (all []ConnectedRunner) {
		for i, v := range versions {
			all = append(all, ConnectedRunner{fmt.Sprint("runner ", i), v})
		}
		return all
	}
	for name, tc := range map[string]struct {
		world func(*world)
		want  string
	}{
		"all have it":          {func(w *world) { w.runners = is("1.1.0", "1.1.0") }, newVersion},
		"one has a newer one":  {func(w *world) { w.runners = is("1.1.0", "1.2.0") }, newVersion},
		"one has the old one":  {func(w *world) { w.runners = is("1.1.0", "1.0.0") }, oldVersion},
		"one is no release":    {func(w *world) { w.runners = is("1.1.0", "0.0.0-dev") }, oldVersion},
		"none is connected":    {func(*world) {}, oldVersion},
		"the Hub does not say": {func(w *world) { w.runners, w.silent = is("1.1.0"), errors.New("404") }, oldVersion},
		"none, after the age":  {func(w *world) { w.now = start.Add(36 * time.Hour) }, newVersion},
		"an old one, after it": {func(w *world) { w.runners, w.now = is("1.0.0"), start.Add(36*time.Hour) }, newVersion},
		"another machine updates": {func(w *world) {
			w.runners = is("1.1.0")
			w.drainReason, w.drainUntil = "updater there: update to v1.1.0", start.Add(time.Hour)
		}, oldVersion},
		"somebody else's drain": {func(w *world) { w.runners = is("1.1.0"); w.drainReason, w.drainUntil = "my work", start.Add(time.Hour) }, oldVersion},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, HubRole)
			w.release.Published = start
			tc.world(w)
			u := w.updater()
			u.Age = 36 * time.Hour
			if err := u.Run(context.Background()); err != nil {
				t.Fatal(err)
			}
			if tc.want == oldVersion && (len(w.log) != 1 || w.get(laterFile) != "") { // it removes what an older try left
				t.Errorf("a look costs something: %q, %q", w.log, w.get(laterFile))
			}
			w.drainUntil = time.Time{}
			w.works(tc.want)
		})
	}
}

// The timer starts the updater often. What did not work is not downloaded and drained for each time.
func TestATryInVainIsNotRepeatedAtOnce(t *testing.T) {
	for name, tc := range map[string]struct{ before, after func(*world) }{
		"tasks run for too long": {func(w *world) { w.busyUntil = start.Add(4 * time.Hour) }, func(*world) {}},
		"not attested":           {func(w *world) { w.refuse = errors.New("no attestation") }, func(w *world) { w.refuse = nil }},
		"another firewall":       {func(w *world) { w.newRule = true }, func(w *world) { w.newRule = false }},
		"a full disk":            {func(w *world) { w.full = "/usr/local/bin/constellation-sidecar" }, func(w *world) { w.full = "" }},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, RunnerRole)
			tc.before(w)
			_, _ = w.run(0)
			tc.after(w)
			tried := w.now
			for w.now = tried.Add(15 * time.Minute); w.now.Before(tried.Add(holdTime)); w.now = w.now.Add(15 * time.Minute) {
				if err, _ := w.run(0); err != nil || w.step != 1 { // it removes what an older try left
					t.Fatalf("after %v: %d steps, %v", w.now.Sub(tried), w.step, err)
				}
			}
			w.works(oldVersion)
			if err, _ := w.run(0); err != nil {
				t.Fatal(err)
			}
			w.works(newVersion)
		})
	}
	// The next release is another one, and a clock that was wrong does not count.
	for _, note := range []string{"v1.0.5 2026-12-16T06:00:00Z", newVersion + " 2036-12-16T06:00:00Z", newVersion + " soon"} {
		w := newWorld(t, RunnerRole)
		w.put(laterFile, note)
		if err, _ := w.run(0); err != nil {
			t.Fatal(err)
		}
		w.works(newVersion)
	}
}

// The new runner does not work, and others have work after the drain. The way back needs a drain, and while that is
// in vain, it must not stop the others all the time.
func TestAWayBackInVainIsNotRepeatedAtOnce(t *testing.T) {
	w := newWorld(t, RunnerRole)
	w.broken = alone
	for kill := 1; w.get("/usr/local/bin/runner") != newVersion+" runner "+alone || !w.active; kill++ {
		w = newWorld(t, RunnerRole)
		w.broken = alone
		if _, dead := w.run(kill); !dead {
			t.Fatal("the new version never ran")
		}
	}
	w.drainUntil, w.busyUntil = time.Time{}, w.now.Add(20*time.Hour)
	w.log = nil
	begin := w.now
	for w.now.Before(begin.Add(18 * time.Hour)) {
		if err, _ := w.run(0); err == nil || !strings.Contains(err.Error(), "does not work here") {
			t.Fatalf("after %v: %v", w.now.Sub(begin), err)
		}
		w.now = w.now.Add(15 * time.Minute)
	}
	drains := 0
	for _, line := range w.log {
		if strings.HasSuffix(line, "start the drain") {
			drains++
		}
		if strings.Contains(line, " /usr/local/") || strings.Contains(line, " stop ") {
			t.Fatalf("a look at the new version does more than look: %s", line)
		}
	}
	if drains < 2 || drains > 3 { // each is 3 hours long and 3 hours away from the next
		t.Errorf("%d drains in 18 hours", drains)
	}
	w.now = w.busyUntil.Add(holdTime)
	_, _ = w.run(0)
	w.works(oldVersion)
}

// A download that fills the disk goes away before the note that keeps the next one off.
func TestTheHoldAfterADownloadThatFillsTheDisk(t *testing.T) {
	w := newWorld(t, RunnerRole)
	w.refuse = errors.New("no space left on device")
	w.meanwhile = func(what string) {
		switch what {
		case "download":
			w.full = laterFile
		case "remove all of " + staging:
			w.full = ""
		}
	}
	if _, _ = w.run(0); w.get(laterFile) == "" {
		t.Errorf("the next start downloads it again:\n%s", strings.Join(w.log, "\n"))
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
	for _, after := range []time.Duration{0, time.Hour} {
		w := newWorld(t, RunnerRole)
		w.busyUntil = start.Add(2 * time.Hour)
		u := w.updater()
		u.Clock = byHand{(*jumps)(w), w, start.Add(after)}
		if err := u.Run(context.Background()); err != nil {
			t.Fatal(err)
		}
		if w.drains() {
			t.Error("the Hub drains again")
		}
		w.works(oldVersion)
	}
}

// byHand is a clock with an owner who ends the drain in the first wait after a time.
type byHand struct {
	clock.Clock
	w    *world
	from time.Time
}

func (b byHand) At(t time.Time) <-chan time.Time {
	if t.After(b.from) && t.Before(b.from.Add(2*pollTime)) {
		b.w.drainUntil = time.Time{}
	}
	return b.Clock.At(t)
}

// A drain of the owner stays, also when its reason looks like one of an updater.
func TestDrainOfTheOwnerStays(t *testing.T) {
	w := newWorld(t, RunnerRole)
	w.release.Version = oldVersion
	w.drainReason, w.drainUntil = "updater here: update to the new disk", start.Add(time.Hour)
	if err, _ := w.run(0); err != nil || !w.drains() {
		t.Errorf("the drain is over: %v", err)
	}
}
