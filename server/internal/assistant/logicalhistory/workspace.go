package logicalhistory

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// WorkspaceSegment keeps receipt lookups read-only. Only a leased write may
// carry the first input, and only to the original activation.
func (s *Component) WorkspaceSegment(ctx context.Context, root assistantwire.SessionRef, method string, p map[string]any) (json.RawMessage, error) {
	switch method {
	case "assistant.segment.check", "assistant.segment.prepare", "assistant.segment.receipt":
		return s.devices.PhysicalCall(ctx, PhysicalSwitch, 0, nil, root.MachineID, method, p)
	case "assistant.segment.input":
		if p["empty_prepare"] == nil {
			return s.devices.PhysicalCall(ctx, PhysicalReadOnly, 0, nil, root.MachineID, method, p)
		}
		store, ok := s.host.Store().(LogicalConversationStore)
		if !ok {
			return nil, db.ErrExtensionBindingConflict
		}
		lease, c, err := s.AcquireLogicalLease(ctx, store, root.MachineID, root.SessionID, 1, db.LeaseSend, method, "", true)
		if err != nil {
			return nil, err
		}
		defer lease.Release()
		a, ok := c.Active()
		if !ok || c.Switch != nil || c.Deleted || a.Ordinal != 1 || a.MachineID != root.MachineID || a.SessionID != p["session_id"] || a.Launcher != "agy" {
			return nil, db.ErrExtensionBindingConflict
		}
		p["segment_epoch"] = c.Epoch
		return s.devices.PhysicalCall(lease.LeaseCtx(), PhysicalLeased, c.Epoch, lease, root.MachineID, method, p)
	default:
		return nil, db.ErrExtensionBindingConflict
	}
}
