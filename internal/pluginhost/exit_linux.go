package pluginhost

import "golang.org/x/sys/unix"

// awaitExit returns when the child process pid has exited, and does not reap it.
func awaitExit(pid int) error {
	for {
		if err := unix.Waitid(unix.P_PID, pid, nil, unix.WEXITED|unix.WNOWAIT, nil); err != unix.EINTR {
			return err
		}
	}
}
