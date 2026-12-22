package integration_test

import (
	"strings"
	"testing"
	"testing/synctest"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestPriorityQueueLeavesWorkingTurnUntouched(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := newPriorityRelayStore()
		const mainID, leadID = "main-conv", "lead-conv"
		st.seedSetting("assistant", map[string]any{
			"machine_id":   "server",
			"main":         mainID,
			"leaders":      []string{leadID},
			"urgent_relay": true,
		})
		svc, hub := newPriorityRelayService(st,
			proto.Session{SessionID: mainID, MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Main"},
			proto.Session{SessionID: leadID, MachineID: "server", Assistant: true, Status: proto.StatusWorking, Title: "Direction Lead"},
		)
		res := callConversationSend(t, svc, mainID, map[string]any{
			"id": leadID, "text": "queue-p0-without-interrupt", "priority": "p0",
		})
		if res.IsError {
			t.Fatalf("conversation_send failed: %+v", res)
		}
		if sends := hub.snapshotSends(); len(sends) != 0 {
			t.Fatalf("priority alone interrupted the working turn: %+v", sends)
		}
		queue := readRelaySnapshot(t, st).Queue[leadID]
		if len(queue) != 1 || queue[0].Priority != "p0" {
			t.Fatalf("queued p0 = %+v, want one prioritized message", queue)
		}

		hub.setSessions(
			proto.Session{SessionID: mainID, MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Main"},
			proto.Session{SessionID: leadID, MachineID: "server", Assistant: true, Status: proto.StatusIdle, Title: "Direction Lead"},
		)
		drainOneTurn(svc, hub)
		sends := hub.snapshotSends()
		if len(sends) != 1 || !strings.Contains(sends[0].Text, "queue-p0-without-interrupt") {
			t.Fatalf("delivery after the turn = %+v, want exactly one p0 message", sends)
		}
	})
}
