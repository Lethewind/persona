package integration_test

import (
	"context"
	"encoding/json"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type quietCloseHub struct {
	*backlogHub
	live  backlogHub
	stops int
}

func (h *quietCloseHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	switch call.Method {
	case assistant.DeviceSessionGet:
		return h.live.DeviceCall(ctx, call)
	case assistantwire.DeviceSessionStop:
		h.stops++
		return json.RawMessage(`{"stopped":true}`), nil
	}
	return h.backlogHub.DeviceCall(ctx, call)
}

// The startup pass lists a silent terminal, then sees its latest state only on session.get.
func TestQuietUntilStalledClose(t *testing.T) {
	for _, tc := range []struct {
		name      string
		minute    int
		state     string
		live      string
		wantState string
		wantStops int
	}{
		{"first threshold", 60, "", "", "", 0},
		{"restart with intent", 65, "timeout_closing", "", "", 0},
		{"already stopped", 65, "timeout_closing", "stopped", "timed_out", 0},
		{"missing session", 65, "timeout_closing", "missing", "timeout_closing", 0},
		{"silent at expiry", 90, "", "", "timed_out", 1},
		{"progress at expiry", 90, "", "progress", "", 0},
		{"approval at expiry", 90, "", "approval", "", 0},
		{"restart after progress", 90, "timeout_closing", "progress", "", 0},
		{"restart discovers activity before intent", 90, "timeout_closing", "late sample", "", 0},
		{"restart still silent at expiry", 90, "timeout_closing", "", "timed_out", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				now := time.Now().UTC()
				start := now.Add(-time.Duration(tc.minute) * time.Minute)
				until := start.Add(90 * time.Minute)
				st := newSetupTestStore()
				st.seedSetting("assistant", map[string]any{"machine_id": "server", "main": "main", "auto_supervision_mode": "all"})
				st.todos = []db.TodoRow{{ID: "todo_build", Title: "Build", Origin: "main", CreatedAt: start, UpdatedAt: start}}
				st.agents = []db.TodoAgentRow{{TodoID: "todo_build", MachineID: "server", SessionID: "worker", LinkedAt: start}}
				st.supervision = []db.TodoSupervisionRow{{
					TodoID: "todo_build", Supervisor: "main", ExpectMinutes: 20, State: tc.state,
					QuietSince: &start, QuietUntil: &until, UpdatedAt: start,
				}}
				row := &st.supervision[0]
				if tc.state == "timeout_closing" {
					row.UpdatedAt = start.Add(time.Hour)
				}
				worker := proto.Session{
					SessionID: "worker", MachineID: "server", StartedByPersona: true, PaneID: "w1:p1",
					State: proto.StateWorking, Status: proto.StatusWorking, UpdatedAt: start,
				}
				hub := &quietCloseHub{backlogHub: &backlogHub{sessions: []proto.Session{worker}}}
				switch tc.live {
				case "progress":
					worker.UpdatedAt = now.Add(-time.Minute)
				case "late sample":
					worker.UpdatedAt = start.Add(55 * time.Minute)
				case "approval":
					worker.PendingInteractions = 1
				case "stopped":
					worker.State, worker.Status = proto.StateIdle, proto.StatusOffline
				}
				if tc.live != "missing" {
					hub.live.sessions = []proto.Session{worker}
				}
				svc := assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return st }})
				ctx, cancel := context.WithCancel(t.Context())
				go svc.Run(ctx)
				synctest.Wait()
				cancel()
				synctest.Wait()
				svc.Close()
				if row.State != tc.wantState || hub.stops != tc.wantStops {
					t.Fatalf("minute %d: state %q, stops %d; want %q, %d", tc.minute, row.State, hub.stops, tc.wantState, tc.wantStops)
				}
				if tc.minute == 60 && !row.UpdatedAt.Equal(start) {
					t.Fatal("quiet terminal entered timeout closing")
				}
			})
		})
	}
}
