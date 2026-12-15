//go:build linux

package clock

import (
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// The timer uses CLOCK_BOOTTIME, which keeps counting while a Linux machine is
// suspended. Go's time.After runs on CLOCK_MONOTONIC, which stops during
// suspend, so a deadline set before a sleep would fire late after it.
var (
	nowWall     = time.Now
	createTimer = unix.TimerfdCreate
	setTimer    = unix.TimerfdSettime
)

type timerWaiter struct {
	at time.Time
	ch chan time.Time
}

// suspendTimers shares one timerfd between every At call, so abandoned waits
// (a new heartbeat or event replaces an old wait) do not each hold an fd.
type suspendTimers struct {
	mu      sync.Mutex
	fd      int
	waiters []timerWaiter
	done    chan struct{}
}

var timers = &suspendTimers{fd: -1}

func after(t time.Time) <-chan time.Time {
	ch := make(chan time.Time, 1)
	now := nowWall().Round(0)
	at := t.Round(0)
	if !at.After(now) {
		ch <- now
		return ch
	}
	timers.mu.Lock()
	defer timers.mu.Unlock()
	if timers.fd < 0 {
		fd, err := createTimer(unix.CLOCK_BOOTTIME, unix.TFD_CLOEXEC)
		if err != nil {
			return time.After(at.Sub(now))
		}
		timers.fd = fd
		timers.done = make(chan struct{})
		go timers.run()
	}
	timers.waiters = append(timers.waiters, timerWaiter{at, ch})
	if err := timers.armLocked(); err != nil {
		timers.waiters = timers.waiters[:len(timers.waiters)-1]
		return time.After(at.Sub(now))
	}
	return ch
}

// armLocked sets the timerfd to the earliest waiter, or disarms it. The caller
// holds s.mu.
func (s *suspendTimers) armLocked() error {
	var earliest time.Time
	for _, w := range s.waiters {
		if earliest.IsZero() || w.at.Before(earliest) {
			earliest = w.at
		}
	}
	var spec unix.ItimerSpec
	if !earliest.IsZero() {
		if delay := earliest.Sub(nowWall().Round(0)); delay > 0 {
			spec.Value = unix.NsecToTimespec(int64(delay))
		}
	}
	return setTimer(s.fd, 0, &spec, nil)
}

func (s *suspendTimers) run() {
	defer close(s.done)
	var buf [8]byte
	for {
		n, err := unix.Read(s.fd, buf[:])
		if err != nil {
			if err == unix.EINTR {
				continue
			}
			return
		}
		if n == 0 {
			return
		}
		s.mu.Lock()
		now := nowWall().Round(0)
		keep := s.waiters[:0]
		for _, w := range s.waiters {
			if w.at.After(now) {
				keep = append(keep, w)
			} else {
				w.ch <- now
			}
		}
		s.waiters = keep
		_ = s.armLocked()
		s.mu.Unlock()
	}
}
