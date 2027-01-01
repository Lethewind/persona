package nodecmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	rq "github.com/nwverse/persona/server/internal/resourcequeue"
)

func TestGateNewJoinedCachedSubmitExactlyOnce(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell transport fixture")
	}
	for _, status := range []string{"granted", "joined", "cached"} {
		t.Run(status, func(t *testing.T) {
			dir := t.TempDir()
			count := filepath.Join(dir, "count")
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("GATE_COUNT", count)
			if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte("#!/bin/sh\necho run >> \"$GATE_COUNT\"\nprintf 'RESULT=example-run\\nEXIT_CODE=0\\n'\n"), 0700); err != nil {
				t.Fatal(err)
			}
			old := resourceCall
			t.Cleanup(func() { resourceCall = old })
			lease := &rq.Lease{ID: "example-lease", State: "granted", Token: 1, Outcome: &rq.Outcome{Exit: 0, Run: "example-run", Output: "RESULT=example-run\nEXIT_CODE=0\n"}}
			resourceCall = func(_ context.Context, name string, args, out any) error {
				var result any
				switch name {
				case "resource_status":
					result = map[string]any{"resources": []rq.Status{{Definition: rq.Definition{ID: "ci.example", Capacity: 3, Mirror: rq.Mirror{Target: "runner.example.com"}}}}}
				case "resource_acquire":
					result = rq.Reply{Status: status, Lease: lease}
				case "resource_get":
					copy := *lease
					copy.State = "released"
					result = rq.Reply{Status: "released", Lease: &copy}
				case "resource_release":
					result = rq.Reply{Status: "released", Lease: lease}
				default:
					return fmt.Errorf("unexpected %s", name)
				}
				raw, _ := json.Marshal(result)
				return json.Unmarshal(raw, out)
			}
			var stdout, stderr bytes.Buffer
			var code int
			gate := func(t *testing.T) {
				code = gateCommand(t.Context(), []string{"example", strings.Repeat("a", 40), "web"}, strings.NewReader(""), &stdout, &stderr)
			}
			if status == "joined" { // asks for the outcome every two seconds, here of virtual time, and starts no process
				synctest.Test(t, gate)
			} else {
				gate(t)
			}
			if code != 0 || stdout.String() != "RESULT=example-run\nEXIT_CODE=0\n" {
				t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
			}
			raw, _ := os.ReadFile(count)
			want := 0
			if status == "granted" {
				want = 1
			}
			if strings.Count(string(raw), "run") != want {
				t.Fatalf("%s made %q submissions", status, raw)
			}
		})
	}
}
func TestGateManagerUnavailableFallsBackExplicitly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell transport fixture")
	}
	old := resourceCall
	t.Cleanup(func() { resourceCall = old })
	resourceCall = func(context.Context, string, any, any) error { return errors.New("unreachable") }
	dir := t.TempDir()
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("PERSONA_GATE_SSH_TARGET", "runner.example.com")
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte("#!/bin/sh\nprintf 'RESULT=example-run\\nEXIT_CODE=7\\n'\nexit 7\n"), 0700); err != nil {
		t.Fatal(err)
	}
	var out, errout bytes.Buffer
	code := gateCommand(context.Background(), []string{"example", strings.Repeat("a", 40), "web"}, strings.NewReader(""), &out, &errout)
	if code != 7 || !strings.Contains(errout.String(), "DEGRADED") || !strings.Contains(out.String(), "EXIT_CODE=7") {
		t.Fatalf("%d %q %q", code, out.String(), errout.String())
	}
}
func TestGateCaptureRetainsResultBeforeLargeLogs(t *testing.T) {
	var capture gateCapture
	_, _ = capture.Write([]byte("RES"))
	_, _ = capture.Write([]byte("ULT=example-run\n"))
	_, _ = capture.Write([]byte(strings.Repeat("x", 300<<10)))
	if capture.result() != "example-run" || len(capture.data) > 256<<10 {
		t.Fatalf("result=%q length=%d", capture.result(), len(capture.data))
	}
}

type startedWriter struct {
	mu      sync.Mutex
	buf     bytes.Buffer
	once    sync.Once
	started chan struct{}
}

func (w *startedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	n, err := w.buf.Write(p)
	ready := bytes.Contains(w.buf.Bytes(), []byte("STARTED\n"))
	w.mu.Unlock()
	if ready {
		w.once.Do(func() { close(w.started) })
	}
	return n, err
}

type deadlineCancelContext struct {
	context.Context
}

func (c deadlineCancelContext) Err() error {
	if c.Context.Err() != nil {
		return context.DeadlineExceeded
	}
	return nil
}

func (c deadlineCancelContext) Value(any) any { return nil }

func TestGateAbortedSSHLeavesLeaseToExpire(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell transport fixture")
	}
	commit := strings.Repeat("a", 40)

	t.Run("canceled", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
		t.Setenv("GATE_HOLD_FIFO", filepath.Join(dir, "hold.fifo"))
		if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte("#!/bin/sh\nmkfifo \"$GATE_HOLD_FIFO\"\nprintf 'STARTED\\n'\nexec < \"$GATE_HOLD_FIFO\"\n"), 0700); err != nil {
			t.Fatal(err)
		}
		old := resourceCall
		t.Cleanup(func() { resourceCall = old })
		lease := &rq.Lease{ID: "lease-cancel", State: "granted", Token: 7}
		var releaseCalls atomic.Int32
		resourceCall = func(_ context.Context, name string, args, out any) error {
			var result any
			switch name {
			case "resource_status":
				result = map[string]any{"resources": []rq.Status{{Definition: rq.Definition{ID: "ci.example", Capacity: 1, Mirror: rq.Mirror{Target: "runner.example.com"}}}}}
			case "resource_acquire":
				result = rq.Reply{Status: "granted", Lease: lease}
			case "resource_release":
				releaseCalls.Add(1)
				result = rq.Reply{Status: "released", Lease: lease}
			default:
				return fmt.Errorf("unexpected %s", name)
			}
			raw, _ := json.Marshal(result)
			return json.Unmarshal(raw, out)
		}

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		out := &startedWriter{started: make(chan struct{})}
		var stderr bytes.Buffer
		done := make(chan int, 1)
		go func() {
			done <- gateCommand(ctx, []string{"example", commit, "web"}, strings.NewReader(""), out, &stderr)
		}()
		<-out.started
		cancel()
		code := <-done
		if releaseCalls.Load() != 0 {
			t.Fatalf("canceled gate called resource_release %d times, want 0", releaseCalls.Load())
		}
		if code != 130 {
			t.Fatalf("canceled gate exit code = %d, want 130 (stderr=%q)", code, stderr.String())
		}
	})

	t.Run("deadline_exceeded", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
		t.Setenv("GATE_HOLD_FIFO", filepath.Join(dir, "hold.fifo"))
		if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte("#!/bin/sh\nmkfifo \"$GATE_HOLD_FIFO\"\nprintf 'STARTED\\n'\nexec < \"$GATE_HOLD_FIFO\"\n"), 0700); err != nil {
			t.Fatal(err)
		}
		old := resourceCall
		t.Cleanup(func() { resourceCall = old })
		lease := &rq.Lease{ID: "lease-timeout", State: "granted", Token: 8}
		var releaseCalls atomic.Int32
		resourceCall = func(_ context.Context, name string, args, out any) error {
			var result any
			switch name {
			case "resource_status":
				result = map[string]any{"resources": []rq.Status{{Definition: rq.Definition{ID: "ci.example", Capacity: 1, Mirror: rq.Mirror{Target: "runner.example.com"}}}}}
			case "resource_acquire":
				result = rq.Reply{Status: "granted", Lease: lease}
			case "resource_release":
				releaseCalls.Add(1)
				result = rq.Reply{Status: "released", Lease: lease}
			default:
				return fmt.Errorf("unexpected %s", name)
			}
			raw, _ := json.Marshal(result)
			return json.Unmarshal(raw, out)
		}

		base, cancel := context.WithCancel(context.Background())
		defer cancel()
		ctx := deadlineCancelContext{Context: base}
		out := &startedWriter{started: make(chan struct{})}
		var stderr bytes.Buffer
		done := make(chan int, 1)
		go func() {
			done <- gateCommand(ctx, []string{"example", commit, "web"}, strings.NewReader(""), out, &stderr)
		}()
		<-out.started
		cancel()
		code := <-done
		if releaseCalls.Load() != 0 {
			t.Fatalf("timed-out gate called resource_release %d times, want 0", releaseCalls.Load())
		}
		if code != 75 || !strings.Contains(stderr.String(), "RESOURCE_STATUS=timeout") {
			t.Fatalf("timed-out gate exit code = %d stderr=%q, want 75 with RESOURCE_STATUS=timeout", code, stderr.String())
		}
	})

	t.Run("signal_killed_ssh", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
		if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte("#!/bin/sh\nkill -KILL $$\n"), 0700); err != nil {
			t.Fatal(err)
		}
		old := resourceCall
		t.Cleanup(func() { resourceCall = old })
		lease := &rq.Lease{ID: "lease-killed", State: "granted", Token: 9}
		var releaseCalls atomic.Int32
		resourceCall = func(_ context.Context, name string, args, out any) error {
			var result any
			switch name {
			case "resource_status":
				result = map[string]any{"resources": []rq.Status{{Definition: rq.Definition{ID: "ci.example", Capacity: 1, Mirror: rq.Mirror{Target: "runner.example.com"}}}}}
			case "resource_acquire":
				result = rq.Reply{Status: "granted", Lease: lease}
			case "resource_release":
				releaseCalls.Add(1)
				result = rq.Reply{Status: "released", Lease: lease}
			default:
				return fmt.Errorf("unexpected %s", name)
			}
			raw, _ := json.Marshal(result)
			return json.Unmarshal(raw, out)
		}

		var stdout, stderr bytes.Buffer
		code := gateCommand(context.Background(), []string{"example", commit, "web"}, strings.NewReader(""), &stdout, &stderr)
		if releaseCalls.Load() != 0 {
			t.Fatalf("signal-killed ssh called resource_release %d times, want 0", releaseCalls.Load())
		}
		if code != 75 {
			t.Fatalf("signal-killed ssh exit code = %d, want 75 (stderr=%q)", code, stderr.String())
		}
	})

	t.Run("fenced", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
		t.Setenv("GATE_HOLD_FIFO", filepath.Join(dir, "hold.fifo"))
		if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte("#!/bin/sh\nmkfifo \"$GATE_HOLD_FIFO\"\nprintf 'STARTED\\n'\nexec < \"$GATE_HOLD_FIFO\"\n"), 0700); err != nil {
			t.Fatal(err)
		}
		oldCall, oldInterval := resourceCall, gateRenewInterval
		t.Cleanup(func() {
			resourceCall = oldCall
			gateRenewInterval = oldInterval
		})
		gateRenewInterval = 0
		lease := &rq.Lease{ID: "lease-fenced", State: "granted", Token: 11}
		out := &startedWriter{started: make(chan struct{})}
		var releaseCalls atomic.Int32
		resourceCall = func(callCtx context.Context, name string, args, outArg any) error {
			var result any
			switch name {
			case "resource_status":
				result = map[string]any{"resources": []rq.Status{{Definition: rq.Definition{ID: "ci.example", Capacity: 1, Mirror: rq.Mirror{Target: "runner.example.com"}}}}}
			case "resource_acquire":
				result = rq.Reply{Status: "granted", Lease: lease}
			case "resource_renew":
				select {
				case <-out.started:
				case <-callCtx.Done():
					return callCtx.Err()
				}
				result = rq.Reply{Status: "fenced"}
			case "resource_release":
				releaseCalls.Add(1)
				result = rq.Reply{Status: "released", Lease: lease}
			default:
				return fmt.Errorf("unexpected %s", name)
			}
			raw, _ := json.Marshal(result)
			return json.Unmarshal(raw, outArg)
		}

		var stderr bytes.Buffer
		code := gateCommand(context.Background(), []string{"example", commit, "web"}, strings.NewReader(""), out, &stderr)
		if releaseCalls.Load() != 0 {
			t.Fatalf("fenced gate called resource_release %d times, want 0", releaseCalls.Load())
		}
		if code != 75 || !strings.Contains(stderr.String(), "fenced") {
			t.Fatalf("fenced gate exit code = %d stderr=%q, want 75 mentioning fenced", code, stderr.String())
		}
	})

	t.Run("renew_lost", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
		t.Setenv("GATE_HOLD_FIFO", filepath.Join(dir, "hold.fifo"))
		if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte("#!/bin/sh\nmkfifo \"$GATE_HOLD_FIFO\"\nprintf 'STARTED\\n'\nexec < \"$GATE_HOLD_FIFO\"\n"), 0700); err != nil {
			t.Fatal(err)
		}
		oldCall, oldInterval, oldGrace := resourceCall, gateRenewInterval, gateRenewGrace
		t.Cleanup(func() {
			resourceCall = oldCall
			gateRenewInterval = oldInterval
			gateRenewGrace = oldGrace
		})
		gateRenewInterval = 0
		gateRenewGrace = -1
		lease := &rq.Lease{ID: "lease-renew-lost", State: "granted", Token: 12}
		out := &startedWriter{started: make(chan struct{})}
		var releaseCalls atomic.Int32
		resourceCall = func(callCtx context.Context, name string, args, outArg any) error {
			var result any
			switch name {
			case "resource_status":
				result = map[string]any{"resources": []rq.Status{{Definition: rq.Definition{ID: "ci.example", Capacity: 1, Mirror: rq.Mirror{Target: "runner.example.com"}}}}}
			case "resource_acquire":
				result = rq.Reply{Status: "granted", Lease: lease}
			case "resource_renew":
				select {
				case <-out.started:
				case <-callCtx.Done():
					return callCtx.Err()
				}
				return errors.New("manager temporarily unreachable")
			case "resource_release":
				releaseCalls.Add(1)
				result = rq.Reply{Status: "released", Lease: lease}
			default:
				return fmt.Errorf("unexpected %s", name)
			}
			raw, _ := json.Marshal(result)
			return json.Unmarshal(raw, outArg)
		}

		var stderr bytes.Buffer
		code := gateCommand(context.Background(), []string{"example", commit, "web"}, strings.NewReader(""), out, &stderr)
		if releaseCalls.Load() != 0 {
			t.Fatalf("renew-lost gate called resource_release %d times, want 0", releaseCalls.Load())
		}
		if code != 75 || !strings.Contains(stderr.String(), "renewal lost") {
			t.Fatalf("renew-lost gate exit code = %d stderr=%q, want 75 mentioning renewal lost", code, stderr.String())
		}
	})

	t.Run("normal_nonzero_exit_still_releases", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
		if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte("#!/bin/sh\nprintf 'RESULT=failed-run\\nEXIT_CODE=3\\n'\nexit 3\n"), 0700); err != nil {
			t.Fatal(err)
		}
		old := resourceCall
		t.Cleanup(func() { resourceCall = old })
		lease := &rq.Lease{ID: "lease-fail", State: "granted", Token: 10}
		var releasedReq rq.Request
		var releaseCalls atomic.Int32
		resourceCall = func(_ context.Context, name string, args, out any) error {
			var result any
			switch name {
			case "resource_status":
				result = map[string]any{"resources": []rq.Status{{Definition: rq.Definition{ID: "ci.example", Capacity: 1, Mirror: rq.Mirror{Target: "runner.example.com"}}}}}
			case "resource_acquire":
				result = rq.Reply{Status: "granted", Lease: lease}
			case "resource_release":
				releaseCalls.Add(1)
				releasedReq = args.(rq.Request)
				result = rq.Reply{Status: "released", Lease: lease}
			default:
				return fmt.Errorf("unexpected %s", name)
			}
			raw, _ := json.Marshal(result)
			return json.Unmarshal(raw, out)
		}

		var stdout, stderr bytes.Buffer
		code := gateCommand(context.Background(), []string{"example", commit, "web"}, strings.NewReader(""), &stdout, &stderr)
		if releaseCalls.Load() != 1 || releasedReq.Outcome == nil || releasedReq.Outcome.Exit != 3 || releasedReq.Outcome.Run != "failed-run" {
			t.Fatalf("normal failure release calls=%d outcome=%+v", releaseCalls.Load(), releasedReq.Outcome)
		}
		if code != 3 {
			t.Fatalf("normal failure exit code = %d, want 3", code)
		}
	})

	t.Run("ssh_transport_error_255", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
		if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte("#!/bin/sh\necho 'client_loop: send disconnect: Broken pipe' >&2\nexit 255\n"), 0700); err != nil {
			t.Fatal(err)
		}
		old := resourceCall
		t.Cleanup(func() { resourceCall = old })
		lease := &rq.Lease{ID: "lease-ssh-255", State: "granted", Token: 13}
		var releaseCalls atomic.Int32
		resourceCall = func(_ context.Context, name string, args, out any) error {
			var result any
			switch name {
			case "resource_status":
				result = map[string]any{"resources": []rq.Status{{Definition: rq.Definition{ID: "ci.example", Capacity: 1, Mirror: rq.Mirror{Target: "runner.example.com"}}}}}
			case "resource_acquire":
				result = rq.Reply{Status: "granted", Lease: lease}
			case "resource_release":
				releaseCalls.Add(1)
				result = rq.Reply{Status: "released", Lease: lease}
			default:
				return fmt.Errorf("unexpected %s", name)
			}
			raw, _ := json.Marshal(result)
			return json.Unmarshal(raw, out)
		}

		var stdout, stderr bytes.Buffer
		code := gateCommand(context.Background(), []string{"example", commit, "web"}, strings.NewReader(""), &stdout, &stderr)
		if releaseCalls.Load() != 0 {
			t.Fatalf("ssh transport failure (exit 255) called resource_release %d times, want 0", releaseCalls.Load())
		}
		if code != 75 {
			t.Fatalf("ssh transport failure exit code = %d, want 75 (stderr=%q)", code, stderr.String())
		}
	})

	t.Run("ssh_exec_failure", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		old := resourceCall
		t.Cleanup(func() { resourceCall = old })
		lease := &rq.Lease{ID: "lease-ssh-exec", State: "granted", Token: 14}
		var releaseCalls atomic.Int32
		resourceCall = func(_ context.Context, name string, args, out any) error {
			var result any
			switch name {
			case "resource_status":
				result = map[string]any{"resources": []rq.Status{{Definition: rq.Definition{ID: "ci.example", Capacity: 1, Mirror: rq.Mirror{Target: "runner.example.com"}}}}}
			case "resource_acquire":
				result = rq.Reply{Status: "granted", Lease: lease}
			case "resource_release":
				releaseCalls.Add(1)
				result = rq.Reply{Status: "released", Lease: lease}
			default:
				return fmt.Errorf("unexpected %s", name)
			}
			raw, _ := json.Marshal(result)
			return json.Unmarshal(raw, out)
		}

		var stdout, stderr bytes.Buffer
		code := gateCommand(context.Background(), []string{"example", commit, "web"}, strings.NewReader(""), &stdout, &stderr)
		if releaseCalls.Load() != 0 {
			t.Fatalf("ssh exec failure called resource_release %d times, want 0", releaseCalls.Load())
		}
		if code != 75 {
			t.Fatalf("ssh exec failure exit code = %d, want 75 (stderr=%q)", code, stderr.String())
		}
	})
}
