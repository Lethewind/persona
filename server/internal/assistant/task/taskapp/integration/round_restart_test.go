package integration_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestFirstRoundStandsAcrossARestart: in a supervised task's first round (which gets no resumed mark), the hub hears the
// parent start, the parent closes its turn cleanly and exits while its spawned sub-agent still works, and the hub
// restarts. The sub-agent then starts a later turn and ends interrupted before its computer lists it again, so the
// first list the new hub gets (on a new connection) has both already stopped. The new hub knows nothing of the round
// but what was kept: the turn ledger keeps when the round was heard to start, so the sweep reads every stopped link's
// last turn as it does for a resumed round, and the parent's clean end stands for the round: judged exactly once, on
// the parent's words, with the sub-agent named. A parent that wrote no end in the round (its last end is the one read
// as it was linked) still stands for nothing: the round stays held, across a restart too.
func TestFirstRoundStandsAcrossARestart(t *testing.T) {
	restore := assistant.SetSuperviseTimings(10*time.Millisecond, 50*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(restore)
	for _, tc := range []struct {
		name                   string
		parentEnds, childHeard bool
	}{
		{"parent_end_stands_child_start_heard", true, true},
		{"parent_end_stands_child_start_unheard", true, false},
		{"no_parent_end_in_the_round_stays_held", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, hub, database, todoID, parentID := setupRRTaskWithDB(t, true)
			ctx := t.Context()
			childID := "01a27901-first-restart-child"
			rr5BackdateLedger(t, database)
			s.Close()
			s = rr5Restart(t, hub, database, true)
			_ = readStaleTodo(t, s, todoID)
			linkSpawnedChild(t, s, todoID, "box", childID, "Spawned child", "box/"+parentID)
			s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
			callsBefore, receiptsBefore := hub.judgeCalls.Load(), len(readTodoReceipts(t, database, todoID))

			t1 := time.Now().UTC().Add(20 * time.Millisecond)
			if tc.parentEnds {
				hub.setItems(parentID, closedCodexItems(t1, "first-restart-p1", "First round parent clean exit.")...)
			}
			parent := exitedRow("box", parentID, "Codex parent", "codex", "codex_history", false, "", proto.SessionCapabilities{Read: true}, t1, 31)
			working := proto.Session{
				SessionID: childID, MachineID: "box", Agent: "codex", SourceKind: "codex_app_server",
				Title: "Spawned child", Status: proto.StatusWorking, State: proto.StateWorking, Cwd: "/code/app",
				IsSubagent: true, ParentSessionID: parentID,
				Capabilities: &proto.SessionCapabilities{Read: true, Send: true}, UpdatedAt: t1, Rev: 7,
			}
			hub.setSessions("box", working, parent)
			rr5NodeSessions(s, "box", working, parent)
			s.TurnEnded(ctx, assistant.SessionRef{MachineID: "box", SessionID: parentID})
			runSupervisionSweeps(t, s, hub.settleIntegrationHub, 3)
			if judged := hub.judgeCalls.Load() - callsBefore; judged != 0 {
				t.Fatalf("judged %d times while the sub-agent still works", judged)
			}

			s.Close()
			s = rr5Restart(t, hub, database, true)
			waitSettleUntil(t, "the hub's clock past the parent's end", 3*time.Second, func() bool {
				return time.Now().UTC().After(t1.Add(10 * time.Millisecond))
			})
			if tc.childHeard {
				s.TurnStarted(ctx, assistant.SessionRef{MachineID: "box", SessionID: childID})
			}
			t2 := time.Now().UTC().Add(time.Second)
			hub.setConnectedAt("box", time.Now().UTC()) // the computer connects again with both already stopped
			hub.setItems(childID, abortedCodexItems(t2, "first-restart-c1-abort", "Child aborted after the restart")...)
			child := exitedRow("box", childID, "Spawned child", "codex", "codex_history", true, parentID, proto.SessionCapabilities{Read: true}, t2, 8)
			hub.setSessions("box", child, parent)
			rr5NodeSessions(s, "box", child, parent)

			if tc.parentEnds {
				judgedOnce(t, s, hub, database, todoID, callsBefore, "First round parent clean exit")
				if !receiptNames(t, database, todoID, "First round parent clean exit", "Spawned child") {
					t.Fatalf("done receipt does not carry the parent's reply and name the aborted sub-agent: %+v", readTodoReceipts(t, database, todoID))
				}
				return
			}
			runSupervisionSweeps(t, s, hub.settleIntegrationHub, 8)
			s.Close()
			s2 := rr5Restart(t, hub, database, true)
			runSupervisionSweeps(t, s2, hub.settleIntegrationHub, 6)
			cur, receipts := readStaleTodo(t, s2, todoID), readTodoReceipts(t, database, todoID)
			if judged := hub.judgeCalls.Load() - callsBefore; judged != 0 || len(receipts) > receiptsBefore || cur.Supervision.State != "" {
				t.Fatalf("the end read as the parent was linked stood for its first round: judged=%d state=%q receipts=%+v",
					judged, cur.Supervision.State, receipts)
			}
		})
	}
}
