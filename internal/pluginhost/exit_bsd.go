//go:build darwin || dragonfly || freebsd || netbsd || openbsd

package pluginhost

import "golang.org/x/sys/unix"

// awaitExit returns when the child process pid has exited, and does not reap it.
func awaitExit(pid int) error {
	queue, err := unix.Kqueue()
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(queue) }()
	var exit unix.Kevent_t
	unix.SetKevent(&exit, pid, unix.EVFILT_PROC, unix.EV_ADD|unix.EV_ONESHOT)
	exit.Fflags = unix.NOTE_EXIT
	for {
		switch _, err := unix.Kevent(queue, []unix.Kevent_t{exit}, make([]unix.Kevent_t, 1), nil); err {
		case unix.EINTR:
		case unix.ESRCH: // it is a child that nobody reaped, so it has exited
			return nil
		default:
			return err
		}
	}
}
