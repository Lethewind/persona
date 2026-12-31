package logicalhistory

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
)

type receiptIndex struct{ DeviceServices }

func (p receiptIndex) PhysicalLogicalIndex(index map[[2]string]*db.LogicalConversation, machine, session string) (*db.LogicalConversation, error) {
	return conversationhistory.IndexLookup(index, p.PhysicalAliases)(machine, session)
}

// A retired segment routes to the public root, even when the active segment is on another machine.
func TestReceiptRouteForRetiredSegment(t *testing.T) {
	_, history, _, store := newProjCacheFixture(t, false, 0)
	history.devices = receiptIndex{history.devices}
	conv := &store.rows[0]
	conv.Segments[0].Ordinal = 2
	conv.Segments = append([]logwire.Segment{{ID: "old", Ordinal: 1, MachineID: "old-machine", SessionID: "old-session", State: "retired"}}, conv.Segments...)
	history.LogicalChanged()
	if m, s, hidden := history.ReceiptRoute("old-machine", "old-session"); hidden || m != conv.MachineID || s != conv.SessionID {
		t.Fatalf("retired segment routed to %s/%s (hidden=%v), want %s/%s", m, s, hidden, conv.MachineID, conv.SessionID)
	}
	conv.Deleted = true
	history.LogicalChanged()
	if m, s, hidden := history.ReceiptRoute("old-machine", "old-session"); !hidden || m != "old-machine" || s != "old-session" {
		t.Fatalf("deleted conversation routed to %s/%s (hidden=%v)", m, s, hidden)
	}
}
