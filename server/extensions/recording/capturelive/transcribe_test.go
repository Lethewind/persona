package capturelive

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona/server/extensions/recording/livealgo"
)

func strPtr(v string) *string     { return &v }
func floatPtr(v float64) *float64 { return &v }

// eventWaiter collects feed events into a channel for deterministic tests.
type eventWaiter struct {
	ch chan feedEvent
}

func newEventWaiter() *eventWaiter { return &eventWaiter{ch: make(chan feedEvent, 64)} }

func (w *eventWaiter) sink(_ string, ev feedEvent) {
	select {
	case w.ch <- ev:
	default:
	}
}

// waitEvent blocks until an event matching typ arrives or the deadline passes.
func (w *eventWaiter) waitEvent(t *testing.T, typ string) feedEvent {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		select {
		case ev := <-w.ch:
			if ev.Type == typ {
				return ev
			}
		case <-ctx.Done():
			t.Fatalf("timed out waiting for %s event", typ)
			return feedEvent{}
		}
	}
}

// TestLiveTranscriptionMapsFrames verifies interim/sentence frames become
// projection lines and feed events.
func TestLiveTranscriptionMapsFrames(t *testing.T) {
	waiter := newEventWaiter()
	s, _, _ := newTestService(t, WithLiveEventSink(waiter.sink))
	sess := &scriptedSession{frames: []wire.TranscriptionFrame{
		{Type: wire.TFInterim, Start: floatPtr(0), Text: strPtr("hel")},
		{Type: wire.TFSentence, Start: floatPtr(0), End: floatPtr(1), Text: strPtr("hello")},
	}}
	s.transcriber = &fakeTranscriber{session: sess}

	lt, err := s.StartLiveTranscription(context.Background(), "rec-live")
	if err != nil {
		t.Fatal(err)
	}
	line := waiter.waitEvent(t, "line")
	if line.Text != "hello" || line.N != 1 {
		t.Fatalf("line event = %+v", line)
	}
	s.recMu.RLock()
	st := s.recs["rec-live"]
	if len(st.live) != 1 || st.live[0].Text != "hello" {
		s.recMu.RUnlock()
		t.Fatalf("live = %+v", st.live)
	}
	s.recMu.RUnlock()

	if err := lt.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestBroadcastNotifiesEventSinkExactlyOnce pins the fan-out contract: each
// broadcast is one source event for the sink, regardless of how many feeds
// receive it, and a broadcast with no feeds still reaches the sink once.
func TestBroadcastNotifiesEventSinkExactlyOnce(t *testing.T) {
	sinkCh := make(chan feedEvent, 32)
	s, _, _ := newTestService(t, WithLiveEventSink(func(_ string, ev feedEvent) {
		sinkCh <- ev
	}))

	assertSinkEvent := func(want feedEvent) {
		t.Helper()
		select {
		case got := <-sinkCh:
			if got.Type != want.Type || got.Code != want.Code || got.N != want.N || got.Text != want.Text {
				t.Fatalf("sink event = %+v, want %+v", got, want)
			}
		default:
			t.Fatalf("sink missing %s event", want.Type)
		}
		// broadcast invokes its callbacks synchronously before returning, so
		// any k+1 duplicate is already queued here.
		select {
		case extra := <-sinkCh:
			t.Fatalf("sink received duplicate after %s: %+v", want.Type, extra)
		default:
		}
	}

	noFeed := feedEvent{Type: "problem", Code: "no_feed"}
	s.broadcast("rec-broadcast", noFeed)
	assertSinkEvent(noFeed)

	c1 := dialFeed(t, s, "rec-broadcast")
	c2 := dialFeed(t, s, "rec-broadcast")
	// ready is written only after the feed is registered, so receiving both
	// frames guarantees the two-connection fan-out is observable.
	_ = readFeedEvent(t, c1)
	_ = readFeedEvent(t, c2)

	events := []feedEvent{
		{Type: "line", N: 1, Start: 0, End: 1, Text: "hello"},
		{Type: "interim", Start: 1, Text: "hel"},
		{Type: "problem", Code: "session_dropped"},
	}
	for _, want := range events {
		s.broadcast("rec-broadcast", want)
		assertSinkEvent(want)
		for i, c := range []*wsClient{c1, c2} {
			got := readFeedEvent(t, c)
			if got.Type != want.Type || got.Code != want.Code || got.N != want.N || got.Text != want.Text {
				t.Fatalf("feed %d event = %+v, want %+v", i+1, got, want)
			}
		}
	}
}

// TestLiveTranscriptionDialFailure verifies a dial error is classified.
func TestLiveTranscriptionDialFailure(t *testing.T) {
	s, _, _ := newTestService(t)
	s.transcriber = &fakeTranscriber{dialErr: context.DeadlineExceeded}
	if _, err := s.StartLiveTranscription(context.Background(), "r"); err == nil {
		t.Fatal("expected dial error")
	}
}

// TestLiveTranscriptionDegradesOnReadError verifies an upstream break marks
// degraded and emits a problem without losing audio.
func TestLiveTranscriptionDegradesOnReadError(t *testing.T) {
	waiter := newEventWaiter()
	s, audio, _ := newTestService(t, WithLiveEventSink(waiter.sink))
	audio.data["rec-deg"] = map[int64][]byte{0: {1, 0, 2, 0}}
	sess := &scriptedSession{} // no frames -> Read returns Canceled immediately
	s.transcriber = &fakeTranscriber{session: sess}
	lt, err := s.StartLiveTranscription(context.Background(), "rec-deg")
	if err != nil {
		t.Fatal(err)
	}
	waiter.waitEvent(t, "problem")
	// markDegraded sets the flag before broadcasting the problem event, so
	// receiving it guarantees the state is visible.
	if !lt.Degraded() {
		t.Fatal("expected degraded state")
	}
	if lt.Problem() == "" {
		t.Fatal("expected problem code")
	}
	if audio.lenBytes("rec-deg") != 4 {
		t.Fatal("audio lost during degradation")
	}
	_ = lt.Close()
}

// TestFinalPassMerge reads PCM windows and merges with live lines.
func TestFinalPassMerge(t *testing.T) {
	s, audio, _ := newTestService(t)
	audio.data["rec-final"] = map[int64][]byte{0: make([]byte, 16000)} // 1s
	s.recMu.Lock()
	st := s.getLocked("rec-final", true, time.Now().UTC())
	st.live = []liveSegment{{Start: 0.2, End: 0.8, Text: "live only"}}
	s.recMu.Unlock()

	runner := &fakeFinalRunner{windows: []livealgo.FinalWindow{{
		From: 0, To: 1, Kept: false, Exact: true,
		Sentences: []livealgo.TranscriptSegment{{Start: 0.1, End: 0.9, Text: "final pass"}},
	}}}
	res, err := s.RunFinalPass(context.Background(), "rec-final", runner)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Segments) != 1 || res.Segments[0].Text != "final pass" {
		t.Fatalf("merged = %+v", res.Segments)
	}
	if runner.calls != 1 {
		t.Fatalf("runner calls = %d", runner.calls)
	}
}

// TestFinalPassCancellation verifies context cancel stops the pass.
func TestFinalPassCancellation(t *testing.T) {
	s, _, _ := newTestService(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := s.RunFinalPass(ctx, "r", &fakeFinalRunner{})
	if err != context.Canceled {
		t.Fatalf("err = %v", err)
	}
}

// TestFinalPassQuiesce verifies quiesce blocks a new pass.
func TestFinalPassQuiesce(t *testing.T) {
	s, _, _ := newTestService(t)
	s.BeginQuiesce()
	if _, err := s.RunFinalPass(context.Background(), "r", &fakeFinalRunner{}); err != ErrQuiescing {
		t.Fatalf("err = %v", err)
	}
}

// TestFinalizeAudioIdempotentMissing verifies MarkFinal not-found is tolerated.
func TestFinalizeAudioIdempotentMissing(t *testing.T) {
	s, audio, _ := newTestService(t)
	audio.finalErr = newWireError(404, codeNotFound, "gone")
	if err := s.FinalizeAudio(context.Background(), "missing"); err != nil {
		t.Fatalf("missing final should be idempotent: %v", err)
	}
}
