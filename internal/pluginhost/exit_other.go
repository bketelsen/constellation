//go:build !linux && !darwin && !dragonfly && !freebsd && !netbsd && !openbsd

package pluginhost

import "errors"

// awaitExit cannot see an exit here without reaping the process.
func awaitExit(int) error { return errors.ErrUnsupported }
