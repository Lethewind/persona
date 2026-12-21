//go:build !node_shard || node_agy

package node

import (
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// The companion lists every Antigravity conversation in the assistant's directory. The list keeps the assistant's
// quiet ones to the node's own bounds, and keeps whatever the manager names or is under way.
func TestBoundQuietAgyAssistants(t *testing.T) {
	n, _ := runtimeNode(t)
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	assistant := func(id string) {
		n.state.put(id, sessionState{Launcher: agyAgent, Cwd: t.TempDir(), RuntimeAssistant: true})
	}
	var rows []proto.Session
	row := func(id, status string, age time.Duration) {
		rows = append(rows, proto.Session{SessionID: id, Agent: agyAgent, Status: status, UpdatedAt: now.Add(-age)})
	}
	const quietRecent = maxAssistantOffline + 30
	for i := range quietRecent { // a scheduled task's fresh conversation every few minutes
		id := fmt.Sprintf("agy-quiet-%03d", i)
		assistant(id)
		row(id, proto.StatusIdle, time.Duration(i)*5*time.Minute)
	}
	for _, id := range []string{"agy-old", "agy-kept", "agy-working", "agy-unseen"} {
		assistant(id)
	}
	row("agy-old", proto.StatusDone, 8*24*time.Hour)
	row("agy-kept", proto.StatusIdle, 30*24*time.Hour)
	row("agy-working", proto.StatusWorking, 30*24*time.Hour)
	row("agy-unseen", proto.StatusIdle, 30*24*time.Hour)
	rows[len(rows)-1].UnseenResult = true
	row("agy-not-assistant", proto.StatusIdle, 30*24*time.Hour) // the companion's own window bounds these
	n.setKept([]string{"agy-kept"})

	got := n.boundQuietAgyAssistants(rows, now)
	listed := map[string]bool{}
	for _, s := range got {
		listed[s.SessionID] = true
	}
	for i := range quietRecent {
		id := fmt.Sprintf("agy-quiet-%03d", i)
		if want := i < maxAssistantOffline; listed[id] != want {
			t.Fatalf("%s listed=%v, want %v (newest %d quiet ones)", id, listed[id], want, maxAssistantOffline)
		}
	}
	for id, want := range map[string]bool{"agy-old": false, "agy-kept": true, "agy-working": true, "agy-unseen": true, "agy-not-assistant": true} {
		if listed[id] != want {
			t.Errorf("%s listed=%v, want %v", id, listed[id], want)
		}
	}
	if len(got) != maxAssistantOffline+4 {
		t.Fatalf("listed %d rows, want %d", len(got), maxAssistantOffline+4)
	}
	for i := 1; i < maxAssistantOffline; i++ { // the rows left keep their order
		if got[i].SessionID != fmt.Sprintf("agy-quiet-%03d", i) {
			t.Fatalf("row %d is %s", i, got[i].SessionID)
		}
	}
}
