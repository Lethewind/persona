package capturelive

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona/server/extensions/recording/livealgo"
)

// LiveTranscriber runs one duplex real-time transcription session for a
// recording: PCM frames go to the Transcriber port, provider interim/sentence
// frames update the live projection and are pushed to feed connections. It
// degrades explicitly when the upstream stream breaks: already persisted
// audio ranges remain readable and the session records a problem state.
//
// It performs no time.Sleep; the read loop is event-driven and cancellation
// driven.
type LiveTranscriber struct {
	s  *Service
	id string

	mu          sync.Mutex
	session     TranscriptionSession
	cancel      context.CancelFunc
	closed      bool
	closeFailed bool
	started     bool
	degraded    bool
	problem     string

	// done is closed by the read pump when it exits, making the run drainable.
	done     chan struct{}
	doneOnce sync.Once

	// live is the ordered transcript segments for this session.
	live []liveSegment
}

// StartLiveTranscription returns the recording's shared live run, creating it
// only when no usable run exists. Phone and Lark audio entry points therefore
// cannot dial duplicate providers for the same recording, and a reconnect
// reuses the run while its upstream session is alive. Creation is serialized
// per recording.
func (s *Service) StartLiveTranscription(ctx context.Context, id string) (*LiveTranscriber, error) {
	unlock := s.lockRecording("transcribe:" + id)
	defer unlock()

	s.liveMu.Lock()
	if lt := s.liveRuns[id]; lt != nil && lt.usable() {
		s.liveMu.Unlock()
		return lt, nil
	}
	s.liveMu.Unlock()

	if s.transcriber == nil {
		return nil, newWireError(501, codeCapabilityDisabled, "transcription is not configured")
	}
	sess, err := s.transcriber.Dial(ctx)
	if err != nil {
		return nil, wrapWireError(502, codeUnavailable, "transcription dial failed", err)
	}
	runCtx, cancel := context.WithCancel(context.Background())
	lt := &LiveTranscriber{s: s, id: id, session: sess, cancel: cancel, done: make(chan struct{})}
	start := wire.TranscriptionFrame{Type: wire.TFStart, Mode: wire.TranscriptionLive, Language: ""}
	if err := sess.Send(ctx, start); err != nil {
		cancel()
		_ = sess.Close()
		return nil, wrapWireError(502, codeUnavailable, "transcription start failed", err)
	}
	lt.started = true

	s.liveMu.Lock()
	if old := s.liveRuns[id]; old != nil && old.usable() {
		// Another creator won despite the per-id lock only if a stale entry was
		// replaced concurrently; keep the first healthy run and close ours.
		s.liveMu.Unlock()
		cancel()
		_ = sess.Close()
		return old, nil
	}
	s.liveRuns[id] = lt
	s.liveMu.Unlock()

	go lt.readLoop(runCtx)
	return lt, nil
}

// usable reports whether the run can accept more audio. A run whose upstream
// broke is replaced on the next connection rather than reused forever.
func (lt *LiveTranscriber) usable() bool {
	lt.mu.Lock()
	defer lt.mu.Unlock()
	return !lt.closed && !lt.degraded && lt.session != nil
}

// writeLiveAudio forwards one durably stored PCM frame to the shared run.
// Transcription is an enhancement: a provider failure degrades the live view
// but never turns an already durable audio append into a failed upload.
func (s *Service) writeLiveAudio(ctx context.Context, id string, pcm []byte) {
	if s.transcriber == nil || len(pcm) == 0 {
		return
	}
	lt, err := s.StartLiveTranscription(ctx, id)
	if err != nil {
		return
	}
	if err := lt.WriteAudio(ctx, pcm); err != nil {
		lt.markDegraded("session_dropped")
	}
}

// CloseLiveTranscription closes and removes one recording's shared run and
// waits for its read pump to exit or ctx to end. It is safe when no run exists.
// A run whose read pump has not exited is retained for a later close attempt.
func (s *Service) CloseLiveTranscription(ctx context.Context, id string) error {
	s.liveMu.Lock()
	lt := s.liveRuns[id]
	delete(s.liveRuns, id)
	s.liveMu.Unlock()
	if lt == nil {
		return nil
	}
	return s.closeLiveRun(ctx, id, lt)
}

type liveRunRef struct {
	id string
	lt *LiveTranscriber
}

// closeAllLiveTranscriptions drains every shared run after the audio admits
// have reached zero. Every run is closed and waited on; failures are joined
// instead of abandoning the remaining runs.
func (s *Service) closeAllLiveTranscriptions(ctx context.Context) error {
	s.liveMu.Lock()
	runs := make([]liveRunRef, 0, len(s.liveRuns))
	for id, lt := range s.liveRuns {
		delete(s.liveRuns, id)
		runs = append(runs, liveRunRef{id: id, lt: lt})
	}
	s.liveMu.Unlock()

	var errs []error
	// Trigger every upstream close before waiting on any read pump, so one
	// blocked session cannot prevent the others from being closed.
	for _, run := range runs {
		if err := run.lt.Close(); err != nil {
			errs = append(errs, fmt.Errorf("close transcription %s: %w", run.id, err))
		}
	}
	for _, run := range runs {
		if err := run.lt.waitDone(ctx); err != nil {
			errs = append(errs, fmt.Errorf("wait for transcription %s: %w", run.id, err))
		}
		s.restoreLiveRunIfRunning(run.id, run.lt)
	}
	return errors.Join(errs...)
}

// closeLiveRun closes one run, waits for its read pump even when Close fails,
// and keeps the run reachable when the pump is still alive.
func (s *Service) closeLiveRun(ctx context.Context, id string, lt *LiveTranscriber) error {
	var errs []error
	if err := lt.Close(); err != nil {
		errs = append(errs, fmt.Errorf("close transcription %s: %w", id, err))
	}
	if err := lt.waitDone(ctx); err != nil {
		errs = append(errs, fmt.Errorf("wait for transcription %s: %w", id, err))
	}
	s.restoreLiveRunIfRunning(id, lt)
	return errors.Join(errs...)
}

// restoreLiveRunIfRunning makes an unfinished run visible to a later Drain,
// Resume or CloseLiveTranscription. A newer run for the same recording wins;
// the old one is never overwritten.
func (s *Service) restoreLiveRunIfRunning(id string, lt *LiveTranscriber) {
	if lt.doneClosed() {
		return
	}
	s.liveMu.Lock()
	defer s.liveMu.Unlock()
	if _, exists := s.liveRuns[id]; !exists {
		s.liveRuns[id] = lt
	}
}

func (lt *LiveTranscriber) doneClosed() bool {
	if lt.done == nil {
		return true
	}
	select {
	case <-lt.done:
		return true
	default:
		return false
	}
}

func (lt *LiveTranscriber) waitDone(ctx context.Context) error {
	if lt.done == nil {
		return nil
	}
	select {
	case <-lt.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// WriteAudio sends one PCM frame to the upstream session.
func (lt *LiveTranscriber) WriteAudio(ctx context.Context, pcm []byte) error {
	lt.mu.Lock()
	defer lt.mu.Unlock()
	if lt.closed || lt.session == nil {
		return ErrQuiescing
	}
	return lt.session.SendAudio(ctx, pcm)
}

// Close ends the upstream session. It is idempotent.
func (lt *LiveTranscriber) Close() error {
	lt.mu.Lock()
	shouldClose := !lt.closed || lt.closeFailed
	lt.closed = true
	sess := lt.session
	cancel := lt.cancel
	lt.mu.Unlock()
	// Cancellation unblocks Read even when the provider Close fails. A failed
	// Close remains retryable on a later drain; a successful one need not be
	// repeated.
	if cancel != nil {
		cancel()
	}
	if sess == nil || !shouldClose {
		return nil
	}
	err := sess.Close()
	lt.mu.Lock()
	lt.closeFailed = err != nil
	lt.mu.Unlock()
	return err
}

// Degraded reports whether the upstream stream broke and live mode degraded.
func (lt *LiveTranscriber) Degraded() bool {
	lt.mu.Lock()
	defer lt.mu.Unlock()
	return lt.degraded
}

// Problem returns the standing problem code ("" when healthy).
func (lt *LiveTranscriber) Problem() string {
	lt.mu.Lock()
	defer lt.mu.Unlock()
	return lt.problem
}

func (lt *LiveTranscriber) readLoop(ctx context.Context) {
	if lt.done != nil {
		defer lt.doneOnce.Do(func() { close(lt.done) })
	}
	for {
		lt.mu.Lock()
		sess := lt.session
		closed := lt.closed
		lt.mu.Unlock()
		if closed || sess == nil {
			return
		}
		frame, err := sess.Read(ctx)
		if err != nil {
			if ctx.Err() == nil {
				lt.markDegraded("session_dropped")
			}
			return
		}
		lt.handleFrame(frame)
	}
}

func (lt *LiveTranscriber) handleFrame(frame wire.TranscriptionFrame) {
	switch frame.Type {
	case wire.TFInterim:
		if frame.Start == nil || frame.Text == nil {
			return
		}
		lt.s.broadcast(lt.id, feedEvent{Type: "interim", Start: *frame.Start, Text: *frame.Text})
	case wire.TFSentence:
		sg := liveSegmentFromFrame(frame)
		if sg.Text == "" {
			return
		}
		lt.mu.Lock()
		lt.live = append(lt.live, sg)
		n := len(lt.live)
		lt.mu.Unlock()
		lt.s.appendLiveLine(lt.id, sg)
		lt.s.broadcast(lt.id, feedEvent{
			Type:  "line",
			N:     n,
			Start: sg.Start,
			End:   sg.End,
			Text:  sg.Text,
		})
	case wire.TFError:
		code := frame.Code
		if code == "" {
			code = "transcription_error"
		}
		fatal := frame.Fatal
		lt.mu.Lock()
		lt.problem = code
		if fatal {
			lt.degraded = true
		}
		lt.mu.Unlock()
		lt.s.broadcast(lt.id, feedEvent{Type: "problem", Code: code})
		if fatal {
			lt.s.broadcast(lt.id, feedEvent{Type: "error", Code: code, Fatal: true})
		}
	case wire.TFDone:
		_ = lt.Close()
	}
}

func (lt *LiveTranscriber) markDegraded(code string) {
	lt.mu.Lock()
	lt.degraded = true
	lt.problem = code
	lt.mu.Unlock()
	// The audio ranges already persisted through AudioStore remain the source
	// for the final pass; broadcast the standing problem without sleeping.
	lt.s.broadcast(lt.id, feedEvent{Type: "problem", Code: code})
}

func liveSegmentFromFrame(frame wire.TranscriptionFrame) liveSegment {
	sg := liveSegment{}
	if frame.Start != nil {
		sg.Start = *frame.Start
	}
	if frame.End != nil {
		sg.End = *frame.End
	}
	if frame.Text != nil {
		sg.Text = *frame.Text
	}
	return sg
}

// appendLiveLine persists one recognized line and then appends it to the
// projection and advances the positional next cursor. The per-recording lock
// keeps this write ordered with HTTP live appends and PUT segments.
func (s *Service) appendLiveLine(id string, sg liveSegment) {
	unlock := s.lockRecording(id)
	defer unlock()

	s.recMu.RLock()
	var next []liveSegment
	if st := s.recs[id]; st != nil {
		next = append([]liveSegment(nil), st.live...)
	}
	next = append(next, sg)
	s.recMu.RUnlock()

	if err := s.saveLiveProjection(context.Background(), id, next); err != nil {
		s.broadcast(id, feedEvent{Type: "problem", Code: "live_persist_failed"})
		return
	}

	s.recMu.Lock()
	st := s.getLocked(id, true, time.Now().UTC())
	st.live = next
	st.liveNext = len(next)
	st.updatedAt = time.Now().UTC()
	s.recMu.Unlock()
}

// broadcast writes one event to every open feed for id. It is best-effort: a
// slow or closed feed is removed by its own read loop.
func (s *Service) broadcast(id string, ev feedEvent) {
	s.feedMu.Lock()
	feeds := make([]*feedConn, 0, len(s.feeds))
	for f := range s.feeds {
		if f.id == id {
			feeds = append(feeds, f)
		}
	}
	s.feedMu.Unlock()
	for _, f := range feeds {
		// Fan-out writes must not emit to the sink per connection; the single
		// emit below reports this event once for the whole broadcast.
		_ = f.writeJSONFrame(ev)
	}
	s.emitEventSink(id, ev)
}

// encodeTimeline is a small helper used by tests and future timeline apply.
func encodeTimeline(v any) json.RawMessage {
	raw, _ := json.Marshal(v)
	return raw
}

// Ensure livealgo is referenced for the final-pass merge semantics in
// transcribe_final.go; keep the import used here via the audio rate constant
// mirror.
var _ = livealgo.AudioRate
