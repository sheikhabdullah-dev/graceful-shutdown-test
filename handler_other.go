//go:build unix && !linux

package main

import "syscall"

// handles can't see the handlers of another process here.
func handles(int, syscall.Signal) (yes, known bool) { return false, false }
