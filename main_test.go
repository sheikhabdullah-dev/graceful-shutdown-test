//go:build unix

package main

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

var testserver string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "gst")
	if err != nil {
		panic(err)
	}
	testserver = filepath.Join(dir, "testserver")
	if out, err := exec.Command("go", "build", "-o", testserver, "./testserver").CombinedOutput(); err != nil {
		panic(string(out))
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

type outcome struct {
	code   int
	out    string
	errOut string
	checks map[string]finding
	svg    []byte
}

// try tests the test server with one mistake.
func try(t *testing.T, mode, route string, options ...string) outcome {
	t.Helper()
	addr := freeAddr(t)
	return tool(t, addr, route, options, testserver, addr, mode)
}

func tool(t *testing.T, addr, route string, options []string, command ...string) (o outcome) {
	t.Helper()
	dir := t.TempDir()
	args := []string{"--url", "http://" + addr + route, "--ready", "/fast", "--upload", "/upload",
		"--grace", "3s", "--balancer", "0", "--json", dir + "/r.json", "--svg", dir + "/r.svg"}
	args = append(append(append(args, options...), "--"), command...)
	var out, errOut bytes.Buffer
	o.code = start(args, &out, &errOut)
	o.out, o.errOut = out.String(), errOut.String()
	var r struct{ Checks []finding }
	if data, err := os.ReadFile(dir + "/r.json"); err == nil {
		if err := json.Unmarshal(data, &r); err != nil {
			t.Error(err)
		}
	}
	o.checks = map[string]finding{}
	for _, f := range r.Checks {
		o.checks[f.ID] = f
	}
	o.svg, _ = os.ReadFile(dir + "/r.svg")
	return o
}

func TestPlantedMistakes(t *testing.T) {
	for _, tt := range []struct {
		mode, route string
		options     []string
		fails       string // the checks that have to fail, and no others
		says        string // part of the report
	}{
		{"good", "/slow", []string{"--stream", "/events"}, "", "No problem found."},
		{"good", "/body", nil, "", "all 10 were answered"},
		{"good", "/old", nil, "", "all 10 were answered"},
		{"exit-now", "/slow", nil, "running upload", "without waiting for them"},
		{"impatient", "/slow", nil, "running upload", "check the time limit of your server's shutdown"},
		{"ignore", "/slow", nil, "idle", "catches or blocks SIGTERM but does not stop"},
		{"held", "/slow", []string{"--stream", "/events"}, "reuse held stream", "clients that keep sending requests kept the server running"},
		{"stream", "/slow", []string{"--stream", "/events"}, "stream", "end the streams when the signal comes"},
		{"deaf", "/slow", nil, "upload reuse", "still saw these connections as open"},
		{"backlog", "/slow", nil, "new", "no longer answers them"},
		{"503", "/slow", nil, "running", "the server answered 503 after the signal"},
		{"cut", "/body", nil, "running", "cut off in the middle"},
		{"short", "/old", nil, "running", "cut off, and the client cannot tell"},
		{"upload", "/slow", nil, "upload", "the server closed these connections itself"},
		{"linger", "/slow", []string{"--grace", "10s"}, "", "the server waited 3.2s"},
		{"crash", "/slow", nil, "", "exited with code 3"},
		{"raise", "/slow", nil, "", "PASS  stops when nothing is running\n      ended "},
		{"idle-limit", "/slow", []string{"--balancer", "1s"}, "idle-limit", "the server closes them after 3"},
		{"good", "/slow", []string{"--balancer", "500ms"}, "", "still open after"},
		{"good", "/slow", []string{"--lag", "500ms"}, "new", "but they can arrive for 500ms"},
		{"serve-on", "/slow", []string{"--lag", "500ms"}, "", "No problem found."},
		{"good", "/slow", []string{"--signal", "sigquit"}, "", "SIGQUIT, 3.0s to stop"},
	} {
		t.Run(strings.Trim(tt.mode+" "+tt.route+" "+strings.Join(tt.options, " "), " "), func(t *testing.T) {
			t.Parallel()
			o := try(t, tt.mode, tt.route, tt.options...)
			var fails []string
			for _, id := range []string{"idle", "running", "upload", "reuse", "new", "held", "stream", "idle-limit"} {
				if o.checks[id].Level == fail {
					fails = append(fails, id)
				}
			}
			if got := strings.Join(fails, " "); got != tt.fails {
				t.Errorf("failed checks: %q, want %q", got, tt.fails)
			}
			if !strings.Contains(o.out, tt.says) {
				t.Errorf("the report does not say %q", tt.says)
			}
			want := 0
			if tt.fails != "" {
				want = 1
			}
			if o.code != want {
				t.Errorf("exit code %d, want %d", o.code, want)
			}
			if t.Failed() {
				t.Log(o.out, o.errOut)
			}
		})
	}
}

func TestShellKeepsTheSignal(t *testing.T) {
	t.Parallel()
	addr := freeAddr(t)
	o := tool(t, addr, "/slow", nil, "sh", "-c", testserver+" "+addr+" good; true")
	if o.checks["running"].Level != fail || !strings.Contains(o.checks["running"].Why, "was still running. A container ends with its first process") {
		t.Error(o.out, o.errOut)
	}
}

func TestProcess1(t *testing.T) {
	if runtime.GOOS != "linux" {
		addr := freeAddr(t)
		if o := tool(t, addr, "/slow", []string{"--pid1"}, testserver, addr, "good"); o.code != 2 || !strings.Contains(o.errOut, "Linux only") {
			t.Error(o.code, o.errOut)
		}
		return
	}
	cmd := exec.Command("true")
	ownGroup(cmd)
	if asPID1(cmd); cmd.Run() != nil {
		t.Skip("no PID namespaces here")
	}
	t.Parallel()
	addr := freeAddr(t)
	o := tool(t, addr, "/slow", []string{"--pid1"}, "sh", "-c", testserver+" "+addr+" good; true")
	if f := o.checks["idle"]; f.Level != fail || !strings.Contains(f.Why, `the signal went to "sh", which has no handler and did not pass it on`) || len(o.checks) != 1 {
		t.Error(o.out, o.errOut)
	}
	if o := try(t, "good", "/slow", "--pid1"); o.code != 0 {
		t.Error(o.out, o.errOut)
	}
	addr = freeAddr(t)
	o = tool(t, addr, "/slow", []string{"--pid1"}, "sh", "-c", "trap : TERM; "+testserver+" "+addr+" good & while :; do wait; done")
	if f := o.checks["idle"]; f.Level != fail {
		t.Error(o.out, o.errOut)
	}
}

// After the first refusal, later clients still count when new connections have to be answered.
func TestLagCountsEachClient(t *testing.T) {
	t.Parallel()
	o := try(t, "good", "/slow", "--lag", "500ms")
	refusals := 0
	for _, s := range o.checks["new"].Shots {
		if s.Result == refused {
			refusals++
		}
	}
	if refusals < 5 {
		t.Errorf("%d refused", refusals)
	}
}

func TestSkips(t *testing.T) {
	t.Parallel()
	o := try(t, "good", "/fast", "--upload", "/missing", "--ready", "/old")
	for id, text := range map[string]string{
		"running": "too fast to be caught running",
		"upload":  "POST /missing answers 404",
		"reuse":   "closes each connection after one answer",
		"held":    "closes each connection after one answer",
	} {
		if f := o.checks[id]; f.Level != skip || !strings.Contains(f.Text, text) {
			t.Errorf("%s: %s %q", id, f.Level, f.Text)
		}
	}
	if o.code != 0 {
		t.Error(o.out, o.errOut)
	}
	if f := try(t, "good", "/fast", "--upload", "/early").checks["upload"]; f.Level != skip || !strings.Contains(f.Text, "before it has the whole body") {
		t.Errorf("%s %q", f.Level, f.Text)
	}
}

func TestCannotRun(t *testing.T) {
	t.Parallel()
	addr := freeAddr(t)
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	for _, tt := range []struct {
		args []string
		says string
	}{
		{nil, "Usage:"},
		{[]string{"--url", "https://localhost/", "--", "true"}, "HTTPS is not supported"},
		{[]string{"--signal", "KILL", "--", "true"}, "--signal is one of"},
		{[]string{"--count", "0", "--", "true"}, "--count is 1 to 1000"},
		{[]string{"--ready", "health", "--", "true"}, "is not a route"},
		{[]string{"--lag", "30s", "--", "true"}, "--lag has to be shorter"},
		{[]string{"--grace", "0", "--", "true"}, "times have to be above 0"},
		{[]string{"--", "no-such-program-here"}, "no-such-program-here"},
		{[]string{"--url", "http://" + addr, "--", "sh", "-c", "echo my reason; exit 1"}, "my reason"},
		{[]string{"--url", "http://" + addr, "--start", "300ms", "--", "sleep", "9"}, "no answer from"},
		{[]string{"--url", "http://" + busy.Addr().String(), "--", "sleep", "9"}, "something else already listens"},
	} {
		var out, errOut bytes.Buffer
		if code := start(tt.args, &out, &errOut); code != 2 || !strings.Contains(errOut.String(), tt.says) {
			t.Errorf("%v: exit code %d, %s", tt.args, code, errOut.String())
		}
	}
}

// Every run has to end with the whole family of processes gone.
func TestLeavesNothingBehind(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	addr := freeAddr(t)
	tool(t, addr, "/slow", []string{"--cleanup", "echo x >> " + dir + "/cleaned"}, "sh", "-c", testserver+" "+addr+" ignore & wait")
	out, err := exec.Command("ps", "-A", "-o", "args=").Output()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), addr) {
		t.Error("a server is still running")
	}
	if cleaned, _ := os.ReadFile(dir + "/cleaned"); len(cleaned) < 4 {
		t.Errorf("--cleanup ran %d times", len(cleaned)/2)
	}
}

// The second start fails once, as with a port or a container name that is not free yet.
func TestStartsAgain(t *testing.T) {
	t.Parallel()
	addr, dir := freeAddr(t), t.TempDir()
	script := `cd ` + dir + `; echo x >> starts; [ "$(grep -c x starts)" = 2 ] && exit 1; exec ` + testserver + ` ` + addr + ` good`
	if o := tool(t, addr, "/slow", nil, "sh", "-c", script); o.code != 0 {
		t.Error(o.out, o.errOut)
	}
}

func TestDrawing(t *testing.T) {
	t.Parallel()
	o := try(t, "exit-now", "/slow")
	if bytes.Contains(o.svg, []byte("new connections")) {
		t.Error("a check that did not fail is in the picture")
	}
	d := xml.NewDecoder(bytes.NewReader(o.svg))
	red := 0
	for {
		tok, err := d.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if e, ok := tok.(xml.StartElement); ok && e.Name.Local == "rect" {
			for _, a := range e.Attr {
				if a.Name.Local == "fill" && a.Value == "#cf222e" {
					red++
				}
				if a.Name.Local == "width" && strings.HasPrefix(a.Value, "-") {
					t.Error("a bar with a negative width")
				}
			}
		}
	}
	if red < 21 { // the legend, 10 requests and 10 uploads
		t.Errorf("%d red bars", red)
	}
}

// A client can notice much later that the server is gone. The bar ends with the server.
func TestBarEndsWithTheServer(t *testing.T) {
	var b strings.Builder
	ms := time.Millisecond
	panel(&b, finding{Exit: 10 * ms, Shots: []shot{{Start: -100 * ms, End: 500 * ms, Result: dropped}}}, "TERM", 0)
	var x, y, width int
	_, rest, _ := strings.Cut(b.String(), "<rect ")
	if _, err := fmt.Sscanf(rest, `x="%d" y="%d" width="%d"`, &x, &y, &width); err != nil || x+width > 800 {
		t.Error(x+width, err)
	}
}

func TestCompare(t *testing.T) {
	now := time.Now()
	ok := reply{status: 200, length: 10, framed: true, first: now, whole: true}
	with := func(change func(*reply)) reply { r := ok; change(&r); return r }
	for _, tt := range []struct {
		r, normal reply
		want      result
	}{
		{ok, ok, answered},
		{reply{}, ok, dropped},
		{with(func(r *reply) { r.whole = false }), ok, cut},
		{with(func(r *reply) { r.status = 503 }), ok, failed},
		{with(func(r *reply) { r.status = 500 }), with(func(r *reply) { r.status = 500 }), answered},
		{with(func(r *reply) { r.framed = false; r.length = 3 }), ok, short},
		{with(func(r *reply) { r.framed = false }), ok, answered},
		{with(func(r *reply) { r.length = 3 }), ok, answered}, // the protocol says it is whole
	} {
		if got := tt.r.compare(tt.normal); got != tt.want {
			t.Errorf("%+v: %q, want %q", tt.r, got, tt.want)
		}
	}
}

func TestCrossed(t *testing.T) {
	ms := time.Millisecond
	quick, slow, good := shot{End: 2 * ms, Result: dropped}, shot{End: 90 * ms, Result: dropped}, shot{Result: answered}
	for i, tt := range []struct {
		list []shot
		want bool
	}{
		{[]shot{quick, good, good, good}, true},
		{[]shot{quick, quick, quick, good}, false},
		{[]shot{slow, good, good, good}, false},
		{[]shot{{End: ms, Result: cut}, good, good, good}, false},
	} {
		if crossed(tt.list) != tt.want {
			t.Error(i)
		}
	}
}

func TestSpan(t *testing.T) {
	for d, want := range map[time.Duration]string{0: "0ms", 40 * time.Millisecond: "40ms", 1500 * time.Millisecond: "1.5s", 30 * time.Second: "30s"} {
		if got := span(d); got != want {
			t.Error(fmt.Sprint(d), got)
		}
	}
}
