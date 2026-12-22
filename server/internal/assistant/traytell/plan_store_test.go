package traytell

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

type historyRows struct {
	legacyCalls int
	windowCalls int
	since       time.Time
}

func (h *historyRows) TaskPlansMadeSince(_ context.Context, since time.Time) ([]db.TaskPlanRow, error) {
	h.since = since
	return []db.TaskPlanRow{{ID: "legacy"}}, nil
}

func TestRowsRequiresHistoryStore(t *testing.T) {
	if _, err := Rows(t.Context(), struct{}{}, time.Time{}, 0); !errors.Is(err, ErrHistory) {
		t.Fatalf("Rows error = %v, want ErrHistory", err)
	}
}

func TestRowsUsesFullLegacyHistoryForActivityWindow(t *testing.T) {
	store := &historyRows{}
	if _, err := Rows(t.Context(), store, time.Now(), 5000); err != nil {
		t.Fatal(err)
	}
	if !store.since.IsZero() {
		t.Fatalf("legacy read was prefiltered at %v; recently updated old plans would be lost", store.since)
	}
}

func TestRowsUsesBoundedStoreWhenAvailable(t *testing.T) {
	store := &boundedHistoryRows{}
	since := time.Now().Round(0)
	rows, err := Rows(t.Context(), store, since, 5000)
	if err != nil || len(rows) != 1 || rows[0].ID != "window" || store.legacyCalls != 0 || store.windowCalls != 1 || store.since != since || store.limit != 5000 {
		t.Fatalf("Rows = %#v, %v; store = %+v", rows, err, store)
	}
	rows, err = Rows(t.Context(), store, since, 0)
	if err != nil || len(rows) != 1 || rows[0].ID != "legacy" || store.legacyCalls != 1 {
		t.Fatalf("full Rows = %#v, %v; legacy calls %d", rows, err, store.legacyCalls)
	}
}

type boundedHistoryRows struct {
	historyRows
	legacyCalls int
	windowCalls int
	since       time.Time
	limit       int
}

func (s *boundedHistoryRows) TaskPlansMadeSince(context.Context, time.Time) ([]db.TaskPlanRow, error) {
	s.legacyCalls++
	return []db.TaskPlanRow{{ID: "legacy"}}, nil
}

func (s *boundedHistoryRows) TaskPlansMadeSinceWindow(_ context.Context, since time.Time, limit int) ([]db.TaskPlanRow, error) {
	s.windowCalls, s.since, s.limit = s.windowCalls+1, since, limit
	return []db.TaskPlanRow{{ID: "window"}}, nil
}
