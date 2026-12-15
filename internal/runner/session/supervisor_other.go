//go:build !linux

package session

import (
	"errors"
	"os"
	"os/exec"
)

// supervisor exists only on Linux: no other system here has a way to find
// every process that a session has left behind.
type supervisor struct {
	*exec.Cmd
	stopping, report *os.File
	theirs           []*os.File
}

var errNeedsLinux = errors.New("sessions need Linux, where the runner can stop every process that the agent started")

// HideProcess fails where no session can run.
func HideProcess() error { return errNeedsLinux }

func newSupervisor([]string, []byte) (*supervisor, error) { return nil, errNeedsLinux }

func (*supervisor) connect() (*os.File, *os.File, error) { return nil, nil, errNeedsLinux }

func checkKeyHandoff([]string) error { return nil } // newSupervisor refuses

func (*supervisor) start() error          { return nil }
func (*supervisor) stop()                 {}
func (*supervisor) wait() (string, error) { return "", nil }
