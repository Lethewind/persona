//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// wholeHistoryStore counts the reads of a conversation's whole plan history.
type wholeHistoryStore struct {
	*db.DB
	reads int
}

func (s *wholeHistoryStore) seedPlans(tb testing.TB, old int) {
	tb.Helper()
	now := time.Now().UTC()
	tasks, err := json.Marshal([]PlanTask{{Title: "fix the login crash", Prompt: strings.Repeat("p", 8<<10)}})
	if err != nil {
		tb.Fatal(err)
	}
	for i := range old + 2 {
		at := now.Add(-time.Duration(old+2-i) * time.Hour)
		row := db.TaskPlanRow{ID: fmt.Sprintf("plan_%03d", i), Conversation: "main1", State: planStarted, Tasks: tasks, CreatedAt: at, UpdatedAt: at}
		if i >= old { // two decided just now
			row.UpdatedAt = now
		}
		if err := s.CreateTaskPlan(tb.Context(), row); err != nil {
			tb.Fatal(err)
		}
	}
}

func (s *wholeHistoryStore) TaskPlans(ctx context.Context, conversation string) ([]db.TaskPlanRow, error) {
	s.reads++
	return s.DB.TaskPlans(ctx, conversation)
}

func TestSnapshotRecentPlansReadsNoOldPlans(t *testing.T) {
	st := &wholeHistoryStore{DB: todoTestDB(t)}
	st.seedPlans(t, 20)
	s := newServiceOn(t, newFakeHub().withMachine(), st)
	st.reads = 0
	got := s.snapshotRecentPlans(t.Context(), "main1", time.UTC, time.Now(), nil)
	if len(got) != 2 || got[0].ID != "plan_021" || got[1].ID != "plan_020" {
		t.Fatalf("recent plans = %+v", got)
	}
	if st.reads != 0 {
		t.Fatalf("the snapshot read the whole plan history %d times", st.reads)
	}
}

// BenchmarkSnapshotRecentPlans is what every message's snapshot pays for the recent plans of a conversation with 260
// plans, two of them decided within the window.
func BenchmarkSnapshotRecentPlans(b *testing.B) {
	st := &wholeHistoryStore{DB: todoTestDB(b)}
	st.seedPlans(b, 258)
	s := newServiceOn(b, newFakeHub().withMachine(), st)
	b.ReportAllocs()
	for b.Loop() {
		if got := s.snapshotRecentPlans(b.Context(), "main1", time.UTC, time.Now(), nil); len(got) != 2 {
			b.Fatal(got)
		}
	}
}
