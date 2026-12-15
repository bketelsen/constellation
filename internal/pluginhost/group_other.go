//go:build !unix

package pluginhost

import (
	"errors"
	"os/exec"
)

func startGroup(*exec.Cmd) error { return errors.New("plugins need a Unix system") }

func killGroup(*exec.Cmd) {}
