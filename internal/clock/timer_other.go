//go:build !linux

package clock

import "time"

// after waits on Go's timer, which on systems without CLOCK_BOOTTIME does not
// count suspend time. Linux uses timerfd on CLOCK_BOOTTIME instead.
func after(t time.Time) <-chan time.Time {
	return time.After(time.Until(t))
}
