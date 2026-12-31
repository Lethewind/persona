package record

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestFinishRunningCompactionTerminalOnce(t *testing.T) {
	started := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	now := started.Add(time.Minute)
	c := &proto.Compaction{State: proto.CompactionRunning, StartedAt: started}

	if !FinishRunningCompaction(&c, now, "") {
		t.Fatal("first ending should write the terminal record")
	}
	if c.State != proto.CompactionDone || c.Error != "" || !c.StartedAt.Equal(started) || c.FinishedAt == nil {
		t.Fatalf("done record = %+v", c)
	}
	firstFinished := c.FinishedAt

	// A later failure must not overwrite the done result.
	if FinishRunningCompaction(&c, now.Add(time.Minute), "later failure") {
		t.Fatal("second ending wrote again")
	}
	if c.State != proto.CompactionDone || c.Error != "" || c.FinishedAt == nil || !c.FinishedAt.Equal(*firstFinished) {
		t.Fatalf("second ending overwrote the first: %+v", c)
	}

	failed := &proto.Compaction{State: proto.CompactionRunning, StartedAt: started}
	if !FinishRunningCompaction(&failed, now, "first failure") || failed.State != proto.CompactionFailed || failed.Error != "first failure" {
		t.Fatalf("failure record = %+v", failed)
	}
	if FinishRunningCompaction(&failed, now.Add(time.Minute), "") {
		t.Fatal("a failure ending was overwritten by a later success")
	}
	if failed.Error != "first failure" {
		t.Fatalf("error overwritten: %+v", failed)
	}

	var nilCompaction *proto.Compaction
	if FinishRunningCompaction(&nilCompaction, now, "x") || nilCompaction != nil {
		t.Fatal("nil compaction must not be written")
	}
	done := &proto.Compaction{State: proto.CompactionDone}
	if FinishRunningCompaction(&done, now, "x") {
		t.Fatal("non-running compaction must not be written")
	}
}

// A compaction that starts is recorded, also of a session without a record, and gives the record a directory only when it
// has none.
func TestStartRunningCompaction(t *testing.T) {
	at := time.Now()
	s := testStore(map[string]wireRow{"empty": {Launcher: "cl"}, "own": {Launcher: "cl", Cwd: "/kept"}})
	for id, want := range map[string]string{"empty": "/fallback", "own": "/kept", "none": "/fallback"} {
		s.StartCompaction(id, "/fallback", at)
		if got, ok := s.stored(id); !ok || got.Cwd != want || got.Compaction == nil || got.Compaction.State != proto.CompactionRunning || !got.Compaction.StartedAt.Equal(at) {
			t.Errorf("%s: runs in %q, want %q, compaction %+v", id, got.Cwd, want, got.Compaction)
		}
	}
}

// However many ends a compaction has at once, one of them is recorded, and saved once. A guest that was revoked has no
// record to end.
func TestFinishCompactionOnce(t *testing.T) {
	started := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	running := wireRow{Launcher: "claude", Compaction: &proto.Compaction{State: proto.CompactionRunning, StartedAt: started}}
	s := testStore(map[string]wireRow{"c": running, "guest": running})
	var saves, ended atomic.Int32
	s.RevokeGuest("guest", GuestMeeting, "")
	s.Connect(func(string, Saved) { saves.Add(1) }, nil)
	if s.FinishCompaction("guest", "failure") || saves.Load() != 0 {
		t.Fatalf("a revoked guest's compaction was ended, %d saves", saves.Load())
	}
	var all sync.WaitGroup
	start := make(chan struct{})
	for _, failure := range []string{"", "concurrent failure"} {
		all.Go(func() {
			<-start
			if s.FinishCompaction("c", failure) {
				ended.Add(1)
			}
		})
	}
	close(start)
	all.Wait()
	if ended.Load() != 1 || saves.Load() != 1 {
		t.Fatalf("%d ends, %d saves, want one of each", ended.Load(), saves.Load())
	}
	got, _ := s.stored("c")
	c := got.Compaction
	if c == nil || c.State != proto.CompactionDone && (c.State != proto.CompactionFailed || c.Error != "concurrent failure") ||
		!c.StartedAt.Equal(started) || c.FinishedAt == nil || !c.FinishedAt.After(started) {
		t.Fatalf("the record is %+v", c)
	}
}
