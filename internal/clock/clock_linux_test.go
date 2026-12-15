//go:build linux

package clock

import (
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestRealAtUsesSuspendCountingTimer(t *testing.T) {
	var pipe [2]int
	if err := unix.Pipe(pipe[:]); err != nil {
		t.Fatal(err)
	}

	oldNow, oldCreate, oldSet := nowWall, createTimer, setTimer
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	nowWall = func() time.Time { return now }

	var clockID, flags, gotFD int
	var spec unix.ItimerSpec
	set := false
	createTimer = func(id, f int) (int, error) {
		clockID, flags = id, f
		return pipe[0], nil
	}
	setTimer = func(fd, _ int, value, _ *unix.ItimerSpec) error {
		gotFD, spec, set = fd, *value, true
		return nil
	}

	wait := 5 * time.Second
	ch := (Real{}).At(now.Add(wait))
	used := timers
	t.Cleanup(func() {
		if used.done != nil {
			_ = unix.Close(pipe[1])
			<-used.done
		}
		_ = unix.Close(pipe[0])
		nowWall, createTimer, setTimer = oldNow, oldCreate, oldSet
		timers = &suspendTimers{fd: -1}
	})

	if clockID != unix.CLOCK_BOOTTIME {
		t.Fatalf("timer clock is %d, want CLOCK_BOOTTIME (%d)", clockID, unix.CLOCK_BOOTTIME)
	}
	if flags&unix.TFD_CLOEXEC == 0 {
		t.Errorf("timerfd flags %#x do not include TFD_CLOEXEC", flags)
	}
	if !set || gotFD != pipe[0] {
		t.Fatalf("timer was not armed on fd %d (armed=%v, got %d)", pipe[0], set, gotFD)
	}
	want := unix.NsecToTimespec(int64(wait))
	if spec.Value != want {
		t.Errorf("timer delay is %v, want %v", spec.Value, want)
	}

	now = now.Add(wait)
	if _, err := unix.Write(pipe[1], []byte{1}); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-ch:
		if !got.Equal(now) {
			t.Errorf("At sent %v, want %v", got, now)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("At did not receive from the timer")
	}
}
