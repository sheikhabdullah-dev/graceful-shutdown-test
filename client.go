//go:build unix

package main

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

// result says what a client saw of one request.
type result string

const (
	answered   result = "answered"
	failed     result = "with an error answer" // a 5xx that a normal run does not give
	cut        result = "cut off in the middle"
	short      result = "cut off, and the client cannot tell"
	dropped    result = "without an answer" // the connection was closed after the request was sent
	refused    result = "refused"           // no new connection possible
	closed     result = "closed in time"
	unanswered result = "waiting until the kill"
)

func (r result) lost() bool { return r != answered && r != closed }

type reply struct {
	status    int
	length    int
	framed    bool // the protocol shows where the body ends
	keepAlive bool
	first     time.Time // first byte of the answer, zero if there was none
	done      time.Time
	whole     bool
}

// link is one connection to the server.
type link struct {
	net.Conn
	in   *bufio.Reader
	host string
}

func dial(addr string) (*link, error) {
	c, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		return nil, err
	}
	return &link{c, bufio.NewReader(c), addr}, nil
}

func (l *link) head(method, path string, length int) string {
	s := fmt.Sprintf("%s %s HTTP/1.1\r\nHost: %s\r\nUser-Agent: graceful-shutdown-test\r\nAccept: */*\r\n", method, path, l.host)
	if method != "GET" {
		s += fmt.Sprintf("Content-Type: application/octet-stream\r\nContent-Length: %d\r\n", length)
	}
	return s + "\r\n"
}

func (l *link) get(path string) { io.WriteString(l, l.head("GET", path, 0)) }

// gone reports whether the server has already closed the connection, so that a client
// would notice and use another one.
func (l *link) gone() bool {
	l.SetReadDeadline(time.Now().Add(time.Millisecond))
	_, err := l.in.Peek(1)
	e, ok := err.(net.Error)
	return err != nil && !(ok && e.Timeout())
}

// read waits for the whole answer.
func (l *link) read(method string, limit time.Duration) (r reply) {
	l.SetReadDeadline(time.Now().Add(limit))
	defer func() { r.done = time.Now() }()
	if _, err := l.in.Peek(1); err != nil {
		return r
	}
	r.first = time.Now()
	resp, err := http.ReadResponse(l.in, &http.Request{Method: method})
	for err == nil && resp.StatusCode < 200 && resp.StatusCode != 101 {
		resp, err = http.ReadResponse(l.in, &http.Request{Method: method})
	}
	if err != nil {
		return r
	}
	r.status = resp.StatusCode
	r.framed = resp.ContentLength >= 0 || len(resp.TransferEncoding) > 0
	n, err := io.Copy(io.Discard, resp.Body)
	r.length, r.whole = int(n), err == nil
	r.keepAlive = r.framed && !resp.Close && !strings.EqualFold(resp.Header.Get("Connection"), "close")
	return r
}

// compare judges an answer by the one that the same request got in a normal run.
func (r reply) compare(normal reply) result {
	switch {
	case r.first.IsZero():
		return dropped
	case !r.whole:
		return cut
	case r.status >= 500 && normal.status < 500:
		return failed
	case !r.framed && normal.length > r.length:
		return short
	}
	return answered
}
