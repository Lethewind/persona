package node

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The frame-gate unit/race tests moved with the gate core into package termhost
// (framegate_race_test.go / framegate_adaptive_test.go). This file keeps the two
// node-level integration tests that drive the real RPC peer and the control loop.

type fakeTermControl struct {
	done    chan struct{}
	once    sync.Once
	onClose func()
}

func (c *fakeTermControl) Input(string) error               { return nil }
func (c *fakeTermControl) Resize(int, int) error            { return nil }
func (c *fakeTermControl) Scroll(int, bool, int, int) error { return nil }
func (c *fakeTermControl) Click(int, int) error             { return nil }
func (c *fakeTermControl) Done() <-chan struct{}            { return c.done }
func (c *fakeTermControl) Err() error                       { return errors.New("closed") }
func (c *fakeTermControl) Close() {
	c.once.Do(func() {
		if c.onClose != nil {
			c.onClose()
		}
		close(c.done)
	})
}

type failingTermController struct {
	onControl func(fn func(host.Frame)) error
}

func (c *failingTermController) CanControl() bool { return true }
func (c *failingTermController) Control(_ context.Context, _ host.PaneRef, _, _ int, _ bool, fn func(host.Frame)) (host.Control, error) {
	return nil, c.onControl(fn)
}

func TestTerminalControlErrorDiscardsBufferedFrames(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		n2hR, n2hW := io.Pipe()
		h2nR, h2nW := io.Pipe()
		defer n2hW.Close()
		defer h2nW.Close()

		n := &Node{
			peer:  rpc.New("n", n2hW),
			terms: map[string]*termStream{},
		}
		hub := rpc.New("h", h2nW)

		var mu sync.Mutex
		var frames []string
		hub.OnEvent = func(event string, params json.RawMessage) {
			if event != "terminal.frame" {
				return
			}
			var p struct {
				Data string `json:"data"`
			}
			if json.Unmarshal(params, &p) == nil {
				raw, _ := base64.StdEncoding.DecodeString(p.Data)
				mu.Lock()
				frames = append(frames, string(raw))
				mu.Unlock()
			}
		}
		hubDone := make(chan struct{})
		nodeDone := make(chan struct{})
		go func() { defer close(hubDone); _ = hub.Serve(ctx, n2hR) }()
		go func() { defer close(nodeDone); _ = n.peer.Serve(ctx, h2nR) }()
		defer func() {
			cancel()
			_ = n2hW.Close()
			_ = h2nW.Close()
			<-hubDone
			<-nodeDone
		}()

		b := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
		wantErr := errors.New("control startup failed")
		ctlr := &failingTermController{
			onControl: func(fn func(host.Frame)) error {
				// Emit F1 (sent immediately) and F2 (buffered until the pacing timer), then fail.
				fn(host.Frame{Full: true, Width: 80, Height: 24, Data: b("F1")})
				synctest.Wait()
				fn(host.Frame{Width: 80, Height: 24, Data: b("F2")})
				return wantErr
			},
		}

		_, err := n.terminalControl(ctx, "s1", ctlr, host.PaneRef{ID: "w1:p1"}, termControl{Cols: 80, Rows: 24}, 0)
		if !errors.Is(err, wantErr) {
			t.Fatalf("terminalControl err = %v, want %v", err, wantErr)
		}

		// Advance well past the pacing gap: gate.discard() must have dropped F2 and stopped its timer.
		<-time.After(5 * time.Second)
		synctest.Wait()

		mu.Lock()
		got := append([]string(nil), frames...)
		mu.Unlock()
		if want := []string{"F1"}; fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("terminal.frame payloads after failed control start = %v, want %v", got, want)
		}
	})
}

func TestControlLoopNoFramesOrSendCallsAfterTerminalEndOnLeaseExpiry(t *testing.T) {
	// gap > lease-expiry tick (lease=50ms -> 6th 10ms tick at t=60ms) so lease expiry
	// unambiguously triggers controlLoop -> gate.close() while F2 is still held behind the timer.
	const gap = 200 * time.Millisecond
	const lease = 50 * time.Millisecond

	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		n2hR, n2hW := io.Pipe()
		h2nR, h2nW := io.Pipe()
		defer n2hW.Close()
		defer h2nW.Close()

		n := &Node{
			peer:  rpc.New("n", n2hW),
			terms: map[string]*termStream{},
		}
		hub := rpc.New("h", h2nW)

		var mu sync.Mutex
		var events []string
		var framesBeforeEnd []string
		endSeen := make(chan struct{})
		var endOnce sync.Once
		var ended atomic.Bool
		var sendAfterEnd atomic.Int32
		hub.OnEvent = func(event string, params json.RawMessage) {
			mu.Lock()
			events = append(events, event)
			if event == "terminal.frame" && !ended.Load() {
				var p struct {
					Data string `json:"data"`
				}
				if json.Unmarshal(params, &p) == nil {
					raw, _ := base64.StdEncoding.DecodeString(p.Data)
					framesBeforeEnd = append(framesBeforeEnd, string(raw))
				}
			}
			mu.Unlock()
			if event == "terminal.end" {
				ended.Store(true)
				endOnce.Do(func() { close(endSeen) })
			}
		}
		hubDone := make(chan struct{})
		nodeDone := make(chan struct{})
		go func() { defer close(hubDone); _ = hub.Serve(ctx, n2hR) }()
		go func() { defer close(nodeDone); _ = n.peer.Serve(ctx, h2nR) }()
		defer func() {
			cancel()
			_ = n2hW.Close()
			_ = h2nW.Close()
			<-hubDone
			<-nodeDone
		}()

		b := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
		sctx, scancel := context.WithCancel(ctx)
		s := termhost.NewLeasedStream(scancel, nil, termhost.NewSize(0, 0), 0, lease)

		inFlushSend := make(chan struct{})
		releaseFlushSend := make(chan struct{})
		var gate *termhost.FrameGate
		ctrl := &fakeTermControl{
			done: make(chan struct{}),
			onClose: func() {
				// Simulate a final frame arriving while control is tearing down.
				gate.Put(host.Frame{Data: b("ON_CLOSE")})
			},
		}
		s.SetControl(ctrl)
		n.terms["s1"] = s

		firstFlushFrame := true
		gate = termhost.NewFrameGate(nil, func(f host.Frame) {
			if ended.Load() {
				sendAfterEnd.Add(1)
			}
			if s.IsLeaving() {
				return
			}
			raw, _ := base64.StdEncoding.DecodeString(f.Data)
			if string(raw) == "F2" && firstFlushFrame {
				firstFlushFrame = false
				close(inFlushSend)
				<-releaseFlushSend
			}
			_ = n.peer.Notify("terminal.frame", map[string]any{"session_id": "s1", "data": f.Data})
		})
		gate.SetGap(gap)

		// Prime F1 (sent immediately) and F2 (held behind the 200ms minGap timer).
		gate.Put(host.Frame{Full: true, Data: b("F1")})
		synctest.Wait()
		gate.Put(host.Frame{Data: b("F2")})

		loopDone := make(chan struct{})
		go func() {
			defer close(loopDone)
			n.controlLoop(sctx, "s1", s, gate)
		}()

		// Wait for lease expiry at t=60ms to trigger controlLoop -> gate.close() draining F2.
		<-inFlushSend
		if !gate.Closed() {
			t.Fatal("expected controlLoop -> gate.close() (not rate-limit timer) to drain F2")
		}
		// While controlLoop is draining F2 (before letGo runs), control emits F3; close() must drop it.
		gate.Put(host.Frame{Data: b("F3")})
		close(releaseFlushSend)

		<-endSeen
		<-loopDone
		// Advance past minGap to catch any dangling timer firing after terminal.end.
		<-time.After(2 * gap)
		synctest.Wait()

		if n := sendAfterEnd.Load(); n != 0 {
			t.Fatalf("gate.send invoked %d time(s) after terminal.end", n)
		}
		mu.Lock()
		gotEvents := append([]string(nil), events...)
		gotFrames := append([]string(nil), framesBeforeEnd...)
		mu.Unlock()
		endIdx := -1
		for i, ev := range gotEvents {
			if ev == "terminal.end" {
				endIdx = i
				break
			}
		}
		if endIdx < 0 {
			t.Fatalf("missing terminal.end in %v", gotEvents)
		}
		for _, ev := range gotEvents[endIdx+1:] {
			if ev == "terminal.frame" {
				t.Fatalf("terminal.frame emitted after terminal.end: %v", gotEvents)
			}
		}
		if want := []string{"F1", "F2"}; fmt.Sprint(gotFrames) != fmt.Sprint(want) {
			t.Fatalf("terminal.frame payloads before terminal.end = %v, want %v (F3 and ON_CLOSE must be dropped)", gotFrames, want)
		}
	})
}
