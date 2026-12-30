package termhost

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/host"
)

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

		d := newTestTerminals("")
		var mu sync.Mutex
		var frames []string
		d.onFrame = func(ev recordedTermEvent) {
			raw, _ := base64.StdEncoding.DecodeString(ev.Data)
			mu.Lock()
			frames = append(frames, string(raw))
			mu.Unlock()
		}
		m := d.manager()

		wantErr := errors.New("control startup failed")
		ctlr := &failingTermController{
			onControl: func(fn func(host.Frame)) error {
				// Emit F1 (sent immediately) and F2 (buffered until the pacing timer), then fail.
				fn(host.Frame{Full: true, Width: 80, Height: 24, Data: b64Text("F1")})
				synctest.Wait()
				fn(host.Frame{Width: 80, Height: 24, Data: b64Text("F2")})
				return wantErr
			},
		}

		_, err := m.control(ctx, "s1", ctlr, host.PaneRef{ID: "w1:p1"}, NewControlRequest(80, 24, false, false), 0, nil)
		if !errors.Is(err, wantErr) {
			t.Fatalf("control err = %v, want %v", err, wantErr)
		}

		// Advance well past the pacing gap: gate.Discard() must have dropped F2 and stopped its timer.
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
	// unambiguously triggers controlLoop -> gate.Close() while F2 is still held behind the timer.
	const gap = 200 * time.Millisecond
	const lease = 50 * time.Millisecond

	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		d := newTestTerminals("")
		var mu sync.Mutex
		var events []string
		var framesBeforeEnd []string
		endSeen := make(chan struct{})
		var endOnce sync.Once
		var ended atomic.Bool
		var sendAfterEnd atomic.Int32
		d.onFrame = func(ev recordedTermEvent) {
			mu.Lock()
			events = append(events, ev.Event)
			if !ended.Load() {
				raw, _ := base64.StdEncoding.DecodeString(ev.Data)
				framesBeforeEnd = append(framesBeforeEnd, string(raw))
			}
			mu.Unlock()
		}
		d.onEnd = func(ev recordedTermEvent) {
			mu.Lock()
			events = append(events, ev.Event)
			mu.Unlock()
			ended.Store(true)
			endOnce.Do(func() { close(endSeen) })
		}
		m := d.manager()

		sctx, scancel := context.WithCancel(ctx)
		s := newLeasedStream(scancel, nil, NewSize(0, 0), 0, lease)

		inFlushSend := make(chan struct{})
		releaseFlushSend := make(chan struct{})
		var gate *FrameGate
		ctrl := &fakeTermControl{
			done: make(chan struct{}),
			onClose: func() {
				// Simulate a final frame arriving while control is tearing down.
				gate.Put(host.Frame{Data: b64Text("ON_CLOSE")})
			},
		}
		s.setControl(ctrl)
		d.streams.Set("s1", s)

		firstFlushFrame := true
		gate = newFrameGate(nil, func(f host.Frame) {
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
			_ = m.link.peer.Notify(FrameEvent, map[string]any{"session_id": "s1", "data": f.Data})
		})
		gate.SetGap(gap)

		// Prime F1 (sent immediately) and F2 (held behind the 200ms minGap timer).
		gate.Put(host.Frame{Full: true, Data: b64Text("F1")})
		synctest.Wait()
		gate.Put(host.Frame{Data: b64Text("F2")})

		loopDone := make(chan struct{})
		go func() {
			defer close(loopDone)
			m.controlLoop(sctx, "s1", s, gate)
		}()

		// Wait for lease expiry at t=60ms to trigger controlLoop -> gate.Close() draining F2.
		<-inFlushSend
		if !gate.closedFlag() {
			t.Fatal("expected controlLoop -> gate.Close() (not rate-limit timer) to drain F2")
		}
		// While controlLoop is draining F2 (before letGo runs), control emits F3; close() must drop it.
		gate.Put(host.Frame{Data: b64Text("F3")})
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
