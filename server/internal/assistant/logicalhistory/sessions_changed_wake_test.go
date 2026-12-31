package logicalhistory

import (
	"context"
	"encoding/json"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
	"testing"
	"time"
)

type sessionsWakeDevices struct {
	ports.Devices
	byMachine map[string][]proto.Session
}

func (d *sessionsWakeDevices) Sessions(machine string) ([]proto.Session, bool) {
	list, ok := d.byMachine[machine]
	return list, ok
}

func (d *sessionsWakeDevices) ConnectedAt(string) time.Time { return time.Time{} }

func (d *sessionsWakeDevices) Shown(string) (devices.Shown, bool) {
	return devices.Shown{}, false
}

type sessionsWakeStore struct {
	ports.LogicalConversationStore
	rows []db.LogicalConversation
}

func (s *sessionsWakeStore) LogicalConversations(context.Context) ([]db.LogicalConversation, error) {
	return s.rows, nil
}

type sessionsWakeServices struct {
	DeviceServices
	HistoryFeedServices
	devs         ports.Devices
	setSessions  int
	historyWakes int
}

func (w *sessionsWakeServices) HistorySignal(string, string, json.RawMessage) {}
func (w *sessionsWakeServices) PhysicalSameMachine(a, b string) bool          { return a == b }
func (w *sessionsWakeServices) DeviceLayer() ports.Devices                    { return w.devs }
func (w *sessionsWakeServices) SetSessionsFromNode(string, []proto.Session, Projection) {
	w.setSessions++
}
func (w *sessionsWakeServices) HistoryWake()      { w.historyWakes++ }
func (w *sessionsWakeServices) InOrder(fn func()) { fn() }

func TestSessionsChangedSkipsDirectHistoryWakeWhenNoSwitchPending(t *testing.T) {
	base := platformtest.NewBase(t)
	st := &sessionsWakeStore{
		rows: []db.LogicalConversation{{
			MachineID: "server",
			SessionID: "main",
			History:   "logical:h1",
			Segments: []logwire.Segment{{
				ID:        "seg-1",
				Ordinal:   1,
				MachineID: "server",
				SessionID: "live",
				State:     "active",
			}},
		}},
	}
	base.SetStore(&struct {
		*platformtest.MemStore
		ports.LogicalConversationStore
	}{base.MemStore(), st})
	devs := &sessionsWakeDevices{
		byMachine: map[string][]proto.Session{
			"server": {{MachineID: "server", SessionID: "main", Assistant: true, Rev: 10, Status: proto.StatusIdle}},
		},
	}
	wp := &sessionsWakeServices{devs: devs}
	c := New(fakeHost{base}, WithDeviceServices(wp), WithHistoryFeedServices(wp))

	c.NodeEvent("server", "sessions.changed", json.RawMessage(`{}`))
	c.WaitSessionLists()
	if wp.setSessions != 1 {
		t.Fatalf("setSessions = %d, want 1", wp.setSessions)
	}
	if wp.historyWakes != 0 {
		t.Fatalf("historyWakes = %d, want 0 when no switch or segment close is pending", wp.historyWakes)
	}

	// An active switch or retired segment close must still wake history immediately.
	st.rows[0].Switch = &db.ConversationSwitch{OperationID: "op-1", Phase: "preparing"}
	c.NodeEvent("server", "sessions.changed", json.RawMessage(`{}`))
	c.WaitSessionLists()
	if wp.historyWakes != 1 {
		t.Fatalf("historyWakes with active switch = %d, want 1", wp.historyWakes)
	}

	st.rows[0].Switch = nil
	st.rows[0].Segments[0].ClosePending = true
	c.NodeEvent("server", "sessions.changed", json.RawMessage(`{}`))
	c.WaitSessionLists()
	if wp.historyWakes != 2 {
		t.Fatalf("historyWakes with close_pending segment = %d, want 2", wp.historyWakes)
	}
}
