package captures

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/captureswire"
)

// loopStore is a minimal captures store: each round the loop takes is signalled on rounds, so a test waits on the
// channel instead of sleeping. It implements the Writer plane the loop uses.
type loopStore struct {
	rounds chan struct{}
}

func (s *loopStore) InsertCapture(context.Context, captureswire.Capture) (captureswire.Capture, bool, error) {
	return captureswire.Capture{}, false, nil
}
func (s *loopStore) Captures(context.Context, captureswire.Filter) ([]captureswire.Capture, error) {
	return nil, nil
}
func (s *loopStore) CapturesToSort(context.Context, int, int) ([]captureswire.Capture, error) {
	select {
	case s.rounds <- struct{}{}:
	default:
	}
	return nil, nil // no rows: the round ends without a model call
}
func (s *loopStore) SetCaptureResult(context.Context, captureswire.CaptureID, assistantwire.CaptureStatus, []byte, []byte, string, bool) (bool, error) {
	return true, nil
}

// fakeModelPort answers the capture.sort resolution as configured; its JSON client is never reached with no rows.
type fakeModelPort struct {
	usable bool
}

func (fakeModelPort) ResolveModel(context.Context, string) (assistantwire.ModelBinding, error) {
	return assistantwire.ModelBinding{Model: "fake"}, nil
}
func (m fakeModelPort) ModelUsable(context.Context, assistantwire.ModelBinding) bool { return m.usable }
func (fakeModelPort) PurposeModel(string) JSONModel                                  { return nil }

// loopHost is the Host the loop test uses: a normalizer, a store and a model port.
type loopHost struct {
	Host
	st     *loopStore
	models ModelPort
}

func (h loopHost) CaptureStore() captureswire.Store {
	if h.st == nil {
		return nil
	}
	return h.st
}
func (h loopHost) Models() ModelPort { return h.models }
func (h loopHost) NormalCategories(cats []string) ([]string, bool) {
	return cats, true
}
func (h loopHost) Background(ctx context.Context) context.Context { return ctx }

func newLoopHost(withStore bool) *loopHost {
	var st *loopStore
	if withStore {
		st = &loopStore{rounds: make(chan struct{}, 16)}
	}
	return &loopHost{st: st, models: fakeModelPort{usable: true}}
}

// waitRound waits for the next loop round the store signalled, or fails after a bounded deadline.
func waitRound(t *testing.T, st *loopStore) {
	t.Helper()
	select {
	case <-st.rounds:
	case <-time.After(5 * time.Second):
		t.Fatal("the capture loop did not run a round in time")
	}
}

// The module loop runs an immediate round and wakes again when the shared Work is kicked (the POST route kicks it).
func TestLoopRunsRoundAndWakes(t *testing.T) {
	h := newLoopHost(true)
	s := New(h)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go s.Loop(ctx)

	waitRound(t, h.st) // the immediate startup round
	s.Kick()           // a new capture kicks the same Work the POST route holds
	waitRound(t, h.st)
}

// The component loop exits when its context is canceled, rather than leaving the registered goroutine running.
func TestLoopStopsOnContextCancel(t *testing.T) {
	h := newLoopHost(true)
	s := New(h)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		s.Loop(ctx)
		close(done)
	}()

	waitRound(t, h.st)
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("capture Loop did not return after context cancellation")
	}
}

// A manager without a database starts the loop with no store: Loop returns at once, instead of spinning.
func TestLoopWithoutStoreReturns(t *testing.T) {
	h := newLoopHost(false)
	s := New(h)
	done := make(chan struct{})
	go func() { s.Loop(context.Background()); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Loop blocked without a store")
	}
}
