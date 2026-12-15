//go:build unix

package store

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// lockDatabase takes a non-blocking exclusive flock on <db>.lock. The kernel
// releases it when the process exits, so a crash never leaves a stale lock.
func lockDatabase(path string) (*os.File, error) {
	name, err := lockPath(path)
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(name, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, fmt.Errorf("database %s is already in use by another hubd", path)
		}
		return nil, err
	}
	return f, nil
}

func unlockDatabase(f *os.File) error {
	return errors.Join(syscall.Flock(int(f.Fd()), syscall.LOCK_UN), f.Close())
}
