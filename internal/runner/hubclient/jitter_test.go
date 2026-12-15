package hubclient

import (
	"testing"
	"time"
)

func TestRetryDelayStaysWithinTheBackoff(t *testing.T) {
	if got := retryDelay(0); got != 0 {
		t.Errorf("retryDelay(0) = %s, want 0", got)
	}
	for _, backoff := range []time.Duration{time.Second, 4 * time.Second, 30 * time.Second} {
		for range 100 {
			got := retryDelay(backoff)
			if got < backoff/2 || got > backoff {
				t.Fatalf("retryDelay(%s) = %s, want between %s and %s", backoff, got, backoff/2, backoff)
			}
		}
	}
}
