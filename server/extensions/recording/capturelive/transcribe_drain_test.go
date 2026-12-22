package capturelive

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

// blockingCloseSession stays in Read until released. Close can optionally
// unblock it and can return a scripted error, modeling an upstream close that
// fails while the read pump still needs to finish.
type blockingCloseSession struct {
	started chan struct{}
	release chan struct{}
	closed  chan struct{}

	closeOnce   sync.Once
	releaseOnce sync.Once

	closeErr       error
	unblockOnClose bool
}

func newBlockingCloseSession(closeErr error, unblockOnClose bool) *blockingCloseSession {
	return &blockingCloseSession{
		started:        make(chan struct{}, 1),
		release:        make(chan struct{}),
		closed:         make(chan struct{}),
		closeErr:       closeErr,
		unblockOnClose: unblockOnClose,
	}
}

func (s *blockingCloseSession) Send(context.Context, wire.TranscriptionFrame) error {
	return nil
}

func (s *blockingCloseSession) SendAudio(context.Context, []byte) error { return nil }

func (s *blockingCloseSession) Read(ctx context.Context) (wire.TranscriptionFrame, error) {
	select {
	case s.started <- struct{}{}:
	default:
	}
	select {
	case <-s.release:
		return wire.TranscriptionFrame{}, errors.New("session closed")
	case <-ctx.Done():
		return wire.TranscriptionFrame{}, ctx.Err()
	}
}

func (s *blockingCloseSession) Close() error {
	s.closeOnce.Do(func() {
		close(s.closed)
		if s.unblockOnClose {
			s.unblock()
		}
	})
	return s.closeErr
}

func (s *blockingCloseSession) unblock() {
	s.releaseOnce.Do(func() { close(s.release) })
}

func installLiveRun(s *Service, id string, sess TranscriptionSession) *LiveTranscriber {
	lt := &LiveTranscriber{s: s, id: id, session: sess, done: make(chan struct{})}
	s.liveMu.Lock()
	s.liveRuns[id] = lt
	s.liveMu.Unlock()
	go lt.readLoop(context.Background())
	return lt
}

func waitReadStarted(t *testing.T, sess *blockingCloseSession) {
	t.Helper()
	select {
	case <-sess.started:
	case <-time.After(5 * time.Second):
		t.Fatal("read loop did not reach Read")
	}
}

func waitRunDone(t *testing.T, lt *LiveTranscriber) {
	t.Helper()
	select {
	case <-lt.done:
	case <-time.After(5 * time.Second):
		t.Fatal("read loop did not exit")
	}
}

func storedLiveRun(s *Service, id string) *LiveTranscriber {
	s.liveMu.Lock()
	defer s.liveMu.Unlock()
	return s.liveRuns[id]
}

func TestCloseAllLiveTranscriptionsClosesEveryRunAndJoinsErrors(t *testing.T) {
	s, _, _ := newTestService(t)
	errFirst := errors.New("close first failed")
	errSecond := errors.New("close second failed")
	first := newBlockingCloseSession(errFirst, true)
	second := newBlockingCloseSession(errSecond, true)
	defer first.unblock()
	defer second.unblock()

	ltFirst := installLiveRun(s, "rec-drain-1", first)
	ltSecond := installLiveRun(s, "rec-drain-2", second)
	waitReadStarted(t, first)
	waitReadStarted(t, second)

	ctx, cancel := withTimeout(t)
	defer cancel()
	err := s.closeAllLiveTranscriptions(ctx)
	if !errors.Is(err, errFirst) || !errors.Is(err, errSecond) {
		t.Fatalf("closeAll error = %v, want both close failures", err)
	}
	select {
	case <-first.closed:
	default:
		t.Fatal("first run was not closed")
	}
	select {
	case <-second.closed:
	default:
		t.Fatal("second run was not closed")
	}
	waitRunDone(t, ltFirst)
	waitRunDone(t, ltSecond)
	if got := storedLiveRun(s, "rec-drain-1"); got != nil {
		t.Fatalf("first liveRuns entry after drain = %p, want nil", got)
	}
	if got := storedLiveRun(s, "rec-drain-2"); got != nil {
		t.Fatalf("second liveRuns entry after drain = %p, want nil", got)
	}
}

func TestDrainTimeoutRestoresUnfinishedLiveRunForRetry(t *testing.T) {
	s, _, _ := newTestService(t)
	sess := newBlockingCloseSession(nil, false)
	defer sess.unblock()
	lt := installLiveRun(s, "rec-drain-timeout", sess)
	waitReadStarted(t, sess)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.Drain(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Drain error = %v, want context.Canceled", err)
	}
	if got := storedLiveRun(s, "rec-drain-timeout"); got != lt {
		t.Fatalf("liveRuns entry after timeout = %p, want original %p", got, lt)
	}

	sess.unblock()
	ctx2, cancel2 := withTimeout(t)
	defer cancel2()
	if err := s.Drain(ctx2); err != nil {
		t.Fatalf("second Drain: %v", err)
	}
	waitRunDone(t, lt)
	if got := storedLiveRun(s, "rec-drain-timeout"); got != nil {
		t.Fatalf("liveRuns entry after successful retry = %p, want nil", got)
	}
}

func TestCloseLiveTranscriptionKeepsRunAfterCloseErrorAndTimeout(t *testing.T) {
	s, _, _ := newTestService(t)
	closeErr := errors.New("upstream close failed")
	sess := newBlockingCloseSession(closeErr, false)
	defer sess.unblock()
	lt := installLiveRun(s, "rec-close-one", sess)
	waitReadStarted(t, sess)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := s.CloseLiveTranscription(ctx, "rec-close-one")
	if !errors.Is(err, closeErr) || !errors.Is(err, context.Canceled) {
		t.Fatalf("CloseLiveTranscription error = %v, want close and context errors", err)
	}
	if got := storedLiveRun(s, "rec-close-one"); got != lt {
		t.Fatalf("liveRuns entry after failed close = %p, want original %p", got, lt)
	}
	// Model a transient upstream failure: the retry must call Close again and
	// may now succeed instead of replaying the first error forever.
	sess.closeErr = nil

	sess.unblock()
	ctx2, cancel2 := withTimeout(t)
	defer cancel2()
	if err := s.CloseLiveTranscription(ctx2, "rec-close-one"); err != nil {
		t.Fatalf("retry CloseLiveTranscription: %v", err)
	}
	waitRunDone(t, lt)
	if got := storedLiveRun(s, "rec-close-one"); got != nil {
		t.Fatalf("liveRuns entry after successful retry = %p, want nil", got)
	}
}
