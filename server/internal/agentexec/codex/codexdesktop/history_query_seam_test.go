package codexdesktop

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// TestCodexHistoryLastTurnsQueryResolvesAfterInit guards the package-level copy
// trap: codexHistoryLastTurnsQuery must resolve QuerySQLite at call time, so a
// seam installed after package initialization (the node bridge does it in init)
// is observed instead of the nil default captured at init.
func TestCodexHistoryLastTurnsQueryResolvesAfterInit(t *testing.T) {
	oldQuery, oldStamp := QuerySQLite, CodexSQLiteStamp
	t.Cleanup(func() {
		QuerySQLite = oldQuery
		CodexSQLiteStamp = oldStamp
	})

	var calls int
	QuerySQLite = func(_ context.Context, db, query string, into any) error {
		calls++
		if got := filepath.Base(db); got != "thread_history_1.sqlite" {
			t.Errorf("query db = %q, want thread_history_1.sqlite", got)
		}
		if query != LatestTurnStatusQuery {
			t.Errorf("query = %q, want %q", query, LatestTurnStatusQuery)
		}
		rows, ok := into.(*[]lastTurnRow)
		if !ok {
			t.Fatalf("into type %T, want *[]lastTurnRow", into)
		}
		*rows = append(*rows, lastTurnRow{Thread: "thread-1", Status: "interrupted"})
		return nil
	}
	CodexSQLiteStamp = func() string { return "test-stamp" }

	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "thread_history_1.sqlite"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	codexHistoryLastTurnsCache.Delete(home)

	got := CodexHistoryLastTurnsIn(home, nil)
	if calls != 1 {
		t.Fatalf("post-init QuerySQLite called %d times, want 1 (the dynamic seam was not used)", calls)
	}
	if got["thread-1"] != "interrupted" {
		t.Fatalf("last turns = %v, want thread-1=interrupted", got)
	}
}

// TestCodexHistoryLastTurnsNilQueryIsAnErrorNotAPanic confirms an unwired query
// seam fails understandably (the error is cached and the read yields no rows)
// rather than dereferencing a nil function.
func TestCodexHistoryLastTurnsNilQueryIsAnErrorNotAPanic(t *testing.T) {
	oldQuery, oldStamp := QuerySQLite, CodexSQLiteStamp
	t.Cleanup(func() {
		QuerySQLite = oldQuery
		CodexSQLiteStamp = oldStamp
	})
	QuerySQLite = nil
	CodexSQLiteStamp = func() string { return "test-stamp" }

	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "thread_history_1.sqlite"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	codexHistoryLastTurnsCache.Delete(home)

	if got := CodexHistoryLastTurnsIn(home, nil); got != nil {
		t.Fatalf("unwired query returned %v, want nil", got)
	}
}
