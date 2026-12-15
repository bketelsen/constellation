// Package clock lets the Hub and the runner tell time through an interface, so
// tests move leases and heartbeats along without waiting.
package clock

import (
	"sync"
	"time"
)

// Clock is the time source of anything with a deadline.
type Clock interface {
	Now() time.Time
	// At returns a channel that receives once the clock reaches t, at once when
	// it already has. Naming the instant, not a duration, leaves no gap between
	// reading the clock and starting to wait.
	At(t time.Time) <-chan time.Time
}

// Real is the system clock.
type Real struct{}

// Now returns time.Now.
func (Real) Now() time.Time { return time.Now() }

// At waits on a timer that counts suspend time where the system has one
// (CLOCK_BOOTTIME on Linux), so a deadline passes while the machine sleeps.
func (Real) At(t time.Time) <-chan time.Time { return after(t) }

// Fake is a Clock for tests that moves only when Advance is called.
type Fake struct {
	mu      sync.Mutex
	now     time.Time
	waiters []waiter
}

type waiter struct {
	at time.Time
	ch chan time.Time
}

// NewFake returns a Fake that stands at now.
func NewFake(now time.Time) *Fake { return &Fake{now: now} }

// Now returns the instant the clock stands at.
func (f *Fake) Now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

// At returns a channel that receives when Advance reaches t.
func (f *Fake) At(t time.Time) <-chan time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	w := waiter{t, make(chan time.Time, 1)}
	f.waiters = append(f.waiters, w)
	f.fire()
	return w.ch
}

// Advance moves the clock by d and wakes every waiter whose time has come.
func (f *Fake) Advance(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.now = f.now.Add(d)
	f.fire()
}

func (f *Fake) fire() {
	left := f.waiters[:0]
	for _, w := range f.waiters {
		if w.at.After(f.now) {
			left = append(left, w)
		} else {
			w.ch <- f.now
		}
	}
	f.waiters = left
}
