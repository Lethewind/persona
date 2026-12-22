package schedule

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetstate"
	"github.com/nwverse/persona/server/internal/proto"
)

type interruptedHost struct {
	Host
	row, raw     proto.Session
	missing, own bool
}

func (h *interruptedHost) Session(context.Context, string, string) (proto.Session, bool) {
	return h.row, true
}
func (h *interruptedHost) DecoratedSession(string, string) (proto.Session, bool) { return h.row, true }
func (h *interruptedHost) NodeSession(string, string) (proto.Session, bool)      { return h.raw, !h.missing }
func (h *interruptedHost) OwnQuestionOut(string, string) bool                    { return h.own }
func (h *interruptedHost) ManagerCardsOf(string, string) (int, bool)             { return 1, true }
func (h *interruptedHost) AgentState(s proto.Session, t time.Time) string {
	return fleetstate.AgentState(s, t)
}
func (h *interruptedHost) StateWithBackground(state string, s proto.Session) (string, bool) {
	return fleetstate.StateWithBackground(state, s)
}

func TestInterruptedScheduleIgnoresOnlyManagerCard(t *testing.T) {
	waiting := []proto.UndeliveredMessage{{Reason: proto.UndeliveredAwaitingReceipt, State: proto.UndeliveredWaiting}}
	for _, tt := range []struct {
		name   string
		change func(*interruptedHost)
	}{
		{"manager alone", nil},
		{"an own question", func(h *interruptedHost) { h.own = true }},
		{"changed count", func(h *interruptedHost) { h.row.PendingInteractions++ }},
		{"missing raw session", func(h *interruptedHost) { h.missing = true }},
		{"new turn", func(h *interruptedHost) { h.raw.Status = proto.StatusWorking }},
		{"native working", func(h *interruptedHost) { h.raw.State = proto.StateWorking }},
		{"native waiting", func(h *interruptedHost) { h.raw.State = proto.StateNeedsYou }},
		{"native unknown", func(h *interruptedHost) { h.raw.State = proto.StateUnknown }},
		{"native pending", func(h *interruptedHost) { h.raw.PendingInteractions = 1 }},
		{"native starting", func(h *interruptedHost) { h.raw.Starting = true }},
		{"starting", func(h *interruptedHost) { h.row.Starting = true }},
		{"queued delivery", func(h *interruptedHost) { h.row.Undelivered = &waiting }},
		{"workflow", func(h *interruptedHost) { h.raw.Workflows = []proto.Workflow{{Status: proto.WorkflowRunning}} }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			raw := proto.Session{SessionID: "s", Status: proto.StatusInterrupted}
			h := &interruptedHost{raw: raw, row: raw}
			h.row.State, h.row.PendingInteractions = proto.StateNeedsYou, 1
			if tt.change != nil {
				tt.change(h)
			}
			c := Component{host: h}
			if busy := c.SessionBusy(t.Context(), "m", "s"); busy != (tt.change != nil) {
				t.Fatalf("busy=%v", busy)
			}
			if !proto.BlocksPlannedSwitch(h.row) || h.row.PendingInteractions < 1 || h.row.State != proto.StateNeedsYou {
				t.Fatal("the private schedule check changed the published waiting card")
			}
		})
	}
}
