package logicalhistory

import (
	"context"
	"encoding/json"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"testing"
)

type panicAuthorityStore struct {
	*platformtest.MemStore
	ports.LogicalConversationStore
	conv     *db.LogicalConversation
	reserved []string
	finished []string
}

func (s *panicAuthorityStore) CheckConversationEpoch(context.Context, string, string, int64) (*db.LogicalConversation, error) {
	return s.conv, nil
}

func (s *panicAuthorityStore) ReserveConversationInteraction(_ context.Context, ix proto.Interaction, _, _, _, _ string, _ int64) error {
	s.reserved = append(s.reserved, ix.ID)
	return nil
}

func (s *panicAuthorityStore) ConversationInteraction(context.Context, string) (*db.ConversationInteractionRoute, error) {
	return nil, nil
}

func (s *panicAuthorityStore) FinishConversationInteraction(_ context.Context, id string) error {
	s.finished = append(s.finished, id)
	return nil
}

type panicAuthorityServices struct {
	DeviceServices
	SupervisionServices
	conv *db.LogicalConversation
}

func (w panicAuthorityServices) LogicalCaller(context.Context, string, string) (string, string, *db.LogicalConversation, error) {
	return w.conv.MachineID, w.conv.SessionID, w.conv, nil
}

func (panicAuthorityServices) PhysicalSameMachine(a, b string) bool { return a == b }
func (panicAuthorityServices) ReservedCardError(proto.Interaction) error {
	return nil
}
func (panicAuthorityServices) FleetInteractionLive(string) bool { return false }

func TestLogicalNodeRequestPanicClosesLiveAndFinishesReservation(t *testing.T) {
	conv := &db.LogicalConversation{
		MachineID: "origin",
		SessionID: "logical",
		Epoch:     2,
		Segments: []logwire.Segment{
			{ID: "seg-2", Ordinal: 2, State: "active", MachineID: "worker", SessionID: "phys"},
		},
	}
	base := platformtest.NewBase(t)
	st := &panicAuthorityStore{MemStore: base.MemStore(), conv: conv}
	base.SetStore(st)
	p := panicAuthorityServices{conv: conv}
	c := New(fakeHost{base}, WithDeviceServices(p), WithSupervisionServices(p))

	raw := json.RawMessage(`{"interaction":{"id":"ix-panic","session_id":"phys","machine_id":"worker","kind":"approval"}}`)
	var captured LogicalAuthenticated
	var panicked any
	func() {
		defer func() { panicked = recover() }()
		_, _, _ = c.LogicalNodeRequest(t.Context(), "worker", "interaction.create", raw, func(ctx context.Context, _, _ string, _ json.RawMessage) (any, bool, error) {
			captured, _ = ctx.Value(LogicalAuthenticatedKey{}).(LogicalAuthenticated)
			if !captured.Current() {
				t.Error("expected authenticated proof to be current inside next")
			}
			panic("synthetic handler panic")
		})
	}()
	if panicked == nil {
		t.Fatal("expected panic to propagate")
	}
	if captured.Current() {
		t.Fatal("LogicalAuthenticated.Live remained open after next panicked")
	}
	if len(st.reserved) != 1 || len(st.finished) != 1 || st.finished[0] != "ix-panic" {
		t.Fatalf("interaction reservation leaked after panic: reserved=%v finished=%v", st.reserved, st.finished)
	}
}
