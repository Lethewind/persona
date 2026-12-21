package lockhealth

import (
	"testing"
	"time"
)

func TestReasonCriticalTables(t *testing.T) {
	for _, query := range []string{
		`UPDATE settings SET value = $1 WHERE key = 'assistant'`,
		`UPDATE public."settings" SET value = $1`,
		`DELETE FROM conversation_items WHERE conversation_id = $1`,
		`SELECT * FROM ONLY conversation_rows WHERE session_id = $1 FOR UPDATE`,
		`WITH blocked AS (SELECT 1) UPDATE conversations SET updated_at = now()`,
	} {
		waits := []Wait{{Age: MinWaitAge, Query: query}}
		if got := Reason(1, waits); got != ReasonCriticalTable {
			t.Errorf("Reason(%q) = %q, want %q", query, got, ReasonCriticalTable)
		}
	}
}

func TestReasonDoesNotTreatConversationColumnAsTable(t *testing.T) {
	query := `UPDATE todos SET conversation_id = $1 WHERE id = $2`
	if got := Reason(1, []Wait{{Age: MinWaitAge, Query: query}}); got != "" {
		t.Fatalf("Reason(%q) = %q, want no signal", query, got)
	}
}

func TestReasonCountAndAge(t *testing.T) {
	highWater := []Wait{{Age: MinWaitAge, Query: `UPDATE todos SET done = true`}, {Age: MinWaitAge, Query: `UPDATE todos SET done = true`}, {Age: MinWaitAge, Query: `UPDATE todos SET done = true`}}
	if got := Reason(HighWaterCount, highWater); got != ReasonHighWater {
		t.Fatalf("Reason(high water) = %q, want %q", got, ReasonHighWater)
	}
	if got := Reason(HighWaterCount, nil); got != "" {
		t.Fatalf("Reason(count without ages) = %q, want no signal", got)
	}
	subsecond := []Wait{{Age: MinWaitAge / 2, Query: `UPDATE settings SET value = $1`}}
	if got := Reason(1, subsecond); got != "" {
		t.Fatalf("sub-second critical wait = %q, want no signal", got)
	}
	subsecondQueue := []Wait{{Age: MinWaitAge / 2, Query: `UPDATE todos SET done = true`}, {Age: MinWaitAge / 2, Query: `UPDATE todos SET done = true`}, {Age: MinWaitAge / 2, Query: `UPDATE todos SET done = true`}}
	if got := Reason(HighWaterCount, subsecondQueue); got != "" {
		t.Fatalf("three sub-second waits = %q, want no high-water signal", got)
	}
	if got := Reason(1, []Wait{{Age: time.Second, Query: `UPDATE todos SET done = true`}}); got != "" {
		t.Fatalf("short ordinary wait = %q, want no signal", got)
	}
	if got := Reason(1, []Wait{{Age: AgedWait, Query: `UPDATE todos SET done = true`}}); got != ReasonAged {
		t.Fatalf("aged ordinary wait = %q, want %q", got, ReasonAged)
	}
}
