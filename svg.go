//go:build unix

package main

import (
	"fmt"
	"html"
	"slices"
	"strings"
	"time"
)

const (
	svgWidth = 860
	barLeft  = 30
	barRight = 830
	barStep  = 11
	maxLanes = 24
)

// drawing shows each request as a bar on a time line around the signal. If a check
// failed, it leaves out those that did not.
func (r *report) drawing() []byte {
	failed := slices.ContainsFunc(r.list, func(f finding) bool { return f.Level == fail && len(f.Shots) > 0 })
	var b strings.Builder
	y := 92
	for _, f := range r.list {
		if len(f.Shots) == 0 || failed && f.Level != fail {
			continue
		}
		y = panel(&b, f, r.c.signalName, y)
	}
	title := clip(strings.Join(r.c.command, " "), 90)
	var s strings.Builder
	fmt.Fprintf(&s, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" font-family="ui-sans-serif, system-ui, sans-serif" font-size="14">
<rect width="%d" height="%d" rx="10" fill="#ffffff" stroke="#d0d7de"/>
<text x="%d" y="34" font-weight="700" font-size="16" fill="#24292f">%s</text>
<rect x="%d" y="50" width="22" height="8" rx="3" fill="#2da44e"/><text x="%d" y="59" fill="#57606a" font-size="13">answered</text>
<rect x="%d" y="50" width="22" height="8" rx="3" fill="#cf222e"/><text x="%d" y="59" fill="#57606a" font-size="13">lost</text>
<rect x="%d" y="50" width="22" height="8" rx="3" fill="#8c959f"/><text x="%d" y="59" fill="#57606a" font-size="13">connection closed before the request</text>
`, svgWidth, y, svgWidth, y, barLeft, html.EscapeString(title), barLeft, barLeft+30, barLeft+120, barLeft+150, barLeft+210, barLeft+240)
	s.WriteString(b.String())
	s.WriteString("</svg>\n")
	return []byte(s.String())
}

// panel draws one check and returns where the next one starts.
func panel(b *strings.Builder, f finding, signal string, y int) int {
	list := slices.Clone(f.Shots)
	from, to := time.Duration(0), 20*time.Millisecond
	for i, s := range list {
		if s.Result == dropped && s.Start < f.Exit { // the client may notice it later
			list[i].End = min(s.End, f.Exit)
		}
		from, to = min(from, s.Start), max(to, list[i].End)
	}
	to = max(to, min(f.Exit, 2*to))
	from -= (to - from) / 50
	x := func(d time.Duration) int {
		return barLeft + int(float64(barRight-barLeft)*float64(d-from)/float64(to-from))
	}
	color := map[string]string{fail: "#cf222e", pass: "#1a7f37"}[f.Level]
	if color == "" {
		color = "#57606a"
	}
	fmt.Fprintf(b, `<text x="%d" y="%d" font-weight="600" fill="%s">%s</text><text x="%d" y="%d" fill="#24292f" font-size="13">%s</text>`+"\n",
		barLeft, y+8, color, html.EscapeString(f.Name), barLeft, y+27, html.EscapeString(f.Text))
	top := y + 54
	var lanes []int // where the last bar of each lane ends
	for _, s := range list {
		left := x(s.Start)
		right := max(x(s.End), left+7)
		lane := slices.IndexFunc(lanes, func(end int) bool { return end+3 <= left })
		if lane < 0 {
			if len(lanes) == maxLanes {
				continue
			}
			lane = len(lanes)
			lanes = append(lanes, 0)
		}
		lanes[lane] = right
		fill := "#2da44e"
		if s.Result == closed {
			fill = "#8c959f"
		}
		if s.Result.lost() {
			fill = "#cf222e"
		}
		fmt.Fprintf(b, `<rect x="%d" y="%d" width="%d" height="7" rx="3" fill="%s"><title>%s</title></rect>`+"\n",
			left, top+lane*barStep, right-left, fill, html.EscapeString(string(s.Result)))
	}
	bottom := top + barStep*len(lanes)
	line := func(d time.Duration, y int, label, color string) {
		anchor := "middle"
		if x(d) < 120 {
			anchor = "start"
		} else if x(d) > svgWidth-120 {
			anchor = "end"
		}
		fmt.Fprintf(b, `<path d="M%d %d V%d" stroke="%s" stroke-width="2" stroke-dasharray="5 4"/><text x="%d" y="%d" font-size="12" font-weight="600" fill="%s" text-anchor="%s">%s</text>`+"\n",
			x(d), top-6, bottom+2, color, x(d), y, color, anchor, label)
	}
	line(0, top-10, "SIG"+signal, "#0969da")
	if f.Exit <= to {
		line(f.Exit, bottom+15, "server gone after "+span(f.Exit), "#57606a")
	}
	return bottom + 44
}
