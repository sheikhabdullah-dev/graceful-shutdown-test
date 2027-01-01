//go:build unix

// Command graceful-shutdown-test finds the requests that a web server loses when it is stopped or restarted.
//
// It starts the server many times, sends it SIGTERM while requests are at every stage,
// and reports which clients got no answer, and why.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

const usage = `Usage: graceful-shutdown-test [options] -- <command that starts your server>

Name a route in --url that takes a moment to answer, for example half a second.

Exit code: 0 no request was lost, 1 something went wrong, 2 the test could not run.

Options:
`

type config struct {
	command    []string
	addr       string
	path       string // takes a moment
	ready      string
	upload     string
	stream     string
	signalName string
	signal     syscall.Signal
	grace      time.Duration
	lag        time.Duration
	balancer   time.Duration
	startLimit time.Duration
	count      int
	pid1       bool
	cleanup    string
	cleaning   sync.Mutex
	worked     bool // the server has answered once
}

func main() { os.Exit(start(os.Args[1:], os.Stdout, os.Stderr)) }

func start(args []string, stdout, stderr io.Writer) int {
	c := &config{}
	fs := flag.NewFlagSet("graceful-shutdown-test", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, usage)
		fs.PrintDefaults()
	}
	target := fs.String("url", "http://127.0.0.1:8080/", "address of the server and a route that takes a moment to answer")
	fs.StringVar(&c.ready, "ready", "", "a `route` that answers fast, such as /health (default: the route in --url)")
	fs.StringVar(&c.upload, "upload", "", "a `route` that takes a POST body (default: the route in --url)")
	fs.StringVar(&c.stream, "stream", "", "a `route` with an answer that never ends, such as server-sent events")
	fs.StringVar(&c.signalName, "signal", "TERM", "the signal that stops the server")
	fs.DurationVar(&c.grace, "grace", 30*time.Second, "how long the server may take to stop before it is killed (Kubernetes: 30s, docker stop: 10s)")
	fs.DurationVar(&c.lag, "lag", 0, "how long new connections can still arrive after the signal. They must be answered")
	fs.DurationVar(&c.balancer, "balancer", 60*time.Second, "how long your load balancer keeps idle connections (AWS ALB: 60s). 0 leaves out this check")
	fs.DurationVar(&c.startLimit, "start", 30*time.Second, "how long the server may take to start")
	fs.IntVar(&c.count, "count", 10, "requests at the same time in each check")
	fs.BoolVar(&c.pid1, "pid1", false, "run the server as process 1, as in a container (Linux)")
	fs.StringVar(&c.cleanup, "cleanup", "", "shell `command` to run after each stop, such as docker rm -f web")
	jsonFile := fs.String("json", "", "also write the result to this `file`")
	svgFile := fs.String("svg", "", "draw the requests of the failed checks in this `file`")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	stop := func(err error) int {
		fmt.Fprintln(stderr, "graceful-shutdown-test:", err)
		return 2
	}
	if c.command = fs.Args(); len(c.command) == 0 {
		fs.Usage()
		return 2
	}
	if err := c.complete(*target); err != nil {
		return stop(err)
	}
	if _, err := exec.LookPath(c.command[0]); err != nil {
		return stop(err)
	}

	r, err := c.test(stderr)
	if err != nil {
		return stop(err)
	}
	r.write(stdout)
	if *jsonFile != "" {
		if err := os.WriteFile(*jsonFile, r.json(), 0o644); err != nil {
			return stop(err)
		}
	}
	if *svgFile != "" {
		if err := os.WriteFile(*svgFile, r.drawing(), 0o644); err != nil {
			return stop(err)
		}
	}
	if r.failures() > 0 {
		return 1
	}
	return 0
}

// complete checks the options and fills in what follows from others.
func (c *config) complete(target string) error {
	u, err := url.Parse(target)
	if err != nil {
		return err
	}
	if u.Scheme != "http" || u.Hostname() == "" {
		return errors.New("--url needs an address like http://127.0.0.1:8080/slow. HTTPS is not supported")
	}
	port := u.Port()
	if port == "" {
		port = "80"
	}
	c.addr = net.JoinHostPort(u.Hostname(), port)
	c.path = u.RequestURI()
	for _, p := range []*string{&c.ready, &c.upload} {
		if *p == "" {
			*p = c.path
		}
	}
	for _, p := range []string{c.ready, c.upload, c.stream} {
		if p != "" && (p[0] != '/' || strings.ContainsAny(p, " \r\n")) {
			return fmt.Errorf("%q is not a route: it has to start with /", p)
		}
	}
	c.signalName = strings.TrimPrefix(strings.ToUpper(c.signalName), "SIG")
	sig, ok := signals[c.signalName]
	if !ok {
		names := make([]string, 0, len(signals))
		for name := range signals {
			names = append(names, name)
		}
		slices.Sort(names)
		return fmt.Errorf("--signal is one of %s", strings.Join(names, ", "))
	}
	c.signal = sig
	if c.count < 1 || c.count > 1000 {
		return errors.New("--count is 1 to 1000")
	}
	if c.grace <= 0 || c.lag < 0 || c.balancer < 0 || c.startLimit <= 0 {
		return errors.New("times have to be above 0")
	}
	if c.lag >= c.grace {
		return errors.New("--lag has to be shorter than --grace")
	}
	return nil
}

// test makes all the checks, one after the other.
func (c *config) test(progress io.Writer) (*report, error) {
	r := &report{c: c}
	say := func(text string) { fmt.Fprintln(progress, "...", text) }
	say("a normal run")
	n, err := c.learn()
	if err != nil {
		return nil, err
	}
	r.n = n
	say("stop with nothing running")
	f, err := c.checkIdle()
	if err != nil {
		return nil, err
	}
	r.list = append(r.list, f)
	if f.Level == fail { // every other check would end the same way
		return r, nil
	}
	say("stop with requests running")
	running, fresh, err := c.checkRunning(n)
	if err != nil {
		return nil, err
	}
	r.list = append(r.list, running)
	rest := []struct {
		text string
		when bool
		do   func() (finding, error)
	}{
		{"stop during uploads", true, func() (finding, error) { return c.checkUpload(n) }},
		{"stop while open connections are used", true, func() (finding, error) { return c.checkReuse(n) }},
		{"", true, func() (finding, error) { return fresh, nil }},
		{"stop while a client keeps a connection open", true, func() (finding, error) { return c.checkHeld(n) }},
		{"stop during a stream", c.stream != "", c.checkStream},
		{"wait up to " + span(c.balancer) + " for the server to close an idle connection", c.balancer > 0, func() (finding, error) { return c.checkIdleLimit(n) }},
	}
	for _, check := range rest {
		if !check.when {
			continue
		}
		if check.text != "" {
			say(check.text)
		}
		f, err := check.do()
		if err != nil {
			return nil, err
		}
		r.list = append(r.list, f)
	}
	return r, nil
}
