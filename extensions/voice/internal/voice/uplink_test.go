package voice

import (
	"context"
	"net"
	"net/http"
	"sync"

	"github.com/coder/websocket"
)

// fakeLink is an upstream socket that takes everything and says only what a test puts in out (nil: nothing), for the
// tests that need a session up without a service (the built-in's tests used the fake dialect's stand-in under this
// name; the package has no fake dialect).
type fakeLink struct {
	once   sync.Once
	closed chan struct{}
	out    chan []byte
}

func newFakeLink() *fakeLink { return &fakeLink{closed: make(chan struct{})} }

func (f *fakeLink) Read(ctx context.Context) (websocket.MessageType, []byte, error) {
	select {
	case b := <-f.out:
		return websocket.MessageText, b, nil
	case <-ctx.Done():
		return 0, nil, ctx.Err()
	case <-f.closed:
		return 0, nil, net.ErrClosed
	}
}

func (f *fakeLink) Write(context.Context, websocket.MessageType, []byte) error {
	select {
	case <-f.closed:
		return net.ErrClosed
	default:
		return nil
	}
}

func (f *fakeLink) Close(websocket.StatusCode, string) error { return f.CloseNow() }

func (f *fakeLink) CloseNow() error {
	f.once.Do(func() { close(f.closed) })
	return nil
}

// fakeWire is a wire that frames everything as the built-in's fake dialect did (fake.*) and decodes nothing, for the
// tests of a wire that takes quiet context within a session (quietContextWire, meeting.go): no dialect the package
// has does (the built-in's fake dialect was the only one), so this stand-in under the fake dialect's old name keeps
// those tests of the meeting call's own code.
type fakeWire struct{}

func (fakeWire) url(string, string) (string, error) { return "", nil }
func (fakeWire) header() http.Header                { return http.Header{} }
func (fakeWire) start(session) any                  { return map[string]any{"type": "fake.start"} }
func (fakeWire) audio([]byte) any                   { return map[string]any{"type": "fake.audio"} }
func (fakeWire) text(s string) any                  { return map[string]any{"type": "fake.text", "text": s} }
func (fakeWire) say(s, _ string) []any              { return []any{map[string]any{"type": "fake.say", "text": s}} }
func (fakeWire) reply(delegation, s string, final bool, _ string) []any {
	return []any{map[string]any{"type": "fake.reply", "delegation_id": delegation, "text": s, "final": final}}
}
func (fakeWire) quietContext(s string) []any {
	return []any{map[string]any{"type": "fake.context", "text": s}}
}
func (fakeWire) acks() bool            { return false }
func (fakeWire) close() any            { return map[string]any{"type": "fake.close"} }
func (fakeWire) decode([]byte) []event { return nil }
func (fakeWire) outputRate(in int) int { return in }
