//go:build !linux

package session

import (
	"errors"
	"os/exec"
	"time"
)

// supervisor exists only on Linux: no other system here has a way to find
// every process that a session has left behind.
type supervisor struct{ *exec.Cmd }

func newSupervisor([]string, time.Duration, []byte) (*supervisor, error) {
	return nil, errors.New("sessions need Linux, where the runner can stop every process that the agent started")
}

func checkKeyHandoff([]string) error { return nil } // newSupervisor refuses

func (*supervisor) start() error          { return nil }
func (*supervisor) stop()                 {}
func (*supervisor) wait() (string, error) { return "", nil }
