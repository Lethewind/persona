package assistant

import "testing"

func TestZeroSessionsIsUsable(t *testing.T) {
	var s Sessions // one that never went through NewSessions
	dir := s.Execution()
	if dir == nil {
		t.Fatal("Execution on a zero Sessions returned nil")
	}
	if s.Execution() != dir {
		t.Fatal("Execution must lazily build and return the same directory")
	}
	if s.Life() == nil || s.Segments() == nil {
		t.Fatal("Life and Segments must be non-nil on a zero Sessions")
	}
}

func TestRetireWhileRestoring(t *testing.T) {
	var s Segments
	done, ok := s.Restore("a")
	if !ok {
		t.Fatal("restore blocked")
	}
	if _, ok := s.Retire("a"); ok {
		t.Fatal("retired during restore")
	}
	second, ok := s.Restore("a")
	if !ok {
		t.Fatal("active segment rejected concurrent restore")
	}
	done()
	second()
	retire, ok := s.Retire("a")
	if !ok {
		t.Fatal("retirement blocked")
	}
	defer retire()
	if _, ok := s.Restore("a"); ok {
		t.Fatal("restore raced retirement")
	}
	if !s.Start("op") || s.Start("op") {
		t.Fatal("repeated an unconfirmed start")
	}
	s.Record("a", "first")
	snapshot := s.Snapshot()
	s.Record("a", "second")
	if !s.Accepted("a", "second") || len(snapshot["a"]) != 1 {
		t.Fatal("unstable receipt snapshot")
	}
}
