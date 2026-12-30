package logicalhistory

import (
	"testing"

	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestProjectTurnOriginTranslatesIDsAndRespectsClearFloor(t *testing.T) {
	c := &db.LogicalConversation{
		MachineID: "root-box",
		SessionID: "logical-1",
		History:   "logical-gen-1",
	}
	seg := logwire.Segment{
		ID:        "seg-2",
		Ordinal:   2,
		State:     "active",
		MachineID: "worker-box",
		SessionID: "phys-2",
		Offset:    100,
	}
	open := proto.Item{ID: "u1#0", Seq: 5, Role: "user", Kind: proto.KindText, Text: "Merge all PRs", ClientMsgID: "c1"}
	queued := proto.Item{ID: "q1#0", Seq: 12, Role: "user", Kind: proto.KindText, Text: "Also check CI", ClientMsgID: "c2", Queued: true}
	origin := &proto.TurnOrigin{
		Complete:          true,
		AllRoleProvenance: true,
		Opening:           &open,
		UserItems:         []proto.Item{open, queued},
		BriefItems:        []proto.Item{open, queued},
	}

	projected, err := projectTurnOrigin(seg, origin, c, false, 0)
	if err != nil {
		t.Fatalf("projectTurnOrigin: %v", err)
	}
	if projected == nil || !projected.Complete || !projected.AllRoleProvenance || projected.Opening == nil {
		t.Fatalf("projected = %+v, want complete with AllRoleProvenance", projected)
	}
	// Legacy origins without AllRoleProvenance must keep AllRoleProvenance false through projection.
	legacyOrigin := *origin
	legacyOrigin.AllRoleProvenance = false
	legacyProjected, err := projectTurnOrigin(seg, &legacyOrigin, c, false, 0)
	if err != nil || legacyProjected == nil || !legacyProjected.Complete || legacyProjected.AllRoleProvenance {
		t.Fatalf("legacyProjected = (%+v, %v), want complete with AllRoleProvenance=false", legacyProjected, err)
	}
	if projected.Opening.Seq != 105 || projected.Opening.ID != seg.ItemID("u1#0") {
		t.Fatalf("Opening = %+v, want seq=105 id=%s", projected.Opening, seg.ItemID("u1#0"))
	}
	if len(projected.UserItems) != 2 || projected.UserItems[1].Seq != 112 || projected.UserItems[1].ID != seg.ItemID("q1#0") {
		t.Fatalf("UserItems = %+v", projected.UserItems)
	}

	// Opening at/below clearFloor must be dropped (nil) so pre-clear inputs never leak.
	dropped, err := projectTurnOrigin(seg, origin, c, false, 105)
	if err != nil {
		t.Fatalf("projectTurnOrigin clearFloor: %v", err)
	}
	if dropped != nil {
		t.Fatalf("expected nil TurnOrigin when opening seq <= clearFloor, got %+v", dropped)
	}

	// Incomplete origin is never propagated.
	inc, err := projectTurnOrigin(seg, &proto.TurnOrigin{Complete: false, Opening: &open}, c, false, 0)
	if err != nil || inc != nil {
		t.Fatalf("incomplete origin = (%+v, %v), want (nil, nil)", inc, err)
	}
}
