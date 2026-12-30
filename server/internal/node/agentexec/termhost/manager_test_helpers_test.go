package termhost

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/secretref/scrub"
)

type recordedTermEvent struct {
	Event     string
	SessionID string
	Epoch     string
	Seq       int
	Full      bool
	Cols      int
	Rows      int
	Data      string
	Error     string
	Control   bool
	Taken     bool
	TakenBack bool
	At        time.Time
}

type fakeTermControl struct {
	done      chan struct{}
	once      sync.Once
	onClose   func()
	onCloseAt func(cols, rows int)
	onResize  func(cols, rows int)
	err       error
}

func (c *fakeTermControl) Input(string) error               { return nil }
func (c *fakeTermControl) Scroll(int, bool, int, int) error { return nil }
func (c *fakeTermControl) Click(int, int) error             { return nil }
func (c *fakeTermControl) Done() <-chan struct{}            { return c.done }
func (c *fakeTermControl) Resize(cols, rows int) error {
	if c.onResize != nil {
		c.onResize(cols, rows)
	}
	return nil
}
func (c *fakeTermControl) Err() error {
	if c.err != nil {
		return c.err
	}
	return errors.New("closed")
}
func (c *fakeTermControl) Close() {
	c.once.Do(func() {
		if c.onClose != nil {
			c.onClose()
		}
		close(c.done)
	})
}
func (c *fakeTermControl) CloseAt(cols, rows int) {
	if c.onCloseAt != nil {
		c.onCloseAt(cols, rows)
	}
	c.Close()
}

// testTerminals is a node connection for the Manager without a node: the streams it owns, a real peer whose lines are
// recorded as the hub would read them, and the computer around it.
type testTerminals struct {
	mu      sync.Mutex
	streams Streams
	dir     string
	hosts   []host.Host
	paneOf  map[string]string
	events  []recordedTermEvent
	onFrame func(recordedTermEvent)
	onEnd   func(recordedTermEvent)
}

func newTestTerminals(dir string) *testTerminals {
	return &testTerminals{dir: dir, paneOf: map[string]string{}}
}

func (d *testTerminals) manager() *Manager {
	return NewManager(&d.streams, NewLink(rpc.New("node", d), host.NewRegistry(d.hosts...), scrub.NewSecretScrubber(), d.dir, Lease), d)
}

// Write is the hub's end of the connection.
func (d *testTerminals) Write(line []byte) (int, error) {
	var wire struct {
		Event  string `json:"event"`
		Params struct {
			SessionID string `json:"session_id"`
			Epoch     string `json:"epoch"`
			Seq       int    `json:"seq"`
			Full      bool   `json:"full"`
			Cols      int    `json:"cols"`
			Rows      int    `json:"rows"`
			Data      string `json:"data"`
			Error     string `json:"error"`
			Control   bool   `json:"control"`
			Taken     bool   `json:"taken"`
			TakenBack bool   `json:"taken_back"`
		} `json:"params"`
	}
	if err := json.Unmarshal(line, &wire); err != nil {
		return 0, err
	}
	p := wire.Params
	ev := recordedTermEvent{Event: wire.Event, SessionID: p.SessionID, Epoch: p.Epoch, Seq: p.Seq, Full: p.Full, Cols: p.Cols,
		Rows: p.Rows, Data: p.Data, Error: p.Error, Control: p.Control, Taken: p.Taken, TakenBack: p.TakenBack, At: time.Now()}
	d.mu.Lock()
	d.events = append(d.events, ev)
	cb := d.onFrame
	if ev.Event == endEvent {
		cb = d.onEnd
	}
	d.mu.Unlock()
	if cb != nil {
		cb(ev)
	}
	return len(line), nil
}

func (d *testTerminals) Pane(_ context.Context, id string) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if p, ok := d.paneOf[id]; ok {
		return p, nil
	}
	return "", errors.New("pane not found")
}
func (d *testTerminals) OrcaFitter() host.Fitter { return nil }
func (d *testTerminals) OutputPaused() bool      { return false }
func (d *testTerminals) Logf(string, ...any)     {}

func (d *testTerminals) Events() []recordedTermEvent {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]recordedTermEvent(nil), d.events...)
}

func b64Text(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
