package logicalhistory

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

type projectionTestStore struct {
	*platformtest.MemStore
	ports.LogicalConversationStore
	convs []db.LogicalConversation
	reads atomic.Int64
}

func (s *projectionTestStore) LogicalConversations(context.Context) ([]db.LogicalConversation, error) {
	s.reads.Add(1)
	out := make([]db.LogicalConversation, len(s.convs))
	copy(out, s.convs)
	return out, nil
}

type projectionTestDevices struct {
	ports.Devices
	byMachine map[string][]proto.Session
}

func (d *projectionTestDevices) Canonical(id string) string { return id }
func (d *projectionTestDevices) Sessions(machine string) ([]proto.Session, bool) {
	rows, ok := d.byMachine[machine]
	return rows, ok
}
func (d *projectionTestDevices) Session(machine, id string) (proto.Session, bool) {
	for _, row := range d.byMachine[machine] {
		if row.SessionID == id {
			return row, true
		}
	}
	return proto.Session{}, false
}
func (d *projectionTestDevices) Summary(id string) (devices.Summary, bool) {
	_, ok := d.byMachine[id]
	return devices.Summary{Reachable: ok}, ok
}
func (d *projectionTestDevices) ConnectedAt(string) time.Time       { return time.Time{} }
func (d *projectionTestDevices) Shown(string) (devices.Shown, bool) { return devices.Shown{}, false }

type projectionTestServices struct {
	DeviceServices
	HistoryFeedServices
	devs ports.Devices
}

func (w *projectionTestServices) DeviceLayer() ports.Devices           { return w.devs }
func (w *projectionTestServices) PhysicalSameMachine(a, b string) bool { return a == b }
func (w *projectionTestServices) PhysicalAliases(m string) []string    { return []string{m} }
func (w *projectionTestServices) ForgetSearchRefusals()                {}
func (w *projectionTestServices) ReadNotedSpaces(context.Context, []string) (map[string]string, error) {
	return nil, nil
}
func (w *projectionTestServices) TrackStrictness(context.Context, string) int { return 0 }
func (w *projectionTestServices) PhysicalLogicalIndex(index map[[2]string]*db.LogicalConversation, machine, session string) (*db.LogicalConversation, error) {
	return index[[2]string{machine, session}], nil
}

func newProjectionTestDevices(t *testing.T, convs []db.LogicalConversation, rows map[string][]proto.Session) (*LogicalDevices, *Component, *projectionTestStore, *projectionTestDevices) {
	t.Helper()
	base := platformtest.NewBase(t)
	st := &projectionTestStore{MemStore: base.MemStore(), convs: convs}
	base.SetStore(st)
	phys := &projectionTestDevices{byMachine: rows}
	wp := &projectionTestServices{}
	c := New(fakeHost{base}, WithDeviceServices(wp), WithHistoryFeedServices(wp))
	ld := NewLogicalDevices(phys, c)
	wp.devs = ld
	return ld, c, st, phys
}

func TestLogicalProjectionClampsRewoundZeroTimestamp(t *testing.T) {
	persisted := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	bad2001 := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
	const logicalID = "10000000-0000-4000-8000-000000000001"
	const emptyAgyID = "10000000-0000-4000-8000-000000000002"

	ld, c, _, _ := newProjectionTestDevices(t, []db.LogicalConversation{{
		MachineID: "mac-book",
		SessionID: logicalID,
		Epoch:     2,
		Revision:  9,
		UpdatedAt: persisted,
		Segments: []logwire.Segment{
			{ID: "seg-root", Ordinal: 1, MachineID: "mac-book", SessionID: logicalID, Engine: "claude", State: "retired"},
			{ID: "seg-agy-empty", Ordinal: 2, MachineID: "mac-book", SessionID: emptyAgyID, Engine: "agy", State: "active"},
		},
	}}, map[string][]proto.Session{
		"mac-book": {{
			MachineID: "mac-book", SessionID: emptyAgyID, Cwd: "/home/u/company/stream",
			Assistant: true, Agent: "antigravity", Launcher: "agy", Status: proto.StatusIdle,
			UpdatedAt: bad2001,
		}},
	})
	c.LogicalChanged()

	list, ok := ld.Sessions("mac-book")
	if !ok {
		t.Fatal("expected Sessions(mac-book) to be known")
	}
	var projected *proto.Session
	for i := range list {
		if list[i].SessionID == logicalID {
			projected = &list[i]
			break
		}
	}
	if projected == nil {
		t.Fatalf("logical conversation %s missing from projected list: %+v", logicalID, list)
	}
	if !projected.UpdatedAt.Equal(persisted) {
		t.Fatalf("projected UpdatedAt = %v, want persisted %v (live bad report %v)", projected.UpdatedAt, persisted, bad2001)
	}
	if projected.UpdatedAt.Year() == 2001 {
		t.Fatalf("2001 sentinel reached the projected row: %v", projected.UpdatedAt)
	}
	single, found := ld.Session("mac-book", logicalID)
	if !found {
		t.Fatal("Session(mac-book, logicalID) not found")
	}
	if !single.UpdatedAt.Equal(persisted) {
		t.Fatalf("single Session UpdatedAt = %v, want %v", single.UpdatedAt, persisted)
	}
}

func TestLogicalExecutionMachineProjection(t *testing.T) {
	ld, c, st, phys := newProjectionTestDevices(t, []db.LogicalConversation{
		{
			MachineID: "origin-mac",
			SessionID: "chat-switched",
			Epoch:     2,
			Revision:  42,
			Segments: []logwire.Segment{
				{ID: "seg-1", Ordinal: 1, MachineID: "origin-mac", SessionID: "chat-switched", State: "retired"},
				{ID: "seg-2", Ordinal: 2, MachineID: "target-box", SessionID: "phys-target", State: "active"},
			},
		},
		{
			MachineID: "origin-mac",
			SessionID: "chat-offline-target",
			Epoch:     2,
			Revision:  7,
			Segments: []logwire.Segment{
				{ID: "seg-3", Ordinal: 1, MachineID: "origin-mac", SessionID: "chat-offline-target", State: "retired"},
				{ID: "seg-4", Ordinal: 2, MachineID: "offline-box", SessionID: "phys-offline", State: "active"},
			},
		},
		{
			MachineID: "origin-mac",
			SessionID: "chat-same-machine",
			Epoch:     2,
			Revision:  12,
			Segments: []logwire.Segment{
				{ID: "seg-5", Ordinal: 1, MachineID: "origin-mac", SessionID: "chat-same-machine", State: "retired"},
				{ID: "seg-6", Ordinal: 2, MachineID: "origin-mac", SessionID: "phys-same", State: "active"},
			},
		},
	}, map[string][]proto.Session{
		"origin-mac": {
			{MachineID: "origin-mac", SessionID: "phys-same", Cwd: "/home/u/.persona/assistant", Assistant: true, Status: proto.StatusIdle, Title: "Same machine"},
			{MachineID: "origin-mac", SessionID: "ordinary-chat", Cwd: "/home/u/.persona/assistant", Assistant: true, Status: proto.StatusIdle, Title: "Ordinary"},
		},
		"target-box": {
			{MachineID: "target-box", SessionID: "phys-target", Cwd: "/home/u/.persona/assistant", Assistant: true, Status: proto.StatusWorking, Title: "Switched chat"},
		},
	})
	c.LogicalChanged()

	list, ok := ld.Sessions("origin-mac")
	if !ok {
		t.Fatal("expected Sessions(origin-mac) to be known")
	}
	byID := map[string]proto.Session{}
	for _, row := range list {
		byID[row.SessionID] = row
	}
	switched, found := byID["chat-switched"]
	if !found {
		t.Fatalf("chat-switched missing from list: %+v", byID)
	}
	if switched.MachineID != "origin-mac" || switched.SessionID != "chat-switched" {
		t.Fatalf("logical identity mutated: %s/%s", switched.MachineID, switched.SessionID)
	}
	if switched.ExecutionMachineID() != wireids.MachineID("target-box") {
		t.Fatalf("execution_machine_id = %q, want target-box", switched.ExecutionMachineID())
	}
	if switched.Status != proto.StatusWorking || switched.Rev != 42 {
		t.Fatalf("expected active segment status/rev, got status=%s rev=%d", switched.Status, switched.Rev)
	}
	offline, found := byID["chat-offline-target"]
	if !found {
		t.Fatalf("chat-offline-target missing from list")
	}
	if !offline.LogicalPlaceholder || offline.MachineID != "origin-mac" || offline.ExecutionMachineID() != wireids.MachineID("offline-box") {
		t.Fatalf("offline placeholder projection mismatch: placeholder=%v mid=%q exec=%q",
			offline.LogicalPlaceholder, offline.MachineID, offline.ExecutionMachineID())
	}
	for _, id := range []string{"chat-same-machine", "ordinary-chat"} {
		row, exists := byID[id]
		if !exists {
			t.Fatalf("%s missing from list", id)
		}
		if row.ExecutionMachineID() != "" {
			t.Fatalf("%s execution_machine_id = %q, want empty", id, row.ExecutionMachineID())
		}
		raw, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "execution_machine_id") {
			t.Fatalf("%s unexpectedly serialized execution_machine_id: %s", id, raw)
		}
	}
	readsBeforeNoDB := st.reads.Load()
	noDB, found := c.NodeSessionNoDB("origin-mac", "chat-switched")
	if !found || noDB.MachineID != "origin-mac" || noDB.ExecutionMachineID() != wireids.MachineID("target-box") {
		t.Fatalf("nodeSessionNoDB = (%+v, %v), want origin-mac / target-box", noDB, found)
	}
	if st.reads.Load() != readsBeforeNoDB {
		t.Fatalf("nodeSessionNoDB queried store: %d -> %d", readsBeforeNoDB, st.reads.Load())
	}
	st.convs[0].Segments[1].State = "retired"
	st.convs[0].Segments = append(st.convs[0].Segments, logwire.Segment{ID: "seg-2b", Ordinal: 3, MachineID: "origin-mac", SessionID: "phys-back", State: "active"})
	phys.byMachine["origin-mac"] = []proto.Session{
		{MachineID: "origin-mac", SessionID: "phys-same", Cwd: "/home/u/.persona/assistant", Assistant: true, Status: proto.StatusIdle},
		{MachineID: "origin-mac", SessionID: "phys-back", Cwd: "/home/u/.persona/assistant", Assistant: true, Status: proto.StatusIdle},
	}
	c.LogicalChanged()
	back, found := ld.Session("origin-mac", "chat-switched")
	if !found || back.MachineID != "origin-mac" || back.ExecutionMachineID() != "" {
		t.Fatalf("switched back row = (%q, exec=%q, found=%v), want empty execution_machine_id",
			back.MachineID, back.ExecutionMachineID(), found)
	}
}
