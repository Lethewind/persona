package sidebar

import (
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// ConversationViewHost supplies the manager state used by the conversation projection.
// Callbacks return read-only snapshots; the component owns only projection rules.
type ConversationViewHost struct {
	device            func(context.Context, string) (assistantwire.Device, bool)
	fleetSessions     func(context.Context, string) ([]proto.Session, bool)
	sessions          func(context.Context, string) ([]proto.Session, error)
	fleetOn           func() bool
	rowSpace          func(context.Context, proto.Session) (string, bool)
	sameMachine       func(string, string) bool
	canonical         func(string) string
	session           func(context.Context, string, string) (proto.Session, bool)
	assistantMachines func(context.Context) []string
	dedupe            func([]proto.Session) []proto.Session
	preserveOffline   func(context.Context, string, []proto.Session) []proto.Session
}

// NewConversationViewHost binds the manager's conversation and machine readers.
func NewConversationViewHost(
	device func(context.Context, string) (assistantwire.Device, bool),
	fleetSessions func(context.Context, string) ([]proto.Session, bool),
	sessions func(context.Context, string) ([]proto.Session, error),
	fleetOn func() bool,
	rowSpace func(context.Context, proto.Session) (string, bool),
	sameMachine func(string, string) bool,
	canonical func(string) string,
	session func(context.Context, string, string) (proto.Session, bool),
	assistantMachines func(context.Context) []string,
	dedupe func([]proto.Session) []proto.Session,
	preserveOffline func(context.Context, string, []proto.Session) []proto.Session,
) ConversationViewHost {
	return ConversationViewHost{device: device, fleetSessions: fleetSessions, sessions: sessions, fleetOn: fleetOn, rowSpace: rowSpace,
		sameMachine: sameMachine, canonical: canonical, session: session, assistantMachines: assistantMachines,
		dedupe: dedupe, preserveOffline: preserveOffline}
}

// ViewConversations projects the assistant snapshot's conversation list for one space.
func ViewConversations(ctx context.Context, host ConversationViewHost, machineID, mainID, mainMachineID string, withArchived bool, space string) []proto.Session {
	convs := []proto.Session{}
	if d, ok := host.device(ctx, machineID); ok {
		convs = appendMachineConversations(ctx, host, convs, d, "", space, true)
	}
	if space == "" {
		convs = appendExtraViewConversations(ctx, host, machineID, mainID, mainMachineID, true, convs)
		convs = host.preserveOffline(ctx, "", convs)
	}
	// Choose the authoritative copy before an archived row can expose a stale remote duplicate.
	if !withArchived {
		convs = slices.DeleteFunc(convs, func(c proto.Session) bool { return c.Archived })
	}
	return convs
}

func viewMachineConversations(ctx context.Context, host ConversationViewHost, d assistantwire.Device) []proto.Session {
	if host.fleetOn() {
		// Select headless conversations before copying, decorating, or serializing a potentially large inventory.
		rows, found := host.fleetSessions(ctx, d.ID)
		if !found {
			return nil
		}
		return rows
	}
	list, _ := host.sessions(ctx, d.ID)
	return list
}

func appendMachineConversations(ctx context.Context, host ConversationViewHost, convs []proto.Session, d assistantwire.Device, machine, space string, withArchived bool) []proto.Session {
	rows := viewMachineConversations(ctx, host, d)
	return Append(convs, rows, machine, space, withArchived, func(c proto.Session) (string, bool) {
		// A separate main route still needs an independent lookup; fleet snapshots already resolved placeholders.
		if c.LogicalPlaceholder && host.fleetOn() {
			return c.Space, true
		}
		return host.rowSpace(ctx, c)
	})
}

func appendExtraViewConversations(ctx context.Context, host ConversationViewHost, machineID, mainID, mainMachineID string, withArchived bool, convs []proto.Session) []proto.Session {
	appendConv := func(machine string, c proto.Session) {
		convs = Append(convs, []proto.Session{c}, machine, "", withArchived, func(c proto.Session) (string, bool) { return host.rowSpace(ctx, c) })
	}
	if mainMachineID != "" && !host.sameMachine(mainMachineID, machineID) {
		if c, ok := host.session(ctx, mainMachineID, mainID); ok && c.Assistant {
			appendConv(mainMachineID, c)
		}
	}
	primaryCanon := host.canonical(machineID)
	for _, mid := range host.assistantMachines(ctx) {
		if mid == "" || host.canonical(mid) == primaryCanon {
			continue
		}
		if d, ok := host.device(ctx, mid); ok {
			convs = appendMachineConversations(ctx, host, convs, d, d.ID, "", withArchived)
		}
	}
	return host.dedupe(convs)
}
