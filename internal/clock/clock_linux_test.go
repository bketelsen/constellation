//go:build linux

package clock

import (
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

type pipeTimer struct {
	pipe           [2]int
	clockID, flags int
	gotFD          int
	spec           unix.ItimerSpec
	armed          bool
}

// usePipeTimer replaces the timerfd with a pipe the test can signal by hand.
func usePipeTimer(t *testing.T) (*time.Time, *pipeTimer) {
	t.Helper()
	var pipe [2]int
	if err := unix.Pipe(pipe[:]); err != nil {
		t.Fatal(err)
	}
	oldNow, oldCreate, oldSet := nowWall, createTimer, setTimer
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	nowWall = func() time.Time { return now }
	h := &pipeTimer{pipe: pipe}
	createTimer = func(id, f int) (int, error) {
		h.clockID, h.flags = id, f
		return pipe[0], nil
	}
	setTimer = func(fd, _ int, value, _ *unix.ItimerSpec) error {
		h.gotFD, h.spec, h.armed = fd, *value, true
		return nil
	}
	t.Cleanup(func() {
		used := timers
		_ = unix.Close(pipe[1])
		if used.done != nil {
			<-used.done
		}
		_ = unix.Close(pipe[0])
		nowWall, createTimer, setTimer = oldNow, oldCreate, oldSet
		timers = &suspendTimers{fd: -1}
	})
	return &now, h
}

func TestRealAtUsesSuspendCountingTimer(t *testing.T) {
	now, h := usePipeTimer(t)
	wait := 5 * time.Second
	ch := (Real{}).At(now.Add(wait))

	if h.clockID != unix.CLOCK_BOOTTIME {
		t.Fatalf("timer clock is %d, want CLOCK_BOOTTIME (%d)", h.clockID, unix.CLOCK_BOOTTIME)
	}
	if h.flags&unix.TFD_CLOEXEC == 0 {
		t.Errorf("timerfd flags %#x do not include TFD_CLOEXEC", h.flags)
	}
	if !h.armed || h.gotFD != h.pipe[0] {
		t.Fatalf("timer was not armed on fd %d (armed=%v, got %d)", h.pipe[0], h.armed, h.gotFD)
	}
	want := unix.NsecToTimespec(int64(wait))
	if h.spec.Value != want {
		t.Errorf("timer delay is %v, want %v", h.spec.Value, want)
	}

	*now = now.Add(wait)
	if _, err := unix.Write(h.pipe[1], []byte{1}); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-ch:
		if !got.Equal(*now) {
			t.Errorf("At sent %v, want %v", got, *now)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("At did not receive from the timer")
	}
}

func TestRealAtFiresWhenDeadlinePassesBeforeArm(t *testing.T) {
	now, h := usePipeTimer(t)
	wait := 5 * time.Second
	deadline := now.Add(wait)
	// The clock reaches the deadline while the timer is being set up, after
	// the early check in after and before armLocked arms the timerfd.
	createTimer = func(id, f int) (int, error) {
		h.clockID, h.flags = id, f
		*now = deadline
		return h.pipe[0], nil
	}

	ch := (Real{}).At(deadline)
	select {
	case got := <-ch:
		if !got.Equal(deadline) {
			t.Errorf("At sent %v, want %v", got, deadline)
		}
	default:
		t.Fatal("a deadline that became due before arming did not fire")
	}
	if h.clockID != unix.CLOCK_BOOTTIME {
		t.Errorf("timer clock is %d, want CLOCK_BOOTTIME (%d)", h.clockID, unix.CLOCK_BOOTTIME)
	}
	if h.spec.Value != (unix.Timespec{}) {
		t.Errorf("timer is still armed for %v after its only waiter fired", h.spec.Value)
	}
}

func TestRealAtRechecksAfterArm(t *testing.T) {
	t.Run("fires overdue waiter", func(t *testing.T) {
		now, h := usePipeTimer(t)
		wait := 5 * time.Second
		deadline := now.Add(wait)
		arms := 0
		// The clock jumps past the deadline after the final read and while the
		// timerfd is being armed, so the stale relative delay would start from
		// the later time.
		setTimer = func(fd, _ int, value, _ *unix.ItimerSpec) error {
			h.gotFD, h.spec, h.armed = fd, *value, true
			arms++
			if arms == 1 {
				*now = deadline
			}
			return nil
		}

		ch := (Real{}).At(deadline)
		select {
		case got := <-ch:
			if !got.Equal(deadline) {
				t.Errorf("At sent %v, want %v", got, deadline)
			}
		default:
			t.Fatal("a waiter that became overdue while the timer was armed did not fire")
		}
		if arms != 2 {
			t.Errorf("timer was armed %d times, want 2 including the disarm", arms)
		}
		if h.spec.Value != (unix.Timespec{}) {
			t.Errorf("timer is still armed for %v after its only waiter fired", h.spec.Value)
		}
	})

	t.Run("rearms remaining waiter", func(t *testing.T) {
		now, h := usePipeTimer(t)
		first := now.Add(5 * time.Second)
		second := now.Add(10 * time.Second)
		arms := 0
		setTimer = func(fd, _ int, value, _ *unix.ItimerSpec) error {
			h.gotFD, h.spec, h.armed = fd, *value, true
			arms++
			if arms == 2 {
				*now = first
			}
			return nil
		}

		firstCh := (Real{}).At(first)
		secondCh := (Real{}).At(second)
		select {
		case got := <-firstCh:
			if !got.Equal(first) {
				t.Errorf("first At sent %v, want %v", got, first)
			}
		default:
			t.Fatal("the first waiter did not fire after the clock jumped past its deadline while arming")
		}
		select {
		case got := <-secondCh:
			t.Fatalf("second At sent %v early", got)
		default:
		}
		want := unix.NsecToTimespec(int64(second.Sub(first)))
		if h.spec.Value != want {
			t.Errorf("timer delay after rearm is %v, want %v", h.spec.Value, want)
		}
	})
}
