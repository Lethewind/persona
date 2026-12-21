package rpc

import (
	"context"
	"encoding/json"
	"net"
	"testing"
	"time"
)

func TestSuspendCallsDrainsOldRepliesAndRefusesUnsentWork(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	ctx := testTimeout(t, 2*time.Second)
	manager, node := New("h", a), New("n", b)
	started, release := make(chan struct{}), make(chan struct{})
	node.OnRequest = func(context.Context, string, json.RawMessage) (any, error) {
		close(started)
		<-release
		return map[string]bool{"ok": true}, nil
	}
	go manager.Serve(ctx, a)
	go node.Serve(ctx, b)
	result := async(func() error { return manager.Call(ctx, "operation", nil, nil) })
	_, waitErr := await(ctx, nil, started)
	requireOK(t, waitErr)
	manager.SuspendCalls()
	requireErrorIs(t, manager.Call(ctx, "must-not-be-sent", nil, nil), ErrSuspended)
	manager.mu.Lock()
	pending := len(manager.pending)
	manager.mu.Unlock()
	require(t, pending == 1, "pending calls=%d; refused work was registered", pending)
	close(release)
	requireOK(t, manager.WaitPending(ctx))
	requireOK(t, <-result)
	manager.ResumeCalls()
}

func TestPeerPendingMethodsNamesStuckCallsSorted(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	ctx := testTimeout(t, 2*time.Second)
	manager, node := New("h", a), New("n", b)
	started := make(chan string, 2)
	release := make(chan struct{})
	node.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		started <- method
		<-release
		return map[string]bool{"ok": true}, nil
	}
	go manager.Serve(ctx, a)
	go node.Serve(ctx, b)
	go func() { _ = manager.Call(ctx, "zeta", nil, nil) }()
	go func() { _ = manager.Call(ctx, "alpha", nil, nil) }()
	admitted := map[string]bool{}
	for len(admitted) < 2 {
		select {
		case method := <-started:
			admitted[method] = true
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	got := manager.PendingMethods()
	want := []string{"alpha", "zeta"}
	if len(got) != len(want) {
		t.Fatalf("PendingMethods = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("PendingMethods = %v, want sorted %v", got, want)
		}
	}
	close(release)
	requireOK(t, manager.WaitPending(ctx))
	if methods := manager.PendingMethods(); len(methods) != 0 {
		t.Fatalf("PendingMethods after drain = %v, want empty", methods)
	}
}
