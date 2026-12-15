//go:build !unix

package store

import (
	"errors"
	"fmt"
	"os"
)

// lockDatabase uses an exclusive create on non-Unix systems. A crash can leave
// the lock file behind; remove <db>.lock after checking no hubd runs.
func lockDatabase(path string) (*os.File, error) {
	name, err := lockPath(path)
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return nil, fmt.Errorf("database %s is already in use by another hubd (or a stale .lock file exists)", path)
	}
	if err != nil {
		return nil, err
	}
	return f, nil
}

func unlockDatabase(f *os.File) error {
	name := f.Name()
	return errors.Join(f.Close(), os.Remove(name))
}
