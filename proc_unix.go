//go:build unix

package main

import (
	"os/exec"
	"strconv"
	"strings"
	"syscall"
)

var signals = map[string]syscall.Signal{
	"TERM": syscall.SIGTERM, "INT": syscall.SIGINT, "QUIT": syscall.SIGQUIT,
	"HUP": syscall.SIGHUP, "USR1": syscall.SIGUSR1, "USR2": syscall.SIGUSR2, "WINCH": syscall.SIGWINCH,
}

// ownGroup lets killGroup reach the programs that the command starts.
func ownGroup(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }

// sendSignal reaches only the process that was started, as a container runtime does.
func sendSignal(cmd *exec.Cmd, sig syscall.Signal) error {
	return syscall.Kill(cmd.Process.Pid, sig)
}

func killGroup(pid int) { syscall.Kill(-pid, syscall.SIGKILL) }

func alive(pid int) bool { return syscall.Kill(pid, 0) == nil }

func endedBySignal(cmd *exec.Cmd) (syscall.Signal, bool) {
	ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus)
	return ws.Signal(), ok && ws.Signaled()
}

type process struct {
	pid     int
	command string
}

// group lists the programs that the command has started and that are still running.
func group(leader int) []process {
	out, err := exec.Command("ps", "-A", "-o", "pid=,pgid=,stat=,args=").Output()
	if err != nil {
		return nil
	}
	var list []process
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) < 4 || strings.HasPrefix(f[2], "Z") {
			continue
		}
		pid, _ := strconv.Atoi(f[0])
		pgid, _ := strconv.Atoi(f[1])
		if pgid == leader && pid != leader {
			list = append(list, process{pid, strings.Join(f[3:], " ")})
		}
	}
	return list
}
