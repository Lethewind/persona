package store

import "testing"

func TestRecordCacheAccumulatesSeparateTokenFields(t *testing.T) {
	st := &Store{S: &State{}}
	st.Record("2026-12-13", "daily", 30, 8)
	st.RecordCache("2026-12-13", "daily", 40, 9, 25, 6)
	st.RecordCache("2026-12-13", "daily", 20, 7, 12, 0)

	if len(st.S.Usage) != 1 {
		t.Fatalf("usage rows = %d, want 1", len(st.S.Usage))
	}
	u := st.S.Usage[0]
	if u.Calls != 3 || u.In != 90 || u.Out != 24 {
		t.Fatalf("totals = calls %d in %d out %d, want 3 / 90 / 24", u.Calls, u.In, u.Out)
	}
	if u.CacheRead != 37 || u.CacheWrite != 6 {
		t.Fatalf("cache totals = read %d write %d, want 37 / 6", u.CacheRead, u.CacheWrite)
	}

	st.RecordCache("2026-12-13", "weekly", 10, 2, 3, 4)
	if len(st.S.Usage) != 2 {
		t.Fatalf("different step did not get its own row: %d rows", len(st.S.Usage))
	}
}
