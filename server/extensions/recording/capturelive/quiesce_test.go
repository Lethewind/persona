package capturelive

import (
	"context"
	"sync"
	"testing"
	"time"
)

// TestQuiesceDrainZero verifies BeginQuiesce rejects new admission and Drain
// returns only after every registered activity releases.
func TestQuiesceDrainZero(t *testing.T) {
	s, _, _ := newTestService(t)

	release1, err := s.admit(KindLark, "r1")
	if err != nil {
		t.Fatal(err)
	}
	release2, err := s.admit(KindLark, "r2")
	if err != nil {
		t.Fatal(err)
	}
	if got := s.ActiveCount(""); got != 2 {
		t.Fatalf("active = %d want 2", got)
	}
	if ids := s.SnapshotActive(KindLark); len(ids) != 2 {
		t.Fatalf("snapshot ids = %v", ids)
	}

	s.BeginQuiesce()
	if _, err := s.admit(KindLark, "r3"); err != ErrQuiescing {
		t.Fatalf("admit after quiesce err = %v want ErrQuiescing", err)
	}

	drained := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		drained <- s.Drain(ctx)
	}()

	// Release in-flight units; Drain must then return nil.
	release1()
	release2()
	select {
	case err := <-drained:
		if err != nil {
			t.Fatalf("Drain: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Drain did not return after releases")
	}
	if got := s.ActiveCount(""); got != 0 {
		t.Fatalf("active after drain = %d", got)
	}
}

// TestDrainContextTimeout verifies Drain honors a canceled context while work
// remains.
func TestDrainContextTimeout(t *testing.T) {
	s, _, _ := newTestService(t)
	release, err := s.admit(KindLark, "stuck")
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.Drain(ctx); err != context.Canceled {
		t.Fatalf("Drain err = %v want context.Canceled", err)
	}
}

// TestQuiesceConcurrentAdmissionRace runs admit/release under the race
// detector while quiesce flips.
func TestQuiesceConcurrentAdmissionRace(t *testing.T) {
	s, _, _ := newTestService(t)
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			rel, err := s.admit(KindLark, "r")
			if err != nil {
				return
			}
			rel()
		}(i)
	}
	s.BeginQuiesce()
	wg.Wait()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.Drain(ctx); err != nil {
		t.Fatalf("Drain: %v", err)
	}
}

// TestActiveCountKindFilter verifies per-kind counts.
func TestActiveCountKindFilter(t *testing.T) {
	s, _, _ := newTestService(t)
	r1, _ := s.admit(KindLark, "a")
	defer r1()
	if got := s.ActiveCount(KindLark); got != 1 {
		t.Fatalf("lark count = %d", got)
	}
	if got := s.ActiveCount(Kind("other")); got != 0 {
		t.Fatalf("other count = %d", got)
	}
}
