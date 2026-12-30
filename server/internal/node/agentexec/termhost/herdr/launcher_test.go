package herdr

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestProbeInconclusiveAndDialErrors(t *testing.T) {
	// Empty socket is definitively not running.
	if running, known := Probe(context.Background(), "", nil); running || !known {
		t.Fatalf("empty socket: running=%v known=%v, want false, true", running, known)
	}
	// Already expired parent context is inconclusive.
	expired, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	if running, known := Probe(expired, "/tmp/unused.sock", nil); running || known {
		t.Fatalf("expired ctx: running=%v known=%v, want false, false", running, known)
	}
	// DeadlineExceeded / EAGAIN from dial are inconclusive; ENOENT is definitively absent.
	for _, tc := range []struct {
		name      string
		err       error
		wantKnown bool
	}{
		{"deadline exceeded", context.DeadlineExceeded, false},
		{"eagain", syscall.EAGAIN, false},
		{"enoent", syscall.ENOENT, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			running, known := Probe(context.Background(), "/tmp/probe.sock", func(context.Context, string) (net.Conn, error) {
				return nil, tc.err
			})
			if running || known != tc.wantKnown {
				t.Fatalf("Probe(%s) = (%v, %v), want (false, %v)", tc.name, running, known, tc.wantKnown)
			}
		})
	}
	// A successful dial closes the conn and reports running=true, known=true.
	c1, c2 := net.Pipe()
	defer c2.Close()
	if running, known := Probe(context.Background(), "/tmp/live.sock", func(context.Context, string) (net.Conn, error) {
		return c1, nil
	}); !running || !known {
		t.Fatalf("live dial: running=%v known=%v, want true, true", running, known)
	}
}

func TestServerEnvWithSessionAndNotes(t *testing.T) {
	env := WithSession(ServerEnv([]string{"HOME=/h", "ANTHROPIC_API_KEY=sk-test", "HERDR_CLIENT_SOCKET_PATH=/private/herdr.sock"}, "/bin/sh", []string{"/opt/tools/bin"}), "persona-abc")
	if !slices.Contains(env, "HERDR_SESSION=persona-abc") || slices.Contains(env, "ANTHROPIC_API_KEY=sk-test") {
		t.Fatalf("server env = %q", env)
	}
	if !slices.Contains(env, "HERDR_CLIENT_SOCKET_PATH=/private/herdr.sock") {
		t.Fatal("dropped client socket")
	}
	if !slices.Contains(env, "HOME=/h") {
		t.Fatalf("HOME dropped from server env: %q", env)
	}
	if got := WithSession([]string{"HOME=/h"}, ""); !slices.Equal(got, []string{"HOME=/h"}) {
		t.Fatalf("empty session altered env: %q", got)
	}
	for _, own := range []string{"HERDR_SESSION=mine", "HERDR_SOCKET_PATH=/s/h.sock"} {
		if got := WithSession([]string{own}, "persona-abc"); !slices.Equal(got, []string{own}) {
			t.Fatalf("%s overridden: %q", own, got)
		}
	}
	// Empty HERDR_SESSION / HERDR_SOCKET_PATH entries are treated as unset and replaced.
	if got := WithSession([]string{"HOME=/h", "HERDR_SESSION="}, "persona-abc"); !slices.Equal(got, []string{"HOME=/h", "HERDR_SESSION=persona-abc"}) {
		t.Fatalf("empty HERDR_SESSION not replaced: %q", got)
	}
	if got := SessionNote(""); got != "" {
		t.Fatalf("SessionNote empty = %q", got)
	}
	if got := SessionNote("persona-abc"); !strings.Contains(got, "persona-abc") {
		t.Fatalf("SessionNote = %q", got)
	}
	if got := MissingDetail(errors.New("dial failed"), errors.New("not installed")); !strings.Contains(got, "dial failed") || !strings.Contains(got, "not installed") {
		t.Fatalf("MissingDetail = %q", got)
	}
}

// dialAnswers makes the probe of every socket fail with err, or answer when err is nil.
func dialAnswers(t *testing.T, err *error) {
	t.Helper()
	old := DialFn
	t.Cleanup(func() { DialFn = old })
	DialFn = func(context.Context, string) (net.Conn, error) {
		if *err != nil {
			return nil, *err
		}
		near, far := net.Pipe()
		_ = far.Close()
		return near, nil
	}
}

func TestStartServerBranches(t *testing.T) {
	quiet := func(string, ...any) {}
	t.Run("busy probe returns ErrBusy without launching", func(t *testing.T) {
		var s Starter
		probe := error(context.DeadlineExceeded)
		dialAnswers(t, &probe)
		if start, err := s.Begin(context.Background(), filepath.Join(t.TempDir(), "h.sock"), "test", quiet); !errors.Is(err, ErrBusy) || start != nil {
			t.Fatalf("start=%v err=%v, want ErrBusy and no claim to launch", start, err)
		}
	})
	t.Run("a server that answers is left alone", func(t *testing.T) {
		var s Starter
		var probe error
		dialAnswers(t, &probe)
		if start, err := s.Begin(context.Background(), filepath.Join(t.TempDir(), "h.sock"), "test", quiet); err != nil || start != nil {
			t.Fatalf("start=%v err=%v, want nothing to do", start, err)
		}
	})
	t.Run("a start given up lets the next one begin", func(t *testing.T) { // no herdr installed, or its launch failed
		var s Starter
		probe := error(syscall.ENOENT)
		dialAnswers(t, &probe)
		for range 2 {
			start, err := s.Begin(context.Background(), filepath.Join(t.TempDir(), "h.sock"), "test", quiet)
			if err != nil || start == nil {
				t.Fatalf("start=%v err=%v, want the claim", start, err)
			}
			start.Release()
		}
		if got := s.StartedSocket(); got != "" {
			t.Fatalf("recorded %q as started", got)
		}
	})
	t.Run("successful start records self-started socket", func(t *testing.T) {
		var s Starter
		probe := error(syscall.ENOENT)
		dialAnswers(t, &probe)
		sock := filepath.Join(t.TempDir(), "h.sock")
		start, err := s.Begin(context.Background(), sock, "test", quiet)
		if err != nil || start == nil {
			t.Fatalf("start=%v err=%v, want the claim", start, err)
		}
		probe = nil // launched, and answers
		err = start.Await(context.Background(), nil, quiet)
		start.Release()
		if err != nil || s.StartedSocket() != sock {
			t.Fatalf("err=%v started=%q", err, s.StartedSocket())
		}
	})
}
