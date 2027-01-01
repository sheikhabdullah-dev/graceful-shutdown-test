//go:build unix

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

type report struct {
	c    *config
	n    *normal
	list []finding
}

func (r *report) failures() (n int) {
	for _, f := range r.list {
		if f.Level == fail {
			n++
		}
	}
	return
}

func (r *report) write(w io.Writer) {
	fmt.Fprintf(w, "%s\nSIG%s, %s to stop. GET %s normally takes %s.\n\n", strings.Join(r.c.command, " "), r.c.signalName, span(r.c.grace), r.c.path, span(r.n.total))
	for _, f := range r.list {
		fmt.Fprintf(w, "%s  %s\n      %s\n", f.Level, f.Name, f.Text)
		if f.Why != "" {
			fmt.Fprintf(w, "      why: %s\n", f.Why)
		}
		if f.Fix != "" {
			fmt.Fprintf(w, "      fix: %s\n", f.Fix)
		}
	}
	fmt.Fprintln(w)
	switch n := r.failures(); {
	case n > 0 && len(r.list) == 1:
		fmt.Fprintln(w, "The other checks need a server that stops, so they were left out.")
	case n == 0:
		fmt.Fprintln(w, "No problem found.")
	case n == 1:
		fmt.Fprintln(w, "1 problem found.")
	default:
		fmt.Fprintf(w, "%d problems found.\n", n)
	}
}

func (r *report) json() []byte {
	data, _ := json.MarshalIndent(map[string]any{
		"command": r.c.command, "signal": "SIG" + r.c.signalName, "grace_ns": r.c.grace,
		"normal_request_ns": r.n.total, "problems": r.failures(), "checks": r.list,
	}, "", "  ")
	return append(data, '\n')
}
