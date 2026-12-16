package updater

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"time"
)

// Systemd is the machine's systemd.
type Systemd struct{}

// Stop waits until the unit has stopped.
func (Systemd) Stop(ctx context.Context, unit string) error { return systemctl(ctx, "stop", unit) }

// Start starts the unit, also when systemd has given up on it.
func (Systemd) Start(ctx context.Context, unit string) error {
	_ = systemctl(ctx, "reset-failed", unit) // it fails for a unit that has not failed
	return systemctl(ctx, "start", unit)
}

// Reload reads the units again.
func (Systemd) Reload(ctx context.Context) error { return systemctl(ctx, "daemon-reload") }

// Active says whether the unit runs.
func (Systemd) Active(ctx context.Context, unit string) (bool, error) {
	err := systemctl(ctx, "is-active", "--quiet", unit)
	if exit, ok := errors.AsType[*exec.ExitError](err); ok && exit.ExitCode() > 0 {
		return false, nil
	}
	return err == nil, err
}

func systemctl(ctx context.Context, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "systemctl", args...).CombinedOutput(); err != nil {
		return fmt.Errorf("systemctl %s: %w: %s", args[0], err, bytes.TrimSpace(out))
	}
	return nil
}
