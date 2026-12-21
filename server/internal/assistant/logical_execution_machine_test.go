//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

type logicalExecutionMemStore struct {
	*memStore
	convs []db.LogicalConversation
	reads atomic.Int64
}

func (m *logicalExecutionMemStore) LogicalConversation(_ context.Context, machine, session string) (*db.LogicalConversation, error) {
	for i := range m.convs {
		c := m.convs[i]
		if c.MachineID == machine && c.SessionID == session {
			return &c, nil
		}
		for _, seg := range c.Segments {
			if seg.MachineID == machine && seg.SessionID == session {
				return &c, nil
			}
		}
	}
	return nil, nil
}

func (m *logicalExecutionMemStore) LogicalConversations(context.Context) ([]db.LogicalConversation, error) {
	m.reads.Add(1)
	out := make([]db.LogicalConversation, len(m.convs))
	copy(out, m.convs)
	return out, nil
}

func (m *logicalExecutionMemStore) AdoptConversationAliases(context.Context, string, string, string, string, string, []string) error {
	return nil
}
func (m *logicalExecutionMemStore) AcquireConversationLease(context.Context, db.ConversationLeaseRequest) (*db.ConversationLease, *db.LogicalConversation, error) {
	return nil, nil, nil
}
func (m *logicalExecutionMemStore) RenewConversationLease(context.Context, *db.ConversationLease, time.Duration) (time.Time, error) {
	return time.Time{}, nil
}
func (m *logicalExecutionMemStore) ReleaseConversationLease(context.Context, *db.ConversationLease) error {
	return nil
}
func (m *logicalExecutionMemStore) CheckConversationEpoch(context.Context, string, string, int64) (*db.LogicalConversation, error) {
	return nil, nil
}
func (m *logicalExecutionMemStore) BeginConversationSwitch(context.Context, string, string, db.ConversationSwitch) error {
	return nil
}
func (m *logicalExecutionMemStore) PrepareConversationSegment(context.Context, string, string, string, logwire.Segment, db.SegmentRoute, int) error {
	return nil
}
func (m *logicalExecutionMemStore) ActivateConversationSegment(context.Context, string, string, string, int64) error {
	return nil
}
func (m *logicalExecutionMemStore) ConversationSwitch(context.Context, string, string, string) (*db.ConversationSwitch, error) {
	return nil, nil
}
func (m *logicalExecutionMemStore) ObserveConversationSource(context.Context, string, string, string) error {
	return nil
}
func (m *logicalExecutionMemStore) ObserveConversationRevision(context.Context, string, string, int64) error {
	return nil
}
func (m *logicalExecutionMemStore) ConversationSegmentClosed(context.Context, string) error {
	return nil
}
func (m *logicalExecutionMemStore) EnqueueConversationInput(context.Context, string, string, string, int64, json.RawMessage) error {
	return nil
}
func (m *logicalExecutionMemStore) ConversationInputReceipt(context.Context, string, string, string, json.RawMessage) (string, error) {
	return "", nil
}
func (m *logicalExecutionMemStore) ClaimConversationInput(context.Context, string, string, int64) (*db.ConversationInput, error) {
	return nil, nil
}
func (m *logicalExecutionMemStore) ResolveConversationInput(context.Context, string, string, string, string) error {
	return nil
}

func TestLogicalExecutionMachineProjection(t *testing.T) {
	st := &logicalExecutionMemStore{
		memStore: &memStore{},
		convs: []db.LogicalConversation{
			{
				MachineID: "origin-mac",
				SessionID: "chat-switched",
				Epoch:     2,
				Revision:  42,
				Segments: []logwire.Segment{
					placeholderSegment("seg-1", 1, "origin-mac", "chat-switched", "", "retired"),
					placeholderSegment("seg-2", 2, "target-box", "phys-target", "", "active"),
				},
			},
			{
				MachineID: "origin-mac",
				SessionID: "chat-offline-target",
				Epoch:     2,
				Revision:  7,
				Segments: []logwire.Segment{
					placeholderSegment("seg-3", 1, "origin-mac", "chat-offline-target", "", "retired"),
					placeholderSegment("seg-4", 2, "offline-box", "phys-offline", "", "active"),
				},
			},
			{
				MachineID: "origin-mac",
				SessionID: "chat-same-machine",
				Epoch:     2,
				Revision:  12,
				Segments: []logwire.Segment{
					placeholderSegment("seg-5", 1, "origin-mac", "chat-same-machine", "", "retired"),
					placeholderSegment("seg-6", 2, "origin-mac", "phys-same", "", "active"),
				},
			},
		},
	}

	physical := newFleetDevs()
	physical.add("origin-mac", "Origin Mac")
	physical.add("target-box", "Target Box")
	physical.setSessions("origin-mac", []proto.Session{
		{MachineID: "origin-mac", SessionID: "phys-same", Cwd: "/home/u/.persona/assistant", Assistant: true, Status: proto.StatusIdle, Title: "Same machine"},
		{MachineID: "origin-mac", SessionID: "ordinary-chat", Cwd: "/home/u/.persona/assistant", Assistant: true, Status: proto.StatusIdle, Title: "Ordinary"},
	})
	physical.setSessions("target-box", []proto.Session{
		{MachineID: "target-box", SessionID: "phys-target", Cwd: "/home/u/.persona/assistant", Assistant: true, Status: proto.StatusWorking, Title: "Switched chat"},
	})

	s := New(Options{Hub: newFakeHub(), Store: func() Store { return st }, Logf: testLogf(t)})
	s.devs = logicalTestDevices(physical, s)
	s.logicalChanged()

	list, ok := s.devs.Sessions("origin-mac")
	if !ok {
		t.Fatal("expected Sessions(origin-mac) to be known")
	}
	byID := map[string]proto.Session{}
	for _, row := range list {
		byID[row.SessionID] = row
	}

	// Switched live conversation keeps logical machine_id/session_id and exposes target-box as execution_machine_id.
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

	// Offline placeholder on another machine still reports the active segment's machine.
	offline, found := byID["chat-offline-target"]
	if !found {
		t.Fatalf("chat-offline-target missing from list")
	}
	if !offline.LogicalPlaceholder || offline.MachineID != "origin-mac" || offline.ExecutionMachineID() != wireids.MachineID("offline-box") {
		t.Fatalf("offline placeholder projection mismatch: placeholder=%v mid=%q exec=%q",
			offline.LogicalPlaceholder, offline.MachineID, offline.ExecutionMachineID())
	}

	// Same-machine active segment and ordinary non-logical session omit execution_machine_id.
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

	// nodeSessionNoDB uses the same projection without touching Postgres again.
	readsBeforeNoDB := st.reads.Load()
	noDB, found := s.logicalHistory().NodeSessionNoDB("origin-mac", "chat-switched")
	if !found || noDB.MachineID != "origin-mac" || noDB.ExecutionMachineID() != wireids.MachineID("target-box") {
		t.Fatalf("nodeSessionNoDB = (%+v, %v), want origin-mac / target-box", noDB, found)
	}
	if st.reads.Load() != readsBeforeNoDB {
		t.Fatalf("nodeSessionNoDB queried store: %d -> %d", readsBeforeNoDB, st.reads.Load())
	}

	// Switching the active segment back to origin-mac clears execution_machine_id.
	st.convs[0].Segments[1].State = "retired"
	st.convs[0].Segments = append(st.convs[0].Segments, placeholderSegment("seg-2b", 3, "origin-mac", "phys-back", "", "active"))
	physical.setSessions("origin-mac", []proto.Session{
		{MachineID: "origin-mac", SessionID: "phys-same", Cwd: "/home/u/.persona/assistant", Assistant: true, Status: proto.StatusIdle},
		{MachineID: "origin-mac", SessionID: "phys-back", Cwd: "/home/u/.persona/assistant", Assistant: true, Status: proto.StatusIdle},
	})
	s.logicalChanged()
	back, found := s.devs.Session("origin-mac", "chat-switched")
	if !found || back.MachineID != "origin-mac" || back.ExecutionMachineID() != "" {
		t.Fatalf("switched back row = (%q, exec=%q, found=%v), want empty execution_machine_id",
			back.MachineID, back.ExecutionMachineID(), found)
	}
}
