//go:build unix

package main

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

// shot is one request of a check. Times count from the signal.
type shot struct {
	Start  time.Duration `json:"start_ns"`
	End    time.Duration `json:"end_ns"`
	Result result        `json:"result"`
	Status int           `json:"status,omitempty"`
	Begun  bool          `json:"answer_had_started,omitempty"` // when the signal came
}

// finding is the outcome of one check.
type finding struct {
	ID     string        `json:"id"`
	Level  string        `json:"level"` // PASS, FAIL, NOTE or SKIP
	Name   string        `json:"name"`
	Text   string        `json:"text"`
	Why    string        `json:"why,omitempty"`
	Fix    string        `json:"fix,omitempty"`
	Exit   time.Duration `json:"stopped_after_ns,omitempty"`
	Killed bool          `json:"killed,omitempty"`
	Shots  []shot        `json:"requests,omitempty"`
}

const (
	pass = "PASS"
	fail = "FAIL"
	note = "NOTE"
	skip = "SKIP"
)

// normal is how the server behaves without a signal.
type normal struct {
	ready, main, upload reply
	total               time.Duration // of the main request
	noUpload            string        // why uploads can't be tested
}

const fast = 40 * time.Millisecond

// learn makes each kind of request once without a signal.
func (c *config) learn() (*normal, error) {
	s, err := c.launch()
	if err != nil {
		return nil, err
	}
	defer s.stop()
	n := &normal{}
	ask := func(path string) (r reply, took time.Duration, err error) {
		l, err := dial(c.addr)
		if err != nil {
			return r, 0, err
		}
		defer l.Close()
		begin := time.Now()
		l.get(path)
		r = l.read("GET", c.startLimit)
		if !r.whole {
			return r, 0, fmt.Errorf("no complete answer from http://%s%s, even without a signal", c.addr, path)
		}
		return r, r.done.Sub(begin), nil
	}
	if n.ready, _, err = ask(c.ready); err != nil {
		return nil, err
	}
	if _, _, err = ask(c.path); err != nil { // the first request can be slow
		return nil, err
	}
	if n.main, n.total, err = ask(c.path); err != nil {
		return nil, err
	}
	if n.main.status >= 500 {
		return nil, fmt.Errorf("http://%s%s answers %d, even without a signal", c.addr, c.path, n.main.status)
	}
	l, err := dial(c.addr)
	if err != nil {
		return nil, err
	}
	defer l.Close()
	sh := c.sendUpload(l, nil)
	n.upload = sh.reply
	switch {
	case sh.early:
		n.noUpload = fmt.Sprintf("the server answers POST %s (status %d) before it has the whole body", c.upload, n.upload.status)
	case !n.upload.whole:
		n.noUpload = fmt.Sprintf("POST %s gets no complete answer, even without a signal", c.upload)
	case n.upload.status >= 400:
		n.noUpload = fmt.Sprintf("POST %s answers %d", c.upload, n.upload.status)
	}
	return n, nil
}

type uploaded struct {
	reply
	early bool
}

const uploadSize = 4000

// sendUpload sends half a body, waits for half to return, then sends the rest.
func (c *config) sendUpload(l *link, half func()) uploaded {
	body := strings.Repeat("x", uploadSize)
	l.Write([]byte(l.head("POST", c.upload, uploadSize) + body[:uploadSize/2]))
	if half != nil {
		half()
	}
	time.Sleep(200 * time.Millisecond)
	l.SetReadDeadline(time.Now().Add(time.Millisecond))
	_, err := l.in.Peek(1)
	early := err == nil
	l.Write([]byte(body[uploadSize/2:]))
	return uploaded{l.read("POST", c.patience()), early}
}

// patience is longer than any answer that can still come.
func (c *config) patience() time.Duration { return c.grace + 5*time.Second }

// shots collects the requests of one run.
type shots struct {
	sync.Mutex
	sync.WaitGroup
	s    *server
	list []timed
}

type timed struct {
	begin time.Time
	reply
	result
}

func (ss *shots) add(begin time.Time, r reply, res result) {
	ss.Lock()
	defer ss.Unlock()
	ss.list = append(ss.list, timed{begin, r, res})
}

// relative gives the requests with times counted from the signal. After the run only.
func (ss *shots) relative() []shot {
	out := make([]shot, 0, len(ss.list))
	for _, t := range ss.list {
		at := ss.s.signalAt
		res := t.result
		if res == dropped && ss.s.killed && !t.done.Before(at.Add(ss.s.c.grace)) {
			res = unanswered
		}
		out = append(out, shot{
			Start: t.begin.Sub(at), End: t.done.Sub(at), Result: res, Status: t.status,
			Begun: !t.first.IsZero() && t.first.Before(at),
		})
	}
	slices.SortFunc(out, func(a, b shot) int { return int(a.Start - b.Start) })
	return out
}

// run starts the server, lets before set up the connections, sends the signal and waits for the end.
func (c *config) run(before func(s *server) error, after func(s *server)) (*server, error) {
	s, err := c.launch()
	if err != nil {
		return nil, err
	}
	defer s.stop()
	if err := before(s); err != nil {
		return nil, err
	}
	select {
	case <-s.exited:
		return nil, fmt.Errorf("the server stopped before the signal\n%s", s.out.String())
	default:
	}
	if err := s.signal(); err != nil {
		return nil, err
	}
	if after != nil {
		after(s)
	}
	<-s.exited
	return s, nil
}

// idle: nothing is running when the signal comes.
func (c *config) checkIdle() (finding, error) {
	f := finding{ID: "idle", Name: "stops when nothing is running"}
	s, err := c.run(func(*server) error { return nil }, nil)
	if err != nil {
		return f, err
	}
	f.Exit, f.Killed = s.took(), s.killed
	sig, bySignal := endedBySignal(s.cmd)
	switch {
	case s.killed:
		f.Level = fail
		f.Text = "the server " + s.ending()
		f.Why, f.Fix = c.ignored(s)
	case len(s.orphans) > 0:
		f.Level = note
		f.Text = fmt.Sprintf("the started process ended %s after the signal while the server was still running", span(s.took()))
		f.Why = fmt.Sprintf("%q did not get the signal, or did not stop in time", clip(s.orphans[len(s.orphans)-1].command, 60))
	case s.bare && bySignal:
		f.Level = note
		f.Text = "the server " + s.ending()
		f.Why = "a request that is running dies with it, and the first process of a container can ignore the signal instead. Use --pid1 to test that"
	case bySignal && sig != c.signal || !bySignal && (s.cmd.ProcessState.ExitCode() != 0 && s.cmd.ProcessState.ExitCode() != 128+int(c.signal)):
		f.Level = note
		f.Text = "the server " + s.ending()
		f.Why = "container platforms show this as a crash"
	default:
		f.Level = pass
		f.Text = s.ending()
	}
	return f, nil
}

// ignored explains why a server did not react to the signal at all.
func (c *config) ignored(s *server) (why, fix string) {
	name := c.command[0]
	if i := strings.LastIndexByte(name, '/'); i >= 0 {
		name = name[i+1:]
	}
	container := name == "docker" || name == "podman"
	if len(s.children) > 0 && !container {
		child := clip(s.children[len(s.children)-1].command, 60)
		why = fmt.Sprintf("the signal went to %q, and it did not stop, or did not pass the signal on to %q", name, child)
		if s.bare {
			why = fmt.Sprintf("the signal went to %q, which has no handler and did not pass it on to %q", name, child)
		}
		return why, "start the server itself, not through a shell or package script. In a shell script, use exec. In a Dockerfile, use CMD [\"program\", \"argument\"]"
	}
	if c.pid1 || container {
		return "the first process of a container ignores SIG" + c.signalName + " unless the program stops itself in a handler",
			"stop the server in a handler for SIG" + c.signalName + ", or run the container with an init such as docker run --init"
	}
	return "the program catches or blocks SIG" + c.signalName + " but does not stop",
		"stop the server in the handler, then exit"
}

// running: requests at every stage are running when the signal comes, and new ones keep arriving.
func (c *config) checkRunning(n *normal) (running, fresh finding, err error) {
	running = finding{ID: "running", Name: "finishes running requests"}
	fresh = finding{ID: "new", Name: "new connections after the signal"}
	slow := n.total >= fast
	var ours, theirs shots
	s, err := c.run(func(s *server) error {
		ours.s, theirs.s = s, s
		if !slow {
			return nil
		}
		links, err := open(c, c.count)
		if err != nil {
			return err
		}
		begin := time.Now()
		for i, l := range links {
			ours.Add(1)
			go func() {
				defer ours.Done()
				defer l.Close()
				time.Sleep(n.total * 85 / 100 * time.Duration(i) / time.Duration(len(links)))
				at := time.Now()
				l.get(c.path)
				r := l.read("GET", c.patience())
				ours.add(at, r, r.compare(n.main))
			}()
		}
		time.Sleep(time.Until(begin.Add(n.total * 9 / 10)))
		return nil
	}, func(s *server) {
		until := s.signalAt.Add(max(c.lag, min(n.total+time.Second, c.grace/2)))
		for time.Now().Before(until) {
			if at := time.Now(); !c.visit(&theirs, n) {
				theirs.add(at, reply{done: time.Now()}, refused)
				if c.lag == 0 {
					break
				}
			}
			time.Sleep(50 * time.Millisecond)
		}
		theirs.Wait()
		ours.Wait()
	})
	if err != nil {
		return
	}
	running.Exit, running.Killed = s.took(), s.killed
	fresh.Exit, fresh.Killed = s.took(), s.killed
	running.Shots, fresh.Shots = ours.relative(), theirs.relative()
	if !slow {
		running.Level = skip
		running.Text = fmt.Sprintf("GET %s answers in %s, too fast to be caught running. Name a slower route in --url", c.path, span(n.total))
	} else {
		c.judgeRunning(&running, s)
	}
	c.judgeNew(&fresh)
	return
}

func (c *config) judgeRunning(f *finding, s *server) {
	lost := count(f.Shots)
	if lost == 0 {
		f.Level = pass
		f.Text = fmt.Sprintf("all %d were answered", len(f.Shots))
		return
	}
	f.Level = fail
	f.Text = lostText(f.Shots)
	f.Why, f.Fix = c.whyLost(s, f.Shots)
}

// whyLost explains lost requests by how the server ended.
func (c *config) whyLost(s *server, list []shot) (why, fix string) {
	_, bySignal := endedBySignal(s.cmd)
	var last time.Duration
	status := 0
	for _, r := range list {
		if r.Result.lost() {
			last = max(last, r.End)
		}
		if r.Result == failed {
			status = r.Status
		}
	}
	switch {
	case status > 0:
		return fmt.Sprintf("the server answered %d after the signal", status), "let the requests finish that are already running"
	case len(s.orphans) > 0:
		return fmt.Sprintf("the started process ended %s after the signal while %q was still running. A container ends with its first process", span(s.took()), clip(s.orphans[len(s.orphans)-1].command, 60)),
			"start the server itself, not through a shell or package script. Use --pid1 to test it as the first process of a container"
	case s.killed:
		return "the server " + s.ending(), "finish the running requests, then exit. Give up on the last ones before the grace period ends"
	case s.bare && bySignal:
		return "the server " + s.ending(), "on SIG" + c.signalName + ", stop taking new connections, let the running requests finish, then exit"
	case last < s.took()-100*time.Millisecond:
		return fmt.Sprintf("the server closed these connections itself and ended only %s after the signal", span(s.took())),
			"let running requests finish before you close their connections. This includes requests that wait for a free worker"
	}
	return "the server " + s.ending() + ", without waiting for them", "wait for the running requests before you exit, and check the time limit of your server's shutdown"
}

func (c *config) judgeNew(f *finding) {
	first := time.Duration(-1)
	bad, no := 0, time.Duration(-1)
	for _, r := range f.Shots {
		if r.Result != answered && first < 0 {
			first = r.Start
		}
		switch {
		case r.Result == refused && no < 0:
			no = r.Start
		case r.Result.lost() && r.Result != refused:
			bad++
		}
	}
	const fix = "keep serving for a few seconds after the signal, or let the platform wait before it sends the signal (Kubernetes: a preStop sleep)"
	switch {
	case c.lag > 0 && first >= 0 && first < c.lag:
		f.Level = fail
		f.Text = fmt.Sprintf("the first one failed %s after the signal, but they can arrive for %s", span(first), span(c.lag))
		f.Why, f.Fix = "load balancers keep sending for a moment after the signal", fix
	case bad == 1 && no >= 0 || bad == 0 && first >= 0:
		f.Level = note
		f.Text = fmt.Sprintf("refused from %s after the signal", span(no))
		if bad == 1 {
			f.Text = fmt.Sprintf("1 was lost when the server stopped listening, and they are refused from %s after the signal", span(no))
		}
		f.Why = "normal, but a load balancer may still send requests then. Use --lag 5s to test for that"
	case bad > 0:
		f.Level = fail
		f.Text = fmt.Sprintf("%d of %d were accepted and then lost: %s", bad, len(f.Shots), kinds(f.Shots, refused))
		f.Why, f.Fix = "the server still lets clients connect but no longer answers them", "close the listening socket first, or keep answering until you do"
	default:
		f.Level = pass
		f.Text = fmt.Sprintf("all %d were answered", len(f.Shots))
	}
}

// visit makes one request on a new connection. It returns false if the server takes none.
func (c *config) visit(to *shots, n *normal) bool {
	at := time.Now()
	l, err := dial(c.addr)
	if err != nil {
		return false
	}
	to.Add(1)
	go func() {
		defer to.Done()
		defer l.Close()
		l.get(c.ready)
		r := l.read("GET", c.patience())
		to.add(at, r, r.compare(n.ready))
	}()
	return true
}

// upload: clients are in the middle of sending a body when the signal comes.
func (c *config) checkUpload(n *normal) (finding, error) {
	f := finding{ID: "upload", Name: "takes uploads to the end"}
	if n.noUpload != "" {
		f.Level, f.Text = skip, n.noUpload+". Name a route that takes a body in --upload"
		return f, nil
	}
	var ss shots
	var ready sync.WaitGroup
	s, err := c.run(func(s *server) error {
		ss.s = s
		links, err := open(c, c.count)
		if err != nil {
			return err
		}
		for _, l := range links {
			ss.Add(1)
			ready.Add(1)
			go func() {
				defer ss.Done()
				defer l.Close()
				at := time.Now()
				r := c.sendUpload(l, func() { time.Sleep(100 * time.Millisecond); ready.Done() })
				ss.add(at, r.reply, r.compare(n.upload))
			}()
		}
		ready.Wait()
		return nil
	}, func(*server) { ss.Wait() })
	if err != nil {
		return f, err
	}
	f.Exit, f.Killed, f.Shots = s.took(), s.killed, ss.relative()
	c.judgeRunning(&f, s)
	return f, nil
}

// reuse: clients use connections that were open before the signal. One half sends requests
// all the time, the other half sends one request shortly after the signal.
func (c *config) checkReuse(n *normal) (finding, error) {
	f := finding{ID: "reuse", Name: "open connections after the signal"}
	if !n.ready.keepAlive {
		f.Level, f.Text = skip, "the server closes each connection after one answer"
		return f, nil
	}
	pauses := []time.Duration{0, 2, 5, 10, 20, 50, 100, 200, 500, 1000}
	var ss shots
	s, err := c.run(func(s *server) error {
		ss.s = s
		links, err := open(c, 2*c.count)
		if err != nil {
			return err
		}
		for _, l := range links {
			l.get(c.ready)
			if r := l.read("GET", c.startLimit); !r.whole {
				return fmt.Errorf("no answer on one of %d open connections, even without a signal", len(links))
			}
		}
		if n.total >= fast { // one running request keeps the server busy
			visitor, err := dial(c.addr)
			if err != nil {
				return err
			}
			ss.Add(1)
			go func() {
				defer ss.Done()
				defer visitor.Close()
				visitor.get(c.path)
				visitor.read("GET", c.patience())
			}()
		}
		for i, l := range links {
			ss.Add(1)
			go func() {
				defer ss.Done()
				defer l.Close()
				if i%2 == 0 {
					c.keepAsking(l, &ss, n, time.Duration(3+i)*time.Millisecond)
					return
				}
				for !s.signalled() {
					time.Sleep(200 * time.Microsecond)
				}
				time.Sleep(pauses[i/2%len(pauses)] * time.Millisecond)
				c.askOnce(l, &ss, n)
			}()
		}
		time.Sleep(50 * time.Millisecond)
		return nil
	}, func(*server) { ss.Wait() })
	if err != nil {
		return f, err
	}
	f.Exit, f.Killed, f.Shots = s.took(), s.killed, ss.relative()
	lost := count(f.Shots)
	if s.killed {
		f.Level = fail
		f.Text = fmt.Sprintf("clients that keep sending requests kept the server running until it was killed after %s", span(c.grace))
		f.Why = "the server goes on answering on open connections and never ends them"
		f.Fix = "answer with Connection: close after the signal, and close connections that wait for the next request"
		return f, nil
	}
	if lost == 0 {
		f.Level = pass
		f.Text = fmt.Sprintf("all %d were answered or closed in time", len(f.Shots))
		return f, nil
	}
	if crossed(f.Shots) {
		f.Level = note
		f.Text = fmt.Sprintf("%d of %d were lost at the moment the server closed the connection", lost, len(f.Shots))
		f.Why = "the request and the close crossed on the way. Only a server that first answers with Connection: close avoids this"
		return f, nil
	}
	f.Level = fail
	f.Text = lostText(f.Shots)
	f.Why = "the server " + s.ending() + ", and clients still saw these connections as open"
	f.Fix = "answer with Connection: close after the signal, and close connections that wait for the next request"
	return f, nil
}

// crossed reports whether the few lost requests were sent in the same moment as the server
// closed the connection. That can happen to any server that closes idle connections.
func crossed(list []shot) bool {
	for _, s := range list {
		if s.Result.lost() && (s.Result != dropped || s.End-s.Start > 20*time.Millisecond) {
			return false
		}
	}
	return count(list)*2 <= len(list)
}

// askOnce returns false when the connection can't be used again.
func (c *config) askOnce(l *link, ss *shots, n *normal) bool {
	at := time.Now()
	if l.gone() {
		ss.add(at, reply{done: at}, closed)
		return false
	}
	l.get(c.ready)
	r := l.read("GET", c.patience())
	ss.add(at, r, r.compare(n.ready))
	return r.keepAlive && r.whole
}

// keepAsking sends requests until the server closes the connection. It records the last one.
func (c *config) keepAsking(l *link, ss *shots, n *normal, pause time.Duration) {
	var mine shots
	for c.askOnce(l, &mine, n) {
		time.Sleep(pause)
	}
	last := mine.list[len(mine.list)-1]
	ss.add(last.begin, last.reply, last.result)
}

func (s *server) signalled() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.signalAt.IsZero()
}

// held: a client keeps a connection open and sends nothing.
func (c *config) checkHeld(n *normal) (finding, error) {
	return c.hold(finding{ID: "held", Name: "stops while a client keeps a connection open"}, c.ready, n.ready.keepAlive,
		"the server closes each connection after one answer",
		"close connections that wait for the next request when the signal comes")
}

// stream: a client reads an answer that never ends.
func (c *config) checkStream() (finding, error) {
	return c.hold(finding{ID: "stream", Name: "stops while a client reads an endless stream"}, c.stream, true, "",
		"end the streams when the signal comes, so that clients can connect to another server")
}

func (c *config) hold(f finding, path string, possible bool, otherwise, fix string) (finding, error) {
	if !possible {
		f.Level, f.Text = skip, otherwise
		return f, nil
	}
	var l *link
	s, err := c.run(func(*server) (err error) {
		if l, err = dial(c.addr); err != nil {
			return err
		}
		l.get(path)
		if f.ID == "held" {
			l.read("GET", c.startLimit)
			return nil
		}
		l.SetReadDeadline(time.Now().Add(c.startLimit))
		if _, err := l.in.Peek(1); err != nil {
			return fmt.Errorf("no answer from http://%s%s", c.addr, path)
		}
		time.Sleep(100 * time.Millisecond)
		return nil
	}, nil)
	if l != nil {
		defer l.Close()
	}
	if err != nil {
		return f, err
	}
	f.Exit, f.Killed = s.took(), s.killed
	switch {
	case s.killed:
		f.Level, f.Text = fail, "the server "+s.ending()
		f.Why, f.Fix = "it waits for the client to leave, and everything else that is running dies with it", fix
	case s.took() > 3*time.Second:
		f.Level, f.Text = note, fmt.Sprintf("the server waited %s", span(s.took()))
		f.Why = "each restart takes this much longer while a client is connected"
	default:
		f.Level, f.Text = pass, s.ending()
	}
	return f, nil
}

// idleLimit: the server closes an idle connection earlier than the load balancer does.
func (c *config) checkIdleLimit(n *normal) (finding, error) {
	f := finding{ID: "idle-limit", Name: fmt.Sprintf("keeps idle connections longer than the load balancer (%s)", span(c.balancer))}
	if !n.ready.keepAlive {
		f.Level, f.Text = skip, "the server closes each connection after one answer"
		return f, nil
	}
	s, err := c.launch()
	if err != nil {
		return f, err
	}
	defer s.stop()
	l, err := dial(c.addr)
	if err != nil {
		return f, err
	}
	defer l.Close()
	l.get(c.ready)
	l.read("GET", c.startLimit)
	begin := time.Now()
	l.SetReadDeadline(begin.Add(c.balancer + 500*time.Millisecond))
	_, err = l.in.Peek(1)
	kept := time.Since(begin)
	if kept > c.balancer {
		f.Level, f.Text = pass, "still open after "+span(kept)
		return f, nil
	}
	f.Level = fail
	f.Text = fmt.Sprintf("the server closes them after %s", span(kept))
	f.Why = "a load balancer can send a request at the moment the server closes the connection, and answers 502"
	f.Fix = fmt.Sprintf("set the keep-alive timeout of the server above %s, or that of the load balancer below %s", span(c.balancer), span(kept))
	return f, nil
}

func open(c *config, n int) ([]*link, error) {
	links := make([]*link, n)
	for i := range links {
		l, err := dial(c.addr)
		if err != nil {
			return nil, err
		}
		links[i] = l
	}
	return links, nil
}

func count(list []shot) (lost int) {
	for _, s := range list {
		if s.Result.lost() {
			lost++
		}
	}
	return
}

func lostText(list []shot) string {
	return fmt.Sprintf("%d of %d were lost: %s", count(list), len(list), kinds(list, ""))
}

// kinds counts the ways in which requests were lost.
func kinds(list []shot, except result) string {
	var parts []string
	for _, r := range []result{dropped, unanswered, cut, short, failed, refused} {
		n := 0
		for _, s := range list {
			if s.Result == r {
				n++
			}
		}
		if n > 0 && r != except {
			parts = append(parts, fmt.Sprintf("%d %s", n, r))
		}
	}
	return strings.Join(parts, ", ")
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-3]) + "..."
	}
	return s
}
