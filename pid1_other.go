//go:build unix && !linux

package main

import (
	"errors"
	"os/exec"
)

func asPID1(*exec.Cmd) error { return errors.New("--pid1 works on Linux only") }
