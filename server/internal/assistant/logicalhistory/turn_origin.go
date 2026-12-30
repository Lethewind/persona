package logicalhistory

import (
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/conversationlog/logread"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// projectTurnOrigin projects a physical segment's TurnOrigin onto the logical conversation's public item IDs and
// sequence numbers, dropping any origin that falls outside the segment's frozen projection, at/below clearFloor,
// or fails projection.
func projectTurnOrigin(seg logwire.Segment, origin *proto.TurnOrigin, c *db.LogicalConversation, agyHandoff bool, clearFloor int) (*proto.TurnOrigin, error) {
	if origin == nil || !origin.Complete {
		return nil, nil
	}
	projectOne := func(it proto.Item) (proto.Item, bool, error) {
		projected, ok, err := logread.Project(seg, it, c.MachineID, c.SessionID, c.History)
		if err != nil || !ok {
			return proto.Item{}, ok, err
		}
		if clearFloor > 0 && projected.Seq <= clearFloor {
			return proto.Item{}, false, nil
		}
		if seg.State == "retired" {
			projected.RetiredSegment = true
		}
		if agyHandoff && projected.Kind == proto.KindText && projected.Role == "user" {
			projected.Text = compat.CleanAgyHandoffUserText(projected.Text)
		}
		projected.MemoryInjections = nil
		return projected, true, nil
	}
	out := &proto.TurnOrigin{Complete: true, AllRoleProvenance: origin.AllRoleProvenance}
	if origin.Opening != nil {
		op, ok, err := projectOne(*origin.Opening)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, nil
		}
		out.Opening = &op
	}
	if len(origin.UserItems) > 0 {
		out.UserItems = make([]proto.Item, 0, len(origin.UserItems))
		for _, it := range origin.UserItems {
			proj, ok, err := projectOne(it)
			if err != nil {
				return nil, err
			}
			if !ok {
				return nil, nil
			}
			out.UserItems = append(out.UserItems, proj)
		}
	}
	if len(origin.BriefItems) > 0 {
		out.BriefItems = make([]proto.Item, 0, len(origin.BriefItems))
		for _, it := range origin.BriefItems {
			proj, ok, err := projectOne(it)
			if err != nil {
				return nil, err
			}
			if !ok {
				continue
			}
			out.BriefItems = append(out.BriefItems, proj)
		}
	}
	return out, nil
}
