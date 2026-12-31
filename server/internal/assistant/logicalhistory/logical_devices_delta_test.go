package logicalhistory

import (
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

type deltaFakeDevices struct {
	ports.Devices
	canonical string
	delta     devices.SessionDelta
	found     bool
	byMachine map[string][]proto.Session
}

func (d *deltaFakeDevices) Canonical(id string) string {
	if d.canonical != "" {
		return d.canonical
	}
	return id
}

func (d *deltaFakeDevices) Sessions(machine string) ([]proto.Session, bool) {
	rows, ok := d.byMachine[machine]
	return rows, ok
}

func (d *deltaFakeDevices) Summary(id string) (devices.Summary, bool) {
	_, ok := d.byMachine[id]
	return devices.Summary{Reachable: ok}, ok
}

func (d *deltaFakeDevices) ConnectedAt(string) time.Time { return time.Time{} }

func (d *deltaFakeDevices) Shown(string) (devices.Shown, bool) {
	return devices.Shown{}, false
}

func (d *deltaFakeDevices) SessionDeltaSince(string, uint64) (devices.SessionDelta, bool) {
	return d.delta, d.found
}

type nodeDeltaServices struct {
	sessionsWakeServices
	fromNodeCalls int
	fullCalls     int
}

func (w *nodeDeltaServices) PhysicalAliases(m string) []string { return []string{m} }
func (w *nodeDeltaServices) SetSessionsFromNode(_ string, _ []proto.Session, p Projection) {
	if p.full {
		w.fullCalls++
		return
	}
	w.fromNodeCalls++
}

func TestLogicalDevicesSessionDeltaSince(t *testing.T) {
	setup := func(rows []db.LogicalConversation, devs *deltaFakeDevices) *LogicalDevices {
		t.Helper()
		base := platformtest.NewBase(t)
		st := &sessionsWakeStore{rows: rows}
		base.SetStore(&struct {
			*platformtest.MemStore
			ports.LogicalConversationStore
		}{base.MemStore(), st})
		wp := &nodeDeltaServices{}
		wp.devs = devs
		c := New(fakeHost{base}, WithDeviceServices(wp), WithHistoryFeedServices(wp))
		return NewLogicalDevices(devs, c)
	}

	// 1. Physical segment change maps to logical conversation ID.
	devs := &deltaFakeDevices{
		delta: devices.NewPatchSessionDelta(5, map[string]struct{}{"phys-1": {}}, nil, false),
		found: true,
	}
	ld := setup([]db.LogicalConversation{{
		MachineID: "mac",
		SessionID: "logical-root",
		Epoch:     1,
		Segments: []logwire.Segment{{
			ID: "seg-1", Ordinal: 1, MachineID: "mac", SessionID: "phys-1", State: "active",
		}},
	}}, devs)
	got, ok := SessionDeltaSince(ld, "mac", 4)
	if !ok || got.IsFull() {
		t.Fatalf("expected incremental mapped delta, got (%+v, %v)", got, ok)
	}
	if _, mapped := got.Changed()["logical-root"]; !mapped {
		t.Fatalf("expected logical-root in changed set, got %+v", got.Changed())
	}

	// 2. Same-machine switched logical root (Epoch > 1) is marked dirty even when physical delta is empty.
	devsSwitched := &deltaFakeDevices{
		delta: devices.NewPatchSessionDelta(6, nil, nil, false),
		found: true,
	}
	ldSwitched := setup([]db.LogicalConversation{{
		MachineID: "mac",
		SessionID: "switched-root",
		Epoch:     2,
		Revision:  11,
		Segments: []logwire.Segment{
			{ID: "seg-1", Ordinal: 1, MachineID: "mac", SessionID: "old-phys", State: "retired"},
			{ID: "seg-2", Ordinal: 2, MachineID: "mac", SessionID: "new-phys", State: "active"},
		},
	}}, devsSwitched)
	gotSwitched, ok := SessionDeltaSince(ldSwitched, "mac", 5)
	if !ok || gotSwitched.IsFull() {
		t.Fatalf("expected incremental delta with switched root marked dirty, got (%+v, %v)", gotSwitched, ok)
	}
	if _, dirty := gotSwitched.Changed()["switched-root"]; !dirty {
		t.Fatalf("expected Epoch>1 switched-root marked dirty on empty physical delta, got %+v", gotSwitched.Changed())
	}

	// 3. Cross-machine logical conversation degrades conservatively to Full.
	devsCross := &deltaFakeDevices{
		delta: devices.NewPatchSessionDelta(7, map[string]struct{}{"phys-1": {}}, nil, false),
		found: true,
	}
	ldCross := setup([]db.LogicalConversation{{
		MachineID: "mac",
		SessionID: "cross-root",
		Epoch:     2,
		Segments: []logwire.Segment{
			{ID: "seg-1", Ordinal: 1, MachineID: "mac", SessionID: "phys-1", State: "retired"},
			{ID: "seg-2", Ordinal: 2, MachineID: "linuxbox", SessionID: "phys-2", State: "active"},
		},
	}}, devsCross)
	if gotCross, ok := SessionDeltaSince(ldCross, "mac", 6); !ok || !gotCross.IsFull() {
		t.Fatalf("cross-machine logical root must degrade to Full, got (%+v, %v)", gotCross, ok)
	}

	// 4. Non-canonical machine alias degrades conservatively to Full.
	devsAlias := &deltaFakeDevices{
		canonical: "mac-canonical",
		delta:     devices.NewPatchSessionDelta(8, map[string]struct{}{"phys-1": {}}, nil, false),
		found:     true,
	}
	ldAlias := setup(nil, devsAlias)
	if gotAlias, ok := SessionDeltaSince(ldAlias, "mac-alias", 7); !ok || !gotAlias.IsFull() {
		t.Fatalf("non-canonical machine alias must degrade to Full, got (%+v, %v)", gotAlias, ok)
	}
}

func TestNodeEventSessionsChangedRoutesToSetSessionsFromNode(t *testing.T) {
	run := func(t *testing.T, rows []db.LogicalConversation) (fromNode, full int) {
		t.Helper()
		base := platformtest.NewBase(t)
		st := &sessionsWakeStore{rows: rows}
		base.SetStore(&struct {
			*platformtest.MemStore
			ports.LogicalConversationStore
		}{base.MemStore(), st})
		devs := &deltaFakeDevices{
			byMachine: map[string][]proto.Session{
				"server": {{MachineID: "server", SessionID: "main", Assistant: true, Status: proto.StatusIdle}},
				"other":  {{MachineID: "other", SessionID: "cross", Assistant: true, Status: proto.StatusIdle}},
			},
		}
		wp := &nodeDeltaServices{}
		wp.devs = devs
		c := New(fakeHost{base}, WithDeviceServices(wp), WithHistoryFeedServices(wp))
		c.NodeEvent("server", "sessions.changed", json.RawMessage(`{}`))
		c.WaitSessionLists()
		return wp.fromNodeCalls, wp.fullCalls
	}

	// Single same-machine root uses SetSessionsFromNode.
	single := []db.LogicalConversation{{
		MachineID: "server",
		SessionID: "main",
		Segments: []logwire.Segment{{
			ID: "seg-1", Ordinal: 1, MachineID: "server", SessionID: "live", State: "active",
		}},
	}}
	if fromNode, full := run(t, single); fromNode != 1 || full != 0 {
		t.Fatalf("single same-machine root: fromNode=%d full=%d, want 1/0", fromNode, full)
	}

	// Cross-machine segment affects multiple roots and falls back to full SetSessions.
	multi := append(single, db.LogicalConversation{
		MachineID: "other",
		SessionID: "cross",
		Segments: []logwire.Segment{{
			ID: "seg-2", Ordinal: 1, MachineID: "server", SessionID: "live-2", State: "active",
		}},
	})
	if fromNode, full := run(t, multi); fromNode != 0 || full != 2 {
		t.Fatalf("multi-root event: fromNode=%d full=%d, want 0/2", fromNode, full)
	}
}
