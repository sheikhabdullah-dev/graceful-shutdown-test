package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// handles reports whether a process has a handler for a signal. known is false if that can't be seen.
func handles(pid int, sig syscall.Signal) (yes, known bool) {
	status, _ := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	_, rest, _ := strings.Cut(string(status), "\nSigCgt:")
	mask, err := strconv.ParseUint(strings.TrimSpace(strings.SplitN(rest, "\n", 2)[0]), 16, 64)
	return mask&(1<<(uint(sig)-1)) != 0, err == nil
}
