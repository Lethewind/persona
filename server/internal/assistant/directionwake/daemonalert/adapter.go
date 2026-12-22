package daemonalert

import (
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// TargetReader supplies read-only conversation facts and observed-event delivery from the assistant root.
// It never creates, starts, restarts, or unarchives a conversation.
type TargetReader interface {
	FindTargetSession(ctx context.Context, targetID, preferred string) (string, proto.Session, bool)
	Session(ctx context.Context, machine, targetID string) (proto.Session, bool)
	IsArchived(ctx context.Context, targetID string) (bool, error)
	IsDeleted(ctx context.Context, machine, targetID string) (bool, error)
	IsGuest(ctx context.Context, machine, targetID string) (bool, error)
	IsAside(ctx context.Context, machine, targetID string) (aside bool, known bool)
	IsBackgroundOrRoom(targetID string) (background bool, room bool)
	IsZeroTurnPlaceholder(ctx context.Context, machine, targetID string) bool
	DirectionOutside(ctx context.Context, targetID string) (outside bool, loaded bool)
	SupervisorSeat(ctx context.Context, targetID string) (active, directionNoSpace, space, outside bool)
	RowSpace(ctx context.Context, c proto.Session) (space string, known bool)
	DeliverObserved(ctx context.Context, machine, targetID string, c proto.Session, msg assistantwire.DaemonAlertMessage) (string, error)
	QueuedFor(targetID string) int
}

type readerHost struct {
	mainID       string
	routeMachine string
	allowed      []string
	reader       TargetReader
}

// NewHost adapts one immutable settings snapshot and a read-only TargetReader into the Host port used by Post.
func NewHost(mainID, routeMachine string, allowed []string, reader TargetReader) Host {
	return readerHost{
		mainID:       mainID,
		routeMachine: routeMachine,
		allowed:      NormalizeTargets(allowed),
		reader:       reader,
	}
}

func (h readerHost) Resolve(ctx context.Context, id string) (assistantwire.DaemonAlertTarget, *assistantwire.DaemonAlertRejection) {
	machine, c, ok := h.reader.FindTargetSession(ctx, id, h.routeMachine)
	t := assistantwire.DaemonAlertTarget{
		ID:      wireids.ConversationID(id),
		Machine: wireids.MachineID(machine),
		MainID:  wireids.ConversationID(h.mainID),
		Allowed: h.allowed,
	}
	if !ok || machine == "" {
		return t, nil
	}
	var stateErr error
	archived, aerr := h.reader.IsArchived(ctx, id)
	stateErr = errors.Join(stateErr, aerr)
	deleted, derr := h.reader.IsDeleted(ctx, machine, id)
	stateErr = errors.Join(stateErr, derr)
	t.Found, t.Assistant, t.Pane = true, c.Assistant, c.PaneID != ""
	t.Deleted = c.IsDeleted() || deleted
	t.Archived = c.Archived || archived
	if guest, gerr := h.reader.IsGuest(ctx, machine, id); gerr != nil {
		stateErr = errors.Join(stateErr, gerr)
	} else if guest {
		t.Guest = true
	}
	aside, asideKnown := h.reader.IsAside(ctx, machine, id)
	t.Aside = aside
	if !asideKnown {
		stateErr = errors.Join(stateErr, errors.New("conversation origin state could not be read"))
	}
	t.Background, t.Room = h.reader.IsBackgroundOrRoom(id)
	t.PlaceholderInactive = c.LogicalPlaceholder && !h.reader.IsZeroTurnPlaceholder(ctx, machine, id)
	outside, loaded := h.reader.DirectionOutside(ctx, id)
	if !loaded {
		stateErr = errors.Join(stateErr, errors.New("direction state could not be read"))
	}
	if outside {
		t.Outside = true
	}
	if active, dirNoSpace, seatSpace, seatOutside := h.reader.SupervisorSeat(ctx, id); active {
		t.DirectionSupervisor = dirNoSpace
		t.Space = seatSpace
		if seatOutside {
			t.Outside = true
		}
	}
	space, spaceKnown := h.reader.RowSpace(ctx, c)
	t.SpaceKnown = spaceKnown
	t.Space = t.Space || space != ""
	if stateErr != nil {
		return t, Unavailable("target_state_unavailable", stateErr.Error())
	}
	return t, nil
}

func (h readerHost) Deliver(ctx context.Context, target assistantwire.DaemonAlertTarget, in assistantwire.DaemonAlertMessage) (assistantwire.DaemonAlertDelivery, *assistantwire.DaemonAlertRejection) {
	targetID, targetMachine := target.ID.String(), target.Machine.String()
	c, ok := h.reader.Session(ctx, targetMachine, targetID)
	archived, aerr := h.reader.IsArchived(ctx, targetID)
	deleted, derr := h.reader.IsDeleted(ctx, targetMachine, targetID)
	if stateErr := errors.Join(aerr, derr); stateErr != nil {
		return assistantwire.DaemonAlertDelivery{}, Unavailable("target_state_unavailable", stateErr.Error())
	}
	if !ok || c.IsDeleted() || deleted || c.Archived || archived {
		return assistantwire.DaemonAlertDelivery{}, Failed("target_not_found", "active conversation not found")
	}
	delivery, err := h.reader.DeliverObserved(ctx, targetMachine, targetID, c, in)
	if err != nil {
		return assistantwire.DaemonAlertDelivery{}, DeliveryRejection(err)
	}
	return assistantwire.DaemonAlertDelivery{
		Status:      assistantwire.DaemonAlertStatus(delivery),
		QueuedCount: h.reader.QueuedFor(targetID),
	}, nil
}
