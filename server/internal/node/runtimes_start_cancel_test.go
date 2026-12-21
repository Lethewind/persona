//go:build !node_shard || node_runtime

package node

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func TestRuntimeStartPropagatesCancelAndTimeoutMS(t *testing.T) {
	n, _ := runtimeNode(t)
	rt := dialRuntime(t, n, map[string]any{
		"runtime":  "agy",
		"name":     "Antigravity",
		"launcher": "agy",
		"caps":     map[string]any{"start": true, "send": true, "assistant": true},
	})

	type startAttempt struct {
		timeoutMS int64
		cancelled chan struct{}
	}
	attempts := make(chan startAttempt, 4)
	rt.peer.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		if method != "session.start" {
			return nil, errors.New("unexpected method " + method)
		}
		var p struct {
			TimeoutMS int64 `json:"timeout_ms"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		cancelled := make(chan struct{})
		attempts <- startAttempt{timeoutMS: p.TimeoutMS, cancelled: cancelled}
		<-ctx.Done()
		close(cancelled)
		return nil, ctx.Err()
	}

	h := n.runtimes.launcherRuntime("agy")
	if h == nil {
		t.Fatal("agy runtime not registered")
	}

	// 1. Explicit caller cancellation on runtimeStartOn sends rpc.cancel to the runtime and bounds timeout_ms.
	ctx1, cancel1 := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel1()
	errCh1 := make(chan error, 1)
	go func() {
		_, _, err := n.runtimeStartOn(ctx1, h, runtimeStartParams{Cwd: t.TempDir(), Launcher: "agy", Prompt: "hello"})
		errCh1 <- err
	}()
	var a1 startAttempt
	select {
	case a1 = <-attempts:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for first session.start")
	}
	if a1.timeoutMS < 230_000 || a1.timeoutMS > 240_000 {
		t.Fatalf("first session.start timeout_ms = %d, want [230000, 240000]", a1.timeoutMS)
	}
	cancel1()
	select {
	case <-a1.cancelled:
	case <-time.After(3 * time.Second):
		t.Fatal("runtime did not receive rpc.cancel after caller cancel")
	}
	if err := <-errCh1; !errors.Is(err, context.Canceled) {
		t.Fatalf("runtimeStartOn err = %v, want context.Canceled", err)
	}

	// 2. Deadline expiry on runtimeStartOn also sends rpc.cancel and bounded timeout_ms.
	ctx2, cancel2 := context.WithTimeout(context.Background(), 120*time.Millisecond)
	defer cancel2()
	_, _, err2 := n.runtimeStartOn(ctx2, h, runtimeStartParams{Cwd: t.TempDir(), Launcher: "agy"})
	if !errors.Is(err2, context.DeadlineExceeded) {
		t.Fatalf("runtimeStartOn deadline err = %v, want context.DeadlineExceeded", err2)
	}
	var a2 startAttempt
	select {
	case a2 = <-attempts:
	case <-time.After(3 * time.Second):
		t.Fatal("missing second session.start attempt")
	}
	if a2.timeoutMS <= 0 || a2.timeoutMS > 200 {
		t.Fatalf("second session.start timeout_ms = %d, want (0, 200]", a2.timeoutMS)
	}
	select {
	case <-a2.cancelled:
	case <-time.After(3 * time.Second):
		t.Fatal("runtime did not receive rpc.cancel after deadline expiry")
	}

	// 3. Assistant start path (runtimeStartWith) sends timeout_ms without mutating caller map and propagates rpc.cancel.
	ctx3, cancel3 := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel3()
	startParams := map[string]any{"cwd": t.TempDir(), "assistant": true}
	errCh3 := make(chan error, 1)
	go func() {
		_, err := n.runtimeStartWith(ctx3, h, startParams)
		errCh3 <- err
	}()
	var a3 startAttempt
	select {
	case a3 = <-attempts:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for assistant session.start")
	}
	if a3.timeoutMS < 230_000 || a3.timeoutMS > 240_000 {
		t.Fatalf("assistant session.start timeout_ms = %d, want [230000, 240000]", a3.timeoutMS)
	}
	if _, mutated := startParams["timeout_ms"]; mutated {
		t.Fatal("runtimeStartWith mutated caller's params map")
	}
	cancel3()
	select {
	case <-a3.cancelled:
	case <-time.After(3 * time.Second):
		t.Fatal("runtime did not receive rpc.cancel for assistant session.start")
	}
	if err := <-errCh3; !errors.Is(err, context.Canceled) {
		t.Fatalf("runtimeStartWith err = %v, want context.Canceled", err)
	}
}

func TestDaemonLinkForwardsSessionStartCancel(t *testing.T) {
	f := startFakeDaemon(t, "tok-cancel", map[string]any{
		"runtime":  "remote-agy",
		"name":     "Remote AGY",
		"launcher": "remote-agy",
		"caps":     map[string]any{"start": true, "send": true},
	})
	rh, _ := daemonHost(t, map[string]any{
		"id":       "remote",
		"url":      f.url(),
		"token":    "tok-cancel",
		"launcher": "remote-agy",
	})
	waitFor(t, "daemon registered with runtime host", func() bool {
		return daemonConn(rh, "remote") != nil && f.current() != nil
	})
	h := daemonConn(rh, "remote")

	started := make(chan struct{}, 1)
	cancelled := make(chan struct{}, 1)
	f.current().OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		if method != "session.start" {
			return nil, errors.New("unexpected method " + method)
		}
		started <- struct{}{}
		<-ctx.Done()
		cancelled <- struct{}{}
		return nil, ctx.Err()
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	errCh := make(chan error, 1)
	go func() {
		var res map[string]any
		errCh <- h.peer.Call(ctx, "session.start", map[string]any{"cwd": t.TempDir()}, &res)
	}()

	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("daemon never received session.start")
	}
	cancel()
	select {
	case <-cancelled:
	case <-time.After(3 * time.Second):
		t.Fatal("daemon did not receive forwarded rpc.cancel on session.start")
	}
	if err := <-errCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("daemon session.start err = %v, want context.Canceled", err)
	}
}
