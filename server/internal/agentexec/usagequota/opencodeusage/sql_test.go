package opencodeusage_test

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/usagequota/opencodeusage"
)

func TestSQLQueryPlansAvoidFullTableScans(t *testing.T) {
	if _, err := exec.LookPath("sqlite3"); err != nil {
		t.Skip("no sqlite3:", err)
	}
	db := filepath.Join(t.TempDir(), "opencode.db")
	run := func(query string) string {
		t.Helper()
		out, err := exec.Command("sqlite3", db, query).CombinedOutput()
		if err != nil {
			t.Fatalf("sqlite3 %q: %v\n%s", query, err, out)
		}
		return string(out)
	}
	run(`
		CREATE TABLE session (id text PRIMARY KEY, directory text NOT NULL);
		CREATE TABLE session_message (
			id text PRIMARY KEY, session_id text NOT NULL, type text NOT NULL,
			seq integer NOT NULL, time_created integer NOT NULL, time_updated integer NOT NULL, data text NOT NULL
		);
		CREATE INDEX session_message_time_created_idx ON session_message (time_created);
		CREATE INDEX session_message_session_time_created_id_idx ON session_message (session_id, time_created, id);
	`)
	for _, tc := range []struct {
		name string
		sql  string
	}{
		{"initial_poll", opencodeusage.PollSQL(false, 0, nil, 1_700_000_000_000)},
		{"zero_last_poll", opencodeusage.PollSQL(true, 0, nil, 1_700_000_000_000)},
		{"incremental_poll", opencodeusage.PollSQL(true, 100, nil, 1_700_000_000_000)},
		{"incremental_with_pending", opencodeusage.PollSQL(true, 100, []int64{90, 95}, 1_700_000_000_000)},
		{"between", opencodeusage.BetweenSQL(1_700_000_000_000, 1_700_086_400_000)},
		{"local_batch", opencodeusage.LocalBatchSQL([]string{"ses_1", "ses_2"}, 1_700_000_000_000, 1_700_086_400_000)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan := run("EXPLAIN QUERY PLAN " + tc.sql)
			if strings.Contains(plan, "SCAN session_message") {
				t.Fatalf("%s fell back to full table scan:\n%s\nsql: %s", tc.name, plan, tc.sql)
			}
		})
	}
}

func TestBackoffAndSessionIDValid(t *testing.T) {
	if opencodeusage.Backoff(0) != 0 || opencodeusage.Backoff(1) != 30*time.Second || opencodeusage.Backoff(10) != 30*time.Minute {
		t.Fatalf("unexpected backoff sequence: %v %v %v", opencodeusage.Backoff(0), opencodeusage.Backoff(1), opencodeusage.Backoff(10))
	}
	if !opencodeusage.SessionIDValid("ses_abc-123") || opencodeusage.SessionIDValid("") || opencodeusage.SessionIDValid("ses'; DROP TABLE session;--") {
		t.Fatal("SessionIDValid failed")
	}
}

func TestLocalBatchesBoundSQLBytes(t *testing.T) {
	ids := make([]string, 100)
	for i := range ids {
		ids[i] = fmt.Sprintf("ses_%024d", i)
	}
	batches := opencodeusage.LocalBatches(ids, 1_700_000_000_000, 1_700_086_400_000)
	if len(batches) < 2 {
		t.Fatalf("expected 100 sessions to split into multiple batches, got %d", len(batches))
	}
	var flat []string
	for i, batch := range batches {
		if len(batch) == 0 || len(batch) > opencodeusage.LocalBatchMaxSessions {
			t.Fatalf("batch %d size %d out of range", i, len(batch))
		}
		sql := opencodeusage.LocalBatchSQL(batch, 1_700_000_000_000, 1_700_086_400_000)
		if len(sql) > opencodeusage.LocalBatchMaxSQLBytes {
			t.Fatalf("batch %d SQL len %d exceeds limit %d", i, len(sql), opencodeusage.LocalBatchMaxSQLBytes)
		}
		flat = append(flat, batch...)
	}
	if len(flat) != len(ids) {
		t.Fatalf("flattened %d ids, want %d", len(flat), len(ids))
	}
	for i := range ids {
		if flat[i] != ids[i] {
			t.Fatalf("id[%d] = %q, want %q", i, flat[i], ids[i])
		}
	}
}
