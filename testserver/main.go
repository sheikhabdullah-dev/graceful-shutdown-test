//go:build unix

// Command testserver is a web server with one chosen mistake, to check that the tool finds it.
package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const slow = 300 * time.Millisecond

func main() {
	addr, mode := os.Args[1], os.Args[2]
	stopping := make(chan struct{})
	var open, running atomic.Int64

	slowly := func(w http.ResponseWriter, r *http.Request) {
		running.Add(1)
		defer running.Add(-1)
		w.WriteHeader(http.StatusEarlyHints) // not the answer yet
		select {
		case <-time.After(slow):
		case <-whenever(mode == "503", stopping):
			http.Error(w, "stopping", 503)
			return
		}
		fmt.Fprintln(w, "done")
	}
	body := func(w http.ResponseWriter, r *http.Request) { // the answer itself takes time
		running.Add(1)
		defer running.Add(-1)
		for range 10 {
			io.WriteString(w, strings.Repeat("y", 1000))
			w.(http.Flusher).Flush()
			select {
			case <-time.After(slow / 10):
			case <-whenever(mode == "cut", stopping):
				panic(http.ErrAbortHandler)
			}
		}
	}
	oldBody := func(w http.ResponseWriter, r *http.Request) { // HTTP/1.0: the end of the connection ends the body
		running.Add(1)
		defer running.Add(-1)
		c, rw, _ := w.(http.Hijacker).Hijack()
		defer c.Close()
		rw.WriteString("HTTP/1.0 200 OK\r\n\r\n")
		for range 10 {
			rw.WriteString(strings.Repeat("z", 1000))
			rw.Flush()
			select {
			case <-time.After(slow / 10):
			case <-whenever(mode == "short", stopping):
				return
			}
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/slow", slowly)
	mux.HandleFunc("/body", body)
	mux.HandleFunc("/old", oldBody)
	mux.HandleFunc("/fast", func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-stopping:
			if mode == "deaf" {
				select {}
			}
			if mode == "serve-on" {
				w.Header().Set("Connection", "close")
			}
		default:
		}
		fmt.Fprintln(w, "ok")
	})
	mux.HandleFunc("/upload", func(w http.ResponseWriter, r *http.Request) {
		got := make(chan int64, 1)
		go func() { n, _ := io.Copy(io.Discard, r.Body); got <- n }()
		select {
		case n := <-got:
			fmt.Fprintln(w, n)
		case <-whenever(mode == "upload", stopping):
			c, _, _ := w.(http.Hijacker).Hijack()
			c.Close()
		}
	})
	mux.HandleFunc("/early", func(w http.ResponseWriter, r *http.Request) { // does not wait for the body
		c, rw, _ := w.(http.Hijacker).Hijack()
		defer c.Close()
		rw.WriteString("HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok")
		rw.Flush()
		time.Sleep(slow)
	})
	mux.HandleFunc("/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for {
			fmt.Fprint(w, "data: tick\n\n")
			w.(http.Flusher).Flush()
			select {
			case <-time.After(20 * time.Millisecond):
			case <-r.Context().Done():
				return
			case <-whenever(mode != "stream", stopping):
				return
			}
		}
	})

	srv := &http.Server{Handler: mux, ConnState: func(c net.Conn, s http.ConnState) {
		switch s {
		case http.StateNew:
			open.Add(1)
		case http.StateClosed, http.StateHijacked:
			open.Add(-1)
		}
	}}
	if mode == "idle-limit" {
		srv.IdleTimeout = 300 * time.Millisecond
	}
	l, err := net.Listen("tcp", addr)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	listener := &once{Listener: l}
	go srv.Serve(listener)
	if mode == "no-handler" {
		select {}
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGQUIT)
	<-sig
	if mode == "ignore" {
		select {}
	}
	close(stopping)
	switch mode {
	case "exit-now":
		os.Exit(0)
	case "impatient":
		ctx, cancel := context.WithTimeout(context.Background(), slow/6)
		defer cancel()
		srv.Shutdown(ctx)
		return
	case "held": // waits for the clients to leave, as Node.js did before version 19
		listener.Close()
		for open.Load() > 0 {
			time.Sleep(5 * time.Millisecond)
		}
		return
	case "linger": // the same, but not forever
		listener.Close()
		for end := time.Now().Add(3200 * time.Millisecond); open.Load() > 0 && time.Now().Before(end); {
			time.Sleep(5 * time.Millisecond)
		}
		return
	case "upload":
		time.Sleep(2 * slow)
	case "deaf": // waits for running requests only
		listener.Close()
		time.Sleep(20 * time.Millisecond)
		for running.Load() > 0 {
			time.Sleep(5 * time.Millisecond)
		}
		time.Sleep(50 * time.Millisecond) // the last answers leave
		return
	case "raise": // stops well and then dies of the signal, as uvicorn does
		srv.Shutdown(context.Background())
		signal.Reset(syscall.SIGTERM)
		syscall.Kill(os.Getpid(), syscall.SIGTERM)
		time.Sleep(time.Second)
	case "backlog": // the socket stays open, but nobody takes the connections
		listener.pause.Store(true)
		time.Sleep(2 * slow)
		return
	case "serve-on":
		time.Sleep(3 * slow)
	case "crash":
		srv.Shutdown(context.Background())
		os.Exit(3)
	}
	srv.Shutdown(context.Background())
	for running.Load() > 0 { // Shutdown does not wait for hijacked connections
		time.Sleep(5 * time.Millisecond)
	}
}

func whenever(yes bool, c chan struct{}) chan struct{} {
	if yes {
		return c
	}
	return nil
}

// once is a listener that can be closed twice and told to take no more connections.
type once struct {
	net.Listener
	closing sync.Once
	pause   atomic.Bool
}

func (o *once) Close() error { o.closing.Do(func() { o.Listener.Close() }); return nil }

func (o *once) Accept() (net.Conn, error) {
	c, err := o.Listener.Accept()
	if o.pause.Load() {
		select {} // keeps c open and unanswered
	}
	return c, err
}
