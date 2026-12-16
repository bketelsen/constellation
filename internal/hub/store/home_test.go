package store

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/bketelsen/constellation/internal/clock"
)

// restless goes on by a minute each time that somebody asks for the time.
type restless struct{ *clock.Fake }

func (c restless) Now() time.Time {
	defer c.Advance(time.Minute)
	return c.Fake.Now()
}

// Whether the Hub drains is judged at the time that the answer names.
func TestHomeIsFromOneTime(t *testing.T) {
	begin := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	c := restless{clock.NewFake(begin)}
	s, err := Open(t.Context(), filepath.Join(t.TempDir(), "hub.db"), c)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close() //nolint:errcheck // the test is over
	if _, err := s.StartDrain(t.Context(), "update", 10*time.Minute); err != nil {
		t.Fatal(err)
	}
	for range 20 {
		h, err := s.Home(t.Context(), 10)
		if err != nil {
			t.Fatal(err)
		}
		if h.Draining != h.At.Before(h.Drain.Until) {
			t.Errorf("at %v the drain until %v is on: %v", h.At, h.Drain.Until, h.Draining)
		}
	}
}
