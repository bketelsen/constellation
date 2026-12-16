package updater

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

// File is one line of deploy/ROLE/files: what a release puts where.
type File struct {
	Source, Target string
	Mode           fs.FileMode
	// Hand is for a file that only a person puts in place.
	Hand bool
}

func parseFiles(raw []byte) (files []File, err error) {
	for line := range strings.Lines(string(raw)) {
		words := strings.Fields(line)
		if len(words) == 0 || strings.HasPrefix(words[0], "#") {
			continue
		}
		hand := len(words) == 4 && words[3] == "hand"
		if len(words) != 3 && !hand || !filepath.IsLocal(words[0]) || !filepath.IsAbs(words[1]) {
			return nil, fmt.Errorf("the list of files has the line %q", strings.TrimSpace(line))
		}
		mode, err := strconv.ParseUint(words[2], 8, 9)
		if err != nil {
			return nil, err
		}
		files = append(files, File{words[0], filepath.Clean(words[1]), fs.FileMode(mode), hand})
	}
	if len(files) == 0 || files[len(files)-1].Target != versionFile {
		return nil, errors.New("the list of files does not end with VERSION")
	}
	return files, nil
}

// Saved is a file as it was before the update.
type Saved struct {
	Target string
	Copy   string // "" when there was none
}

// Disk is the machine's files below Root. A file changes at once or not at all, and is on the
// disk before the next one changes.
type Disk struct {
	Root string
	// before is called before each change, so that a test can stop there, or let the change fail.
	before func(what string) error
	// noSync is for tests that start very many updates: they do not wait for the disk.
	noSync bool
}

func (d *Disk) path(name string) string { return filepath.Join(d.Root, name) }

func (d *Disk) change(what, name string) error {
	if d.before != nil {
		return d.before(what + " " + name)
	}
	return nil
}

// lock makes this the only updater.
func (d *Disk) lock(name string) (unlock func(), err error) {
	f, err := os.OpenFile(d.path(name), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return nil, errors.Join(errors.New("another updater runs"), f.Close())
	}
	return func() { _ = f.Close() }, nil
}

func (d *Disk) read(name string) ([]byte, error) { return os.ReadFile(d.path(name)) }

// readLine returns a file without the space around it, and "" when there is none.
func (d *Disk) readLine(name string) (string, error) {
	raw, err := d.read(name)
	if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	return strings.TrimSpace(string(raw)), err
}

func (d *Disk) readJSON(name string, v any) (found bool, err error) {
	raw, err := d.read(name)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	return true, json.Unmarshal(raw, v)
}

func (d *Disk) writeJSON(name string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return d.write(name, raw)
}

func (d *Disk) write(name string, content []byte) error {
	return d.replace(name, func(f *os.File) error {
		_, err := f.Write(content)
		return err
	})
}

// copy copies a file with its owner, and with its mode when mode is 0.
func (d *Disk) copy(from, to string, mode fs.FileMode) error {
	source, err := d.open(from)
	if err != nil {
		return err
	}
	defer source.Close() //nolint:errcheck // only read
	info, err := source.Stat()
	if err != nil {
		return err
	}
	if mode == 0 {
		mode = info.Mode().Perm()
	}
	owner := info.Sys().(*syscall.Stat_t)
	return d.replace(to, func(f *os.File) error {
		if _, err := io.Copy(f, source); err != nil {
			return err
		}
		return errors.Join(f.Chown(int(owner.Uid), int(owner.Gid)), f.Chmod(mode))
	})
}

// replace writes a new file beside name and gives it the name.
func (d *Disk) replace(name string, fill func(*os.File) error) error {
	if err := d.change("write", name); err != nil {
		return err
	}
	path := d.path(name)
	if err := os.Remove(path + ".new"); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	f, err := os.OpenFile(path+".new", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if err := errors.Join(fill(f), d.sync(f), f.Close()); err != nil {
		return errors.Join(err, os.Remove(path+".new"))
	}
	return d.rename(name+".new", name)
}

func (d *Disk) rename(from, to string) error {
	if err := d.change("rename", to); err != nil {
		return err
	}
	if err := os.Rename(d.path(from), d.path(to)); err != nil {
		return err
	}
	return d.syncDir(filepath.Dir(d.path(to)))
}

// link gives a file a second name. It is no error when there is no file, or when it has the name.
func (d *Disk) link(name, other string) error {
	if err := d.change("link", other); err != nil {
		return err
	}
	if err := os.Link(d.path(name), d.path(other)); err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, fs.ErrExist) {
		return err
	}
	return d.syncDir(filepath.Dir(d.path(other)))
}

func (d *Disk) remove(name string) error {
	if err := d.change("remove", name); err != nil {
		return err
	}
	if err := os.Remove(d.path(name)); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	return d.syncDir(filepath.Dir(d.path(name)))
}

func (d *Disk) makeDir(name string) error { return os.Mkdir(d.path(name), 0o700) }

func (d *Disk) removeAll(name string) error {
	if err := d.change("remove all of", name); err != nil {
		return err
	}
	return os.RemoveAll(d.path(name))
}

func (d *Disk) sync(f *os.File) error {
	if d.noSync {
		return nil
	}
	return f.Sync()
}

func (d *Disk) syncDir(name string) error {
	dir, err := os.Open(name)
	if err != nil {
		return err
	}
	return errors.Join(d.sync(dir), dir.Close())
}

func (d *Disk) missing(name string) (bool, error) {
	_, err := os.Lstat(d.path(name))
	if errors.Is(err, fs.ErrNotExist) {
		return true, nil
	}
	return false, err
}

// same says whether two files have the same content. One that is missing is different.
func (d *Disk) same(a, b string) (bool, error) {
	one, errOne := d.sum(a)
	two, errTwo := d.sum(b)
	if errors.Is(errOne, fs.ErrNotExist) || errors.Is(errTwo, fs.ErrNotExist) {
		return false, nil
	}
	return one == two, errors.Join(errOne, errTwo)
}

func (d *Disk) sum(name string) (sum [sha256.Size]byte, err error) {
	f, err := d.open(name)
	if err != nil {
		return sum, err
	}
	defer f.Close() //nolint:errcheck // only read
	hash := sha256.New()
	_, err = io.Copy(hash, f)
	return [sha256.Size]byte(hash.Sum(nil)), err
}

// open opens a regular file. The database is in a folder of the Hub's user, who must not make
// root read another file.
func (d *Disk) open(name string) (*os.File, error) {
	f, err := os.OpenFile(d.path(name), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	if info, err := f.Stat(); err != nil {
		return nil, errors.Join(err, f.Close())
	} else if !info.Mode().IsRegular() {
		return nil, errors.Join(fmt.Errorf("%s is no regular file", name), f.Close())
	}
	return f, nil
}

// save copies the files into the folder dir.
func (d *Disk) save(targets []string, dir string) (all []Saved, err error) {
	for i, target := range targets {
		file := Saved{Target: target, Copy: filepath.Join(dir, fmt.Sprintf("%d-%s", i, filepath.Base(target)))}
		if err := d.copy(target, file.Copy, 0); errors.Is(err, fs.ErrNotExist) {
			file.Copy = ""
		} else if err != nil {
			return nil, err
		}
		all = append(all, file)
	}
	return all, nil
}

// saveDatabase copies the database, which the Hub has closed, with the changes that are not in
// it yet. A command such as hubd token may still write to it, and then the copies do not belong
// together. So it looks whether they are still the same as the files, and else tries again.
func (d *Disk) saveDatabase(dir string) ([]Saved, error) {
	for range 5 {
		files, err := d.save([]string{database, database + "-wal"}, dir)
		if err != nil {
			return nil, err
		}
		good := true
		for _, f := range files {
			same := false
			if f.Copy == "" {
				same, err = d.missing(f.Target)
			} else {
				same, err = d.same(f.Copy, f.Target)
			}
			if err != nil {
				return nil, err
			}
			good = good && same
		}
		if good {
			// SQLite makes the -shm again from the changes. One of a newer Hub must not stay.
			return append(files, Saved{Target: database + "-shm"}), nil
		}
	}
	return nil, errors.New("another program keeps writing to the database")
}

// putBack makes each file but the database what it was, and the service's program, which is the
// first of them, last. It can be repeated.
func (d *Disk) putBack(files []Saved) error {
	for _, f := range append(slices.Clone(files[1:]), files[0]) {
		if isDatabase(f) {
			continue
		}
		back, err := d.isBack(f)
		switch {
		case err != nil || back: // a full disk must not stop what needs no change
		case f.Copy == "":
			err = d.remove(f.Target)
		default:
			err = d.copy(f.Copy, f.Target, 0)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func isDatabase(f Saved) bool { return strings.HasPrefix(f.Target, database) }

func (d *Disk) isBack(f Saved) (bool, error) {
	if f.Copy == "" {
		return d.missing(f.Target)
	}
	return d.same(f.Copy, f.Target)
}

// databaseBack puts the copy of the database, if files has one, in the place of a newer one. The
// newer one is never deleted: it keeps its changes and gets the name aside. kept says that it did.
// It can be repeated with the same name, and needs no space after its first change.
func (d *Disk) databaseBack(files []Saved, aside string) (kept bool, err error) {
	files = slices.DeleteFunc(slices.Clone(files), func(f Saved) bool { return !isDatabase(f) })
	all := true
	for _, f := range files {
		back, err := d.isBack(f)
		if err != nil {
			return false, err
		}
		all = all && back
	}
	if all {
		return false, nil
	}
	const ready = ".old" // the end of the name of a copy that has yet to take its place
	for _, f := range files {
		if f.Copy != "" {
			if err := d.copy(f.Copy, f.Target+ready, 0); err != nil {
				return false, err
			}
		}
	}
	// The database gets its other name after its changes. When that name is there, the first one
	// may have the copy already.
	if first, err := d.missing(aside); err != nil {
		return false, err
	} else if first {
		for _, end := range []string{"-wal", ""} {
			if err := d.link(database+end, aside+end); err != nil {
				return false, err
			}
		}
	}
	// An old database must never stand beside the changes of a newer one.
	for _, end := range []string{"-wal", "-shm"} {
		if err := d.remove(database + end); err != nil {
			return false, err
		}
	}
	for _, f := range files { // the database is the first
		if f.Copy == "" {
			err = d.remove(f.Target)
		} else {
			err = d.rename(f.Target+ready, f.Target)
		}
		if err != nil {
			return false, err
		}
	}
	return true, nil
}
