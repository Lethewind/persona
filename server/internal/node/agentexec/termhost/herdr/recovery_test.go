package herdr

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
)

// recycle is a caller of the recovery: it recycles when it gets the claim, and says how that went.
func recycle(s *Starter, stop func() error, logf func(string, ...any)) error {
	finish, err := s.Recycle(context.Background(), "/tmp/herdr.sock", RecycleCooldown, logf)
	if finish == nil {
		return err
	}
	err = stop()
	finish(err)
	return err
}

func TestRecoverStartPaneHappyAndCooldown(t *testing.T) {
	var s Starter
	var probe error
	dialAnswers(t, &probe)
	quiet := func(string, ...any) {}
	stops := 0
	stop := func() error { stops++; return nil }

	if err := recycle(&s, stop, quiet); err != nil {
		t.Fatalf("first recycle failed: %v", err)
	}
	if stops != 1 {
		t.Fatalf("stops=%d, want 1", stops)
	}

	// Second call inside cooldown skips another stop/start and succeeds once socket answers.
	if err := recycle(&s, stop, quiet); err != nil {
		t.Fatalf("cooldown path failed: %v", err)
	}
	if stops != 1 {
		t.Fatalf("cooldown must suppress second recycle: stops=%d", stops)
	}
}

func TestRecoverStartPaneFailedRecycleDoesNotPoisonCooldown(t *testing.T) {
	var s Starter
	probe := error(syscall.ENOENT) // a wait for the server would not end well
	dialAnswers(t, &probe)
	quiet := func(string, ...any) {}
	stops := 0
	stop := func() error {
		if stops++; stops == 1 {
			return errors.New("server is busy")
		}
		return nil
	}

	if err := recycle(&s, stop, quiet); err == nil {
		t.Fatal("first recycle must fail when stop fails")
	}
	if err := recycle(&s, stop, quiet); err != nil {
		t.Fatalf("second recycle after failed stop must not be suppressed by cooldown: %v", err)
	}
	if stops != 2 {
		t.Fatalf("stops=%d, want 2", stops)
	}
}

func TestRecoverStartPaneConcurrentWaiterSharesInFlightFailure(t *testing.T) {
	var s Starter
	waiterLogged := make(chan struct{})
	var waiterOnce sync.Once
	logf := func(format string, args ...any) {
		if strings.Contains(fmt.Sprintf(format, args...), "already in flight") {
			waiterOnce.Do(func() { close(waiterLogged) })
		}
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	var stops atomic.Int32
	stopErr := errors.New("server is busy")
	stop := func() error {
		if stops.Add(1) == 1 {
			close(entered)
		}
		<-release
		return stopErr
	}

	var wg sync.WaitGroup
	errs := make([]error, 2)
	wg.Go(func() { errs[0] = recycle(&s, stop, logf) })
	<-entered
	wg.Go(func() { errs[1] = recycle(&s, stop, logf) })
	<-waiterLogged
	close(release)
	wg.Wait()

	if stops.Load() != 1 {
		t.Fatalf("stops=%d, want 1 shared attempt", stops.Load())
	}
	for i, err := range errs {
		if !errors.Is(err, stopErr) {
			t.Fatalf("caller %d err = %v, want %v", i, err, stopErr)
		}
	}
}
