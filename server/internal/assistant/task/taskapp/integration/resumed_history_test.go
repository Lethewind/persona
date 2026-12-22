package integration_test

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestResumedReviewAfterRuntimeLoss(t *testing.T) {
	for _, tc := range []struct {
		name                         string
		history, archived, userCheck bool
	}{
		{"history", true, false, false},
		{"archived", false, true, false},
		{"archived history with owner check", true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, hub, id, sid := setupSupervisedStaleEnv(t, `{"verdict":"done","reason":"tests pass"}`)
			ref := assistant.SessionRef{MachineID: "box", SessionID: sid}
			s.TurnStarted(t.Context(), ref)
			runDoneCheck(t, s, id)
			s.TurnStarted(t.Context(), ref)
			row := proto.Session{MachineID: "box", SessionID: sid, Title: "Worker", Status: proto.StatusOffline, State: proto.StateOffline, Archived: tc.archived}
			if tc.history {
				row.Agent, row.SourceKind = "codex", "codex_history"
				row.Capabilities = &proto.SessionCapabilities{Read: true}
			}
			check := func(blocked bool) {
				t.Helper()
				view, err := runToolOn(t, s, "server", "main0001", "task_get", map[string]any{"id": id})
				if err != nil || strings.Contains(view, "new_round_pending") != blocked {
					t.Errorf("task_get blocked = %v, want %v (err %v)", strings.Contains(view, "new_round_pending"), blocked, err)
				}
				if readStaleTodo(t, s, id).Supervision.ResumedAt == nil {
					t.Fatal("lost the unjudged marker before review")
				}
			}
			check(true)
			hub.setSessions("box", row)
			check(false)
			if _, err := runToolOn(t, s, "server", "main0001", "task_review", map[string]any{
				"todo_id": id, "verdict": "accepted", "user_check": tc.userCheck, "note": "Verified the delivery", "checks": acceptChecks(),
			}); err != nil {
				t.Fatal(err)
			}
			got := readStaleTodo(t, s, id)
			if got.Supervision.ResumedAt != nil || (got.DoneAt == nil) != tc.userCheck {
				t.Fatalf("unexpected review result: %+v", got.Supervision)
			}
		})
	}
}

func TestResumedReviewNamesLivePeer(t *testing.T) {
	s, hub, id, sid := setupSupervisedStaleEnv(t, `{"verdict":"done","reason":"tests pass"}`)
	ref := assistant.SessionRef{MachineID: "box", SessionID: sid}
	s.TurnStarted(t.Context(), ref)
	runDoneCheck(t, s, id)
	linkSpawnedChild(t, s, id, "box", "peer", "Peer worker", "box/"+sid)
	s.TurnStarted(t.Context(), ref)
	history := proto.Session{MachineID: "box", SessionID: sid, Status: proto.StatusOffline, SourceKind: "codex_history", Archived: true}
	for _, status := range []string{proto.StatusWorking, proto.StatusIdle} {
		hub.setSessions("box", history, proto.Session{MachineID: "box", SessionID: "peer", Title: "Peer worker", Status: status})
		_, err := runToolOn(t, s, "server", "main0001", "task_review", map[string]any{
			"todo_id": id, "verdict": "accepted", "note": "Verified the delivery", "checks": acceptChecks(),
		})
		if err == nil || !strings.Contains(err.Error(), "Peer worker") {
			t.Fatalf("%s peer must block acceptance by name, got %v", status, err)
		}
		if got := readStaleTodo(t, s, id); got.DoneAt != nil || got.Supervision.ResumedAt == nil {
			t.Fatal("refused review consumed the marker")
		}
	}
}
