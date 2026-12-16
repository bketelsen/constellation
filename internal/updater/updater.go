// Package updater installs a new release on a machine that has the Hub or a runner. It lets
// running work end first, and goes back when the new version does not work. It can be killed
// at any moment: the next start ends what was begun, or takes it back
// (docs/design/updater.md).
package updater

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/bketelsen/constellation/internal/clock"
	"github.com/bketelsen/constellation/internal/systemd"
)

const (
	// Dir has all that the updater keeps.
	Dir = "/var/lib/constellation-updater"

	versionFile = "/usr/local/lib/constellation/VERSION"
	database    = "/var/lib/constellation/hub.db"

	// installTime is what a drain has left for the installation when the wait is at its end.
	installTime = 30 * time.Minute
	// MaxWait keeps the drain within the Hub's limit of 24 hours.
	MaxWait = 23 * time.Hour

	// A new version works when all is well for settleTime within healthTime. systemd starts a
	// program that ends again after at most 30 seconds, so one that ends again and again is not well.
	settleTime = 45 * time.Second
	healthTime = 5 * time.Minute
	pollTime   = 5 * time.Second

	// The timer starts the updater each quarter of an hour. A release that it has tried to install in
	// vain is left alone for holdTime, so that work goes on and nothing is downloaded again and again.
	holdTime = 3 * time.Hour
)

// Role is what a machine has.
type Role string

// The roles.
const (
	HubRole    Role = "hub"
	RunnerRole Role = "runner"
)

func (r Role) unit() string { return "constellation-" + string(r) + ".service" }

// Hub is the part of the Hub's API that the updater uses.
type Hub interface {
	Drain(context.Context) (Drain, error)
	StartDrain(ctx context.Context, reason string, length time.Duration) error
	EndDrain(context.Context) error
	Runners(context.Context) ([]ConnectedRunner, error)
}

// Services is systemd.
type Services interface {
	Stop(ctx context.Context, unit string) error
	Start(ctx context.Context, unit string) error
	// Status says whether the unit runs, and what its program has told systemd.
	Status(ctx context.Context, unit string) (active bool, text string, err error)
	Reload(context.Context) error
}

// Releases is where releases come from.
type Releases interface {
	Latest(context.Context) (Release, error)
	// Fetch puts the files of the release into the new folder dir, when it has made sure where
	// they come from.
	Fetch(ctx context.Context, r Release, dir string) error
}

// Updater updates one machine.
type Updater struct {
	Role Role
	// Name is the machine in the reason of a drain. No other updater may have the same.
	Name     string
	Disk     *Disk
	Services Services
	Hub      Hub
	Releases Releases
	Clock    clock.Clock
	Log      *slog.Logger
	// Wait is the most time for running tasks to end, and Age how old a release must be. A Hub takes a
	// younger one too, when all connected runners have it.
	Wait, Age time.Duration
}

// The phases of an update, each stored before its first change. The next start goes by them.
const (
	draining   = "drain"   // nothing is changed
	saving     = "save"    // the service may be stopped, and all files are the old ones
	installing = "install" // files are replaced
	returning  = "return"  // the new version does not work, and the old files come back
)

// state is the update that is going on. An updater of the next version may read it, so its
// fields and phases keep their meaning.
type state struct {
	Phase    string  `json:"phase"`
	From, To string  // versions
	Files    []Saved `json:",omitempty"`
	// Until is when the drain of the update ends by itself.
	Until time.Time
	// Connected says that this machine's runner had its connection before the service stopped.
	Connected bool
	// Why the new version does not work.
	Why string `json:",omitempty"`
	// Aside is the other name of the database that the new version left behind.
	Aside string `json:",omitempty"`
}

var (
	stateFile   = filepath.Join(Dir, "state.json")
	refusedFile = filepath.Join(Dir, "refused")
	laterFile   = filepath.Join(Dir, "later")
	staging     = filepath.Join(Dir, "new")
	copies      = filepath.Join(Dir, "old")
)

// Run ends an update that was cut off, or else looks for a release and installs it. An error
// says that something is wrong. That there is nothing to do, or not yet, is none.
func (u *Updater) Run(ctx context.Context) error {
	unlock, err := u.Disk.lock(filepath.Join(Dir, "lock"))
	if err != nil {
		return err
	}
	defer unlock()
	var s state
	if found, err := u.Disk.readJSON(stateFile, &s); err != nil {
		return fmt.Errorf("%s: %w", stateFile, err)
	} else if found {
		if done, err := u.recover(ctx, s); done || err != nil {
			return err
		}
	}
	u.endDrain(ctx) // of an updater that was killed
	if err := u.Disk.removeAll(staging); err != nil {
		return err
	}
	return u.update(ctx)
}

// recover goes on after an updater that was killed. done says that this is enough for one start.
// The machine may have started again since then, and its service with whatever was there. So
// recover does not stop the service, which may have work, unless it has to go back.
func (u *Updater) recover(ctx context.Context, s state) (done bool, err error) {
	u.Log.Warn("the last update was cut off", "phase", s.Phase, "version", s.To)
	steps := context.WithoutCancel(ctx)
	switch s.Phase {
	case draining:
		return false, u.Disk.remove(stateFile)
	case saving:
		return true, u.goOn(steps, s)
	case installing, returning:
		if len(s.Files) == 0 {
			return true, fmt.Errorf("%s names no files", stateFile)
		}
		return u.recoverFiles(ctx, s)
	}
	return true, fmt.Errorf("%s has the phase %q, which this version does not know", stateFile, s.Phase)
}

// recoverFiles goes by the service's program, which says what can have run. It is the last file to
// change but for VERSION, and on the way back the first that goes and the last that comes.
func (u *Updater) recoverFiles(ctx context.Context, s state) (done bool, err error) {
	steps := context.WithoutCancel(ctx)
	program := s.Files[0].Target
	gone, err := u.Disk.missing(program)
	if err != nil {
		return true, err
	}
	old, err := u.Disk.same(s.Files[0].Copy, program)
	if err != nil {
		return true, err
	}
	release, err := u.Disk.same(filepath.Join(staging, filepath.Base(program)), program)
	if err != nil {
		return true, err
	}
	switch {
	case gone && s.Phase == returning: // nothing can have run since goBack began
		return true, u.goBack(steps, s)
	case old && s.Phase == installing: // the new version never ran
		return true, u.undo(steps, s)
	case old: // the copy of the database came back before the program
		if err := u.Disk.putBack(s.Files); err != nil {
			return true, err
		}
		return true, u.refuse(steps, s)
	case release:
		// It may do well by now, and have new work: what failed may have been the machine.
		// VERSION is the last file, so with it all are in place, and each start only looks.
		if installed, err := u.Disk.readLine(versionFile); err != nil {
			return true, err
		} else if installed != s.To {
			if err := u.place(steps); err != nil {
				return true, err
			}
		}
		return true, u.start(ctx, s)
	}
	u.Log.Warn("somebody has installed another version since then, so the updater forgets its update and leaves that version as it is",
		"program", program, "copies", copies, "database of the release", s.Aside)
	return false, u.Disk.remove(stateFile)
}

// undo puts the old files back when the new program never ran, so the database is as the old
// one left it. The service may run.
func (u *Updater) undo(ctx context.Context, s state) error {
	if err := u.Disk.putBack(s.Files); err != nil {
		return err
	}
	return u.goOn(ctx, s)
}

// update installs the newest release, if there is one to install and the work allows it.
func (u *Updater) update(ctx context.Context) error {
	installed, err := u.Disk.readLine(versionFile)
	if err != nil {
		return err
	}
	if !IsVersion(installed) {
		return errors.New("the programs on this machine are no release, so none is compared with them: install one by hand first")
	}
	release, err := u.Releases.Latest(ctx)
	if err != nil {
		return err
	}
	if !newer(release.Version, installed) {
		u.Log.Info("nothing to do", "installed", installed, "newest", release.Version)
		return nil
	}
	refused, err := u.Disk.readLine(refusedFile)
	if err != nil {
		return err
	}
	if version, why, _ := strings.Cut(refused, " "); version == release.Version {
		u.Log.Warn("this release did not work here and is not tried again; remove the file to try it", "version", version, "why", why, "file", refusedFile)
		return nil
	}
	if why, err := u.notYet(ctx, release); err != nil || why != "" {
		if err == nil {
			u.Log.Info("the release waits", "version", release.Version, "why", why)
		}
		return err
	}
	if err := u.Releases.Fetch(ctx, release, u.Disk.path(staging)); err != nil {
		return u.later(ctx, release, fmt.Errorf("release %s is not installed: %w", release.Version, err))
	}
	s := state{From: installed, To: release.Version}
	if err := u.forHand(); err != nil {
		return u.later(ctx, release, err)
	}
	s.Phase = draining
	if err := u.Disk.writeJSON(stateFile, s); err != nil {
		return u.later(ctx, release, err)
	}
	ready, err := u.drain(ctx, &s)
	if !ready {
		return u.later(ctx, release, errors.Join(err, u.Disk.remove(stateFile)))
	}
	if err := u.replace(ctx, s); err != nil {
		return errors.Join(err, u.hold(ctx, release.Version))
	}
	return nil
}

// notYet says why this machine does not take the release now, or "". It costs nothing to ask again soon.
func (u *Updater) notYet(ctx context.Context, r Release) (why string, err error) {
	now := u.Clock.Now()
	if until, err := u.held(r.Version); err != nil || until != "" {
		return "it was tried in vain, and is tried again from " + until + "; remove " + laterFile + " to try it now", err
	}
	// Asked before the drain: a runner that is missing because of its own update is then seen by its drain.
	wait := ""
	if from := r.Published.Add(u.Age); now.Before(from) {
		wait = "it is too new for this machine until " + from.UTC().Format(time.RFC3339)
		if u.Role == HubRole {
			if wait = u.runnersWithout(ctx, r.Version); wait != "" {
				wait += ", so the Hub takes it at " + from.UTC().Format(time.RFC3339) + " at the latest"
			}
		}
	}
	// When the Hub does not answer, the drain of the update says so.
	if d, err := u.Hub.Drain(ctx); err == nil && d.On {
		switch other := strings.HasPrefix(d.Reason, drainOwner); {
		case !other:
			return "the Hub drains for somebody else: " + d.Reason, nil
		case u.Role == HubRole:
			return "another machine updates now: " + d.Reason, nil
		}
	}
	return wait, nil
}

// runnersWithout says why the Hub's runners are not known to have the version or a newer one, or "".
// One that is not connected does not count: both orders work, and it must not hold up the Hub for good.
func (u *Updater) runnersWithout(ctx context.Context, version string) string {
	runners, err := u.Hub.Runners(ctx)
	if err != nil {
		return "the Hub does not say which version its runners have: " + err.Error()
	}
	if len(runners) == 0 {
		return "no runner is connected"
	}
	for _, r := range runners {
		if has := "v" + r.Version; !IsVersion(has) || newer(version, has) {
			return fmt.Sprintf("the runner %s has version %s", r.Name, r.Version)
		}
	}
	return ""
}

// later ends a try that has changed nothing.
func (u *Updater) later(ctx context.Context, r Release, err error) error {
	// First the download goes away, which can have filled the disk.
	return errors.Join(err, u.Disk.removeAll(staging), u.hold(ctx, r.Version))
}

// hold leaves the version alone for a while. A signal to stop says nothing about the version.
func (u *Updater) hold(ctx context.Context, version string) error {
	if ctx.Err() != nil {
		return nil
	}
	return u.Disk.write(laterFile, []byte(version+" "+u.Clock.Now().Add(holdTime).UTC().Format(time.RFC3339)+"\n"))
}

// held returns until when hold leaves the version alone, or "".
func (u *Updater) held(version string) (until string, err error) {
	noted, err := u.Disk.readLine(laterFile)
	if err != nil {
		return "", err
	}
	of, text, _ := strings.Cut(noted, " ")
	end, err := time.Parse(time.RFC3339, text)
	// A time that is further away comes from a clock that was wrong.
	if now := u.Clock.Now(); err != nil || of != version || !now.Before(end) || end.Sub(now) > holdTime {
		return "", nil
	}
	return text, nil
}

// forHand fails when the release needs a person, because it changes what no updater puts in place.
func (u *Updater) forHand() error {
	files, err := u.files()
	if err != nil {
		return err
	}
	for _, f := range files {
		if !f.Hand {
			continue
		}
		if same, err := u.Disk.same(filepath.Join(staging, f.Source), f.Target); err != nil {
			return err
		} else if !same {
			return fmt.Errorf("the release changes %s, so it has to be installed by hand", f.Source)
		}
	}
	return nil
}

// files is what the release has for this machine.
func (u *Updater) files() ([]File, error) {
	raw, err := u.Disk.read(filepath.Join(staging, "deploy", string(u.Role), "files"))
	if err != nil {
		return nil, err
	}
	return parseFiles(raw)
}

func (u *Updater) reason(s state) string { return u.prefix() + s.To }

// mine says whether this updater started the drain with the reason, for any version.
func (u *Updater) mine(reason string) bool {
	version, ok := strings.CutPrefix(reason, u.prefix())
	return ok && IsVersion(version)
}

// prefix is the owner of a drain. Each updater's begins with the same word.
func (u *Updater) prefix() string { return drainOwner + u.Name + ": update to " }

const drainOwner = "updater "

// drain waits until no task runs and the Hub gives out none. ready is false when that is not
// so within the time, or when somebody else drains the Hub.
func (u *Updater) drain(ctx context.Context, s *state) (ready bool, err error) {
	end := u.Clock.Now().Add(u.Wait)
	mine := false // the Hub drained for this update at the last look
	for {
		d, err := u.Hub.Drain(ctx)
		owner := ""
		if err == nil && d.On {
			owner = d.Reason
		}
		before := mine
		mine = owner == u.reason(*s)
		switch {
		case err != nil:
			mine = before
			u.Log.Warn("the Hub does not answer", "error", err)
		case !d.On && before:
			u.Log.Info("somebody ended the drain, so the update waits", "version", s.To)
			return false, nil
		case !d.On:
			// Replaces nothing, unless another one starts at this moment. The next look shows whose it is.
			s.Until = u.Clock.Now().Add(u.Wait + installTime)
			if err = u.Hub.StartDrain(ctx, u.reason(*s), u.Wait+installTime); err != nil {
				u.Log.Warn("the Hub takes no drain", "error", err)
			} else {
				mine = true
				u.Log.Info("the Hub drains", "running", *d.Running, "until", end.UTC())
			}
		case mine && *d.Running == 0:
			return true, nil
		case !mine && !strings.HasPrefix(owner, drainOwner):
			u.Log.Info("the Hub drains for somebody else, so the update waits", "reason", owner)
			return false, nil
		}
		now := u.Clock.Now()
		if !now.Before(end) || ctx.Err() != nil {
			u.endDrain(context.WithoutCancel(ctx))
			u.Log.Warn("tasks still run or the Hub does not answer, so the update waits", "version", s.To)
			return false, err
		}
		u.pause(ctx)
	}
}

// endDrain ends the drain of this updater and no other. When that fails, its time ends it.
func (u *Updater) endDrain(ctx context.Context) {
	d, err := u.Hub.Drain(ctx)
	if err == nil && d.On && u.mine(d.Reason) {
		err = u.Hub.EndDrain(ctx)
	}
	if err != nil {
		u.Log.Warn("the drain ends at its time only", "error", err)
	}
}

func (u *Updater) pause(ctx context.Context) {
	select {
	case <-u.Clock.At(u.Clock.Now().Add(pollTime)):
	case <-ctx.Done():
	}
}

// replace stops the service, keeps a copy of what it has, and installs the release. From here
// on a signal does not stop the updater.
func (u *Updater) replace(ctx context.Context, s state) error {
	steps := context.WithoutCancel(ctx)
	s.Phase = saving
	_, text, err := u.Services.Status(steps, u.Role.unit())
	s.Connected = text == systemd.Connected
	if err == nil {
		err = u.Disk.writeJSON(stateFile, s)
	}
	if err != nil {
		return errors.Join(err, u.end(steps))
	}
	err = u.save(steps, &s)
	if err == nil {
		s.Phase = installing
		err = u.Disk.writeJSON(stateFile, s)
	}
	if err != nil { // such as a full disk
		return errors.Join(fmt.Errorf("release %s is not installed: %w", s.To, err), u.goOn(steps, s))
	}
	return u.install(ctx, s)
}

func (u *Updater) save(ctx context.Context, s *state) error {
	u.Log.Info("no task runs, the service stops", "unit", u.Role.unit())
	if err := u.Services.Stop(ctx, u.Role.unit()); err != nil {
		return err
	}
	files, err := u.files()
	if err != nil {
		return err
	}
	if err := u.Disk.removeAll(copies); err != nil {
		return err
	}
	if err := u.Disk.makeDir(copies); err != nil {
		return err
	}
	targets := []string{}
	for _, f := range files {
		targets = append(targets, f.Target)
	}
	if s.Files, err = u.Disk.save(targets, copies); err != nil || u.Role != HubRole {
		return err
	}
	data, err := u.Disk.saveDatabase(copies)
	s.Files = append(s.Files, data...)
	return err
}

// goOn starts the old version again, when nothing of it has changed.
func (u *Updater) goOn(ctx context.Context, s state) error {
	if err := u.startOld(ctx, s); err != nil {
		return err
	}
	u.Log.Info("the old version runs", "version", s.From)
	return u.end(ctx)
}

func (u *Updater) startOld(ctx context.Context, s state) error {
	if err := u.Services.Reload(ctx); err != nil {
		return err
	}
	if err := u.Services.Start(ctx, u.Role.unit()); err != nil {
		return err
	}
	if err := u.healthy(ctx, s.Connected); err != nil {
		return fmt.Errorf("the old version %s does not work either: %w", s.From, err)
	}
	return nil
}

// end forgets the update. The drain ends last: with new work, nothing may be repeated.
func (u *Updater) end(ctx context.Context) error {
	if err := u.Disk.remove(stateFile); err != nil {
		return err
	}
	u.endDrain(ctx)
	return u.Disk.removeAll(staging)
}

// install puts the files of the release in place and starts it.
func (u *Updater) install(ctx context.Context, s state) error {
	steps := context.WithoutCancel(ctx)
	if err := u.place(steps); err != nil {
		// Nothing of the new version has run, whatever is in place.
		return errors.Join(fmt.Errorf("release %s is not installed: %w", s.To, err), u.undo(steps, s))
	}
	return u.start(ctx, s)
}

// start starts the new version, unless it runs. When it does not work, the old one comes back.
func (u *Updater) start(ctx context.Context, s state) error {
	steps := context.WithoutCancel(ctx)
	// Only the look at it decides: it may run and have work, also when systemd did not answer.
	started := errors.Join(u.Services.Reload(steps), u.Services.Start(steps, u.Role.unit()))
	err := u.healthy(ctx, s.Connected)
	if err == nil {
		u.Log.Info("updated", "from", s.From, "to", s.To)
		return u.end(steps)
	}
	err = errors.Join(started, err)
	if ctx.Err() != nil {
		// The machine may be going down, where no service starts. The next start decides.
		return fmt.Errorf("interrupted: %w", err)
	}
	s.Why = strings.ReplaceAll(err.Error(), "\n", " ")
	u.Log.Error("the new version does not work", "version", s.To, "error", err)
	if u.drains(ctx, s) {
		u.Log.Warn("the old version comes back", "version", s.From)
		s.Aside = database + ".of-" + s.To + "-" + u.Clock.Now().UTC().Format("20060102T150405Z")
		return u.goBack(steps, s)
	}
	if u.Role == HubRole {
		return fmt.Errorf("release %s does not work here: %s. The drain of the update is over, so the Hub may have new work, which the copy of the database does not have. "+
			"The updater changes nothing more and installs nothing: you decide whether %s comes back, see https://github.com/%s/blob/main/docs/design/updater.md#when-you-have-to-decide",
			s.To, s.Why, s.From, repository)
	}
	// Other machines go on with their work, so this one does not drain the Hub for it all the time.
	if until, err := u.held(s.To); err != nil || until != "" {
		return errors.Join(fmt.Errorf("release %s does not work here: %s. The old version %s comes back when no task runs, and the next try begins at %s; remove %s to try it now",
			s.To, s.Why, s.From, until, laterFile), err)
	}
	// Tasks may run again, also on this machine. After the wait for them, it may do well.
	if ready, err := u.drain(ctx, &s); !ready {
		return errors.Join(fmt.Errorf("release %s does not work here: %s. The old version %s comes back when no task runs, and this was not so in time: the updater tries it again in %v",
			s.To, s.Why, s.From, holdTime), err, u.hold(ctx, s.To))
	}
	return u.start(ctx, s)
}

// drains says whether the drain of the update is still on, so that no task has run since it began.
// A Hub that does not answer is taken to drain until its time is over.
func (u *Updater) drains(ctx context.Context, s state) bool {
	d, err := u.Hub.Drain(ctx)
	if err != nil {
		return u.Clock.Now().Before(s.Until)
	}
	return d.On && d.Reason == u.reason(s) && *d.Running == 0
}

// place replaces the files: the service's program after all others, so that it says whether the
// new version can have run, and then VERSION.
func (u *Updater) place(ctx context.Context) error {
	files, err := u.files()
	if err != nil {
		return err
	}
	// The list begins with the program and ends with VERSION.
	for _, f := range append(slices.Clone(files[1:len(files)-1]), files[0], files[len(files)-1]) {
		if err := u.Disk.copy(filepath.Join(staging, f.Source), f.Target, f.Mode); err != nil {
			return err
		}
	}
	return nil
}

// goBack puts the copy of the database and the old files back. It can be repeated, with the same
// s.Aside. Only a drain that is still on allows its begin.
func (u *Updater) goBack(ctx context.Context, s state) error {
	s.Phase = returning
	err := u.Disk.writeJSON(stateFile, s)
	if err == nil {
		err = u.Services.Stop(ctx, u.Role.unit())
	}
	if err != nil {
		return fmt.Errorf("release %s does not work here: %s. The way back to %s has not begun: %w", s.To, s.Why, s.From, err)
	}
	if err := u.filesBack(s); err != nil {
		return fmt.Errorf("release %s does not work here: %s. The way back to %s is not finished, and %s is stopped until the updater has run again: %w",
			s.To, s.Why, s.From, u.Role.unit(), err)
	}
	return u.refuse(ctx, s)
}

// filesBack is for a service that is stopped.
func (u *Updater) filesBack(s state) error {
	// Without its program, the service cannot start with a database that is only half back.
	if err := u.Disk.remove(s.Files[0].Target); err != nil {
		return err
	}
	kept, err := u.Disk.databaseBack(s.Files, s.Aside)
	if err != nil {
		return err
	}
	if kept {
		u.Log.Warn("the database as the new version left it is kept under another name", "file", s.Aside)
	}
	return u.Disk.putBack(s.Files)
}

// refuse starts the old version and remembers that the new one does not work here.
func (u *Updater) refuse(ctx context.Context, s state) error {
	noted := u.Disk.write(refusedFile, []byte(s.To+" "+s.Why+"\n"))
	if err := u.startOld(ctx, s); err != nil {
		return errors.Join(err, noted)
	}
	if noted != nil {
		// The state stays, so that the next start notes it before it looks for a release.
		u.endDrain(ctx)
		return fmt.Errorf("release %s does not work here, and %s is back: %s. That is not noted yet, and the next start of the updater does it: %w", s.To, s.From, s.Why, noted)
	}
	return errors.Join(fmt.Errorf("release %s does not work here, and %s is back: %s", s.To, s.From, s.Why), u.end(ctx))
}

// healthy waits until the service runs, and the Hub answers or this machine's runner is
// connected to it, all of it for settleTime. After healthTime, the next thing that is wrong ends it.
func (u *Updater) healthy(ctx context.Context, connected bool) error {
	end := u.Clock.Now().Add(healthTime)
	var since time.Time
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		err := u.look(ctx, connected)
		now := u.Clock.Now()
		switch {
		case err != nil:
			since = time.Time{}
		case since.IsZero():
			since = now
		case now.Sub(since) >= settleTime:
			return nil
		}
		if err != nil && !now.Before(end) {
			return fmt.Errorf("not well after %v: %w", healthTime, err)
		}
		u.pause(ctx)
	}
}

// look does not ask the Hub about runners: it knows how many are connected, and not which.
func (u *Updater) look(ctx context.Context, connected bool) error {
	active, text, err := u.Services.Status(ctx, u.Role.unit())
	switch {
	case err != nil:
		return err
	case !active:
		return fmt.Errorf("%s does not run", u.Role.unit())
	case u.Role == HubRole:
		_, err = u.Hub.Drain(ctx)
		return err
	case connected && text != systemd.Connected:
		return fmt.Errorf("this machine's runner is not connected to the Hub, and it was before; its status is %q", text)
	}
	return nil
}
