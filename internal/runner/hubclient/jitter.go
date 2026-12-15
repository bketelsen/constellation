package hubclient

import (
	"math/rand/v2"
	"time"
)

// retryDelay returns the wait before a reconnect attempt: a random value
// between half and all of backoff, so that many runners do not dial together.
func retryDelay(backoff time.Duration) time.Duration {
	half := backoff / 2
	if half <= 0 {
		return backoff
	}
	return half + time.Duration(rand.Int64N(int64(half)+1))
}
