//go:build unix

package main

import (
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// tail keeps the end of what the server prints.
type tail struct {
	sync.Mutex
	b []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.Lock()
	defer t.Unlock()
	t.b = append(t.b, p...)
	if len(t.b) > 4000 {
		t.b = t.b[len(t.b)-4000:]
	}
	return len(p), nil
}

func (t *tail) String() string {
	t.Lock()
	defer t.Unlock()
	return strings.TrimSpace(string(t.b))
}

// server is one run of the command under test.
type server struct {
	c      *config
	cmd    *exec.Cmd
	out    tail
	exited chan struct{}

	mu       sync.Mutex
	children []process
	orphans  []process // set if the server was still listening when the started process ended
	bare     bool      // the started process surely has no handler for the signal
	end      time.Time
	signalAt time.Time
	killed   bool // still running at the end of the grace period
}

// launch starts the command and waits until it answers. A server that has worked before
// gets more than one try, because the port or the container name can take a moment to be free.
func (c *config) launch() (s *server, err error) {
	for try := 0; ; try++ {
		if s, err = c.launchOnce(); err == nil {
			c.worked = true
			return s, nil
		}
		if !c.worked || try == 4 {
			return nil, err
		}
		time.Sleep(time.Second)
	}
}

func (c *config) launchOnce() (*server, error) {
	if !waitFor(5*time.Second, 200*time.Millisecond, func() bool { return !listening(c.addr) }) {
		return nil, fmt.Errorf("something else already listens on %s", c.addr)
	}
	s := &server{c: c, exited: make(chan struct{})}
	s.cmd = exec.Command(c.command[0], c.command[1:]...)
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	s.cmd.Stdout, s.cmd.Stderr = w, w
	ownGroup(s.cmd)
	if c.pid1 {
		if err := asPID1(s.cmd); err != nil {
			return nil, err
		}
	}
	err = s.cmd.Start()
	w.Close()
	if err != nil {
		r.Close()
		if c.pid1 {
			err = fmt.Errorf("%w (--pid1 needs user namespaces or root)", err)
		}
		return nil, err
	}
	go func() { io.Copy(&s.out, r); r.Close() }()
	go s.watch()
	ready := waitFor(c.startLimit, 20*time.Millisecond, func() bool {
		select {
		case <-s.exited:
			return true
		default:
		}
		l, err := dial(c.addr)
		if err != nil {
			return false
		}
		defer l.Close()
		l.get(c.ready)
		return !l.read("GET", 5*time.Second).first.IsZero()
	})
	select {
	case <-s.exited:
		return nil, fmt.Errorf("the server stopped before it answered\n%s", s.out.String())
	default:
	}
	if !ready {
		s.stop()
		return nil, fmt.Errorf("no answer from http://%s%s after %s\n%s", c.addr, c.ready, c.startLimit, s.out.String())
	}
	s.mu.Lock()
	s.children = group(s.cmd.Process.Pid)
	s.mu.Unlock()
	return s, nil
}

// watch waits for the end of the process. Like a container, it takes everything else down with it.
func (s *server) watch() {
	s.cmd.Wait()
	s.mu.Lock()
	s.end = time.Now()
	if !s.signalAt.IsZero() && len(s.children) > 0 && listening(s.c.addr) {
		for _, p := range s.children {
			if alive(p.pid) {
				s.orphans = append(s.orphans, p)
			}
		}
	}
	s.mu.Unlock()
	killGroup(s.cmd.Process.Pid)
	close(s.exited)
}

// signal asks the server to stop and kills it at the end of the grace period.
func (s *server) signal() error {
	s.mu.Lock()
	yes, known := handles(s.cmd.Process.Pid, s.c.signal)
	s.bare = known && !yes
	s.signalAt = time.Now()
	s.mu.Unlock()
	time.AfterFunc(s.c.grace, func() {
		select {
		case <-s.exited:
		default:
			s.mu.Lock()
			s.killed = true
			s.mu.Unlock()
			killGroup(s.cmd.Process.Pid)
			s.c.clean()
		}
	})
	return sendSignal(s.cmd, s.c.signal)
}

// stop ends the run, whatever state it is in.
func (s *server) stop() {
	killGroup(s.cmd.Process.Pid)
	<-s.exited
	s.c.clean()
}

// clean runs the user's command, one at a time.
func (c *config) clean() {
	c.cleaning.Lock()
	defer c.cleaning.Unlock()
	if c.cleanup != "" {
		exec.Command("sh", "-c", c.cleanup).Run()
	}
}

func (s *server) took() time.Duration { return s.end.Sub(s.signalAt) }

// ending says how the process ended. Only after exited is closed.
func (s *server) ending() string {
	sig, bySignal := endedBySignal(s.cmd)
	switch {
	case s.killed:
		return fmt.Sprintf("was still running after %s and was killed", span(s.c.grace))
	case len(s.orphans) > 0:
		return fmt.Sprintf("ended %s after SIG%s, and took the program it had started down with it", span(s.took()), s.c.signalName)
	case s.bare && bySignal:
		return fmt.Sprintf("has no handler for SIG%s and died %s after it", s.c.signalName, span(s.took()))
	case bySignal && sig == s.c.signal:
		return fmt.Sprintf("ended %s after SIG%s", span(s.took()), s.c.signalName)
	case bySignal:
		return fmt.Sprintf("died of %s %s after SIG%s", sig, span(s.took()), s.c.signalName)
	}
	return fmt.Sprintf("exited with code %d, %s after SIG%s", s.cmd.ProcessState.ExitCode(), span(s.took()), s.c.signalName)
}

func listening(addr string) bool {
	c, err := net.DialTimeout("tcp", addr, time.Second)
	if err == nil {
		c.Close()
	}
	return err == nil
}

func waitFor(limit, pause time.Duration, ok func() bool) bool {
	for end := time.Now().Add(limit); time.Now().Before(end); time.Sleep(pause) {
		if ok() {
			return true
		}
	}
	return false
}

// span writes a duration the way people read it.
func span(d time.Duration) string {
	switch {
	case d >= 10*time.Second:
		return fmt.Sprintf("%.0fs", d.Seconds())
	case d >= time.Second:
		return fmt.Sprintf("%.1fs", d.Seconds())
	}
	return fmt.Sprintf("%dms", d.Milliseconds())
}
