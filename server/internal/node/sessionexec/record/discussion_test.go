package record

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/compaction"
)

func TestDiscussionCommitAllowed(t *testing.T) {
	const prior = `{"version":1}`
	const next = `{"version":2}`
	const incarnation = "inc-1"
	profile := compaction.Discussion()

	t.Run("identical content accepted without write", func(t *testing.T) {
		accepted, write := DiscussionCommitAllowed(context.Background(), false, prior, prior, profile, false, false, incarnation, incarnation, prior)
		if !accepted || write {
			t.Fatalf("accepted=%v write=%v, want true/false", accepted, write)
		}
	})
	t.Run("changed ledger accepted and writes", func(t *testing.T) {
		accepted, write := DiscussionCommitAllowed(context.Background(), false, prior, prior, profile, false, false, incarnation, incarnation, next)
		if !accepted || !write {
			t.Fatalf("accepted=%v write=%v, want true/true", accepted, write)
		}
	})

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	cases := []struct {
		name    string
		ctx     context.Context
		loading bool
		ledger  string
		profile compaction.CompactionProfile
		guest   bool
		retired bool
		incarn  string
	}{
		{"canceled context", canceled, false, prior, profile, false, false, incarnation},
		{"still loading", context.Background(), true, prior, profile, false, false, incarnation},
		{"ledger changed", context.Background(), false, `{"version":9}`, profile, false, false, incarnation},
		{"profile changed", context.Background(), false, prior, compaction.Delivery(), false, false, incarnation},
		{"guest present", context.Background(), false, prior, profile, true, false, incarnation},
		{"retired", context.Background(), false, prior, profile, false, true, incarnation},
		{"incarnation changed", context.Background(), false, prior, profile, false, false, "inc-2"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			accepted, write := DiscussionCommitAllowed(tc.ctx, tc.loading, tc.ledger, prior, tc.profile, tc.guest, tc.retired, tc.incarn, incarnation, next)
			if accepted || write {
				t.Fatalf("accepted=%v write=%v, want false/false", accepted, write)
			}
		})
	}
}

// The ledger a capture read is looked at again as its result is recorded: one that changed meanwhile stands.
func TestRecordDiscussion(t *testing.T) {
	const prior, next = `{"version":1}`, `{"version":2}`
	s := testStore(map[string]wireRow{"changed": {CompactProfile: compaction.Discussion(), DiscussionLedger: `{"version":9}`, Incarnation: "inc-1"},
		"same": {CompactProfile: compaction.Discussion(), DiscussionLedger: prior, Incarnation: "inc-1"}})
	saves := 0
	s.Connect(func(string, Saved) { saves++ }, nil)
	if s.RecordDiscussion(t.Context(), "changed", prior, next, "inc-1") || saves != 0 {
		t.Fatalf("a stale ledger was accepted, %d saves", saves)
	}
	if !s.RecordDiscussion(t.Context(), "same", prior, next, "inc-1") || saves != 1 {
		t.Fatalf("the ledger was not recorded once, %d saves", saves)
	}
	if got, _ := s.stored("same"); got.DiscussionLedger != next {
		t.Fatalf("the record keeps %s", got.DiscussionLedger)
	}
}
