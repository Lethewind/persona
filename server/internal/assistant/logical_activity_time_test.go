//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestLogicalProjectionClampsRewoundZeroTimestamp reproduces the 2001-01-01 incident at the
// assistant projection boundary. A logical conversation rooted on a real 2026 Feishu/Claude segment
// has switched onto a 0-step Antigravity segment whose old node reports the native Go zero time
// that V8's legacy Date.parse turns into 2001-01-01T00:00:00Z. The projected row — the same path
// the web AllChatsPopover and the conversations_list tool render — must keep the persisted 2026
// activity time instead of rewinding the conversation to 2001.
func TestLogicalProjectionClampsRewoundZeroTimestamp(t *testing.T) {
	persisted := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	bad2001 := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
	const logicalID = "10000000-0000-4000-8000-000000000001"
	const emptyAgyID = "10000000-0000-4000-8000-000000000002"

	st := &logicalExecutionMemStore{
		memStore: &memStore{},
		convs: []db.LogicalConversation{
			{
				MachineID: "mac-book",
				SessionID: logicalID,
				Epoch:     2,
				Revision:  9,
				// db.logicalActivityTracker.best() derives this from the real root items/history.
				UpdatedAt: persisted,
				Segments: []logwire.Segment{
					placeholderSegment("seg-root", 1, "mac-book", logicalID, "claude", "retired"),
					placeholderSegment("seg-agy-empty", 2, "mac-book", emptyAgyID, "agy", "active"),
				},
			},
		},
	}

	physical := newFleetDevs()
	physical.add("mac-book", "Z's MacBook")
	// The active 0-step agy segment is live and reports the anomalous 2001 time from an old node.
	physical.setSessions("mac-book", []proto.Session{
		{
			MachineID: "mac-book", SessionID: emptyAgyID, Cwd: "/home/u/company/stream",
			Assistant: true, Agent: "antigravity", Launcher: "agy", Status: proto.StatusIdle,
			UpdatedAt: bad2001,
		},
	})

	s := New(Options{Hub: newFakeHub(), Store: func() Store { return st }, Logf: testLogf(t)})
	s.devs = logicalTestDevices(physical, s)
	s.logicalChanged()

	list, ok := s.devs.Sessions("mac-book")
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

	// The single-session lookup used by conversation reads and routing shares the same projection.
	single, found := s.devs.Session("mac-book", logicalID)
	if !found {
		t.Fatal("Session(mac-book, logicalID) not found")
	}
	if !single.UpdatedAt.Equal(persisted) {
		t.Fatalf("single Session UpdatedAt = %v, want %v", single.UpdatedAt, persisted)
	}
}
