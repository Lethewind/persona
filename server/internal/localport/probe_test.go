package localport_test

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/localport"
)

func listenRaw(t *testing.T, handle func(net.Conn)) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	done := make(chan struct{})
	t.Cleanup(func() {
		close(done)
		_ = ln.Close()
	})
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				handle(conn)
				<-done
			}(c)
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

func TestProbeHonorsContextCancelAfterDial(t *testing.T) {
	requestRead := make(chan struct{}, 1)
	port := listenRaw(t, func(c net.Conn) {
		buf := make([]byte, 1024)
		if n, _ := c.Read(buf); n > 0 {
			select {
			case requestRead <- struct{}{}:
			default:
			}
		}
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-requestRead
		cancel()
	}()

	start := time.Now()
	got := localport.Probe(ctx, port, "127.0.0.1")
	elapsed := time.Since(start)

	if elapsed >= localport.Wait/2 {
		t.Fatalf("Probe blocked for %v after context cancel (want < %v)", elapsed, localport.Wait/2)
	}
	if got.HTTP() || got.Pending() {
		t.Fatalf("Probe on canceled context = %+v, want empty Result", got)
	}
}

func TestProbeHonorsShorterContextDeadlineAfterDial(t *testing.T) {
	port := listenRaw(t, func(c net.Conn) {})

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
	defer cancel()

	start := time.Now()
	got := localport.Probe(ctx, port, "127.0.0.1")
	elapsed := time.Since(start)

	if elapsed >= localport.Wait/2 {
		t.Fatalf("Probe blocked for %v past 120ms deadline (want < %v)", elapsed, localport.Wait/2)
	}
	if got.HTTP() || got.Pending() {
		t.Fatalf("Probe with expired shorter deadline = %+v, want empty Result", got)
	}
}

func TestProbeHonorsContextCancelDuringBodyRead(t *testing.T) {
	headersSent := make(chan struct{}, 1)
	port := listenRaw(t, func(c net.Conn) {
		buf := make([]byte, 1024)
		_, _ = c.Read(buf)
		_, _ = fmt.Fprint(c, "HTTP/1.1 200 OK\r\nContent-Type: text/html; charset=utf-8\r\n\r\n<html><head><title>Partial")
		select {
		case headersSent <- struct{}{}:
		default:
		}
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-headersSent
		cancel()
	}()

	start := time.Now()
	got := localport.Probe(ctx, port, "127.0.0.1")
	elapsed := time.Since(start)

	if elapsed >= localport.Wait/2 {
		t.Fatalf("Probe blocked for %v during stalled body read after cancel (want < %v)", elapsed, localport.Wait/2)
	}
	if got.HTTP() || got.Title() != "" {
		t.Fatalf("Probe canceled mid-body = %+v, want empty Result", got)
	}
}

func TestProbeReturnsTitleAndPendingWhenUncanceled(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, "<title>Local Preview</title>")
	}))
	defer srv.Close()
	port := srv.Listener.Addr().(*net.TCPAddr).Port

	got := localport.Probe(context.Background(), port, "127.0.0.1")
	if !got.HTTP() || got.Pending() || got.Title() != "Local Preview" {
		t.Fatalf("Probe(html) = %+v, want HTTP=true Pending=false Title=%q", got, "Local Preview")
	}

	silentPort := listenRaw(t, func(c net.Conn) {})
	pctx, cancel := context.WithTimeout(context.Background(), localport.Wait+time.Second)
	defer cancel()
	pending := localport.Probe(pctx, silentPort, "127.0.0.1")
	if !pending.HTTP() || !pending.Pending() {
		t.Fatalf("Probe(silent, longer ctx) = %+v, want HTTP=true Pending=true", pending)
	}
}
