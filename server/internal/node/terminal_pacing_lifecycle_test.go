package node

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/rpc"
)

var pacingTestHome = newTestSize(120, 40)

// pacingLifecycleHost provides both ways to watch a pane without starting an external process.
type pacingLifecycleHost struct {
	bareHost
	streams  chan func(host.Frame)
	released chan termSize
}

func (h *pacingLifecycleHost) CanObserve() bool { return true }
func (h *pacingLifecycleHost) CanControl() bool { return true }

func (h *pacingLifecycleHost) PaneSize(context.Context, host.PaneRef) (int, int, error) {
	return pacingTestHome.Cols(), pacingTestHome.Rows(), nil
}

func (h *pacingLifecycleHost) Observe(ctx context.Context, _ host.PaneRef, _, _ int, put func(host.Frame)) error {
	h.streams <- put
	<-ctx.Done()
	return ctx.Err()
}

func (h *pacingLifecycleHost) Control(_ context.Context, _ host.PaneRef, cols, rows int, _ bool, put func(host.Frame)) (host.Control, error) {
	c := &pacingLifecycleControl{fakeTermControl: fakeTermControl{done: make(chan struct{})}, size: newTestSize(cols, rows)}
	c.onClose = func() {
		// A same-size or restoring resize can emit a final redraw while control releases the pane.
		put(lifecycleFrame("restoring redraw", true))
		h.released <- c.size
	}
	h.streams <- put
	return c, nil
}

type pacingLifecycleControl struct {
	fakeTermControl
	size termSize
}

func (c *pacingLifecycleControl) CloseAt(cols, rows int) {
	c.size = newTestSize(cols, rows)
	c.Close()
}

type pacingLifecycleEvent struct {
	termEvent
	at time.Time
}

func pacingLifecycleWire(t *testing.T) (*pacingLifecycleHost, *rpc.Peer, <-chan pacingLifecycleEvent, func()) {
	t.Helper()
	h := &pacingLifecycleHost{
		bareHost: bareHost{kind: host.Herdr},
		streams:  make(chan func(host.Frame), 2),
		released: make(chan termSize, 2),
	}
	n := &Node{hosts: host.NewRegistry(h), agents: map[string]host.Agent{"s1": {PaneID: "w1:p1"}}, state: newState()}
	nodeReads, hubWrites := io.Pipe()
	hubReads, nodeWrites := io.Pipe()
	n.peer = rpc.New("node", nodeWrites)
	n.peer.OnRequest = n.handle
	n.peer.OnEvent = n.onTerminalEvent
	hub := rpc.New("hub", hubWrites)
	events := make(chan pacingLifecycleEvent, 8)
	hub.OnEvent = func(event string, params json.RawMessage) {
		var e termEvent
		if err := json.Unmarshal(params, &e); err != nil {
			t.Errorf("decode %s: %v", event, err)
			return
		}
		e.Event = event
		events <- pacingLifecycleEvent{termEvent: e, at: time.Now()}
	}
	nodeDone, hubDone := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(nodeDone)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel() // As in Node.Serve, the connection context ends when the peer stops reading.
		_ = n.peer.Serve(ctx, nodeReads)
	}()
	go func() {
		defer close(hubDone)
		_ = hub.Serve(context.Background(), hubReads)
	}()
	drop := func() {
		_ = hubWrites.Close()
		_ = hubReads.Close()
		<-nodeDone
		<-hubDone
	}
	t.Cleanup(drop)
	return h, hub, events, drop
}

func lifecycleFrame(data string, full bool) host.Frame {
	return host.Frame{Data: base64.StdEncoding.EncodeToString([]byte(data)), Full: full, Width: 44, Height: 30}
}

func nextPacingFrame(t *testing.T, events <-chan pacingLifecycleEvent, data string, full bool, seq int) pacingLifecycleEvent {
	t.Helper()
	var got pacingLifecycleEvent
	select {
	case got = <-events:
	default:
		t.Fatalf("missing terminal frame %d with %q", seq, data)
	}
	if text, err := base64.StdEncoding.DecodeString(got.Data); err != nil || got.Event != "terminal.frame" ||
		got.SessionID != "s1" || got.Epoch == "" || got.Seq != seq || got.Full != full || string(text) != data {
		t.Fatalf("event = %+v with text %q, want frame %d with %q (full=%v)", got, text, seq, data, full)
	}
	return got
}

func expectNoPacingEvent(t *testing.T, events <-chan pacingLifecycleEvent) {
	t.Helper()
	select {
	case got := <-events:
		t.Fatalf("unexpected terminal event: %+v", got)
	default:
	}
}

func watchPacingControl(t *testing.T, hub *rpc.Peer, pace string) {
	t.Helper()
	var res struct {
		Control bool `json:"control"`
		Pacing  bool `json:"pacing"`
		Cols    int  `json:"cols"`
		Rows    int  `json:"rows"`
	}
	params := map[string]any{"session_id": "s1", "control": map[string]int{"cols": 44, "rows": 30}, "pace": pace}
	if err := hub.Call(context.Background(), "terminal.watch", params, &res); err != nil {
		t.Fatal(err)
	}
	if !res.Control || !res.Pacing || res.Cols != 44 || res.Rows != 30 {
		t.Fatalf("terminal.watch = %+v, want paced control at 44×30", res)
	}
}

func expectPacingSizeRestored(t *testing.T, released <-chan termSize) {
	t.Helper()
	select {
	case got := <-released:
		if got != pacingTestHome {
			t.Fatalf("released at %v, want original pane size %v", got, pacingTestHome)
		}
	default:
		t.Fatal("terminal control did not restore the pane size")
	}
}

func TestTerminalPacingLeaseExpiryRestoresPane(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, hub, events, _ := pacingLifecycleWire(t)
		started := time.Now()
		watchPacingControl(t, hub, "desktop_local")
		put := <-h.streams
		put(lifecycleFrame("screen", true))
		synctest.Wait()
		first := nextPacingFrame(t, events, "screen", true, 1)

		// A pace change and output near expiry must leave the original lease deadline in place.
		<-time.After(termLease - 30*time.Millisecond)
		if err := hub.Call(context.Background(), "terminal.pace", map[string]string{"session_id": "s1", "pace": "desktop_remote"}, nil); err != nil {
			t.Fatal(err)
		}
		put(lifecycleFrame("echo", false))
		synctest.Wait()
		echo := nextPacingFrame(t, events, "echo", false, 2)
		if echo.Epoch != first.Epoch {
			t.Fatalf("pace changed epoch from %q to %q", first.Epoch, echo.Epoch)
		}
		put(lifecycleFrame("paced", false))
		<-time.After(15 * time.Millisecond)
		synctest.Wait()
		expectNoPacingEvent(t, events)
		<-time.After(time.Millisecond)
		synctest.Wait()
		paced := nextPacingFrame(t, events, "paced", false, 3)
		if paced.Epoch != first.Epoch || paced.at.Sub(echo.at) != 16*time.Millisecond {
			t.Fatalf("diff epoch %q after %v, want epoch %q after 16ms", paced.Epoch, paced.at.Sub(echo.at), first.Epoch)
		}

		// The lease check is periodic and expires on the first tick strictly after the lease.
		<-time.After(time.Until(started.Add(termLease + termLease/5 + time.Millisecond)))
		synctest.Wait()
		expectPacingSizeRestored(t, h.released)
		select {
		case got := <-events:
			if got.Event != "terminal.end" || !got.Control || got.Taken || got.Error == "" {
				t.Fatalf("event = %+v, want terminal.end for expired control", got)
			}
		default:
			t.Fatal("missing terminal.end after lease expiry")
		}
		expectNoPacingEvent(t, events)
	})
}

func TestTerminalPacingConnectionDropRestoresPaneWithPendingFrame(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, hub, events, drop := pacingLifecycleWire(t)
		watchPacingControl(t, hub, "desktop_local")
		put := <-h.streams
		put(lifecycleFrame("screen", true))
		synctest.Wait()
		first := nextPacingFrame(t, events, "screen", true, 1)
		put(lifecycleFrame("local", false))
		<-time.After(8 * time.Millisecond)
		synctest.Wait()
		local := nextPacingFrame(t, events, "local", false, 2)
		if local.at.Sub(first.at) != 8*time.Millisecond {
			t.Fatalf("desktop_local diff followed first frame by %v, want 8ms", local.at.Sub(first.at))
		}
		put(lifecycleFrame("pending", false))
		synctest.Wait()
		expectNoPacingEvent(t, events)

		disconnected := time.Now()
		drop()
		synctest.Wait()
		expectPacingSizeRestored(t, h.released)
		if !time.Now().Equal(disconnected) {
			t.Fatalf("restoration after disconnect waited %v", time.Since(disconnected))
		}
		expectNoPacingEvent(t, events)
	})
}

func TestTerminalWatchUsesDefaultPaceForLegacyOrUnknownProfile(t *testing.T) {
	for _, tc := range []struct {
		name string
		pace string
	}{
		{name: "legacy watch"},
		{name: "unknown profile", pace: "future_profile"},
		{name: "mobile", pace: "mobile"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h, hub, events, _ := pacingLifecycleWire(t)
				params := map[string]string{"session_id": "s1"}
				if tc.pace != "" {
					params["pace"] = tc.pace
				}
				var res struct {
					Cols    int  `json:"cols"`
					Rows    int  `json:"rows"`
					Control bool `json:"control"`
				}
				if err := hub.Call(context.Background(), "terminal.watch", params, &res); err != nil {
					t.Fatal(err)
				}
				if res.Cols != 120 || res.Rows != 40 || res.Control {
					t.Fatalf("terminal.watch = %+v, want observe at the pane's size", res)
				}
				put := <-h.streams
				started := time.Now()
				put(lifecycleFrame("screen", true))
				synctest.Wait()
				first := nextPacingFrame(t, events, "screen", true, 1)
				if !first.at.Equal(started) {
					t.Fatalf("idle frame delayed by %v", first.at.Sub(started))
				}
				put(lifecycleFrame("split ", false))
				<-time.After(29 * time.Millisecond)
				synctest.Wait()
				expectNoPacingEvent(t, events)
				put(lifecycleFrame("diff", false))
				<-time.After(time.Millisecond)
				synctest.Wait()
				diff := nextPacingFrame(t, events, "split diff", false, 2)
				if diff.Epoch != first.Epoch || diff.at.Sub(first.at) != 30*time.Millisecond {
					t.Fatalf("diff epoch %q after %v, want epoch %q after 30ms", diff.Epoch, diff.at.Sub(first.at), first.Epoch)
				}
			})
		})
	}
}
