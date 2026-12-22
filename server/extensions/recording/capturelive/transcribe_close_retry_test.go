package capturelive

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

type closeRetrySession struct {
	readStarted chan struct{}
	readOnce    sync.Once
	closeCalls  atomic.Int32
}

func (s *closeRetrySession) Send(context.Context, wire.TranscriptionFrame) error {
	return nil
}

func (s *closeRetrySession) SendAudio(context.Context, []byte) error { return nil }

func (s *closeRetrySession) Read(ctx context.Context) (wire.TranscriptionFrame, error) {
	s.readOnce.Do(func() { close(s.readStarted) })
	<-ctx.Done()
	return wire.TranscriptionFrame{}, ctx.Err()
}

func (s *closeRetrySession) Close() error {
	if s.closeCalls.Add(1) == 1 {
		return errors.New("provider close failed")
	}
	return nil
}

func TestLiveTranscriberCloseFailureCanBeRetriedAndCancelsRead(t *testing.T) {
	sess := &closeRetrySession{readStarted: make(chan struct{})}
	svc, _, _ := newTestService(t, WithTranscriber(&fakeTranscriber{session: sess}))
	ctx, cancel := withTimeout(t)
	defer cancel()

	lt, err := svc.StartLiveTranscription(ctx, "close-retry")
	if err != nil {
		t.Fatalf("StartLiveTranscription: %v", err)
	}
	select {
	case <-sess.readStarted:
	case <-ctx.Done():
		t.Fatal("read loop did not start")
	}

	if err := lt.Close(); err == nil {
		t.Fatal("first Close unexpectedly succeeded")
	}
	if err := lt.Close(); err != nil {
		t.Fatalf("retry Close: %v", err)
	}
	if got := sess.closeCalls.Load(); got != 2 {
		t.Fatalf("session Close calls = %d, want 2", got)
	}
	if err := lt.waitDone(ctx); err != nil {
		t.Fatalf("read loop did not exit after cancellation: %v", err)
	}
}
