package host

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/rpc"
	"golang.org/x/sys/unix"
)

// The child reads exactly the requested frames, then leaves its stdin full.
func TestBackpressureChild(t *testing.T) {
	mode := os.Getenv("HOST_BACKPRESSURE")
	if mode == "" {
		return
	}
	if _, err := unix.FcntlInt(os.Stdin.Fd(), unix.F_SETPIPE_SZ, os.Getpagesize()); err != nil {
		t.Fatal(err)
	}
	in := bufio.NewReader(os.Stdin)
	if mode == "startup" {
		// Shrinking a pipe after the large initialize has filled it can fail with EBUSY.
		fmt.Fprintln(os.Stdout, `{"event":"sized","params":{}}`)
	} else {
		line, err := in.ReadBytes('\n')
		if err != nil {
			t.Fatal(err)
		}
		var init struct{ ID string }
		if err := json.Unmarshal(line, &init); err != nil {
			t.Fatal(err)
		}
		reply := extension.InitializeResult{Protocol: extension.Protocol, ID: "demo", Version: "1.0.0", UIPageCancellation: 1}
		if mode == "legacy" {
			reply.UIPageCancellation = 0
		}
		if err := json.NewEncoder(os.Stdout).Encode(map[string]any{"id": init.ID, "result": reply}); err != nil {
			t.Fatal(err)
		}
		if mode == "cancel" || mode == "legacy" || mode == "queued" {
			if _, err := in.ReadBytes('\n'); err != nil {
				t.Fatal(err)
			}
		}
	}
	if mode == "write" || mode == "startup" || mode == "queued" {
		if _, err := in.ReadByte(); err != nil {
			t.Fatal(err)
		}
	}
	fmt.Fprintln(os.Stdout, `{"event":"blocked","params":{}}`)
	<-time.After(15 * time.Second)
}

func stalledSpec(t *testing.T, mode string) (Spec, <-chan struct{}) {
	s := spec(t, "")
	s.Startup = true
	s.ID = mode
	s.Logf = nil
	s.Args = []string{"-test.run=^TestBackpressureChild$"}
	s.Env = []string{"HOST_BACKPRESSURE=" + mode}
	blocked := make(chan struct{})
	var once sync.Once
	s.OnEvent = func(event string, _ json.RawMessage) {
		if event == "blocked" {
			once.Do(func() { close(blocked) })
		}
	}
	return s, blocked
}

func awaitSignal(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for child or host")
	}
}

func TestOwnedWriteCancellation(t *testing.T) {
	s, blocked := stalledSpec(t, "write")
	p := Start(t.Context(), s)
	defer p.Stop()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := p.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	peer := p.sess.peer
	p.mu.Unlock()
	result := make(chan error, 1)
	go func() { result <- p.Call(ctx, "demo.write", strings.Repeat("x", 2<<20), nil) }()
	awaitSignal(t, blocked)
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled call: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("caller blocked")
	}
	select {
	case <-peer.Done():
	case <-time.After(time.Second):
		t.Fatalf("partial request still owns the writer after cancellation, pending=%d", peer.Pending())
	}
}

func TestOwnedStopDuringBlockedEvent(t *testing.T) {
	old := StopGrace
	StopGrace = 100 * time.Millisecond
	defer func() { StopGrace = old }()
	s, _ := stalledSpec(t, "event")
	entered, resume := make(chan struct{}), make(chan struct{})
	s.OnEvent = func(string, json.RawMessage) { close(entered); <-resume }
	p := Start(t.Context(), s)
	defer func() { close(resume); p.cancel(); awaitSignal(t, p.done) }()
	awaitSignal(t, entered)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := p.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	result := make(chan bool, 1)
	go func() { result <- p.StopIfGeneration(p.Generation()) }()
	select {
	case ok := <-result:
		if ok {
			t.Fatal("reported a successful stop with an active callback")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("stop waited indefinitely for the stdout handler")
	}
}

func TestOwnedPageCancellation(t *testing.T) {
	for _, mode := range []string{"cancel", "queued", "legacy"} {
		t.Run(mode, func(t *testing.T) {
			s, blocked := stalledSpec(t, mode)
			p := Start(t.Context(), s)
			defer p.Stop()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			if err := p.Wait(ctx); err != nil {
				t.Fatal(err)
			}
			p.mu.Lock()
			peer := p.sess.peer
			p.mu.Unlock()
			result := make(chan error, 1)
			sent := make(chan struct{})
			page := rpc.WithAfterDispatched(ctx, func() { close(sent) })
			go func() { result <- p.Call(page, "ui.page.mount", struct{}{}, nil) }()
			awaitSignal(t, sent)
			if mode == "queued" {
				write, abort := context.WithCancel(t.Context())
				defer abort()
				go func() { _ = p.Call(write, "demo.write", strings.Repeat("x", 2<<20), nil) }()
				awaitSignal(t, blocked) // the child has read the start of the large frame
			} else {
				awaitSignal(t, blocked)
				fillPipe(t, p)
			}
			cancel()
			select {
			case err := <-result:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("canceled page: %v", err)
				}
			case <-time.After(time.Second):
				t.Fatal("caller blocked on cancellation")
			}
			switch mode {
			case "queued":
				if peer.WriteWaiters() != 1 {
					t.Fatal("cancel did not queue behind the physical writer")
				}
				waitFor(t, "queued cancel to retire", func() bool { return peer.Pending() == 1 && peer.WriteWaiters() == 0 })
			case "cancel":
				if peer.Pending() != 1 {
					t.Fatal("cancel did not retain the active write")
				}
				drain, stop := context.WithTimeout(t.Context(), 2*time.Second)
				defer stop()
				if err := peer.WaitPending(drain); err != nil {
					t.Fatalf("cancel did not release the writer: %v", err)
				}
			case "legacy":
				if peer.Pending() != 0 {
					t.Fatal("legacy child received cancellation work")
				}
			}
			if !p.Ready() || peer.Err() != nil {
				t.Fatal("dropping an unsent cancellation broke the stream")
			}
		})
	}
}

// Fill one pipe page exactly, so even an atomic control frame blocks.
func fillPipe(t *testing.T, p *Proc) {
	t.Helper()
	n := os.Getpagesize() - len(`{"event":"fill","params":""}`) - 1
	done := make(chan error, 1)
	go func() { done <- p.Notify("fill", strings.Repeat("x", n)) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("fill did not fit into the pipe")
	}
}

func TestOwnedStartupAndPing(t *testing.T) {
	oldGrace, oldReady, oldPing, oldTimeout := StopGrace, ReadyWithin, PingEvery, PingTimeout
	defer func() { StopGrace, ReadyWithin, PingEvery, PingTimeout = oldGrace, oldReady, oldPing, oldTimeout }()
	StopGrace, ReadyWithin = 100*time.Millisecond, time.Second
	for _, mode := range []string{"startup", "ping"} {
		t.Run(mode, func(t *testing.T) {
			s, blocked := stalledSpec(t, mode)
			if mode == "startup" {
				sized := make(chan struct{})
				signal := sync.OnceFunc(func() { close(sized) })
				onEvent := s.OnEvent
				s.OnEvent = func(event string, data json.RawMessage) {
					if event == "sized" {
						signal()
					}
					onEvent(event, data)
				}
				s.Init = func(ctx context.Context) (extension.InitializeParams, error) {
					select {
					case <-sized:
					case <-ctx.Done():
						return extension.InitializeParams{}, ctx.Err()
					}
					return extension.InitializeParams{Config: json.RawMessage(`"` + strings.Repeat("x", 61482) + `"`)}, nil
				}
			} else {
				PingEvery, PingTimeout = 250*time.Millisecond, 10*time.Second
			}
			reaped := make(chan struct{})
			var once sync.Once
			s.Prepare = func(cmd string, args []string) (string, []string, []string, []*os.File, func(), error) {
				return cmd, args, nil, nil, func() { once.Do(func() { close(reaped) }) }, nil
			}
			p := Start(t.Context(), s)
			defer p.Stop()
			awaitSignal(t, blocked)
			if mode == "startup" {
				awaitSignal(t, reaped) // the initialize deadline alone must start teardown
				if p.Ready() {
					t.Fatal("blocked initialization became ready")
				}
				return
			}
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			if err := p.Wait(ctx); err != nil {
				t.Fatal(err)
			}
			fillPipe(t, p)
			p.mu.Lock()
			peer := p.sess.peer
			p.mu.Unlock()
			waitFor(t, "ping on the full pipe", func() bool { return peer.Pending() == 1 && peer.WriteWaiters() == 0 })
			p.cancel()
			awaitSignal(t, reaped)
			awaitSignal(t, p.done)
		})
	}
}

func TestOwnedStopRetainsAdmission(t *testing.T) {
	old := StopGrace
	StopGrace = 100 * time.Millisecond
	defer func() { StopGrace = old }()
	s, _ := stalledSpec(t, "retained")
	disposing := make(chan struct{})
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	var disposals atomic.Int32
	s.Prepare = func(cmd string, args []string) (string, []string, []string, []*os.File, func(), error) {
		return cmd, args, nil, nil, func() {
			disposals.Add(1)
			close(disposing)
			<-release
		}, nil
	}
	p := Start(t.Context(), s)
	defer func() { unblock(); p.cancel(); awaitSignal(t, p.done) }()
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	if err := p.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	bound, cleanup, ok := p.BindRun(ctx)
	if !ok {
		t.Fatal("run not bound")
	}
	defer cleanup()
	returned := make(chan struct{})
	go func() { p.Stop(); close(returned) }()
	awaitSignal(t, disposing)
	awaitSignal(t, returned)
	if state, why := p.Status(); state != StateError || why == "" || p.Ready() || bound.Err() == nil {
		t.Fatalf("pending cleanup: state=%s reason=%q bound=%v", state, why, bound.Err())
	}
	select {
	case <-p.done:
		t.Fatal("supervisor claimed completion before disposal")
	default:
	}

	replacement := spec(t, "rpc")
	replacement.ID, replacement.Startup = s.ID, true
	var starts atomic.Int32
	replacement.Check = func(context.Context) error { starts.Add(1); return nil }
	next := Start(t.Context(), replacement)
	defer next.Stop()
	waitFor(t, "replacement to observe retained admission", func() bool { state, _ := next.Status(); return state == StateError || starts.Load() != 0 })
	if starts.Load() != 0 {
		t.Fatal("replacement admitted during cleanup")
	}
	unblock()
	awaitSignal(t, p.done)
	waitFor(t, "replacement ready", next.Ready)
	if starts.Load() != 1 || disposals.Load() != 1 {
		t.Fatalf("starts=%d disposals=%d", starts.Load(), disposals.Load())
	}
}

// Withhold the waiter's completion signal without relying on an unkillable
// process. No PID is needed to exercise the final wait after escalation.
func TestOwnedFinalWait(t *testing.T) {
	old := StopGrace
	StopGrace = 50 * time.Millisecond
	defer func() { StopGrace = old }()
	ch := &child{exited: make(chan struct{})}
	p := &Proc{spec: Spec{ID: "delayed", Logf: t.Logf}}
	done := make(chan bool, 1)
	go func() { done <- p.finishCleanup(ch, nil) }()
	select {
	case ok := <-done:
		if ok {
			t.Fatal("reported a reap before the waiter completed")
		}
	case <-time.After(time.Second):
		close(ch.exited)
		t.Fatal("unbounded final wait")
	}
	if _, held := overdueRuns.Load(ch); !held {
		t.Fatal("lost admission before reap")
	}
	close(ch.exited)
	p.retainCleanup(ch)
	if _, held := overdueRuns.Load(ch); held {
		t.Fatal("admission retained after reap")
	}
}

// A replacement can cancel the attempt before its supervisor gets scheduled.
// The start check must still observe the attempt, even when it would allow it.
func TestOwnedCanceledStartupChecksBeforeSpawn(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	s := spec(t, "quit")
	s.Startup = true
	var checked, issued bool
	s.Check = func(run context.Context) error {
		checked = errors.Is(run.Err(), context.Canceled)
		return nil
	}
	s.StartEnv = func() []string {
		issued = true
		return nil
	}
	p := Start(ctx, s)
	defer p.Stop()
	awaitSignal(t, p.done)
	if !checked || issued {
		t.Fatalf("canceled startup: checked=%v issued credentials=%v", checked, issued)
	}
}
