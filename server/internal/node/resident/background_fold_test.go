package resident

import (
	"testing"
	"time"
)

type fakeAsks struct{ ids []string }

func (f fakeAsks) PendingToolUseIDs(string) []string { return f.ids }

func TestBackgroundPendingToolUseIDsUnionsAndDedupes(t *testing.T) {
	ledger := NewPermLedger()
	now := time.Now()
	seed := func(session, toolUseID string) {
		p := newPerm(PermRequest{sessionID: session, toolUseID: toolUseID, toolName: "ask_user"}, now)
		ledger.SeedForTest(p)
	}
	seed("s1", "perm-1")
	seed("s1", "perm-2")
	seed("s2", "other-session")

	asks := fakeAsks{ids: []string{"ask-1", "perm-1", "ask-2"}}
	got := BackgroundPendingToolUseIDs(ledger, asks, "s1")
	want := map[string]bool{"perm-1": true, "perm-2": true, "ask-1": true, "ask-2": true}
	if len(got) != len(want) {
		t.Fatalf("ids = %v, want %v", got, want)
	}
	for _, id := range got {
		if !want[id] {
			t.Fatalf("unexpected id %q in %v", id, got)
		}
	}
	// Nil tables are safe.
	if got := BackgroundPendingToolUseIDs(nil, nil, "s1"); len(got) != 0 {
		t.Fatalf("nil tables must yield no ids, got %v", got)
	}
}
