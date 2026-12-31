package termhost

import (
	"context"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/nwverse/persona/server/internal/host"
)

// sizedControl keeps the pane's size as herdr's control does.
type sizedControl struct {
	*fakeTermControl
	mu    sync.Mutex
	sizes []Size
}

func (c *sizedControl) Resize(cols, rows int) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sizes = append(c.sizes, NewSize(cols, rows))
	return nil
}

func (c *sizedControl) resized() []Size {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]Size(nil), c.sizes...)
}

// redrawControl can redraw the pane at the size it has.
type redrawControl struct{ *sizedControl }

func (c redrawControl) Redraw() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sizes = append(c.sizes, c.sizes[len(c.sizes)-1])
	return nil
}

type refreshHost struct {
	homeTestHost
	ctl host.Control
	put func(host.Frame)
}

func (h *refreshHost) Control(_ context.Context, _ host.PaneRef, _, _ int, _ bool, put func(host.Frame)) (host.Control, error) {
	h.put = put
	return h.ctl, nil
}

// The phone turns while the frame that fills the replay goes out. The whole frame asked for next comes at the phone's
// new size, not at the old one of that frame, which would turn the pane back.
func TestReplayRefreshKeepsTheResizedPane(t *testing.T) {
	for name, tc := range map[string]struct {
		redraws bool
		want    Size
	}{
		"a control that redraws":         {true, NewSize(80, 24)},
		"a control that only can resize": {false, NewSize(44, 30)}, // the frame's size is all it can be asked for
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				sized := &sizedControl{fakeTermControl: &fakeTermControl{done: make(chan struct{})}}
				h := &refreshHost{homeTestHost: homeTestHost{cols: 189, rows: 52}, ctl: sized}
				if tc.redraws {
					h.ctl = redrawControl{sized}
				}
				d := newTestTerminals("")
				d.hosts = []host.Host{h}
				d.paneOf["s1"] = "w1:p1"
				m := d.manager()
				d.onFrame = func(recordedTermEvent) {
					m.OnEvent("terminal.resize", []byte(`{"session_id":"s1","cols":80,"rows":24}`))
				}
				p := NewControlRequest(44, 30, false, false)
				if _, err := m.WatchWithOutput(ctx, "s1", &p, "", nil); err != nil {
					t.Fatal(err)
				}
				h.put(host.Frame{Width: 44, Height: 30, Data: b64Text(strings.Repeat("x", replayLimit))})
				synctest.Wait()
				if got := sized.resized(); len(got) != 2 || got[0] != NewSize(80, 24) || got[1] != tc.want {
					t.Errorf("pane sizes %+v, want 80x24 and a whole frame at %+v", got, tc.want)
				}
				d.streams.Unwatch("s1")
				synctest.Wait()
			})
		})
	}
}
