package main

import (
	"os"
	"os/exec"
	"syscall"
)

// asPID1 starts the command as process 1 of a new PID namespace, as in a container.
// The kernel then ignores every signal that the program has no handler for.
func asPID1(cmd *exec.Cmd) error {
	a := cmd.SysProcAttr
	a.Cloneflags = syscall.CLONE_NEWPID
	if uid := os.Getuid(); uid != 0 {
		a.Cloneflags |= syscall.CLONE_NEWUSER
		a.UidMappings = []syscall.SysProcIDMap{{ContainerID: uid, HostID: uid, Size: 1}}
		a.GidMappings = []syscall.SysProcIDMap{{ContainerID: os.Getgid(), HostID: os.Getgid(), Size: 1}}
	}
	return nil
}
