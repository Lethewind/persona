package termhost

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/host"
)

type homeTestHost struct {
	mu           sync.Mutex
	cols, rows   int
	paneSizeErr  error
	failCols     int
	started      []Size
	released     []Size
	plainClosed  int
	observed     []Size
	observeCh    chan Size
	controlFrame func(put func(host.Frame))
}

func (h *homeTestHost) Kind() string                                             { return host.Herdr }
func (h *homeTestHost) Version(context.Context) string                           { return "" }
func (h *homeTestHost) Snapshot(context.Context) (*host.Layout, error)           { return nil, nil }
func (h *homeTestHost) Agents(context.Context) ([]host.Agent, error)             { return nil, nil }
func (h *homeTestHost) Agent(context.Context, host.PaneRef) (*host.Agent, error) { return nil, nil }
func (h *homeTestHost) Read(context.Context, host.PaneRef, host.ReadOpts) (string, error) {
	return "", nil
}
func (h *homeTestHost) SendText(context.Context, host.PaneRef, string) error       { return nil }
func (h *homeTestHost) SendKeys(context.Context, host.PaneRef, ...string) error    { return nil }
func (h *homeTestHost) Prompt(context.Context, host.PaneRef, string) error         { return nil }
func (h *homeTestHost) PaneProcesses(context.Context, host.PaneRef) ([]int, error) { return nil, nil }
func (h *homeTestHost) PaneEnv() string                                            { return "" }
func (h *homeTestHost) CanObserve() bool                                           { return true }
func (h *homeTestHost) CanControl() bool                                           { return true }
func (h *homeTestHost) PaneSize(context.Context, host.PaneRef) (int, int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.paneSizeErr != nil {
		return 0, 0, h.paneSizeErr
	}
	return h.cols, h.rows, nil
}
func (h *homeTestHost) Observe(ctx context.Context, _ host.PaneRef, cols, rows int, put func(host.Frame)) error {
	sz := NewSize(cols, rows)
	h.mu.Lock()
	h.observed = append(h.observed, sz)
	ch := h.observeCh
	h.mu.Unlock()
	if ch != nil {
		ch <- sz
	}
	put(host.Frame{Full: true, Width: cols, Height: rows, Data: b64Text("FULL")})
	<-ctx.Done()
	return ctx.Err()
}
func (h *homeTestHost) Control(_ context.Context, _ host.PaneRef, cols, rows int, _ bool, put func(host.Frame)) (host.Control, error) {
	h.mu.Lock()
	failCols := h.failCols
	h.mu.Unlock()
	if failCols > 0 && cols == failCols {
		return nil, errors.New("herdr: cannot attach")
	}
	h.mu.Lock()
	h.started = append(h.started, NewSize(cols, rows))
	h.cols, h.rows = cols, rows
	onFrame := h.controlFrame
	h.mu.Unlock()
	c := &fakeTermControl{done: make(chan struct{})}
	c.onCloseAt = func(rc, rr int) {
		put(host.Frame{Full: true, Width: rc, Height: rr, Data: b64Text("REDRAW")})
		h.mu.Lock()
		h.released = append(h.released, NewSize(rc, rr))
		h.cols, h.rows = rc, rr
		h.mu.Unlock()
	}
	c.onClose = func() {
		h.mu.Lock()
		h.plainClosed++
		h.mu.Unlock()
	}
	if onFrame != nil {
		onFrame(put)
	} else {
		put(host.Frame{Full: true, Width: cols, Height: rows, Data: b64Text("FULL")})
	}
	return c, nil
}

func TestManagerHomeSizeHandoverAndGiveBack(t *testing.T) {
	t.Run("unwatch restores original home size and drops leaving redraw", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			h := &homeTestHost{cols: 189, rows: 52}
			d := newTestTerminals("")
			d.hosts = []host.Host{h}
			d.paneOf["s1"] = "w1:p1"
			m := d.manager()

			req := NewControlRequest(44, 30, false, false)
			if _, err := m.WatchWithOutput(ctx, "s1", &req, "", nil); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			stream := d.streams.Of("s1")
			d.streams.Unwatch("s1")
			synctest.Wait()
			if !stream.IsLeaving() {
				t.Fatal("stream did not enter leaving state")
			}
			h.mu.Lock()
			got := append([]Size(nil), h.released...)
			h.mu.Unlock()
			if len(got) != 1 || got[0] != NewSize(189, 52) {
				t.Fatalf("released = %+v, want [189x52]", got)
			}
			if evs := d.Events(); len(evs) != 1 || evs[0].Event != FrameEvent {
				t.Fatalf("events = %+v, want only initial frame (no redraw after leaving)", evs)
			}
		})
	})

	t.Run("handover skips intermediate restore and keeps initial home size", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			h := &homeTestHost{cols: 189, rows: 52}
			d := newTestTerminals("")
			d.hosts = []host.Host{h}
			d.paneOf["s1"] = "w1:p1"
			m := d.manager()

			r1 := NewControlRequest(44, 30, false, false)
			if _, err := m.WatchWithOutput(ctx, "s1", &r1, "", nil); err != nil {
				t.Fatal(err)
			}
			r2 := NewControlRequest(40, 20, true, false)
			if _, err := m.WatchWithOutput(ctx, "s1", &r2, "", nil); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			h.mu.Lock()
			midReleased := len(h.released)
			h.mu.Unlock()
			if midReleased != 0 {
				t.Fatalf("handover restored %d times in between, want 0", midReleased)
			}
			d.streams.Unwatch("s1")
			synctest.Wait()
			h.mu.Lock()
			got := append([]Size(nil), h.released...)
			h.mu.Unlock()
			if len(got) != 1 || got[0] != NewSize(189, 52) {
				t.Fatalf("final restore = %+v, want initial [189x52]", got)
			}
		})
	})

	t.Run("failed handover gives original size back via giveBack", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			h := &homeTestHost{cols: 189, rows: 52, failCols: 33}
			d := newTestTerminals("")
			d.hosts = []host.Host{h}
			d.paneOf["s1"] = "w1:p1"
			m := d.manager()

			r1 := NewControlRequest(44, 30, false, false)
			if _, err := m.WatchWithOutput(ctx, "s1", &r1, "", nil); err != nil {
				t.Fatal(err)
			}
			r2 := NewControlRequest(33, 20, false, false)
			if _, err := m.WatchWithOutput(ctx, "s1", &r2, "", nil); err == nil {
				t.Fatal("expected control at 33 columns to fail")
			}
			synctest.Wait()
			h.mu.Lock()
			started := append([]Size(nil), h.started...)
			h.mu.Unlock()
			if len(started) != 2 || started[0] != NewSize(44, 30) || started[1] != NewSize(189, 52) {
				t.Fatalf("started = %+v, want [44x30 189x52]", started)
			}
		})
	})

	t.Run("observe restarts at new pane size when PaneSize changes", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			h := &homeTestHost{cols: 189, rows: 52, observeCh: make(chan Size, 4)}
			d := newTestTerminals("")
			d.hosts = []host.Host{h}
			d.paneOf["s1"] = "w1:p1"
			m := d.manager()

			out, err := m.WatchWithOutput(ctx, "s1", nil, "", nil)
			if err != nil || out.Cols() != 189 || out.Rows() != 52 || out.Control() {
				t.Fatalf("WatchWithOutput = %+v, %v", out, err)
			}
			if got := <-h.observeCh; got != NewSize(189, 52) {
				t.Fatalf("first observe = %+v, want 189x52", got)
			}
			h.mu.Lock()
			h.cols, h.rows = 150, 45
			h.mu.Unlock()
			<-time.After(sizeEvery + time.Millisecond)
			synctest.Wait()
			if got := <-h.observeCh; got != NewSize(150, 45) {
				t.Fatalf("restarted observe = %+v, want 150x45", got)
			}
			d.streams.Unwatch("s1")
			synctest.Wait()
		})
	})
}
